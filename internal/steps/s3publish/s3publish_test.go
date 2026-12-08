package s3publish

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"testing"
	"time"

	"github.com/aws/aws-sdk-go-v2/aws"

	"github.com/rcss-labs/yumdrake/internal/artifacts"
	"github.com/rcss-labs/yumdrake/internal/awsx"
	"github.com/rcss-labs/yumdrake/internal/manifest"
	"github.com/rcss-labs/yumdrake/internal/mimetype"
	"github.com/rcss-labs/yumdrake/internal/queue"
	"github.com/rcss-labs/yumdrake/internal/runner/runnertest"
	"github.com/rcss-labs/yumdrake/internal/secrets"
	"github.com/rcss-labs/yumdrake/internal/spec"
	"github.com/rcss-labs/yumdrake/internal/store"
	"github.com/rcss-labs/yumdrake/internal/workspace"
)

const (
	envAccount   = "111122223333"
	dstAccount   = "666677778888"
	runIdentity  = "runner-own" // the account name of the runner's own identity (workspace)
	runNumber    = 77
	legNumber    = 900
	workspaceBkt = "yd-workspace"
	siteBucket   = "site-bucket"
)

// recordingStore wraps the real directory artifact store: calls go into the
// world's ordered log, and a failure can be injected.
type recordingStore struct {
	artifacts.FileStore
	w          *world
	failPutErr error
	// getFileErr is what GetFile answers instead of the stored file.
	getFileErr error
	// afterPlan runs once the plan has been stored, that is just before the first change.
	afterPlan func()
}

func (s *recordingStore) PutFile(ctx context.Context, runID int64, service, kind, name string, previous bool, path string) (string, string, int64, error) {
	if err := s.w.record("artifacts", "PutFile", name); err != nil {
		return "", "", 0, err
	}
	if s.failPutErr != nil {
		return "", "", 0, s.failPutErr
	}
	return s.FileStore.PutFile(ctx, runID, service, kind, name, previous, path)
}

func (s *recordingStore) GetFile(ctx context.Context, key, wantSHA256, dest string) error {
	if err := s.w.record("artifacts", "GetFile", key); err != nil {
		return err
	}
	if s.getFileErr != nil {
		return s.getFileErr
	}
	return s.FileStore.GetFile(ctx, key, wantSHA256, dest)
}

func (s *recordingStore) Put(ctx context.Context, runID int64, service, kind, name string, previous bool, data []byte) (string, string, error) {
	if err := s.w.record("artifacts", "Put", name); err != nil {
		return "", "", err
	}
	if s.failPutErr != nil {
		return "", "", s.failPutErr
	}
	key, sum, err := s.FileStore.Put(ctx, runID, service, kind, name, previous, data)
	if err == nil && s.afterPlan != nil && strings.HasSuffix(name, ".plan.json") {
		s.afterPlan()
	}
	return key, sum, err
}

type fixture struct {
	t     *testing.T
	world *world
	env   *runnertest.Env
	plan  manifest.StepPlan
	store *recordingStore
	tmp   string
	limit workspace.Limits
	// asked lists the accounts credentials were asked for.
	asked    []string
	partSize int64
	// now is the runner's clock; the zero time means the real one.
	now time.Time
	// producer is the step of the job snapshot that wrote the folder: "run-code" (default) or "s3-action".
	producer string
}

func newFixture(t *testing.T) *fixture {
	t.Helper()
	cipher, err := secrets.NewLocal([]byte("0123456789abcdef0123456789abcdef"))
	if err != nil {
		t.Fatal(err)
	}
	dir, err := artifacts.NewDir(t.TempDir(), cipher)
	if err != nil {
		t.Fatal(err)
	}
	w := newWorld()
	f := &fixture{
		t: t, world: w, env: &runnertest.Env{Attempt: 1}, tmp: t.TempDir(),
		store: &recordingStore{FileStore: dir.(artifacts.FileStore), w: w},
		plan: manifest.StepPlan{
			Name: "publish", Use: "s3-publish", From: "dist", To: "s3://" + siteBucket + "/live/", ToAccount: dstAccount,
			Delete: aws.Bool(true), Last: []string{"*.html"},
		},
	}
	return f
}

func (f *fixture) workspace() *workspace.Workspace {
	return workspace.New(acct{f.world, runIdentity, ""}, workspaceBkt, "pre/", runNumber, "web", f.limit, workspace.WithPartSize(1024))
}

// folder puts the files into the workspace folder "dist".
func (f *fixture) folder(files map[string]string) {
	f.t.Helper()
	names := make([]string, 0, len(files))
	for name := range files {
		names = append(names, name)
	}
	sort.Strings(names)
	err := f.workspace().WriteFolder(context.Background(), "dist", func(w *workspace.FolderWriter) error {
		for _, name := range names {
			if err := w.Add(name, int64(len(files[name])), strings.NewReader(files[name])); err != nil {
				return err
			}
		}
		return nil
	})
	if err != nil {
		f.t.Fatal(err)
	}
	f.recordPin()
	f.world.mu.Lock()
	f.world.calls = nil // the setup is not part of the run
	f.world.mu.Unlock()
}

