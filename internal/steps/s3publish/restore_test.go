package s3publish

import (
	"context"
	"encoding/json"
	"fmt"
	"io/fs"
	"slices"
	"strings"
	"testing"

	"github.com/aws/aws-sdk-go-v2/aws"

	"github.com/rcss-labs/yumdrake/internal/awsx"
	"github.com/rcss-labs/yumdrake/internal/manifest"
	"github.com/rcss-labs/yumdrake/internal/queue"
	"github.com/rcss-labs/yumdrake/internal/runner/runnertest"
	"github.com/rcss-labs/yumdrake/internal/store"
	"github.com/rcss-labs/yumdrake/internal/workspace"
)

const (
	restoreNumber = 78
	restoreLeg    = 901
	restoreStep   = "restore-publish-publish"
)

// restoreOf describes one restore step: what it puts back and how it runs.
type restoreOf struct {
	run     int64 // the run being restored
	step    string
	result  Result
	thisRun int64
	env     *runnertest.Env
	// tamper changes what the plan pinned before the step runs.
	tamper func(*manifest.RestorePublish)
	// tweak changes the step plan itself (destination, account).
	tweak func(*manifest.StepPlan)
	// partSize is the multipart part size of the restore; 0 means the default.
	partSize int64
}

// publishFor runs the fixture's publish and returns what restoring it takes.
func (f *fixture) publishFor(t *testing.T) restoreOf {
	t.Helper()
	out := f.run()
	f.want(out, "succeeded")
	return restoreOf{run: runNumber, step: "publish", result: f.result(out), thisRun: restoreNumber, env: &runnertest.Env{Attempt: 1}}
}

func (f *fixture) restore(r restoreOf) queue.Outcome {
	f.t.Helper()
	pin := &manifest.RestorePublish{SourceRun: r.run, SourceStep: r.step, Bucket: r.result.Bucket, Prefix: r.result.Prefix}
	if a := r.result.Archive; a != nil {
		pin.ArchiveKey, pin.ArchiveSHA256, pin.PlanKey, pin.PlanSHA256 = a.Key, a.SHA256, a.PlanKey, a.PlanSHA256
	}
	if r.tamper != nil {
		r.tamper(pin)
	}
	plan := manifest.StepPlan{Name: "restore-publish-" + r.step, Use: "restore-publish", To: f.plan.To, ToAccount: dstAccount, Restore: pin}
	if r.tweak != nil {
		r.tweak(&plan)
	}
	raw, err := json.Marshal(manifest.Manifest{ID: "m2", RunID: r.thisRun, AWSAccount: envAccount, Services: []manifest.Service{{Name: "web", Group: "g", Steps: []manifest.StepPlan{plan}}}})
	if err != nil {
		f.t.Fatal(err)
	}
	task := queue.Claimed{
		Leg:  store.Leg{ID: restoreLeg, RunID: r.thisRun, Kind: "step", Service: "web", Attempt: r.env.Attempt},
		Run:  store.Run{ID: r.thisRun, Kind: "restore", AWSAccount: envAccount, Manifest: raw},
		Step: &store.RunStep{Name: plan.Name, Use: "restore-publish"},
	}
	d := Deps{
		AWS: func(_ context.Context, account, region, session string) (aws.Config, error) {
			f.asked = append(f.asked, account)
			return awsx.BindBucketOwner(aws.Config{AppID: account, Region: region}, account), nil
		},
		S3:           func(cfg aws.Config) workspace.S3 { return acct{f.world, cfg.AppID, awsx.BucketOwnerOf(cfg)} },
		BucketRegion: func(context.Context, string) string { return "eu-west-1" },
		Artifacts:    f.store,
		TempDir:      f.tmp,
		Workspace:    WorkspaceDeps{PartSize: r.partSize},
	}
	return NewRestore(d).Execute(context.Background(), r.env, task)
}

