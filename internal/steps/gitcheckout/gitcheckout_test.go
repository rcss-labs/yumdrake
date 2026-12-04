package gitcheckout

import (
	"archive/tar"
	"bytes"
	"compress/gzip"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"strings"
	"sync"
	"testing"

	"github.com/aws/aws-sdk-go-v2/aws"
	"github.com/aws/aws-sdk-go-v2/service/s3"
	s3types "github.com/aws/aws-sdk-go-v2/service/s3/types"

	"github.com/rcss-labs/yumdrake/internal/github"
	"github.com/rcss-labs/yumdrake/internal/manifest"
	"github.com/rcss-labs/yumdrake/internal/queue"
	"github.com/rcss-labs/yumdrake/internal/runner/runnertest"
	"github.com/rcss-labs/yumdrake/internal/spec"
	"github.com/rcss-labs/yumdrake/internal/store"
	"github.com/rcss-labs/yumdrake/internal/workspace"
)

const (
	repo      = "example-org/example-app"
	commit    = "0123456789abcdef0123456789abcdef01234567"
	topFolder = "example-org-example-app-0123456"
	runNumber = 77
	bucket    = "yd-workspace"
)

// memS3 is the workspace bucket: single-part objects only.
type memS3 struct {
	mu      sync.Mutex
	objects map[string][]byte
}

func newMemS3() *memS3 { return &memS3{objects: map[string][]byte{}} }

func (m *memS3) GetObject(_ context.Context, in *s3.GetObjectInput, _ ...func(*s3.Options)) (*s3.GetObjectOutput, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	data, ok := m.objects[aws.ToString(in.Key)]
	if !ok {
		return nil, &s3types.NoSuchKey{}
	}
	return &s3.GetObjectOutput{Body: io.NopCloser(bytes.NewReader(data)), ContentLength: aws.Int64(int64(len(data)))}, nil
}

