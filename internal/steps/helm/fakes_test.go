package helm

import (
	"archive/tar"
	"bytes"
	"compress/gzip"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/aws/aws-sdk-go-v2/aws"
	"github.com/aws/aws-sdk-go-v2/service/s3"
	s3types "github.com/aws/aws-sdk-go-v2/service/s3/types"

	"github.com/rcss-labs/yumdrake/internal/approval"
	"github.com/rcss-labs/yumdrake/internal/approval/approvaltest"
	"github.com/rcss-labs/yumdrake/internal/manifest"
	"github.com/rcss-labs/yumdrake/internal/queue"
	"github.com/rcss-labs/yumdrake/internal/runner"
	"github.com/rcss-labs/yumdrake/internal/runner/runnertest"
	"github.com/rcss-labs/yumdrake/internal/secrets"
	"github.com/rcss-labs/yumdrake/internal/spec"
	"github.com/rcss-labs/yumdrake/internal/steps/runcode"
	"github.com/rcss-labs/yumdrake/internal/store"
	"github.com/rcss-labs/yumdrake/internal/workspace"
)

// memS3 is the small part of S3 the workspace reads and writes here; a GET
// pinned to an ETag is refused when the object's ETag differs.
type memS3 struct {
	workspace.S3
	objects map[string][]byte
}

func newMemS3() *memS3 { return &memS3{objects: map[string][]byte{}} }

func etagOf(data []byte) string {
	sum := sha256.Sum256(data)
	return `"` + hex.EncodeToString(sum[:8]) + `"`
}

func (m *memS3) PutObject(_ context.Context, in *s3.PutObjectInput, _ ...func(*s3.Options)) (*s3.PutObjectOutput, error) {
	data, err := io.ReadAll(in.Body)
	if err != nil {
		return nil, err
	}
	m.objects[aws.ToString(in.Key)] = data
	return &s3.PutObjectOutput{}, nil
}

func (m *memS3) GetObject(_ context.Context, in *s3.GetObjectInput, _ ...func(*s3.Options)) (*s3.GetObjectOutput, error) {
	data, ok := m.objects[aws.ToString(in.Key)]
	if !ok || (in.IfMatch != nil && aws.ToString(in.IfMatch) != etagOf(data)) {
		return nil, &s3types.NoSuchKey{}
	}
	return &s3.GetObjectOutput{Body: io.NopCloser(bytes.NewReader(data)), ContentLength: aws.Int64(int64(len(data)))}, nil
}

func (m *memS3) HeadObject(_ context.Context, in *s3.HeadObjectInput, _ ...func(*s3.Options)) (*s3.HeadObjectOutput, error) {
	data, ok := m.objects[aws.ToString(in.Key)]
	if !ok {
		return nil, &s3types.NotFound{}
	}
	return &s3.HeadObjectOutput{ContentLength: aws.Int64(int64(len(data))), ETag: aws.String(etagOf(data))}, nil
}

func (m *memS3) DeleteObjects(_ context.Context, in *s3.DeleteObjectsInput, _ ...func(*s3.Options)) (*s3.DeleteObjectsOutput, error) {
	for _, id := range in.Delete.Objects {
		delete(m.objects, aws.ToString(id.Key))
	}
	return &s3.DeleteObjectsOutput{}, nil
}

// s3Store adds the one call runcode.Store needs on top of memS3.
type s3Store struct{ *memS3 }

func (s3Store) CopyObject(context.Context, *s3.CopyObjectInput, ...func(*s3.Options)) (*s3.CopyObjectOutput, error) {
	return nil, fmt.Errorf("not used")
}

func tarGz(t *testing.T, files map[string][]byte) []byte {
	t.Helper()
	var archive bytes.Buffer
	gz := gzip.NewWriter(&archive)
	tw := tar.NewWriter(gz)
	for name, content := range files {
		if err := tw.WriteHeader(&tar.Header{Typeflag: tar.TypeReg, Name: "./" + name, Size: int64(len(content)), Mode: 0o644}); err != nil {
			t.Fatal(err)
		}
		if _, err := tw.Write(content); err != nil {
			t.Fatal(err)
		}
	}
	if err := tw.Close(); err != nil {
		t.Fatal(err)
	}
	if err := gz.Close(); err != nil {
		t.Fatal(err)
	}
	return archive.Bytes()
}

// fakeClock sleeps a millisecond of real time, so polling loops run fast.
type fakeClock struct{}