func (f *fixture) wantRestored(out queue.Outcome, state string, r restoreOf) {
	f.t.Helper()
	if out.State != state {
		var lines []string
		for _, l := range r.env.Lines() {
			lines = append(lines, l.Level+": "+l.Text)
		}
		f.t.Fatalf("restore outcome = %q %q (%s), want %q\n%s", out.State, out.FailureShort, out.FailureDetail, state, strings.Join(lines, "\n"))
	}
}

func (f *fixture) object(key string) object {
	o, _ := f.world.get(dstAccount, siteBucket+"/live/"+key)
	return o
}

// aSite puts A and B live with distinctive headers, publishes a folder that
// overwrites A, deletes B and adds C.
func aSite(t *testing.T) (*fixture, restoreOf) {
	t.Helper()
	f := newFixture(t)
	f.world.putObject(dstAccount, siteBucket+"/live/a.html", object{data: []byte("A0"), etag: etagOf([]byte("A0")), contentType: "text/html; charset=latin1",
		cacheControl: "max-age=1", contentEncoding: "identity", language: "en", contentDisposition: "inline", metadata: map[string]string{"owner": "web"}, redirect: "/elsewhere"})
	f.world.putObject(dstAccount, siteBucket+"/live/b.css", object{data: []byte("B0"), etag: etagOf([]byte("B0")), contentType: "text/css", metadata: map[string]string{"k": "v"}})
	f.world.put(dstAccount, siteBucket+"/livex/other", []byte("not ours"))
	f.folder(map[string]string{"a.html": "A1", "c.js": "C1"})
	return f, f.publishFor(t)
}

func TestARestoreReversesAPublishExactly(t *testing.T) {
	f, r := aSite(t)
	if got := liveFiles(f.world, "live/"); !equalMaps(got, map[string]string{"a.html": "A1", "c.js": "C1"}) {
		t.Fatalf("after the publish: %v", got)
	}
	out := f.restore(r)
	f.wantRestored(out, "succeeded", r)
	if got := liveFiles(f.world, "live/"); !equalMaps(got, map[string]string{"a.html": "A0", "b.css": "B0"}) {
		t.Errorf("after the restore: %v", got)
	}
	a := f.object("a.html")
	if a.contentType != "text/html; charset=latin1" || a.cacheControl != "max-age=1" || a.contentEncoding != "identity" || a.language != "en" ||
		a.contentDisposition != "inline" || a.metadata["owner"] != "web" || a.redirect != "/elsewhere" {
		t.Errorf("a.html headers = %+v", a)
	}
	if b := f.object("b.css"); b.contentType != "text/css" || b.metadata["k"] != "v" {
		t.Errorf("b.css headers = %+v", b)
	}
	if _, ok := f.world.get(dstAccount, siteBucket+"/livex/other"); !ok {
		t.Error("an object outside the prefix was touched")
	}
	var res Result
	if err := json.Unmarshal(out.Result, &res); err != nil {
		t.Fatal(err)
	}
	if res.Uploaded != 2 || res.Deleted != 1 || res.LeftAlone != 0 || res.Archive == nil {
		t.Errorf("result = %+v", res)
	}
	f.tempEmpty()
}