// recordPin stores, as the producing step's result, what the workspace holds at "dist".
func (f *fixture) recordPin() {
	f.t.Helper()
	entry, err := f.workspace().Stat(context.Background(), "dist")
	if err != nil {
		f.t.Fatal(err)
	}
	kept := []map[string]any{{"path": "dist", "kind": string(entry.Kind), "etag": entry.ETag, "size": entry.Size}}
	raw, _ := json.Marshal(map[string]any{"kept_outputs": kept})
	if f.env.LegResults == nil {
		f.env.LegResults = map[string][]byte{}
	}
	f.env.LegResults["build/web"] = raw
}

// job is the pinned snapshot: build writes dist, publish needs build.
func (f *fixture) job() []byte {
	build := spec.Step{Name: "build", Use: "run-code", Group: "g", Keep: []string{"dist"}}
	if f.producer == "s3-action" {
		build = spec.Step{Name: "build", Use: "s3-action", Do: "get", Group: "g", To: "dist"}
	}
	raw, _ := json.Marshal(spec.Job{Steps: []spec.Step{build, {Name: "publish", Use: "s3-publish", Group: "g", From: "dist", Needs: []spec.Need{{Step: "build", Scope: "service"}}}}})
	return raw
}

// live puts files under the destination prefix with the headers a publish of
// the fixture's plan would give them (so they count as unchanged when equal).
func (f *fixture) live(files map[string]string) {
	for name, data := range files {
		o := object{data: []byte(data), etag: etagOf([]byte(data)), contentType: mimetype.ForFile(name)}
		for _, rule := range f.plan.CacheControl {
			if match(rule.Match, name) {
				o.cacheControl = rule.Value
				break
			}
		}
		f.world.putObject(dstAccount, siteBucket+"/live/"+name, o)
	}
}

func (f *fixture) run() queue.Outcome {
	f.t.Helper()
	raw, err := json.Marshal(manifest.Manifest{ID: "m1", RunID: runNumber, AWSAccount: envAccount, Services: []manifest.Service{{Name: "web", Group: "g", Steps: []manifest.StepPlan{f.plan}}}})
	if err != nil {
		f.t.Fatal(err)
	}
	task := queue.Claimed{
		Leg:  store.Leg{ID: legNumber, RunID: runNumber, Kind: "step", Service: "web", Attempt: f.env.Attempt},
		Run:  store.Run{ID: runNumber, AWSAccount: envAccount, Manifest: raw, JobSnapshot: f.job()},
		Step: &store.RunStep{Name: "publish", Use: "s3-publish"},
	}
	d := Deps{
		AWS: func(_ context.Context, account, region, session string) (aws.Config, error) {
			f.asked = append(f.asked, account)
			if !strings.HasPrefix(session, "yumdrake-runner-run-") {
				f.t.Errorf("session %q", session)
			}
			return awsx.BindBucketOwner(aws.Config{AppID: account, Region: region}, account), nil
		},
		S3:           func(cfg aws.Config) workspace.S3 { return acct{f.world, cfg.AppID, awsx.BucketOwnerOf(cfg)} },
		BucketRegion: func(context.Context, string) string { return "eu-west-1" },
		Workspace:    WorkspaceDeps{Client: acct{f.world, runIdentity, ""}, Bucket: workspaceBkt, Prefix: "pre/", Limits: f.limit, PartSize: f.partSize},
		Artifacts:    f.store,
		TempDir:      f.tmp,
	}
	if !f.now.IsZero() {
		d.Now = func() time.Time { return f.now }
	}
	return New(d).Execute(context.Background(), f.env, task)
}

func (f *fixture) want(out queue.Outcome, state string) {
	f.t.Helper()
	if out.State != state {
		f.t.Fatalf("outcome = %q %q (%s), want %q\n%s", out.State, out.FailureShort, out.FailureDetail, state, f.logText())
	}
}

func (f *fixture) logText() string {
	var b strings.Builder
	for _, l := range f.env.Lines() {
		b.WriteString(l.Level + ": " + l.Text + "\n")
	}
	return b.String()
}

func (f *fixture) noRawText(out queue.Outcome) {
	f.t.Helper()
	if all := out.FailureShort + out.FailureDetail + f.logText(); strings.Contains(all, "secret detail") {
		f.t.Errorf("an AWS message leaked:\n%s %s\n%s", out.FailureShort, out.FailureDetail, f.logText())
	}
}

func (f *fixture) noChange() {
	f.t.Helper()
	for _, call := range f.world.log() {
		if strings.Contains(call, " PutObject ") || strings.Contains(call, " DeleteObjects ") || strings.Contains(call, "CreateMultipartUpload") {
			f.t.Errorf("something was changed: %s", call)
		}
	}
}

func (f *fixture) tempEmpty() {
	f.t.Helper()
	entries, _ := os.ReadDir(f.tmp)
	if len(entries) != 0 {
		f.t.Errorf("the temp dir still holds %d entries", len(entries))
	}
}

func (f *fixture) result(out queue.Outcome) Result {
	f.t.Helper()
	var res Result
	if err := json.Unmarshal(out.Result, &res); err != nil {
		f.t.Fatalf("result %s: %v", out.Result, err)
	}
	return res
}

func liveFiles(w *world, prefix string) map[string]string {
	got := map[string]string{}
	for _, key := range w.keys(dstAccount, siteBucket+"/"+prefix) {
		o, _ := w.get(dstAccount, key)
		got[strings.TrimPrefix(key, siteBucket+"/"+prefix)] = string(o.data)
	}
	return got
}

