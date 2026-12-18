package terragrunt

import (
	"archive/tar"
	"bytes"
	"compress/gzip"
	"context"
	"crypto/aes"
	"crypto/cipher"
	"crypto/rand"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/aws/aws-sdk-go-v2/service/s3"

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

// s3Store adds the one call runcode.Store needs on top of memS3.
type s3Store struct{ *memS3 }

func (s3Store) CopyObject(context.Context, *s3.CopyObjectInput, ...func(*s3.Options)) (*s3.CopyObjectOutput, error) {
	return nil, fmt.Errorf("not used")
}

// sealGo seals plain as the task scripts do (see seal.go), without openssl.
func sealGo(t *testing.T, key PlanKey, plain []byte) []byte {
	t.Helper()
	iv := make([]byte, aes.BlockSize)
	if _, err := rand.Read(iv); err != nil {
		t.Fatal(err)
	}
	block, err := aes.NewCipher(key[:])
	if err != nil {
		t.Fatal(err)
	}
	pad := aes.BlockSize - len(plain)%aes.BlockSize
	padded := append(append([]byte(nil), plain...), bytes.Repeat([]byte{byte(pad)}, pad)...)
	enc := make([]byte, len(padded))
	cipher.NewCBCEncrypter(block, iv).CryptBlocks(enc, padded)
	return []byte(hex.EncodeToString(iv) + "\n" + base64.StdEncoding.EncodeToString(enc) + "\n")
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

// showJSON is a `show -json` with the given numbers of created, updated and
// deleted resources and the given sensitive outputs.
func showJSON(add, change, destroy int, sensitiveOutputs ...string) string {
	var changes []string
	n := 0
	for _, kv := range []struct {
		count   int
		actions string
	}{{add, `["create"]`}, {change, `["update"]`}, {destroy, `["delete"]`}} {
		for i := 0; i < kv.count; i++ {
			n++
			changes = append(changes, fmt.Sprintf(`{"address":"aws_thing.r%d","change":{"actions":%s,"after":{"password":"s3cret-value"}}}`, n, kv.actions))
		}
	}
	outputs := []string{}
	for _, name := range sensitiveOutputs {
		outputs = append(outputs, fmt.Sprintf(`%q:{"sensitive":true}`, name))
	}
	return fmt.Sprintf(`{"resource_changes":[%s],"planned_values":{"outputs":{%s}}}`, strings.Join(changes, ","), strings.Join(outputs, ","))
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

// fakeTasks records the tasks and plays the task side: the plan task puts the
// sealed plans in the workspace, the apply task the sealed outputs.
type fakeTasks struct {
	h     *harness
	mu    sync.Mutex
	tasks []runcode.Task
	// onTask, when set and returning handled, replaces the default behaviour.
	onTask func(t runcode.Task, call int) (res runcode.TaskResult, out *queue.Outcome, handled bool)
	calls  map[string]int
}

func (f *fakeTasks) RunTask(ctx context.Context, env runner.Env, _ queue.Claimed, t runcode.Task) (runcode.TaskResult, *queue.Outcome) {
	f.mu.Lock()
	f.tasks = append(f.tasks, t)
	if f.calls == nil {
		f.calls = map[string]int{}
	}
	f.calls[t.Phase]++
	call := f.calls[t.Phase]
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

type harness struct {
	t         *testing.T
	apply     bool
	tg        manifest.PlannedTerragrunt
	step      spec.Step
	units     map[string]string // unit -> show json
	outputs   string            // the apply task's `output -json`
	s3        *memS3
	fake      *approvaltest.Fake
	waiter    *countingWaiter
	noWaiter  bool
	tasks     *fakeTasks
	env       *runnertest.Env
	cipher    secrets.Cipher
	pollEvery time.Duration
	try       int
	seenKey   string
	// checkpointErr, when set, is returned for a checkpoint of the state it says yes to.
	checkpointErr func(legState) error
}

func newHarness(t *testing.T, apply bool) *harness {
	t.Helper()
	cipher, err := secrets.NewLocal(bytes.Repeat([]byte{7}, 32))
	if err != nil {
		t.Fatal(err)
	}
	h := &harness{
		t: t, apply: apply, s3: newMemS3(), fake: &approvaltest.Fake{}, env: &runnertest.Env{Attempt: 1}, cipher: cipher, try: 1,
		units: map[string]string{".": showJSON(1, 0, 0)},
		tg: manifest.PlannedTerragrunt{
			From: "repo", Path: ".", RunIn: "builds", Image: "tg@sha256:" + strings.Repeat("a", 64), CPU: 1024, Memory: 2048,
			Parallelism: 4, PlanTimeout: 30 * time.Minute, ApplyTimeout: time.Hour, ApprovalTimeout: 2 * time.Hour,
			Retention: "run", Commit: "0123456789abcdef", Repo: "r",
		},
		pollEvery: time.Millisecond,
	}
	name, use := "tg-plan", spec.ActionTerragruntPlan
	if apply {
		name, use = "tg-apply", spec.ActionTerragruntApply
	}
	h.step = spec.Step{Name: name, Use: use, Approvers: &spec.Approvers{Groups: []string{"ops"}}}
	h.tasks = &fakeTasks{h: h}
	h.waiter = &countingWaiter{Waiter: h.fake}
	return h
}

func (h *harness) ws() *workspace.Workspace {
	return workspace.New(h.s3, "bucket", "p/", 5, "web", workspace.Limits{})
}

func (h *harness) plansPath() string {
	return fmt.Sprintf(".yumdrake/terragrunt/%s/t%d/plans", h.step.Name, h.try)
}

func (h *harness) outputsPath() string {
	return fmt.Sprintf(".yumdrake/terragrunt/%s/t%d/outputs.json.enc", h.step.Name, h.try)
}

// playTask is a task that exited 0.
func (h *harness) playTask(t runcode.Task) (runcode.TaskResult, *queue.Outcome) {
	var raw string
	for _, v := range t.Vars {
		if v.Name == KeyVar {
			raw = v.Value
		}
	}
	h.seenKey = raw
	keyBytes, err := hex.DecodeString(raw)
	if err != nil || len(keyBytes) != 32 {
		h.t.Errorf("the task got no usable plan key (len %d)", len(raw))
		return runcode.TaskResult{}, &queue.Outcome{State: "failed", FailureShort: "no key"}
	}
	var key PlanKey
	copy(key[:], keyBytes)
	res := runcode.TaskResult{Tasks: 1}
	switch t.Phase {
	case taskPlan:
		files := map[string][]byte{}
		var index []string
		for unit, show := range h.units {
			index = append(index, unit)
			prefix := ""
			if unit != "." {
				prefix = unit + "/"
			}
			files[prefix+"tfplan.enc"] = []byte("opaque")
			files[prefix+"tfplan.json.enc"] = sealGo(h.t, key, []byte(show))
		}
		files["index"] = []byte(strings.Join(index, "\n") + "\n")
		h.s3.objects[h.ws().FolderKey(h.plansPath())] = tarGz(h.t, files)
		e, err := h.ws().StatKind(context.Background(), h.plansPath(), workspace.Folder)
		if err != nil {
			h.t.Fatal(err)
		}
		res.Kept = []runcode.KeptOutput{{Path: h.plansPath(), Kind: "folder", ETag: e.ETag, VersionID: e.VersionID, Size: e.Size}}
	case taskApply, taskOutput:
		if len(t.Keep) > 0 {
			h.s3.objects[h.ws().FileKey(h.outputsPath())] = sealGo(h.t, key, []byte(h.outputs))
			e, err := h.ws().StatKind(context.Background(), h.outputsPath(), workspace.File)
			if err != nil {
				h.t.Fatal(err)
			}
			res.Kept = []runcode.KeptOutput{{Path: h.outputsPath(), Kind: "file", ETag: e.ETag, VersionID: e.VersionID, Size: e.Size}}
		}
	}
	return res, nil
}

func (h *harness) deps() Deps {
	d := Deps{
		Tasks: h.tasks, Cipher: h.cipher, Store: s3Store{h.s3},
		Workspace: runcode.WorkspaceDeps{Bucket: "bucket", Prefix: "p/"},
		Clock:     fakeClock{}, PollEvery: h.pollEvery,
	}
	if !h.noWaiter {
		d.Approvals = h.waiter
	}
	return d
}

func (h *harness) execute() queue.Outcome { return h.executeCtx(context.Background()) }

func (h *harness) executeCtx(ctx context.Context) queue.Outcome {
	h.t.Helper()
	plan := manifest.StepPlan{Name: h.step.Name, Use: h.step.Use, Terragrunt: &h.tg}
	raw, _ := json.Marshal(manifest.Manifest{RunID: 5, Services: []manifest.Service{{Name: "web", Steps: []manifest.StepPlan{plan}}}})
	snapshot, _ := json.Marshal(spec.Job{Steps: []spec.Step{h.step}})
	claimed := queue.Claimed{
		Leg:  store.Leg{ID: 77, RunID: 5, Kind: "step", Service: "web", Attempt: 1, Try: h.try},
		Run:  store.Run{ID: 5, Manifest: raw, JobSnapshot: snapshot},
		Step: &store.RunStep{Name: h.step.Name, Use: h.step.Use},
	}
	var ex runner.Executor
	if h.apply {
		ex = NewApply(h.deps())
	} else {
		ex = NewPlan(h.deps())
	}
	var env runner.Env = h.env
	if h.checkpointErr != nil {
		env = failingCheckpointEnv{Env: h.env, fail: h.checkpointErr}
	}
	return ex.Execute(ctx, env, claimed)
}

// failingCheckpointEnv refuses the checkpoints fail returns an error for.
type failingCheckpointEnv struct {
	runner.Env
	fail func(legState) error
}

func (e failingCheckpointEnv) Checkpoint(ctx context.Context, v any) error {
	if state, ok := v.(legState); ok {
		if err := e.fail(state); err != nil {
			return err
		}
	}
	return e.Env.Checkpoint(ctx, v)
}

// failingWaiter is an approval engine whose Wait fails.
type failingWaiter struct {
	approval.Waiter
	err error
}

func (w failingWaiter) Wait(context.Context, approval.Pending) (approval.Decision, error) {
	return approval.Decision{}, w.err
}

func (h *harness) lines() string {
	var b strings.Builder
	for _, l := range h.env.Lines() {
		b.WriteString(l.Level + ": " + l.Text + "\n")
	}
	return b.String()
}

// view is the View of an outcome's result.
func viewOf(t *testing.T, out queue.Outcome) (View, int) {
	t.Helper()
	var r struct {
		Terragrunt View `json:"terragrunt"`
		Tasks      int  `json:"tasks"`
	}
	if err := json.Unmarshal(out.Result, &r); err != nil {
		t.Fatalf("result %q: %v", out.Result, err)
	}
	return r.Terragrunt, r.Tasks
}

// checkKeyHidden fails when the plan key shows in a log line, the checkpoint,
// the outcome, the result or an approval request.
func (h *harness) checkKeyHidden(out queue.Outcome) {
	h.t.Helper()
	key := h.seenKey
	if key == "" {
		h.t.Fatal("no task saw a key")
	}
	outJSON, _ := json.Marshal(out)
	opened, _ := json.Marshal(h.fake.Opened())
	for what, text := range map[string]string{
		"log": h.lines(), "checkpoint": string(h.env.Resumed), "outcome": string(outJSON), "result": string(out.Result), "approvals": string(opened),
	} {
		if strings.Contains(text, key) {
			h.t.Errorf("the plan key is in the %s", what)
		}
	}
	state := legState{}
	if err := json.Unmarshal(h.env.Resumed, &state); err == nil && len(state.WrappedKey) == 0 {
		h.t.Error("the wrapped key is not in the checkpoint")
	}
}
