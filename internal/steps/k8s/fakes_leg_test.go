package k8s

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

// fakeToolkit makes scripts whose code names what the leg passed, and reads
// the same simple files the real parsers do, so the tests need neither the
// real scripts nor the real parsers.
func fakeToolkit() toolkit {
	describe := func(kind string, in ScriptInput) string {
		return fmt.Sprintf("%s use=%s out=%s job=%s run=%d step=%s inspected=%v", kind, in.Plan.Use, in.Out, in.JobName, in.RunID, in.StepName, in.Inspected != nil)
	}
	return toolkit{
		InspectScript: func(in ScriptInput) (string, error) { return describe("inspect", in), nil },
		ActScript: func(in ScriptInput) (string, error) {
			code := describe("act", in)
			if in.Inspected != nil {
				code += " changes=" + in.Inspected.Report[KeyChanges]
			}
			return code, nil
		},
		CleanupScript: func(in ScriptInput) (string, error) { return describe("cleanup", in), nil },
		ParseReport: func(raw []byte) (map[string]string, error) {
			out := map[string]string{}
			for _, line := range strings.Split(string(raw), "\n") {
				if line == "" {
					continue
				}
				k, v, ok := strings.Cut(line, "=")
				if !ok {
					return nil, errors.New("report unreadable")
				}
				out[k] = v
			}
			return out, nil
		},
		ParseObjects: func(raw []byte) ([]Object, bool, error) {
			var objects []Object
			for _, line := range strings.Split(string(raw), "\n") {
				if line == "" {
					continue
				}
				f := strings.Split(line, "\t")
				if len(f) != 10 {
					return nil, false, errors.New("objects unreadable")
				}
				o := Object{Kind: f[0], Name: f[1]}
				if f[2] != "-" {
					o.Change = f[2]
				}
				num := func(s string) *int {
					if n, err := strconv.Atoi(s); err == nil {
						return &n
					}
					return nil
				}
				o.Replicas, o.Previous = num(f[3]), num(f[4])
				objects = append(objects, o)
			}
			return objects, false, nil
		},
	}
}

// fakeTasks records the tasks and plays the task side.
type fakeTasks struct {
	h     *harness
	mu    sync.Mutex
	tasks []runcode.Task
	// onTask, when set and returning handled, replaces the default behaviour.
	onTask func(t runcode.Task, call int) (res runcode.TaskResult, out *queue.Outcome, handled bool)
	calls  map[string]int
	// checkpointAtStart is the leg's last checkpoint at the moment each phase's RunTask was entered.
	checkpointAtStart map[string][]byte
	// cancelSeen records what the Env each phase got said about a cancel.
	cancelSeen map[string]bool
}