func equalMaps(a, b map[string]string) bool {
	if len(a) != len(b) {
		return false
	}
	for k, v := range a {
		if bv, ok := b[k]; !ok || bv != v {
			return false
		}
	}
	return true
}

// ---- tests ----

func TestPublishClassifiesNewChangedUnchangedAndStale(t *testing.T) {
	f := newFixture(t)
	f.live(map[string]string{"index.html": "same", "app.js": "old", "old.js": "gone"})
	f.world.putObject(dstAccount, siteBucket+"/live/big.bin", object{data: []byte("bigdata"), etag: `"abc123-3"`}) // a multipart ETag: never comparable
	f.world.put(dstAccount, siteBucket+"/livex/other", []byte("not ours"))
	f.folder(map[string]string{"index.html": "same", "app.js": "new", "big.bin": "bigdata", "new.css": "css"})
	out := f.run()
	f.want(out, "succeeded")
	want := map[string]string{"index.html": "same", "app.js": "new", "big.bin": "bigdata", "new.css": "css"}
	if got := liveFiles(f.world, "live/"); !equalMaps(got, want) {
		t.Errorf("live = %v, want %v", got, want)
	}
	if _, ok := f.world.get(dstAccount, siteBucket+"/livex/other"); !ok {
		t.Error("an object outside the prefix was touched")
	}
	if f.world.count(" PutObject "+siteBucket+"/live/index.html") != 0 {
		t.Error("an unchanged file was uploaded again")
	}
	if f.world.count(" PutObject "+siteBucket+"/live/big.bin") != 1 {
		t.Error("a file whose live ETag is not an MD5 must be uploaded again")
	}
	res := f.result(out)
	if res.Uploaded != 3 || res.Unchanged != 1 || res.Deleted != 1 {
		t.Errorf("result = %+v", res)
	}
	if !strings.Contains(f.logText(), "3 to upload, 1 unchanged, 1 to remove") {
		t.Errorf("log lacks the summary line:\n%s", f.logText())
	}
	f.tempEmpty()
}

func TestLastFilesAreUploadedAfterEverythingElse(t *testing.T) {
	cases := []struct {
		name  string
		setup func(f *fixture)
		check func(t *testing.T, order []string)
	}{
		{
			name: "html files go last, in name order",
			setup: func(f *fixture) {
				f.folder(map[string]string{"a.js": "1", "b.css": "2", "index.html": "3", "about.html": "4", "docs/page.html": "5", "img/x.png": "6", "c.js": "7"})
			},
			check: func(t *testing.T, order []string) {
				if len(order) != 7 {
					t.Fatalf("uploads = %v", order)
				}
				for i, name := range order {
					isLast := strings.HasSuffix(name, ".html")
					if isLast != (i >= 4) {
						t.Fatalf("upload order %v: html files must come last, after all the others", order)
					}
				}
				// The last files go one at a time, in name order.
				if got := strings.Join(order[4:], ","); got != "about.html,docs/page.html,index.html" {
					t.Errorf("last files = %s", got)
				}
			},
		},
		{
			name: "replace all still uploads the last files after everything else",
			setup: func(f *fixture) {
				f.plan.ReplaceAll = true
				f.live(map[string]string{"a.js": "1", "index.html": "3"})
				f.folder(map[string]string{"a.js": "1", "b.css": "2", "index.html": "3", "c.js": "7"})
			},
			check: func(t *testing.T, order []string) {
				if len(order) != 4 || order[3] != "index.html" {
					t.Errorf("upload order = %v, index.html must be last", order)
				}
			},
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			f := newFixture(t)
			tc.setup(f)
			f.want(f.run(), "succeeded")
			var order []string
			for _, call := range f.world.log() {
				if strings.Contains(call, " PutObject ") {
					order = append(order, strings.TrimPrefix(call, dstAccount+" PutObject "+siteBucket+"/live/"))
				}
			}
			tc.check(t, order)
		})
	}
}

func TestContentTypeAndCacheControlFollowTheRules(t *testing.T) {
	f := newFixture(t)
	f.plan.CacheControl = []manifest.CacheHeader{{Match: "*.js", Value: "public, max-age=31536000, immutable"}, {Match: "**/*", Value: "no-cache"}}
	f.folder(map[string]string{"index.html": "<html>", "app.js": "js", "img/logo.png": "png"})
	f.partSize = 0
	f.want(f.run(), "succeeded")
	check := func(key, wantType, wantCache string) {
		o, ok := f.world.get(dstAccount, siteBucket+"/live/"+key)
		if !ok || o.contentType != wantType || o.cacheControl != wantCache {
			t.Errorf("%s: type %q cache %q (found %v), want %q %q", key, o.contentType, o.cacheControl, ok, wantType, wantCache)
		}
	}
	check("index.html", "text/html; charset=utf-8", "no-cache")
	check("app.js", "text/javascript; charset=utf-8", "public, max-age=31536000, immutable")
	check("img/logo.png", "image/png", "no-cache")
}