func TestAKeyChangedSinceThePublishIsLeftAloneAndReported(t *testing.T) {
	cases := []struct {
		name  string
		setup func(f *fixture)
		check func(t *testing.T, f *fixture, r restoreOf, out queue.Outcome)
	}{
		{
			name: "overwritten since the publish is left alone and reported",
			setup: func(f *fixture) {
				f.world.put(dstAccount, siteBucket+"/live/a.html", []byte("A2 by somebody else")) // A changed after the publish
			},
			check: func(t *testing.T, f *fixture, r restoreOf, out queue.Outcome) {
				if got := liveFiles(f.world, "live/"); !equalMaps(got, map[string]string{"a.html": "A2 by somebody else", "b.css": "B0"}) {
					t.Errorf("after the restore: %v", got)
				}
				var res Result
				_ = json.Unmarshal(out.Result, &res)
				if res.LeftAlone != 1 || res.Uploaded != 1 || res.Deleted != 1 {
					t.Errorf("result = %+v", res)
				}
				var text []string
				for _, l := range r.env.Lines() {
					text = append(text, l.Text)
				}
				if !strings.Contains(strings.Join(text, "\n"), "a.html: changed since run #77") {
					t.Errorf("the log does not say why a.html is left alone:\n%s", strings.Join(text, "\n"))
				}
			},
		},
		{
			name: "added file somebody replaced is not removed",
			setup: func(f *fixture) {
				f.world.put(dstAccount, siteBucket+"/live/c.js", []byte("C2"))
			},
			check: func(t *testing.T, f *fixture, r restoreOf, out queue.Outcome) {
				if got := f.object("c.js"); string(got.data) != "C2" {
					t.Errorf("c.js = %q, want it left alone", got.data)
				}
			},
		},
		{
			name: "deleted file written again since is not overwritten",
			setup: func(f *fixture) {
				f.world.put(dstAccount, siteBucket+"/live/b.css", []byte("B2"))
			},
			check: func(t *testing.T, f *fixture, r restoreOf, out queue.Outcome) {
				if got := f.object("b.css"); string(got.data) != "B2" {
					t.Errorf("b.css = %q, want it left alone", got.data)
				}
			},
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			f, r := aSite(t)
			tc.setup(f)
			out := f.restore(r)
			f.wantRestored(out, "succeeded", r)
			tc.check(t, f, r, out)
		})
	}
}

func TestNothingRestorableFailsBeforeAnyChange(t *testing.T) {
	f, r := aSite(t)
	f.world.put(dstAccount, siteBucket+"/live/a.html", []byte("A2"))
	f.world.put(dstAccount, siteBucket+"/live/b.css", []byte("B2"))
	f.world.put(dstAccount, siteBucket+"/live/c.js", []byte("C2"))
	before := len(f.world.log())
	out := f.restore(r)
	f.wantRestored(out, "failed", r)
	if !strings.Contains(out.FailureShort, "nothing can be restored") || !strings.Contains(out.FailureShort, "run #77") {
		t.Errorf("failure = %q", out.FailureShort)
	}
	for _, call := range f.world.log()[before:] {
		if strings.Contains(call, " PutObject ") || strings.Contains(call, " DeleteObjects ") || strings.Contains(call, "artifacts Put") {
			t.Errorf("something was written: %s", call)
		}
	}
	f.tempEmpty()
}

func TestAnExpiredOrMissingCopyFailsBeforeAnyChange(t *testing.T) {
	for name, err := range map[string]error{"missing": fmt.Errorf("artifacts: read key: %w", fs.ErrNotExist)} {
		t.Run(name, func(t *testing.T) {
			f, r := aSite(t)
			f.store.getFileErr = err
			before := len(f.world.log())
			out := f.restore(r)
			f.wantRestored(out, "failed", r)
			if !strings.Contains(out.FailureShort, "the saved copy of the previous site has expired or is missing") {
				t.Errorf("failure = %q", out.FailureShort)
			}
			for _, call := range f.world.log()[before:] {
				if strings.Contains(call, " PutObject ") || strings.Contains(call, " DeleteObjects ") {
					t.Errorf("something was changed: %s", call)
				}
			}
			f.tempEmpty()
		})
	}
}

func TestAnArchiveWhoseChecksumDoesNotMatchIsRefused(t *testing.T) {
	f, r := aSite(t)
	r.tamper = func(p *manifest.RestorePublish) { p.ArchiveSHA256 = strings.Repeat("0", 64) }
	out := f.restore(r)
	f.wantRestored(out, "failed", r)
	if !strings.Contains(out.FailureShort, "does not match its checksum") {
		t.Errorf("failure = %q", out.FailureShort)
	}
	if got := liveFiles(f.world, "live/"); !equalMaps(got, map[string]string{"a.html": "A1", "c.js": "C1"}) {
		t.Errorf("the site changed: %v", got)
	}
	f.tempEmpty()
}