func (m *memS3) PutObject(_ context.Context, in *s3.PutObjectInput, _ ...func(*s3.Options)) (*s3.PutObjectOutput, error) {
	data, err := io.ReadAll(in.Body)
	if err != nil {
		return nil, err
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	m.objects[aws.ToString(in.Key)] = data
	return &s3.PutObjectOutput{}, nil
}

func (m *memS3) HeadObject(_ context.Context, in *s3.HeadObjectInput, _ ...func(*s3.Options)) (*s3.HeadObjectOutput, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	data, ok := m.objects[aws.ToString(in.Key)]
	if !ok {
		return nil, &s3types.NotFound{}
	}
	return &s3.HeadObjectOutput{ContentLength: aws.Int64(int64(len(data))), ETag: aws.String(fmt.Sprintf(`"etag-%d"`, len(data)))}, nil
}

func (m *memS3) ListObjectsV2(context.Context, *s3.ListObjectsV2Input, ...func(*s3.Options)) (*s3.ListObjectsV2Output, error) {
	return &s3.ListObjectsV2Output{}, nil
}

func (m *memS3) DeleteObjects(_ context.Context, in *s3.DeleteObjectsInput, _ ...func(*s3.Options)) (*s3.DeleteObjectsOutput, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	for _, id := range in.Delete.Objects {
		delete(m.objects, aws.ToString(id.Key))
	}
	return &s3.DeleteObjectsOutput{}, nil
}

func (m *memS3) CreateMultipartUpload(context.Context, *s3.CreateMultipartUploadInput, ...func(*s3.Options)) (*s3.CreateMultipartUploadOutput, error) {
	return nil, errors.New("not used")
}

func (m *memS3) UploadPart(context.Context, *s3.UploadPartInput, ...func(*s3.Options)) (*s3.UploadPartOutput, error) {
	return nil, errors.New("not used")
}

func (m *memS3) CompleteMultipartUpload(context.Context, *s3.CompleteMultipartUploadInput, ...func(*s3.Options)) (*s3.CompleteMultipartUploadOutput, error) {
	return nil, errors.New("not used")
}

func (m *memS3) AbortMultipartUpload(context.Context, *s3.AbortMultipartUploadInput, ...func(*s3.Options)) (*s3.AbortMultipartUploadOutput, error) {
	return nil, nil
}

type entry struct {
	name string
	body string
	typ  byte   // 0 means a regular file
	link string // target of a symbolic link
}

// archiveOf builds a gzipped tarball shaped like GitHub's: a pax global header
// with the commit, then everything under one top folder.
func archiveOf(t *testing.T, entries ...entry) []byte {
	t.Helper()
	var buf bytes.Buffer
	gz := gzip.NewWriter(&buf)
	tw := tar.NewWriter(gz)
	if err := tw.WriteHeader(&tar.Header{Typeflag: tar.TypeXGlobalHeader, Name: "pax_global_header", PAXRecords: map[string]string{"comment": commit}}); err != nil {
		t.Fatal(err)
	}
	for _, e := range entries {
		header := &tar.Header{Name: e.name, Mode: 0o644, Typeflag: e.typ}
		switch e.typ {
		case tar.TypeDir:
			header.Mode = 0o755
		case tar.TypeSymlink:
			header.Linkname = e.link
		case 0:
			header.Typeflag, header.Size = tar.TypeReg, int64(len(e.body))
		}
		if err := tw.WriteHeader(header); err != nil {
			t.Fatal(err)
		}
		if header.Size > 0 {
			if _, err := tw.Write([]byte(e.body)); err != nil {
				t.Fatal(err)
			}
		}
	}
	if err := tw.Close(); err != nil {
		t.Fatal(err)
	}
	if err := gz.Close(); err != nil {
		t.Fatal(err)
	}
	return buf.Bytes()
}

func normalArchive(t *testing.T) []byte {
	return archiveOf(t,
		entry{name: topFolder + "/", typ: tar.TypeDir},
		entry{name: topFolder + "/package.json", body: `{"name":"app"}`},
		entry{name: topFolder + "/src/", typ: tar.TypeDir},
		entry{name: topFolder + "/src/index.js", body: "console.log(1)"},
	)
}

// fakeSource serves one archive and records what was asked for.
type fakeSource struct {
	archive []byte
	err     error
	mu      sync.Mutex
	asked   []string
}

func (f *fakeSource) OpenArchive(_ context.Context, repoName, sha string) (io.ReadCloser, error) {
	f.mu.Lock()
	f.asked = append(f.asked, repoName+"@"+sha)
	f.mu.Unlock()
	if f.err != nil {
		return nil, f.err
	}
	return io.NopCloser(bytes.NewReader(f.archive)), nil
}

type fixture struct {
	t      *testing.T
	s3     *memS3
	source *fakeSource
	env    *runnertest.Env
	plan   manifest.StepPlan
	limits workspace.Limits
	// connectErr is what the connection lookup answers instead of the source.
	connectErr error
	owners     []string
	// try is which try of a retried step the leg is on; 0 is the first.
	try int
}

func newFixture(t *testing.T, archive []byte) *fixture {
	t.Helper()
	return &fixture{
		t: t, s3: newMemS3(), source: &fakeSource{archive: archive}, env: &runnertest.Env{Attempt: 1},
		plan: manifest.StepPlan{Name: "co", Use: "git-checkout", Repo: repo, Ref: "1.2.3", Commit: commit, To: "app"},
	}
}

func (f *fixture) workspace() *workspace.Workspace {
	return workspace.New(f.s3, bucket, "pre/", runNumber, "web", f.limits)
}

func (f *fixture) run() queue.Outcome {
	f.t.Helper()
	raw, err := json.Marshal(manifest.Manifest{ID: "m1", RunID: runNumber, Services: []manifest.Service{{Name: "web", Group: "g", Steps: []manifest.StepPlan{f.plan}}}})
	if err != nil {
		f.t.Fatal(err)
	}
	snapshot, _ := json.Marshal(spec.Job{ID: "job", Steps: []spec.Step{{Name: "co", Use: "git-checkout", Group: "g", Repo: repo, Ref: "{version}", To: "app"}}})
	task := queue.Claimed{
		Leg:  store.Leg{ID: 900, RunID: runNumber, Kind: "step", Service: "web", Attempt: 1, Try: f.try},
		Run:  store.Run{ID: runNumber, Manifest: raw, JobSnapshot: snapshot},
		Step: &store.RunStep{Name: "co", Use: "git-checkout"},
	}
	return New(Deps{
		GitHub: func(_ context.Context, owner string) (Source, error) {
			f.owners = append(f.owners, owner)
			if f.connectErr != nil {
				return nil, f.connectErr
			}
			return f.source, nil
		},
		Workspace: WorkspaceDeps{Client: f.s3, Bucket: bucket, Prefix: "pre/", Limits: f.limits},
	}).Execute(context.Background(), f.env, task)
}

func (f *fixture) log() string {
	var b strings.Builder
	for _, l := range f.env.Lines() {
		b.WriteString(l.Level + ": " + l.Text + "\n")
	}
	return b.String()
}

func (f *fixture) want(out queue.Outcome, state string) {
	f.t.Helper()
	if out.State != state {
		f.t.Fatalf("outcome = %q %q (%s), want %q\n%s", out.State, out.FailureShort, out.FailureDetail, state, f.log())
	}
}

func (f *fixture) noFolderKept() {
	f.t.Helper()
	if _, err := f.workspace().Stat(context.Background(), "app"); err == nil {
		f.t.Error("the workspace holds app although the step failed")
	}
}

func TestCheckoutUnpacksThePlannedCommitIntoTheWorkspaceWithoutGitHubsTopFolder(t *testing.T) {
	f := newFixture(t, normalArchive(t))
	out := f.run()
	f.want(out, "succeeded")
	if got := strings.Join(f.source.asked, ","); got != repo+"@"+commit {
		t.Errorf("archive asked for %q", got)
	}
	if strings.Join(f.owners, ",") != "example-org" {
		t.Errorf("the connection was asked for owners %v", f.owners)
	}
	files := map[string]string{}
	err := f.workspace().ReadFolder(context.Background(), "app", func(name string, _ int64, r io.Reader) error {
		data, _ := io.ReadAll(r)
		files[name] = string(data)
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	if len(files) != 2 || files["package.json"] != `{"name":"app"}` || files["src/index.js"] != "console.log(1)" {
		t.Errorf("workspace folder app = %v", files)
	}
	want := fmt.Sprintf("Checked out %s at 1.2.3 (%s) into app: 2 files, %d bytes.", repo, commit, len(`{"name":"app"}`)+len("console.log(1)"))
	if !strings.Contains(f.log(), want) {
		t.Errorf("log lacks %q:\n%s", want, f.log())
	}
}

func TestCheckoutRecordsTheFolderItWroteSoALaterStepIsHeldToIt(t *testing.T) {
	f := newFixture(t, normalArchive(t))
	out := f.run()
	f.want(out, "succeeded")
	var res struct {
		Files int   `json:"files"`
		Bytes int64 `json:"bytes"`
		Kept  []struct {
			Path, Kind, ETag string
			Size             int64
		} `json:"kept_outputs"`
	}
	if err := json.Unmarshal(out.Result, &res); err != nil || len(res.Kept) != 1 {
		t.Fatalf("result = %s (%v)", out.Result, err)
	}
	stored, _ := f.workspace().StatKind(context.Background(), "app", workspace.Folder)
	if got := res.Kept[0]; got.Path != "app" || got.Kind != "folder" || got.ETag != stored.ETag || got.Size != stored.Size || res.Files != 2 {
		t.Errorf("kept_outputs = %+v, workspace holds %+v", res, stored)
	}
}

// Nothing a failed try left behind may make the next try think the checkout is done.
func TestARetriedCheckoutDownloadsAgainAfterAFailedTry(t *testing.T) {
	f := newFixture(t, normalArchive(t))
	f.source.err = errors.New("connection reset")
	f.want(f.run(), "failed")
	f.noFolderKept()
	f.source.err, f.env, f.try = nil, &runnertest.Env{Attempt: 1}, 2
	f.want(f.run(), "succeeded")
	if len(f.source.asked) != 2 {
		t.Errorf("archive requests = %d, want one per try", len(f.source.asked))
	}
	if _, err := f.workspace().StatKind(context.Background(), "app", workspace.Folder); err != nil {
		t.Errorf("the folder is missing after the second try: %v", err)
	}
}

func TestCheckoutRefusesALinkAndNamesIt(t *testing.T) {
	f := newFixture(t, archiveOf(t,
		entry{name: topFolder + "/", typ: tar.TypeDir},
		entry{name: topFolder + "/ok.txt", body: "fine"},
		entry{name: topFolder + "/docs-link", typ: tar.TypeSymlink, link: "../../etc/passwd"},
	))
	out := f.run()
	f.want(out, "failed")
	if !strings.Contains(out.FailureShort, "docs-link") || !strings.Contains(out.FailureShort, "link") {
		t.Errorf("failure %q does not name the link", out.FailureShort)
	}
	f.noFolderKept()
}

func TestCheckoutStopsAtTheWorkspaceSizeLimit(t *testing.T) {
	f := newFixture(t, archiveOf(t,
		entry{name: topFolder + "/", typ: tar.TypeDir},
		entry{name: topFolder + "/big.bin", body: strings.Repeat("x", 600)},
	))
	f.limits = workspace.Limits{MaxUnpackedBytes: 500, MaxEntries: 100}
	out := f.run()
	f.want(out, "failed")
	if !strings.Contains(out.FailureShort, "more than the limit") || !strings.Contains(out.FailureShort, "500") {
		t.Errorf("failure = %q", out.FailureShort)
	}
	f.noFolderKept()

	f2 := newFixture(t, normalArchive(t))
	f2.limits = workspace.Limits{MaxUnpackedBytes: 1 << 20, MaxEntries: 1}
	out = f2.run()
	f2.want(out, "failed")
	if !strings.Contains(out.FailureShort, "too many entries") {
		t.Errorf("failure = %q", out.FailureShort)
	}
}

func TestCheckoutRefusesFilesOutsideTheTopFolder(t *testing.T) {
	f := newFixture(t, archiveOf(t,
		entry{name: topFolder + "/a.txt", body: "a"},
		entry{name: "other-folder/b.txt", body: "b"},
	))
	out := f.run()
	f.want(out, "failed")
	f.noFolderKept()
}

func TestCheckoutFailuresSayWhatToDoAndLeakNothing(t *testing.T) {
	cases := []struct {
		name  string
		setup func(f *fixture)
		want  string
	}{
		{"no connection", func(f *fixture) {
			f.connectErr = errors.New(`no GitHub connection is configured for owner "example-org"`)
		}, `no GitHub connection is configured for owner "example-org"`},
		{"commit gone", func(f *fixture) {
			f.source.err = fmt.Errorf("github: GET /repos/example-org/example-app/tarball/x: %w", github.ErrNotFound)
		}, "commit " + commit + " of " + repo + " cannot be read: it is gone, or the GitHub connection lost access"},
		{"rate limited", func(f *fixture) { f.source.err = &github.RateLimitError{} }, "GitHub rate limit reached"},
		{"other error", func(f *fixture) { f.source.err = errors.New("github: GET /x: unexpected status 502") }, "could not download the archive of " + repo},
		{"not an archive", func(f *fixture) { f.source.archive = []byte("this is not a gzip stream") }, "not a readable tar.gz"},
		{"plan unreadable", func(f *fixture) { f.plan.Unreadable = true }, "the plan could not read what this step works on"},
		{"plan pinned no commit", func(f *fixture) { f.plan.Commit = "" }, "the plan did not pin a commit"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			f := newFixture(t, normalArchive(t))
			tc.setup(f)
			out := f.run()
			f.want(out, "failed")
			if all := out.FailureShort + " " + out.FailureDetail; !strings.Contains(all, tc.want) {
				t.Errorf("failure = %q / %q, want it to contain %q", out.FailureShort, out.FailureDetail, tc.want)
			}
			f.noFolderKept()
		})
	}
}

func TestAStepWithoutAPlanFailsClearly(t *testing.T) {
	f := newFixture(t, normalArchive(t))
	raw, _ := json.Marshal(manifest.Manifest{ID: "m1", RunID: runNumber, Services: []manifest.Service{{Name: "web"}}})
	task := queue.Claimed{
		Leg: store.Leg{ID: 900, RunID: runNumber, Kind: "step", Service: "web"},
		Run: store.Run{ID: runNumber, Manifest: raw}, Step: &store.RunStep{Name: "co", Use: "git-checkout"},
	}
	out := New(Deps{}).Execute(context.Background(), f.env, task)
	if out.State != "failed" || !strings.Contains(out.FailureShort, "no plan") {
		t.Errorf("outcome = %+v", out)
	}
}