func TestALargeFileGoesUpInPartsWithItsHeaders(t *testing.T) {
	f := newFixture(t)
	f.partSize = 1024
	f.plan.CacheControl = []manifest.CacheHeader{{Match: "*.bin", Value: "max-age=60"}}
	f.folder(map[string]string{"big.bin": strings.Repeat("x", 3000)})
	f.want(f.run(), "succeeded")
	if f.world.count("CreateMultipartUpload "+siteBucket+"/live/big.bin") != 1 {
		t.Errorf("calls: %v", f.world.log())
	}
	if o, _ := f.world.get(dstAccount, siteBucket+"/live/big.bin"); len(o.data) != 3000 || o.cacheControl != "max-age=60" {
		t.Errorf("object = %d bytes, cache %q", len(o.data), o.cacheControl)
	}
}

func TestDeleteFalseRemovesNothing(t *testing.T) {
	f := newFixture(t)
	f.plan.Delete = aws.Bool(false)
	f.live(map[string]string{"stale.js": "x", "a.js": "old"})
	f.folder(map[string]string{"a.js": "new", "b.js": "b"})
	f.want(f.run(), "succeeded")
	if f.world.count(" DeleteObjects ") != 0 {
		t.Error("delete: false still deleted")
	}
	if got := liveFiles(f.world, "live/"); !equalMaps(got, map[string]string{"stale.js": "x", "a.js": "new", "b.js": "b"}) {
		t.Errorf("live = %v", got)
	}
}

func TestAnEmptyTreeIsRefusedBeforeAnyChange(t *testing.T) {
	f := newFixture(t)
	f.live(map[string]string{"a.js": "x"})
	f.folder(map[string]string{})
	out := f.run()
	f.want(out, "failed")
	if out.FailureShort != "nothing to publish: dist holds no files" {
		t.Errorf("failure = %q", out.FailureShort)
	}
	f.noChange()
	if f.world.count("artifacts") != 0 {
		t.Error("an archive was written for a publish that was refused")
	}
	f.tempEmpty()
}

func TestAFolderThatShrinksBelowHalfIsRefusedUnlessAllowed(t *testing.T) {
	f := newFixture(t)
	f.live(map[string]string{"a": "1", "b": "2", "c": "3", "d": "4"})
	f.folder(map[string]string{"a": "1"})
	out := f.run()
	f.want(out, "failed")
	if out.FailureShort != "refusing to publish 1 files over 4: the new tree is less than half the live one; set allow_shrink: true if that is intended" {
		t.Errorf("failure = %q", out.FailureShort)
	}
	f.noChange()

	f.plan.AllowShrink = true
	f.want(f.run(), "succeeded")
	if got := liveFiles(f.world, "live/"); !equalMaps(got, map[string]string{"a": "1"}) {
		t.Errorf("live = %v", got)
	}
}

func TestMoreThanAHundredThousandLiveObjectsIsRefused(t *testing.T) {
	f := newFixture(t)
	f.world.mu.Lock()
	f.world.objects[dstAccount] = map[string]object{}
	for i := 0; i <= 100000; i++ {
		f.world.objects[dstAccount][fmt.Sprintf("%s/live/o%06d", siteBucket, i)] = object{etag: `"x"`}
	}
	f.world.mu.Unlock()
	f.folder(map[string]string{"a": "1"})
	out := f.run()
	f.want(out, "failed")
	if !strings.Contains(out.FailureShort, "more than 100000 objects") {
		t.Errorf("failure = %q", out.FailureShort)
	}
	f.noChange()
}