func TestTheRestoreArchivesWhatItWillChangeBeforeTheFirstChangeAndCanBeRestored(t *testing.T) {
	f, r := aSite(t)
	published := map[string]string{"a.html": "A1", "c.js": "C1"}
	before := len(f.world.log())
	out := f.restore(r)
	f.wantRestored(out, "succeeded", r)

	archive, first := -1, -1
	for i, call := range f.world.log()[before:] {
		switch {
		case archive < 0 && strings.Contains(call, fmt.Sprintf("artifacts PutFile %s.tgz", restoreStep)):
			archive = i
		case first < 0 && (strings.Contains(call, " PutObject ") || strings.Contains(call, " DeleteObjects ")):
			first = i
		}
	}
	if archive < 0 || first < 0 || archive > first {
		t.Fatalf("the archive (call %d) must come before the first change (call %d)", archive, first)
	}
	var res Result
	_ = json.Unmarshal(out.Result, &res)
	if res.Archive == nil || res.Archive.Key != fmt.Sprintf("manifests/%d/web/previous/publish/%s.tgz", restoreNumber, restoreStep) {
		t.Fatalf("archive = %+v", res.Archive)
	}
	if res.Archive.Objects != 2 || res.Archive.Added != 1 { // a.html and c.js were there to overwrite or delete; b.css is new
		t.Errorf("archive counts = %+v", res.Archive)
	}

	// Restoring the restore brings the published state back.
	again := restoreOf{run: restoreNumber, step: restoreStep, result: res, thisRun: restoreNumber + 1, env: &runnertest.Env{Attempt: 1}}
	f.wantRestored(f.restore(again), "succeeded", again)
	if got := liveFiles(f.world, "live/"); !equalMaps(got, published) {
		t.Errorf("after restoring the restore: %v, want %v", got, published)
	}
	if a := f.object("a.html"); a.contentType == "" {
		t.Errorf("a.html lost its content type: %+v", a)
	}
}

func TestTheDestinationMustBeTheOneTheSourceRecorded(t *testing.T) {
	cases := []struct {
		name      string
		tweak     func(p *manifest.StepPlan)
		wantShort string
	}{
		{
			name:      "destination prefix differs from the recorded one",
			tweak:     func(p *manifest.StepPlan) { p.To = "s3://" + siteBucket + "/other/" },
			wantShort: "destination",
		},
		{
			name:  "destination is a bucket root",
			tweak: func(p *manifest.StepPlan) { p.To = "s3://" + siteBucket + "/" },
		},
		{
			// The pinned destination says another account than the archive was made for.
			name:      "pinned destination account differs from the archive's",
			tweak:     func(p *manifest.StepPlan) { p.ToAccount = "999900001111" },
			wantShort: "account",
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			f, r := aSite(t)
			before := len(f.world.log())
			r.tweak = tc.tweak
			out := f.restore(r)
			f.wantRestored(out, "failed", r)
			if tc.wantShort != "" && !strings.Contains(out.FailureShort, tc.wantShort) {
				t.Errorf("failure = %q", out.FailureShort)
			}
			for _, call := range f.world.log()[before:] {
				if strings.Contains(call, " PutObject ") || strings.Contains(call, " DeleteObjects ") {
					t.Errorf("something was changed: %s", call)
				}
			}
		})
	}
}

func TestConditionalWritesNameTheETagsSeen(t *testing.T) {
	f, r := aSite(t)
	f.world.mu.Lock()
	f.world.conditions = map[string]string{}
	f.world.deleteETags = map[string]string{}
	f.world.mu.Unlock()
	f.wantRestored(f.restore(r), "succeeded", r)
	f.world.mu.Lock()
	defer f.world.mu.Unlock()
	if got := f.world.conditions["PutObject "+siteBucket+"/live/a.html"]; got != "if-match="+etagOf([]byte("A1"))+" if-none-match=" {
		t.Errorf("a.html condition = %q", got)
	}
	if got := f.world.conditions["PutObject "+siteBucket+"/live/b.css"]; got != "if-match= if-none-match=*" {
		t.Errorf("b.css condition = %q", got)
	}
	if got := f.world.deleteETags[siteBucket+"/live/c.js"]; got != etagOf([]byte("C1")) {
		t.Errorf("c.js delete ETag = %q", got)
	}
}