func (fakeClock) Now() time.Time { return time.Unix(2_000_000, 0) }
func (fakeClock) Sleep(ctx context.Context, d time.Duration) error {
	select {
	case <-time.After(time.Millisecond):
		return nil
	case <-ctx.Done():
		return ctx.Err()
	}
}

// Fake script makers: the code they return names what the leg passed, so a
// test can see which script was made and from which Meta, without T6's scripts.
func fakeToolkit() toolkit {
	tk := realToolkit()
	input := func(kind string, in ScriptInput) string {
		return fmt.Sprintf("%s out=%s login=%v repo=%s", kind, in.Out, in.Login, in.RepositoryURL)
	}
	acting := func(kind string, in ScriptInput, m Meta) string {
		return fmt.Sprintf("%s out=%s login=%v repo=%s revision=%d digest=%s render=%s target=%d", kind, in.Out, in.Login, in.RepositoryURL, m.Revision, m.ChartDigest, m.Render, m.Target)
	}
	tk.diffScript = func(in ScriptInput) (string, error) { return input("diff", in), nil }
	tk.rollbackInspectScript = func(in ScriptInput) (string, error) { return input("rollback-inspect", in), nil }
	tk.uninstallInspectScript = func(in ScriptInput) (string, error) { return input("uninstall-inspect", in), nil }
	tk.upgradeScript = func(in ScriptInput, m Meta) (string, error) { return acting("upgrade", in, m), nil }
	tk.rollbackScript = func(in ScriptInput, m Meta) (string, error) { return acting("rollback", in, m), nil }
	tk.uninstallScript = func(in ScriptInput, m Meta) (string, error) { return acting("uninstall", in, m), nil }
	tk.parseChanges, tk.parseMeta, tk.parseResult = fakeParseChanges, fakeParseMeta, fakeParseResult
	return tk
}

// The fake parsers read the same realistic files the real ones do (helm-diff's
// JSON report; key=value lines), so the tests run with either.
func fakeParseChanges(raw []byte) (Summary, error) {
	var list []Resource
	var report []struct{ API, Kind, Namespace, Name, Change string }
	if err := json.Unmarshal(raw, &report); err != nil {
		return Summary{}, errors.New("changes unreadable")
	}
	var s Summary
	for _, r := range report {
		change := map[string]string{"ADD": "add", "REMOVE": "remove"}[r.Change]
		if change == "" {
			change = "change"
		}
		switch change {
		case "add":
			s.Add++
		case "remove":
			s.Remove++
		default:
			s.Change++
		}
		list = append(list, Resource{Change: change, API: r.API, Kind: r.Kind, Namespace: r.Namespace, Name: r.Name})
	}
	s.Resources = list
	return s, nil
}

func fakeKeyValues(raw []byte) map[string]string {
	out := map[string]string{}
	for _, line := range strings.Split(string(raw), "\n") {
		if k, v, ok := strings.Cut(line, "="); ok {
			out[k] = v
		}
	}
	return out
}

func fakeParseMeta(raw []byte) (Meta, error) {
	kv := fakeKeyValues(raw)
	rev, err := strconv.Atoi(kv["revision"])
	if err != nil {
		return Meta{}, errors.New("meta unreadable")
	}
	target, _ := strconv.Atoi(kv["target"])
	return Meta{Revision: rev, ChartDigest: kv["chart_digest"], Render: kv["render"], Target: target}, nil
}

func fakeParseResult(raw []byte) (int, error) {
	rev, err := strconv.Atoi(fakeKeyValues(raw)["revision"])
	if err != nil {
		return 0, errors.New("result unreadable")
	}
	return rev, nil
}

// fakeTasks records the tasks and plays the task side: the inspect task keeps
// the changes and meta files, the act task the result file.
type fakeTasks struct {
	h     *harness
	mu    sync.Mutex
	tasks []runcode.Task
	// onTask, when set and returning handled, replaces the default behaviour.
	onTask func(t runcode.Task, call int) (res runcode.TaskResult, out *queue.Outcome, handled bool)
	calls  map[string]int
	// checkpointAtStart is the leg's last checkpoint at the moment each phase's RunTask was entered.
	checkpointAtStart map[string][]byte
}