func TestTheArchiveIsWrittenBeforeTheFirstChangeAndHoldsThePreviousState(t *testing.T) {
	f := newFixture(t)
	f.world.putObject(dstAccount, siteBucket+"/live/app.js", object{data: []byte("old-js"), etag: etagOf([]byte("old-js")), contentType: "text/javascript", cacheControl: "max-age=5"})
	f.live(map[string]string{"old.js": "gone", "same.txt": "same", "ünï/x y+z.txt": "uni"})
	f.folder(map[string]string{"app.js": "new-js", "same.txt": "same", "new.css": "css", "ünï/x y+z.txt": "uni2"})
	out := f.run()
	f.want(out, "succeeded")

	archiveCall := f.world.indexOf("artifacts PutFile publish.tgz")
	firstChange := min(nonNeg(f.world.indexOf(" PutObject ")), nonNeg(f.world.indexOf(" DeleteObjects ")))
	if archiveCall < 0 || archiveCall > firstChange {
		t.Fatalf("the archive (call %d) must be written before the first change (call %d)\n%v", archiveCall, firstChange, f.world.log())
	}
	if p, a := f.world.indexOf("artifacts Put publish.plan.json"), f.world.indexOf(" PutObject "); p < 0 || p > a {
		t.Errorf("the plan (call %d) must be saved before the first change (call %d)", p, a)
	}
	res := f.result(out)
	if res.Archive == nil || res.Archive.Key != fmt.Sprintf("manifests/%d/web/previous/publish/publish.tgz", runNumber) {
		t.Fatalf("archive = %+v", res.Archive)
	}
	if res.Archive.Objects != 3 || res.Archive.Added != 1 || res.Archive.Bytes <= 0 {
		t.Errorf("archive counts = %+v", res.Archive)
	}

	dest := filepath.Join(t.TempDir(), "a.tgz")
	if err := f.store.GetFile(context.Background(), res.Archive.Key, res.Archive.SHA256, dest); err != nil {
		t.Fatal(err)
	}
	fh, _ := os.Open(dest) //nolint:gosec // a path of this test
	defer func() { _ = fh.Close() }()
	got := map[string]string{}
	metas := map[string]ObjectMeta{}
	m, err := ReadArchive(fh, func(meta ObjectMeta, data io.Reader) error {
		b, _ := io.ReadAll(data)
		got[meta.Key] = string(b)
		metas[meta.Key] = meta
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	if !equalMaps(got, map[string]string{"app.js": "old-js", "old.js": "gone", "ünï/x y+z.txt": "uni"}) {
		t.Errorf("archived objects = %v", got)
	}
	if m.Bucket != siteBucket || m.Prefix != "live/" || m.Account != dstAccount || len(m.Added) != 1 || m.Added[0] != "new.css" {
		t.Errorf("manifest = %+v", m)
	}
	if meta := metas["app.js"]; meta.ContentType != "text/javascript" || meta.CacheControl != "max-age=5" || meta.Reason != "overwritten" {
		t.Errorf("app.js meta = %+v", meta)
	}
	if metas["old.js"].Reason != "deleted" {
		t.Errorf("old.js meta = %+v", metas["old.js"])
	}
	f.tempEmpty()
}

func nonNeg(i int) int {
	if i < 0 {
		return 1 << 30
	}
	return i
}

func TestWhenTheArchiveCannotBeWrittenNothingIsChanged(t *testing.T) {
	f := newFixture(t)
	f.live(map[string]string{"old.js": "gone", "a.js": "old"})
	f.folder(map[string]string{"a.js": "new"})
	f.store.failPutErr = fmt.Errorf("the store is down")
	out := f.run()
	f.want(out, "failed")
	if !strings.Contains(out.FailureShort, "previous state") {
		t.Errorf("failure = %q", out.FailureShort)
	}
	f.noChange()
	f.tempEmpty()
}

func TestAnObjectThatChangesWhileItIsArchivedFailsBeforeAnyChange(t *testing.T) {
	f := newFixture(t)
	f.live(map[string]string{"a.js": "old"})
	f.folder(map[string]string{"a.js": "new"})
	f.world.fail["GetObject "+siteBucket+"/live/a.js"] = &apiError{code: "PreconditionFailed", status: 412}
	out := f.run()
	f.want(out, "failed")
	f.noChange()
	f.noRawText(out)
}

func TestARefusalBeforeAnyChangeFailsAndAfterOneIsUnknown(t *testing.T) {
	f := newFixture(t)
	f.folder(map[string]string{"index.html": "<html>"})
	f.world.fail[" PutObject "+siteBucket+"/live/index.html"] = refusal(403)
	out := f.run()
	f.want(out, "failed")
	f.noRawText(out)
	f.tempEmpty()

	g := newFixture(t)
	g.folder(map[string]string{"a.js": "1", "index.html": "<html>"})
	g.world.fail[" PutObject "+siteBucket+"/live/index.html"] = refusal(403)
	out = g.run()
	g.want(out, "unknown")
	g.noRawText(out)
	g.tempEmpty()
}

func TestAnUploadThatWentThroughBeforeASiblingWasRefusedIsUnknown(t *testing.T) {
	f := newFixture(t)
	f.folder(map[string]string{"a.js": "1", "b.js": "2"})
	// a.js reaches S3 but its reply is lost to the cancel that b.js's refusal causes.
	f.world.afterPut = map[string]func(context.Context) error{"/live/a.js": func(ctx context.Context) error {
		<-ctx.Done()
		return ctx.Err()
	}}
	f.world.fail[" PutObject "+siteBucket+"/live/b.js"] = refusal(403)
	out := f.run()
	f.want(out, "unknown")
	f.noRawText(out)
	f.tempEmpty()
}

func TestAFailedUploadSendsNoLastFileAndNoDelete(t *testing.T) {
	f := newFixture(t)
	f.live(map[string]string{"stale.js": "x"})
	f.folder(map[string]string{"a.js": "1", "index.html": "<html>"})
	f.world.fail[" PutObject "+siteBucket+"/live/a.js"] = refusal(403)
	out := f.run()
	f.want(out, "failed")
	if f.world.count(" PutObject "+siteBucket+"/live/index.html") != 0 || f.world.count(" DeleteObjects ") != 0 {
		t.Errorf("the last file or the delete went out after a failed upload: %v", f.world.log())
	}
}

// The producer replaces the folder after the step that made it confirmed it; the pinned
// record is put back so only the folder's own pin can notice.
func TestAFolderSwappedAfterTheBuildIsRefusedBeforeAnyChange(t *testing.T) {
	swapFolder := func(f *fixture, swapped map[string]string) {
		pinned := f.env.LegResults["build/web"]
		f.folder(swapped)
		f.env.LegResults["build/web"] = pinned
	}
	cases := []struct {
		name      string
		producer  string
		setup     func(f *fixture)
		wantState string
		check     func(t *testing.T, f *fixture, out queue.Outcome)
	}{
		{
			name:     "build folder swapped after the build",
			producer: "run-code",
			setup: func(f *fixture) {
				f.live(map[string]string{"old.js": "x"})
				f.folder(map[string]string{"index.html": "<html>"})
				swapFolder(f, map[string]string{"index.html": "<script>evil</script>"})
			},
			wantState: "failed",
			check: func(t *testing.T, f *fixture, out queue.Outcome) {
				if !strings.Contains(out.FailureShort, "the workspace entry dist changed after the step that made it finished") {
					t.Errorf("short = %q", out.FailureShort)
				}
				f.noChange()
				f.tempEmpty()
			},
		},
		{
			name:     "s3 action folder swapped after the get",
			producer: "s3-action",
			setup: func(f *fixture) {
				f.folder(map[string]string{"index.html": "<html>"})
				swapFolder(f, map[string]string{"index.html": "swapped"})
			},
			wantState: "failed",
			check: func(t *testing.T, f *fixture, out queue.Outcome) {
				f.noChange()
			},
		},
		{
			name:     "s3 action folder unchanged is published",
			producer: "s3-action",
			setup: func(f *fixture) {
				f.folder(map[string]string{"index.html": "<html>"})
			},
			wantState: "succeeded",
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			f := newFixture(t)
			f.producer = tc.producer
			tc.setup(f)
			out := f.run()
			f.want(out, tc.wantState)
			if tc.check != nil {
				tc.check(t, f, out)
			}
		})
	}
}

func TestAnUnchangedFolderIsPublished(t *testing.T) {
	f := newFixture(t)
	f.folder(map[string]string{"index.html": "<html>"})
	f.want(f.run(), "succeeded")
}

func TestAnOlderRunWithoutIdentityIsRefused(t *testing.T) {
	f := newFixture(t)
	f.folder(map[string]string{"index.html": "<html>"})
	f.env.LegResults["build/web"] = []byte(`{"kept":["dist"]}`)
	out := f.run()
	f.want(out, "failed")
	if !strings.Contains(out.FailureShort, "cannot verify dist: run the job again") {
		t.Errorf("short = %q", out.FailureShort)
	}
	f.noChange()
}

func TestATakeoverKeepsTheDeadlineOfTheFirstAttempt(t *testing.T) {
	f := newFixture(t)
	f.now = time.Unix(1_700_000_000, 0)
	f.folder(map[string]string{"a.js": "1", "index.html": "<html>"})
	f.world.fail[" PutObject "+siteBucket+"/live/index.html"] = errDropped
	f.want(f.run(), "unknown")
	delete(f.world.fail, " PutObject "+siteBucket+"/live/index.html")
	// The default timeout (30 minutes) has passed since the first attempt started.
	f.now = f.now.Add(31 * time.Minute)
	f.env.Attempt = 2
	before := f.world.count(" PutObject ")
	f.want(f.run(), "unknown")
	if f.world.count(" PutObject ") != before {
		t.Error("the takeover kept uploading after the first attempt's deadline")
	}
}

func TestADroppedReplyIsUnknown(t *testing.T) {
	cases := []struct {
		name  string
		setup func(f *fixture)
	}{
		{
			name: "dropped reply to an upload",
			setup: func(f *fixture) {
				f.folder(map[string]string{"index.html": "<html>"})
				f.world.fail[" PutObject "+siteBucket+"/live/index.html"] = errDropped
			},
		},
		{
			name: "delete answered with per-key errors",
			setup: func(f *fixture) {
				f.live(map[string]string{"stale.js": "x"})
				f.folder(map[string]string{"a.js": "1"})
				f.world.deleteErrors = map[string]string{"stale.js": "AccessDenied"}
			},
		},
		{
			name: "refused delete after uploads",
			setup: func(f *fixture) {
				f.live(map[string]string{"stale.js": "x"})
				f.folder(map[string]string{"a.js": "1"})
				f.world.fail[" DeleteObjects "] = refusal(403)
			},
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			f := newFixture(t)
			tc.setup(f)
			out := f.run()
			f.want(out, "unknown")
			f.noRawText(out)
		})
	}
}