func TestARefusalBeforeAnyChangeFailsAndAfterOneIsUnknownForARestore(t *testing.T) {
	f, r := aSite(t)
	f.world.fail[" PutObject "+siteBucket+"/live/a.html"] = refusal(403)
	f.world.fail[" PutObject "+siteBucket+"/live/b.css"] = refusal(403)
	out := f.restore(r)
	f.wantRestored(out, "failed", r)
	f.noRawText(out)
	f.tempEmpty()

	g, s := aSite(t)
	g.world.fail[" PutObject "+siteBucket+"/live/b.css"] = refusal(403) // a.html goes first, then b.css is refused
	out = g.restore(s)
	if out.State != "unknown" {
		t.Fatalf("outcome = %q %q, want unknown", out.State, out.FailureShort)
	}
	g.noRawText(out)
	g.tempEmpty()
}

func TestATakeoverOfARestoreFollowsTheCheckpointedPlan(t *testing.T) {
	f, r := aSite(t)
	f.world.fail[" DeleteObjects "] = errDropped // the puts go through, the removal's reply is lost
	out := f.restore(r)
	f.wantRestored(out, "unknown", r)
	archives := f.world.count(fmt.Sprintf("artifacts PutFile %s.tgz", restoreStep))

	delete(f.world.fail, " DeleteObjects ")
	f.world.put(dstAccount, siteBucket+"/live/added-meanwhile.txt", []byte("keep me")) // not in the plan: must stay
	r.env.Attempt = 2
	out = f.restore(r)
	f.wantRestored(out, "succeeded", r)
	if got := liveFiles(f.world, "live/"); !equalMaps(got, map[string]string{"a.html": "A0", "b.css": "B0", "added-meanwhile.txt": "keep me"}) {
		t.Errorf("live = %v", got)
	}
	if f.world.count(fmt.Sprintf("artifacts PutFile %s.tgz", restoreStep)) != archives {
		t.Error("the takeover archived again instead of following the checkpointed plan")
	}
}

// A restore attempt that saved its plan before the headers were recorded (a
// version-1 plan) is continued by the next attempt, not refused.
func TestARestoreResumedFromAVersion1CheckpointStillRuns(t *testing.T) {
	f, r := aSite(t)
	f.world.fail[" DeleteObjects "] = errDropped
	f.wantRestored(f.restore(r), "unknown", r)

	var cp checkpoint
	if err := json.Unmarshal(r.env.Resumed, &cp); err != nil || cp.Archive.PlanKey == "" {
		t.Fatalf("checkpoint = %s (%v)", r.env.Resumed, err)
	}
	data, err := f.store.Get(context.Background(), cp.Archive.PlanKey, cp.Archive.PlanSHA256)
	if err != nil {
		t.Fatal(err)
	}
	var saved savedPlan
	if err := json.Unmarshal(data, &saved); err != nil {
		t.Fatal(err)
	}
	saved.Version = 1
	raw, _ := json.Marshal(saved)
	cp.Archive.PlanKey, cp.Archive.PlanSHA256, err = f.store.FileStore.Put(context.Background(), restoreNumber, "web", ArchiveKind, PlanName(restoreStep), false, raw)
	if err != nil {
		t.Fatal(err)
	}
	r.env.Resumed, _ = json.Marshal(cp)

	delete(f.world.fail, " DeleteObjects ")
	r.env.Attempt = 2
	f.wantRestored(f.restore(r), "succeeded", r)
	if got := liveFiles(f.world, "live/"); !equalMaps(got, map[string]string{"a.html": "A0", "b.css": "B0"}) {
		t.Errorf("live = %v", got)
	}
}