func (f *fakeTasks) RunTask(ctx context.Context, env runner.Env, _ queue.Claimed, t runcode.Task) (runcode.TaskResult, *queue.Outcome) {
	f.mu.Lock()
	f.tasks = append(f.tasks, t)
	if f.calls == nil {
		f.calls = map[string]int{}
		f.checkpointAtStart = map[string][]byte{}
		f.cancelSeen = map[string]bool{}
	}
	f.calls[t.Phase]++
	call := f.calls[t.Phase]
	f.checkpointAtStart[t.Phase] = append([]byte(nil), f.h.env.Resumed...)
	f.cancelSeen[t.Phase] = env.CancelRequested(ctx)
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

// failingEnv fails every checkpoint with a lost lease.
type failingEnv struct {
	*runnertest.Env
}

func (failingEnv) Checkpoint(context.Context, any) error { return queue.ErrLeaseLost }

type harness struct {
	t    *testing.T
	use  string
	pl   manifest.PlannedK8s
	step spec.Step
	// inspectReport, inspectObjects, actReport and actObjects are the files
	// the fake tasks keep; an empty objects string keeps no objects file.
	inspectReport, inspectObjects string
	actReport, actObjects         string
	s3                            *memS3
	fake                          *approvaltest.Fake
	waiter                        *countingWaiter
	noWaiter                      bool
	tasks                         *fakeTasks
	env                           *runnertest.Env
	// runEnv is what the leg runs with; the harness env unless a test swaps it.
	runEnv runner.Env
	try    int
}

const (
	scaleInspectReport  = "changes=1\nprevious_replicas=3\n"
	shutdownInspect     = "changes=6\nworkloads=4\ncronjobs=2\n"
	resumeInspect       = "changes=3\nworkloads=2\ncronjobs=1\n"
	applyInspectReport  = "changes=4\nadd=2\nchange=1\nremove=1\nrender=" + sampleRender + "\n"
	sampleRender        = "9f86d081884c7d659a2feaa0c55ad015a3bf4f1b2b0b822cd15d6c15b0f00a08"
	applyInspectObjects = "ConfigMap\textra\tadd\t-\t-\t-\t-\t-\t-\t-\n" +
		"Deployment\tapi\tchange\t-\t-\t-\t-\t-\t-\t-\n" +
		"Service\tnew\tadd\t-\t-\t-\t-\t-\t-\t-\n" +
		"Service\told\tprune\t-\t-\t-\t-\t-\t-\t-\n"
)

func intp(n int) *int { return &n }

func newHarness(t *testing.T, use string) *harness {
	t.Helper()
	h := &harness{
		t: t, use: use, s3: newMemS3(), fake: &approvaltest.Fake{}, env: &runnertest.Env{Attempt: 1}, try: 1,
		pl: manifest.PlannedK8s{
			Use: use, RunIn: "builds", Region: "eu-west-1", Cluster: "prod", Namespace: "shop",
			From: "repo", Commit: "0123456789abcdef", Image: "helm@sha256:" + strings.Repeat("a", 64), KubectlVersion: "1.31.2",
			CPU: 1024, Memory: 2048, InspectTimeout: 20 * time.Minute, Timeout: 15 * time.Minute, ApprovalTimeout: 2 * time.Hour,
		},
	}
	switch use {
	case spec.ActionK8sRestart:
		h.pl.Workload = "deployment/api"
	case spec.ActionK8sScale:
		h.pl.Workload, h.pl.Replicas = "deployment/api", intp(5)
		h.inspectReport, h.inspectObjects = scaleInspectReport, "Deployment\tapi\tchange\t5\t3\t-\t-\t-\t-\t-\n"
		h.actReport, h.actObjects = "previous_replicas=3\nextra=ignored\n", "Deployment\tapi\t-\t5\t3\t-\t-\t-\t-\t-\n"
	case spec.ActionK8sShutdown:
		h.inspectReport = shutdownInspect
		h.actReport = "workloads=4\ncronjobs=2\nextra=ignored\n"
	case spec.ActionK8sResume:
		h.inspectReport = resumeInspect
		h.actReport = "workloads=2\ncronjobs=1\n"
	case spec.ActionK8sWait:
		h.pl.Workloads = []string{"deployment/api", "deployment/web"}
	case spec.ActionK8sApply:
		h.pl.Manifests, h.pl.AllowPrune, h.pl.ApplySet = "deploy", true, "set1"
		h.inspectReport, h.inspectObjects = applyInspectReport, applyInspectObjects
		h.actReport = "add=2\nchange=1\nremove=1\nchanged=true\nrender=" + sampleRender + "\n"
	case spec.ActionK8sJob:
		h.pl.Manifest = "deploy/migrate.yaml"
		h.actReport = "job=migrate-yd5-77-1\nstatus=Complete\nexit_code=0\nextra=ignored\n"
	case spec.ActionK8sCronJob:
		h.pl.CronJob, h.pl.Do = "nightly", spec.K8sCronJobSuspend
		h.actReport = "status=suspended\n"
	}
	h.step = spec.Step{Name: "change", Use: use}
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

func (h *harness) base() string        { return fmt.Sprintf(".yumdrake/k8s/%s/t%d", h.step.Name, h.try) }
func (h *harness) inspectPath() string { return h.base() + "/inspect" }
func (h *harness) actPath() string     { return h.base() + "/act" }

func (h *harness) keepFolder(path string, files map[string][]byte) []runcode.KeptOutput {
	h.s3.objects[h.ws().FolderKey(path)] = tarGz(h.t, files)
	e, err := h.ws().StatKind(context.Background(), path, workspace.Folder)
	if err != nil {
		h.t.Fatal(err)
	}
	return []runcode.KeptOutput{{Path: path, Kind: string(workspace.Folder), ETag: e.ETag, VersionID: e.VersionID, Size: e.Size}}
}

func folderFiles(report, objects string) map[string][]byte {
	files := map[string][]byte{ReportFile: []byte(report)}
	if objects != "" {
		files[ObjectsFile] = []byte(objects)
	}
	return files
}

// playTask is a task that exited 0.
func (h *harness) playTask(t runcode.Task) (runcode.TaskResult, *queue.Outcome) {
	res := runcode.TaskResult{Tasks: 1}
	switch t.Phase {
	case taskInspect:
		res.Kept = h.keepFolder(h.inspectPath(), folderFiles(h.inspectReport, h.inspectObjects))
	case taskAct:
		res.Kept = h.keepFolder(h.actPath(), folderFiles(h.actReport, h.actObjects))
	}
	return res, nil
}

func (h *harness) deps() Deps {
	d := Deps{
		Tasks: h.tasks, Store: s3Store{h.s3},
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
	plan := manifest.StepPlan{Name: h.step.Name, Use: h.step.Use, K8s: &h.pl}
	raw, _ := json.Marshal(manifest.Manifest{RunID: 5, Services: []manifest.Service{{Name: "web", Steps: []manifest.StepPlan{plan}}}})
	snapshot, _ := json.Marshal(spec.Job{Steps: []spec.Step{h.step}})
	claimed := queue.Claimed{
		Leg:  store.Leg{ID: 77, RunID: 5, Kind: "step", Service: "web", Attempt: 1, Try: h.try},
		Run:  store.Run{ID: 5, Manifest: raw, JobSnapshot: snapshot},
		Step: &store.RunStep{Name: h.step.Name, Use: h.step.Use},
	}
	ex := newExecutor(h.deps(), h.use)
	ex.tk = fakeToolkit()
	env := h.runEnv
	if env == nil {
		env = h.env
	}
	return ex.Execute(ctx, env, claimed)
}

func (h *harness) jobName() string { return JobName(jobBase(h.pl, h.step.Name), 5, 77, h.try) }

func viewOf(t *testing.T, out queue.Outcome) (View, int) {
	t.Helper()
	var r struct {
		K8s   View `json:"k8s"`
		Tasks int  `json:"tasks"`
	}
	if err := json.Unmarshal(out.Result, &r); err != nil {
		t.Fatalf("result %q: %v", out.Result, err)
	}
	return r.K8s, r.Tasks
}

func wantState(t *testing.T, out queue.Outcome, want string) {
	t.Helper()
	if out.State != want {
		t.Fatalf("state = %q (%s: %s), want %q", out.State, out.FailureShort, out.FailureDetail, want)
	}
}

func exitStatus(n int) *int { return &n }

// failAct makes the act task end the way run-code words a failed code.
func (h *harness) failAct(state string, status *int) {
	h.tasks.onTask = func(task runcode.Task, _ int) (runcode.TaskResult, *queue.Outcome, bool) {
		if task.Phase != taskAct {
			return runcode.TaskResult{}, nil, false
		}
		return runcode.TaskResult{ExitStatus: status}, &queue.Outcome{State: state, FailureShort: "run-code's words"}, true
	}
}

// queueClaimed is a claimed leg for the harness's step with the given manifest.
func queueClaimed(h *harness, manifestJSON string) queue.Claimed {
	snapshot, _ := json.Marshal(spec.Job{Steps: []spec.Step{h.step}})
	return queue.Claimed{
		Leg:  store.Leg{ID: 77, RunID: 5, Kind: "step", Service: "web", Attempt: 1, Try: h.try},
		Run:  store.Run{ID: 5, Manifest: []byte(manifestJSON), JobSnapshot: snapshot},
		Step: &store.RunStep{Name: h.step.Name, Use: h.step.Use},
	}
}