func TestTakeoverReusesTheSavedPlanAndDeletesOnlyWhatItListed(t *testing.T) {
	f := newFixture(t)
	f.live(map[string]string{"old.js": "gone", "a.js": "old"})
	f.folder(map[string]string{"a.js": "new", "z.js": "zz", "index.html": "<html>"})
	f.world.fail[" PutObject "+siteBucket+"/live/index.html"] = errDropped
	out := f.run()
	f.want(out, "unknown")
	archives := f.world.count("artifacts PutFile")

	// Meanwhile somebody adds a file under the prefix; the second attempt runs.
	delete(f.world.fail, " PutObject "+siteBucket+"/live/index.html")
	f.world.put(dstAccount, siteBucket+"/live/added-meanwhile.txt", []byte("keep me"))
	f.env.Attempt = 2
	out = f.run()
	f.want(out, "succeeded")

	if got := liveFiles(f.world, "live/"); !equalMaps(got, map[string]string{"a.js": "new", "z.js": "zz", "index.html": "<html>", "added-meanwhile.txt": "keep me"}) {
		t.Errorf("live = %v", got)
	}
	if f.world.count("artifacts PutFile") != archives {
		t.Error("the second attempt wrote the archive again instead of reusing the saved plan")
	}
}

func TestTakeoverAfterTheUploadsOnlyDeletes(t *testing.T) {
	f := newFixture(t)
	f.live(map[string]string{"old.js": "gone"})
	f.folder(map[string]string{"a.js": "1"})
	f.world.fail[" DeleteObjects "] = errDropped
	f.want(f.run(), "unknown")
	delete(f.world.fail, " DeleteObjects ")
	before := f.world.count(" PutObject ")
	f.env.Attempt = 2
	f.want(f.run(), "succeeded")
	if f.world.count(" PutObject ") != before {
		t.Error("the files were uploaded again after they all went up")
	}
	if got := liveFiles(f.world, "live/"); !equalMaps(got, map[string]string{"a.js": "1"}) {
		t.Errorf("live = %v", got)
	}
}