func TestARestoreOfALargeObjectPutsItBackInPartsWithItsHeaders(t *testing.T) {
	f := newFixture(t)
	f.partSize = 1024
	big := strings.Repeat("x", 3000)
	f.world.putObject(dstAccount, siteBucket+"/live/big.bin", object{data: []byte(big), etag: etagOf([]byte(big)), contentType: "application/x-big", metadata: map[string]string{"m": "1"}, redirect: "/r"})
	f.folder(map[string]string{"big.bin": "small now", "keep.txt": "k"})
	f.live(map[string]string{"keep.txt": "k"})
	r := f.publishFor(t)
	r.partSize = 1024
	f.wantRestored(f.restore(r), "succeeded", r)
	if f.world.count("CreateMultipartUpload "+siteBucket+"/live/big.bin") != 1 {
		t.Error("the large object did not go up in parts")
	}
	if got := f.object("big.bin"); string(got.data) != big || got.contentType != "application/x-big" || got.metadata["m"] != "1" || got.redirect != "/r" {
		t.Errorf("big.bin = %d bytes %+v", len(got.data), got)
	}
}

// A publish that stopped part-way (2 of its 5 uploads went through, the prune
// never ran) is restored from the archive and plan its checkpoint kept: the
// files it never wrote are already as before and are not touched.
func TestAPublishThatStoppedPartWayRestoresExactlyWhatItChanged(t *testing.T) {
	f := newFixture(t)
	f.live(map[string]string{"a.js": "A0", "b.css": "B0", "x.html": "X0", "y.html": "Y0", "old1.js": "O1", "old2.js": "O2"})
	f.folder(map[string]string{"a.js": "A1", "b.css": "B1", "x.html": "X1", "y.html": "Y1", "z.html": "Z1"}) // 5 uploads, 2 deletes
	// The *.html files go last and never reach S3.
	f.world.fail[" PutObject "+siteBucket+"/live/x.html"] = errDropped
	f.world.fail[" PutObject "+siteBucket+"/live/y.html"] = errDropped
	f.world.fail[" PutObject "+siteBucket+"/live/z.html"] = errDropped
	f.want(f.run(), "unknown")
	if got := liveFiles(f.world, "live/"); !equalMaps(got, map[string]string{"a.js": "A1", "b.css": "B1", "x.html": "X0", "y.html": "Y0", "old1.js": "O1", "old2.js": "O2"}) {
		t.Fatalf("after the stopped publish: %v", got)
	}
	var checkpointed struct {
		Archive ArchiveRef `json:"archive"`
	}
	if err := json.Unmarshal(f.env.Resumed, &checkpointed); err != nil || checkpointed.Archive.Key == "" {
		t.Fatalf("checkpoint = %s (%v)", f.env.Resumed, err)
	}
	for fragment := range f.world.fail {
		delete(f.world.fail, fragment)
	}
	f.world.mu.Lock()
	f.world.calls = nil
	f.world.mu.Unlock()

	r := restoreOf{run: runNumber, step: "publish", thisRun: restoreNumber, env: &runnertest.Env{Attempt: 1},
		result: Result{Bucket: siteBucket, Prefix: "live/", Archive: &checkpointed.Archive}}
	f.wantRestored(f.restore(r), "succeeded", r)
	if got := liveFiles(f.world, "live/"); !equalMaps(got, map[string]string{"a.js": "A0", "b.css": "B0", "x.html": "X0", "y.html": "Y0", "old1.js": "O1", "old2.js": "O2"}) {
		t.Errorf("after the restore: %v", got)
	}
	var changes []string
	for _, call := range f.world.log() {
		if strings.Contains(call, " PutObject ") || strings.Contains(call, " DeleteObjects ") || strings.Contains(call, "CreateMultipartUpload") {
			changes = append(changes, call)
		}
	}
	slices.Sort(changes)
	if len(changes) != 2 || !strings.Contains(changes[0], "live/a.js") || !strings.Contains(changes[1], "live/b.css") {
		t.Errorf("the restore changed %v, want exactly a.js and b.css put back", changes)
	}
}