func (f *fakeTasks) RunTask(ctx context.Context, env runner.Env, _ queue.Claimed, t runcode.Task) (runcode.TaskResult, *queue.Outcome) {
	f.mu.Lock()
	f.tasks = append(f.tasks, t)
	if f.calls == nil {
		f.calls = map[string]int{}
	}
	f.calls[t.Phase]++
	call := f.calls[t.Phase]
	if f.checkpointAtStart == nil {
		f.checkpointAtStart = map[string][]byte{}
	}
	f.checkpointAtStart[t.Phase] = append([]byte(nil), f.h.env.Resumed...)
	f.mu.Unlock()
	// RunTask keeps its progress through env; do the same so the wrapper is exercised.
	var progress struct{ Calls int }
	_, _ = env.Resume(&progress)
	progress.Calls++
	if err := env.Checkpoint(ctx, progress); err != nil {
		return runcode.TaskResult{}, &queue.Outcome{State: "unknown"}
	}
	if f.onTask != nil {
		if res, out, handled := f.onTask(t, call); handled {
			return res, out
		}
	}
	return f.h.playTask(t)
}

func (f *fakeTasks) phases() []string {
	f.mu.Lock()
	defer f.mu.Unlock()
	var out []string
	for _, t := range f.tasks {
		out = append(out, t.Phase)
	}
	return out
}

func (f *fakeTasks) task(phase string) runcode.Task {
	f.mu.Lock()
	defer f.mu.Unlock()
	for _, t := range f.tasks {
		if t.Phase == phase {
			return t
		}
	}
	return runcode.Task{}
}

// countingWaiter counts the calls to Open.
type countingWaiter struct {
	approval.Waiter
	mu    sync.Mutex
	opens int
}

func (c *countingWaiter) Open(ctx context.Context, leg approval.Leg, req approval.Request) (approval.Pending, error) {
	c.mu.Lock()
	c.opens++
	c.mu.Unlock()
	return c.Waiter.Open(ctx, leg, req)
}

const (
	sampleDigest = "sha256:" + "1d6c2a0b9e4f8a7d3c5b2e1f0a9d8c7b6a5f4e3d2c1b0a9f8e7d6c5b4a3f2e1d"
	sampleRender = "9f86d081884c7d659a2feaa0c55ad015a3bf4f1b2b0b822cd15d6c15b0f00a08"
)

type harness struct {
	t    *testing.T
	kind string
	pl   manifest.PlannedHelm
	step spec.Step
	// changes, meta and result are the files the fake tasks keep.
	changes, meta, result string
	// real makes the leg use the real parsers instead of the fake ones.
	real       bool
	s3         *memS3
	fake       *approvaltest.Fake
	waiter     *countingWaiter
	noWaiter   bool
	tasks      *fakeTasks
	env        *runnertest.Env
	cipher     secrets.Cipher
	try        int
	repository func(ctx context.Context, name string) (store.HelmRepository, []byte, error)
}

const changesJSON = `[
 {"api":"apps/v1","kind":"Deployment","namespace":"web","name":"api","change":"MODIFY"},
 {"api":"v1","kind":"ConfigMap","namespace":"web","name":"extra","change":"ADD"}
]`

func newHarness(t *testing.T, kind string) *harness {
	t.Helper()
	cipher, err := secrets.NewLocal(bytes.Repeat([]byte{7}, 32))
	if err != nil {
		t.Fatal(err)
	}
	h := &harness{
		t: t, kind: kind, s3: newMemS3(), fake: &approvaltest.Fake{}, env: &runnertest.Env{Attempt: 1}, cipher: cipher, try: 1,
		changes: changesJSON,
		meta:    "revision=3\nchart_digest=" + sampleDigest + "\nrender=" + sampleRender + "\ntarget=2\n",
		result:  "revision=4\n",
		pl: manifest.PlannedHelm{
			RunIn: "builds", Region: "eu-west-1", Cluster: "prod", Namespace: "web", Release: "api",
			ChartKind: spec.HelmChartOCI, Chart: "oci://registry.example/charts/api", Version: "1.4.2",
			From: "repo", Commit: "0123456789abcdef", Image: "helm@sha256:" + strings.Repeat("a", 64),
			HelmVersion: "3.16.2", DiffVersion: "3.9.11", CPU: 1024, Memory: 2048,
			InspectTimeout: 20 * time.Minute, HelmTimeout: 15 * time.Minute, ApprovalTimeout: 2 * time.Hour,
		},
	}
	h.step = spec.Step{Name: "deploy", Use: kind}
	if kind == spec.ActionHelmUninstall {
		h.pl.Chart, h.pl.ChartKind, h.pl.Version, h.pl.From = "", "", "", ""
	}
	h.tasks = &fakeTasks{h: h}
	h.waiter = &countingWaiter{Waiter: h.fake}
	return h
}