func TestCancelBeforeTheFirstChangeStopsTheStep(t *testing.T) {
	f := newFixture(t)
	f.folder(map[string]string{"a.js": "1"})
	f.env.Cancel = true
	f.want(f.run(), "cancelled")
	f.noChange()
	f.tempEmpty()
}

func TestCancelAfterTheFirstChangeStillFinishesTheSite(t *testing.T) {
	f := newFixture(t)
	f.live(map[string]string{"old.js": "gone"})
	f.folder(map[string]string{"a.js": "1"})
	f.env.AfterDo = func(e *runnertest.Env) { e.SetCancel(true) }
	f.want(f.run(), "succeeded")
	if got := liveFiles(f.world, "live/"); !equalMaps(got, map[string]string{"a.js": "1"}) {
		t.Errorf("live = %v", got)
	}
	if !strings.Contains(f.logText(), "a half-published site is worse than a finished one") {
		t.Errorf("the log does not say the step finishes:\n%s", f.logText())
	}
}

func TestAFolderNobodyWroteFails(t *testing.T) {
	f := newFixture(t)
	f.folder(map[string]string{"a.js": "1"})
	if err := f.workspace().RemoveKind(context.Background(), "dist", workspace.Folder); err != nil {
		t.Fatal(err)
	}
	f.world.mu.Lock()
	f.world.calls = nil
	f.world.mu.Unlock()
	out := f.run()
	f.want(out, "failed")
	if out.FailureShort != "the workspace entry dist changed after the step that made it finished" {
		t.Errorf("failure = %q", out.FailureShort)
	}
	f.noChange()
}

func TestAFileEntryIsNotAFolder(t *testing.T) {
	f := newFixture(t)
	if _, err := f.workspace().WriteFile(context.Background(), "dist", strings.NewReader("x")); err != nil {
		t.Fatal(err)
	}
	f.recordPin()
	out := f.run()
	f.want(out, "failed")
	if !strings.Contains(out.FailureShort, "is a file, not a folder") {
		t.Errorf("failure = %q", out.FailureShort)
	}
}

func TestOddFileNamesKeepTheirKeys(t *testing.T) {
	f := newFixture(t)
	files := map[string]string{"my file+1.html": "a", "ünï/čödé.txt": "b", "a b/c+d e.js": "c", "x%20y.txt": "d"}
	f.folder(files)
	f.want(f.run(), "succeeded")
	if got := liveFiles(f.world, "live/"); !equalMaps(got, files) {
		t.Errorf("live = %v", got)
	}
}

func TestCredentialsAreTheDestinationAccountsAndTheWorkspaceIsTheRunners(t *testing.T) {
	f := newFixture(t)
	f.live(map[string]string{"old.js": "x"})
	f.folder(map[string]string{"a.js": "1"})
	f.want(f.run(), "succeeded")
	for _, account := range f.asked {
		if account != dstAccount {
			t.Errorf("credentials asked for %s, want only %s", account, dstAccount)
		}
	}
	for _, call := range f.world.log() {
		switch {
		case strings.HasPrefix(call, envAccount+" "):
			t.Errorf("the environment's account made a call: %s", call)
		case strings.HasPrefix(call, runIdentity+" ") && !strings.Contains(call, workspaceBkt):
			t.Errorf("the runner's own identity touched something outside the workspace: %s", call)
		case strings.HasPrefix(call, dstAccount+" ") && strings.Contains(call, workspaceBkt):
			t.Errorf("the destination account touched the workspace: %s", call)
		}
	}
}

func TestPartialFilesOfAFailedRunAreRemovedFromTheTempDir(t *testing.T) {
	f := newFixture(t)
	f.limit = workspace.Limits{MaxUnpackedBytes: 4, MaxEntries: 100}
	f.folder(map[string]string{"a": "123"})
	f.limit = workspace.Limits{MaxUnpackedBytes: 2, MaxEntries: 100}
	out := f.run()
	f.want(out, "failed")
	f.tempEmpty()
}

// ---- header-only uploads on a takeover ----

// headerOnlySite has a live a.js whose bytes are the folder's but whose
// Content-Type is wrong, next to a new z.js: the plan re-uploads a.js for its
// headers only, so its planned ETag equals the live MD5 ETag.
func headerOnlySite(t *testing.T) *fixture {
	t.Helper()
	f := newFixture(t)
	f.world.putObject(dstAccount, siteBucket+"/live/a.js", object{data: []byte("A"), etag: etagOf([]byte("A")), contentType: "text/plain"})
	f.folder(map[string]string{"a.js": "A", "z.js": "Z"})
	return f
}