// A restore that only puts headers back (the publish only changed them) has the
// same bytes live before and after, so a takeover cannot tell from the listing
// whether the first attempt sent it.
func headerOnlyRestore(t *testing.T) (*fixture, restoreOf) {
	t.Helper()
	f := newFixture(t)
	f.world.putObject(dstAccount, siteBucket+"/live/a.html", object{data: []byte("A0"), etag: etagOf([]byte("A0")), contentType: "text/plain"})
	f.folder(map[string]string{"a.html": "A0"})
	return f, f.publishFor(t)
}

func TestATakeoverOfARestoreSendsAHeaderOnlyPutBackTheFirstAttemptNeverSent(t *testing.T) {
	f, r := headerOnlyRestore(t)
	if got := f.object("a.html"); got.contentType == "text/plain" {
		t.Fatalf("the publish did not change the headers: %+v", got)
	}
	f.world.fail[" PutObject "+siteBucket+"/live/a.html"] = errDropped
	f.wantRestored(f.restore(r), "unknown", r)
	delete(f.world.fail, " PutObject "+siteBucket+"/live/a.html")
	r.env.Attempt = 2
	f.wantRestored(f.restore(r), "succeeded", r)
	if got := f.object("a.html"); got.contentType != "text/plain" || string(got.data) != "A0" {
		t.Errorf("a.html = %+v, want the headers it had before the publish", got)
	}
}

func TestATakeoverOfARestoreAfterAHeaderOnlyPutBackWasSentStillSucceeds(t *testing.T) {
	f, r := headerOnlyRestore(t)
	f.world.afterPut = map[string]func(context.Context) error{"live/a.html": func(context.Context) error { return errDropped }}
	f.wantRestored(f.restore(r), "unknown", r)
	f.world.afterPut = nil
	r.env.Attempt = 2
	f.wantRestored(f.restore(r), "succeeded", r)
	if got := f.object("a.html"); got.contentType != "text/plain" {
		t.Errorf("a.html = %+v", got)
	}
}

func TestARestoreAfterAReplaceAllPublishPutsTheOldSiteBackExactly(t *testing.T) {
	f := newFixture(t)
	f.plan.ReplaceAll = true
	f.world.putObject(dstAccount, siteBucket+"/live/a.html", object{data: []byte("A0"), etag: etagOf([]byte("A0")), contentType: "text/html; charset=latin1", cacheControl: "max-age=1", metadata: map[string]string{"owner": "web"}})
	f.world.putObject(dstAccount, siteBucket+"/live/b.css", object{data: []byte("B0"), etag: etagOf([]byte("B0")), contentType: "text/css"})
	f.world.putObject(dstAccount, siteBucket+"/live/gone.js", object{data: []byte("G0"), etag: etagOf([]byte("G0")), contentType: "text/javascript"})
	// a.html keeps its bytes (rewritten with new headers), b.css changes, gone.js goes, c.js is new.
	f.folder(map[string]string{"a.html": "A0", "b.css": "B1", "c.js": "C1"})
	r := f.publishFor(t)
	if o := f.object("a.html"); o.contentType == "text/html; charset=latin1" || o.cacheControl != "" {
		t.Fatalf("the publish did not rewrite a.html: %+v", o)
	}
	out := f.restore(r)
	f.wantRestored(out, "succeeded", r)
	if got := liveFiles(f.world, "live/"); !equalMaps(got, map[string]string{"a.html": "A0", "b.css": "B0", "gone.js": "G0"}) {
		t.Errorf("after the restore: %v", got)
	}
	if a := f.object("a.html"); a.contentType != "text/html; charset=latin1" || a.cacheControl != "max-age=1" || a.metadata["owner"] != "web" {
		t.Errorf("a.html headers = %+v", a)
	}
}