func (h *harness) withApprovers() *harness {
	h.step.Approvers = &spec.Approvers{Groups: []string{"ops"}}
	return h
}

func (h *harness) ws() *workspace.Workspace {
	return workspace.New(h.s3, "bucket", "p/", 5, "web", workspace.Limits{})
}

func (h *harness) base() string        { return fmt.Sprintf(".yumdrake/helm/%s/t%d", h.step.Name, h.try) }
func (h *harness) inspectPath() string { return h.base() + "/inspect" }
func (h *harness) resultPath() string  { return h.base() + "/act/result" }

func (h *harness) keep(path string, kind workspace.Kind) []runcode.KeptOutput {
	e, err := h.ws().StatKind(context.Background(), path, kind)
	if err != nil {
		h.t.Fatal(err)
	}
	return []runcode.KeptOutput{{Path: path, Kind: string(kind), ETag: e.ETag, VersionID: e.VersionID, Size: e.Size}}
}

// playTask is a task that exited 0.
func (h *harness) playTask(t runcode.Task) (runcode.TaskResult, *queue.Outcome) {
	res := runcode.TaskResult{Tasks: 1}
	switch t.Phase {
	case taskInspect:
		files := map[string][]byte{ChangesFile: []byte(h.changes), MetaFile: []byte(h.meta)}
		h.s3.objects[h.ws().FolderKey(h.inspectPath())] = tarGz(h.t, files)
		res.Kept = h.keep(h.inspectPath(), workspace.Folder)
	case taskAct:
		h.s3.objects[h.ws().FileKey(h.resultPath())] = []byte(h.result)
		res.Kept = h.keep(h.resultPath(), workspace.File)
	}
	return res, nil
}

func (h *harness) deps() Deps {
	d := Deps{
		Tasks: h.tasks, Cipher: h.cipher, Store: s3Store{h.s3}, Repository: h.repository,
		Workspace: runcode.WorkspaceDeps{Bucket: "bucket", Prefix: "p/"},
		Clock:     fakeClock{}, PollEvery: time.Millisecond,
	}
	if !h.noWaiter {
		d.Approvals = h.waiter
	}
	return d
}

func (h *harness) execute() queue.Outcome { return h.executeCtx(context.Background()) }

func (h *harness) executeCtx(ctx context.Context) queue.Outcome {
	h.t.Helper()
	plan := manifest.StepPlan{Name: h.step.Name, Use: h.step.Use, Helm: &h.pl}
	raw, _ := json.Marshal(manifest.Manifest{RunID: 5, Services: []manifest.Service{{Name: "web", Steps: []manifest.StepPlan{plan}}}})
	snapshot, _ := json.Marshal(spec.Job{Steps: []spec.Step{h.step}})
	claimed := queue.Claimed{
		Leg:  store.Leg{ID: 77, RunID: 5, Kind: "step", Service: "web", Attempt: 1, Try: h.try},
		Run:  store.Run{ID: 5, Manifest: raw, JobSnapshot: snapshot},
		Step: &store.RunStep{Name: h.step.Name, Use: h.step.Use},
	}
	ex := newExecutor(h.deps(), h.kind)
	if !h.real {
		ex.tk = fakeToolkit()
	}
	return ex.Execute(ctx, h.env, claimed)
}

func (h *harness) lines() string {
	var b strings.Builder
	for _, l := range h.env.Lines() {
		b.WriteString(l.Level + ": " + l.Text + "\n")
	}
	return b.String()
}

func viewOf(t *testing.T, out queue.Outcome) (View, int) {
	t.Helper()
	var r struct {
		Helm  View `json:"helm"`
		Tasks int  `json:"tasks"`
	}
	if err := json.Unmarshal(out.Result, &r); err != nil {
		t.Fatalf("result %q: %v", out.Result, err)
	}
	return r.Helm, r.Tasks
}

func wantState(t *testing.T, out queue.Outcome, want string) {
	t.Helper()
	if out.State != want {
		t.Fatalf("state = %q (%s: %s), want %q", out.State, out.FailureShort, out.FailureDetail, want)
	}
}

func exitStatus(n int) *int { return &n }