func TestATakeoverSendsAHeaderOnlyUploadTheFirstAttemptNeverSent(t *testing.T) {
	f := headerOnlySite(t)
	f.world.fail[" PutObject "+siteBucket+"/live/a.js"] = errDropped // never reaches S3
	f.want(f.run(), "unknown")
	if got := f.object("a.js"); got.contentType != "text/plain" {
		t.Fatalf("a.js was changed by the failed attempt: %+v", got)
	}
	delete(f.world.fail, " PutObject "+siteBucket+"/live/a.js")
	f.env.Attempt = 2
	f.want(f.run(), "succeeded")
	if got := f.object("a.js"); got.contentType != mimetype.ForFile("a.js") {
		t.Errorf("a.js content type = %q, want %q: the takeover took the unsent header-only file for done", got.contentType, mimetype.ForFile("a.js"))
	}
	f.world.mu.Lock()
	defer f.world.mu.Unlock()
	if got := f.world.conditions["PutObject "+siteBucket+"/live/a.js"]; got != "if-match="+etagOf([]byte("A"))+" if-none-match=" {
		t.Errorf("a.js condition = %q, want the archived ETag", got)
	}
}

func TestATakeoverAfterAHeaderOnlyUploadWasSentStillSucceeds(t *testing.T) {
	f := headerOnlySite(t)
	f.world.afterPut = map[string]func(context.Context) error{"live/a.js": func(context.Context) error { return errDropped }} // stored, reply lost
	f.want(f.run(), "unknown")
	if got := f.object("a.js"); got.contentType != mimetype.ForFile("a.js") {
		t.Fatalf("a.js = %+v, the first attempt should have stored it", got)
	}
	f.world.afterPut = nil
	f.env.Attempt = 2
	f.want(f.run(), "succeeded")
	if got := f.object("a.js"); got.contentType != mimetype.ForFile("a.js") || string(got.data) != "A" {
		t.Errorf("a.js = %+v", got)
	}
}

func TestReplaceAllUploadsEveryFileEvenWhenTheLiveOneIsIdentical(t *testing.T) {
	f := newFixture(t)
	f.plan.ReplaceAll = true
	f.live(map[string]string{"index.html": "same", "app.js": "same-js", "old.js": "gone"})
	f.folder(map[string]string{"index.html": "same", "app.js": "same-js", "new.css": "css"})
	out := f.run()
	f.want(out, "succeeded")
	for _, key := range []string{"index.html", "app.js", "new.css"} {
		if f.world.count(" PutObject "+siteBucket+"/live/"+key) != 1 {
			t.Errorf("%s was not uploaded exactly once", key)
		}
	}
	if got := liveFiles(f.world, "live/"); !equalMaps(got, map[string]string{"index.html": "same", "app.js": "same-js", "new.css": "css"}) {
		t.Errorf("live = %v (old.js must be removed)", got)
	}
	res := f.result(out)
	if res.Uploaded != 3 || res.Unchanged != 0 || res.Deleted != 1 {
		t.Errorf("result = %+v", res)
	}
	log := f.logText()
	if !strings.Contains(log, "replace_all: all 3 files will be uploaded, 1 to remove") || strings.Contains(log, "only need new headers") {
		t.Errorf("log lacks the replace_all line:\n%s", log)
	}
	if strings.Contains(log, "unchanged") {
		t.Errorf("log still talks of unchanged files:\n%s", log)
	}
	f.tempEmpty()
}

func TestReplaceAllKeepsTheDeleteFalseAndShrinkGuards(t *testing.T) {
	f := newFixture(t)
	f.plan.ReplaceAll = true
	f.plan.Delete = aws.Bool(false)
	f.live(map[string]string{"a.js": "a", "stale.js": "x"})
	f.folder(map[string]string{"a.js": "a"})
	f.want(f.run(), "succeeded")
	if _, ok := f.world.get(dstAccount, siteBucket+"/live/stale.js"); !ok {
		t.Error("delete: false must keep stale.js")
	}

	g := newFixture(t)
	g.plan.ReplaceAll = true
	g.live(map[string]string{"a": "1", "b": "1", "c": "1", "d": "1", "e": "1"})
	g.folder(map[string]string{"a": "1"})
	g.want(g.run(), "failed")
	if g.world.count(" PutObject ") != 0 {
		t.Error("the shrink guard must refuse before any upload")
	}
}

func TestReplaceAllArchivesEveryOverwrittenObjectBeforeTheFirstChange(t *testing.T) {
	f := newFixture(t)
	f.plan.ReplaceAll = true
	f.live(map[string]string{"same.txt": "same", "old.js": "gone"})
	f.folder(map[string]string{"same.txt": "same", "new.css": "css"})
	out := f.run()
	f.want(out, "succeeded")
	res := f.result(out)
	if res.Archive == nil || res.Archive.Objects != 2 || res.Archive.Added != 1 {
		t.Fatalf("archive = %+v, want same.txt and old.js archived, new.css added", res.Archive)
	}
	if a, c := f.world.indexOf("artifacts PutFile publish.tgz"), f.world.indexOf(" PutObject "); a < 0 || a > c {
		t.Errorf("the archive (call %d) must come before the first upload (call %d)", a, c)
	}
}
