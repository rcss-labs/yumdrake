package runcode

import (
	"context"
	"encoding/json"
	"strings"
	"testing"
	"time"

	"github.com/aws/aws-sdk-go-v2/aws"
	ecstypes "github.com/aws/aws-sdk-go-v2/service/ecs/types"
	"github.com/aws/aws-sdk-go-v2/service/s3"

	"github.com/rcss-labs/yumdrake/internal/queue"
	"github.com/rcss-labs/yumdrake/internal/runner/runnertest"
	"github.com/rcss-labs/yumdrake/internal/spec"
	"github.com/rcss-labs/yumdrake/internal/store"
	"github.com/rcss-labs/yumdrake/internal/workspace"
)

// ifMatchStore makes HeadObject honour If-Match, as S3 does.
type ifMatchStore struct{ *memStore }

func (s ifMatchStore) HeadObject(ctx context.Context, in *s3.HeadObjectInput, opts ...func(*s3.Options)) (*s3.HeadObjectOutput, error) {
	out, err := s.memStore.HeadObject(ctx, in, opts...)
	if err == nil && in.IfMatch != nil && aws.ToString(in.IfMatch) != aws.ToString(out.ETag) {
		return nil, refusal(412, "PreconditionFailed")
	}
	return out, err
}

// goodTask is a task that needs nothing from the workspace.
func goodTask() Task {
	return Task{Phase: "plan", Image: "alpine:3.20", CPU: 1024, Memory: 2048, Code: "echo hi\n"}
}

// runTask runs the task as the leg of the harness's step.
func (h *harness) runTask(t Task) (TaskResult, *queue.Outcome) {
	h.t.Helper()
	own := h.step
	for _, name := range h.producers {
		own.Needs = append(own.Needs, spec.Need{Step: name, Scope: "service"})
	}
	snapshot, _ := json.Marshal(spec.Job{Steps: append(append([]spec.Step(nil), h.jobStep...), own)})
	claimed := queue.Claimed{
		Leg:  h.leg,
		Run:  store.Run{ID: h.runID, JobSnapshot: snapshot, Environment: "prod", Label: "production", AWSAccount: "222222222222", InventorySnapshotID: 9},
		Step: &store.RunStep{Name: h.step.Name, Use: "terragrunt-plan"},
	}
	var st Store = h.store
	if h.ifMatch {
		st = ifMatchStore{h.store}
	}
	deps := Deps{
		Config: h.cfg, ECS: h.ecs, Logs: h.logs, Presign: h.presign, Store: st, Secrets: h.sm, SecretsAccount: h.secretsAccount,
		Workspace: WorkspaceDeps{Bucket: "yd-ws", Prefix: "yd/"},
		Inventory: func(context.Context, int64) (spec.Inventory, error) {
			return spec.Inventory{Services: map[string]spec.Service{"web": {Environments: map[string]spec.ServiceEnv{"prod": {Vars: h.vars}}}}}, nil
		},
		Region: h.region, PollEvery: 5 * time.Second, Clock: h.clock,
	}
	ctx := h.ctx
	if ctx == nil {
		ctx = context.Background()
	}
	return NewTasks(deps).RunTask(ctx, h.env, claimed, t)
}

func wantTaskState(t *testing.T, out *queue.Outcome, state string) {
	t.Helper()
	if out == nil {
		if state != "succeeded" {
			t.Fatalf("outcome = nil, want %s", state)
		}
		return
	}
	if out.State != state {
		t.Fatalf("state = %s (%s / %s), want %s", out.State, out.FailureShort, out.FailureDetail, state)
	}
}

func newTaskHarness(t *testing.T) *harness {
	h := newHarness(t, func(h *harness) { h.step.Keep, h.step.Path = nil, "" })
	return h
}

func TestRunTaskStartsWithPhaseTag(t *testing.T) {
	h := newTaskHarness(t)
	res, out := h.runTask(goodTask())
	wantTaskState(t, out, "succeeded")
	if res.Tasks != 1 || res.ExitStatus == nil || *res.ExitStatus != 0 {
		t.Errorf("result = %+v", res)
	}
	if got := startedByValues(h); len(got) != 1 || got[0] != "yd-rc-5-77-plan-0" {
		t.Errorf("startedBy = %v", got)
	}
	for _, key := range h.env.DoKeys() {
		if !strings.Contains(key, ":plan") {
			t.Errorf("operation key %q has no phase", key)
		}
	}
	t.Run("a second try adds its number", func(t *testing.T) {
		h := newTaskHarness(t)
		h.leg.Try = 2
		_, out := h.runTask(goodTask())
		wantTaskState(t, out, "succeeded")
		if got := startedByValues(h); len(got) != 1 || got[0] != "yd-rc-5-77-plan-0-t2" {
			t.Errorf("startedBy = %v", got)
		}
	})
	t.Run("the script key carries the phase", func(t *testing.T) {
		h := newTaskHarness(t)
		var keys []string
		h.ecs.onRun = func() { keys = h.store.bootstraps() }
		_, out := h.runTask(goodTask())
		wantTaskState(t, out, "succeeded")
		if len(keys) != 1 || !strings.Contains(keys[0], "/steps/77-1-0-plan/bootstrap.sh") {
			t.Errorf("script keys = %v", keys)
		}
	})
}

func TestRunTaskAdoptsOnlyItsPhase(t *testing.T) {
	t.Run("a running task of another phase is not adopted", func(t *testing.T) {
		h := newTaskHarness(t)
		h.ecs.addTask("yd-rc-5-77-plan-0", script{polls: 100000, exit: exitOf(0), stopCode: ecstypes.TaskStopCodeEssentialContainerExited})
		apply := goodTask()
		apply.Phase = "apply"
		_, out := h.runTask(apply)
		wantTaskState(t, out, "succeeded")
		if got := startedByValues(h); len(got) != 1 || got[0] != "yd-rc-5-77-apply-0" {
			t.Errorf("startedBy = %v, want a new task of phase apply", got)
		}
	})
	t.Run("a task of its own phase is adopted", func(t *testing.T) {
		h := newTaskHarness(t)
		h.ecs.addTask("yd-rc-5-77-plan-0", script{exit: exitOf(0), stopCode: ecstypes.TaskStopCodeEssentialContainerExited})
		_, out := h.runTask(goodTask())
		wantTaskState(t, out, "succeeded")
		if len(h.ecs.runCalls) != 0 {
			t.Errorf("RunTask calls = %d, want the task adopted", len(h.ecs.runCalls))
		}
	})
}

func TestRunTaskGivesReadsPinned(t *testing.T) {
	h := newTaskHarness(t)
	h.seedFile("config/app.json", "{}")
	task := goodTask()
	task.Reads = []string{"config/app.json"}
	_, out := h.runTask(task)
	wantTaskState(t, out, "succeeded")
	key := h.ws().FileKey("config/app.json")
	at, ok := h.presign.pinned[key]
	data, _ := h.store.get(key)
	if !ok || at.ETag != etagOf(data) {
		t.Errorf("link pinned to %+v, want the producer's ETag %s", at, etagOf(data))
	}
	t.Run("a path no needed step wrote fails before any task", func(t *testing.T) {
		h := newTaskHarness(t)
		h.recordProducer("other.txt", workspace.File, h.ws().FileKey("other.txt"), false)
		task := goodTask()
		task.Reads = []string{"other.txt"}
		_, out := h.runTask(task)
		wantTaskState(t, out, "failed")
		if !strings.Contains(out.FailureShort, "no step this step needs wrote other.txt") {
			t.Errorf("failure = %q", out.FailureShort)
		}
		if len(h.ecs.runCalls) != 0 {
			t.Error("a task was started")
		}
	})
	t.Run("an entry changed since its step finished fails before any task", func(t *testing.T) {
		h := newTaskHarness(t)
		h.seedFile("config/app.json", "{}")
		h.store.set(h.ws().FileKey("config/app.json"), []byte("{changed}"))
		task := goodTask()
		task.Reads = []string{"config/app.json"}
		_, out := h.runTask(task)
		wantTaskState(t, out, "failed")
		if len(h.ecs.runCalls) != 0 {
			t.Error("a task was started")
		}
	})
}

func TestRunTaskGivesOwnPinned(t *testing.T) {
	data := []byte("plan bytes")
	keptOutput := func(h *harness) KeptOutput {
		h.store.set(h.ws().FileKey("plans/a"), data)
		return KeptOutput{Path: "plans/a", Kind: "file", ETag: etagOf(data), Size: int64(len(data))}
	}
	t.Run("the link is signed for what the phase confirmed", func(t *testing.T) {
		h := newTaskHarness(t)
		h.ifMatch = true
		task := goodTask()
		task.Own = []KeptOutput{keptOutput(h)}
		_, out := h.runTask(task)
		wantTaskState(t, out, "succeeded")
		if at := h.presign.pinned[h.ws().FileKey("plans/a")]; at.ETag != etagOf(data) {
			t.Errorf("link pinned to %+v", at)
		}
	})
	t.Run("an entry replaced since fails before any task", func(t *testing.T) {
		h := newTaskHarness(t)
		h.ifMatch = true
		task := goodTask()
		task.Own = []KeptOutput{keptOutput(h)}
		h.store.set(h.ws().FileKey("plans/a"), []byte("replaced"))
		_, out := h.runTask(task)
		wantTaskState(t, out, "failed")
		if len(h.ecs.runCalls) != 0 {
			t.Error("a task was started")
		}
	})
}

func TestRunTaskMasksValues(t *testing.T) {
	const value = "s3cr3t-plan-key-value"
	h := newTaskHarness(t)
	h.ecs.scripts = []script{{
		stopCode: ecstypes.TaskStopCodeTaskFailedToStart, reason: "failed", containerReason: "bad " + value,
		logs: []string{"key is " + value + " ok"},
	}}
	task := goodTask()
	task.Vars = []Var{{"KEY", value}}
	task.Masks = []string{value}
	_, out := h.runTask(task)
	wantTaskState(t, out, "failed")
	if strings.Contains(h.lines(), value) || strings.Contains(out.FailureShort+out.FailureDetail, value) {
		t.Errorf("the value leaked:\n%s\n%q / %q", h.lines(), out.FailureShort, out.FailureDetail)
	}
	if !strings.Contains(h.lines(), "key is *** ok") || !strings.Contains(out.FailureDetail, "bad ***") {
		t.Errorf("not masked:\n%s\n%q", h.lines(), out.FailureDetail)
	}
}

func TestRunTaskFinishOnCancelWaits(t *testing.T) {
	cancelOnceStarted := func(h *harness) {
		h.env.AfterDo = func(e *runnertest.Env) {
			if len(h.ecs.runCalls) == 1 {
				e.SetCancel(true)
			}
		}
	}
	h := newTaskHarness(t)
	h.ecs.scripts = []script{{polls: 8, exit: exitOf(0), stopCode: ecstypes.TaskStopCodeEssentialContainerExited}}
	cancelOnceStarted(h)
	task := goodTask()
	task.FinishOnCancel = true
	res, out := h.runTask(task)
	wantTaskState(t, out, "succeeded")
	if h.ecs.stopCalls != 0 || res.ExitStatus == nil {
		t.Errorf("stop calls = %d, result = %+v: the task should have run to its end", h.ecs.stopCalls, res)
	}
	t.Run("without it a cancel stops the task", func(t *testing.T) {
		h := newTaskHarness(t)
		h.ecs.scripts = []script{{polls: 100000, exit: exitOf(0), stopCode: ecstypes.TaskStopCodeEssentialContainerExited}}
		cancelOnceStarted(h)
		_, out := h.runTask(goodTask())
		wantTaskState(t, out, "cancelled")
		if h.ecs.stopCalls != 1 {
			t.Errorf("stop calls = %d", h.ecs.stopCalls)
		}
	})
}

func TestRunTaskCancelBeforeStart(t *testing.T) {
	h := newTaskHarness(t)
	h.env.Cancel = true
	task := goodTask()
	task.FinishOnCancel = true
	_, out := h.runTask(task)
	wantTaskState(t, out, "cancelled")
	if len(h.ecs.runCalls) != 0 {
		t.Error("a task was started after a cancel")
	}
}

func TestRunTaskNoRetriesFailsOnSpot(t *testing.T) {
	h := newTaskHarness(t)
	h.ecs.scripts = []script{spotInterrupted(), exited(0)}
	_, out := h.runTask(goodTask())
	wantTaskState(t, out, "failed")
	if len(h.ecs.runCalls) != 1 || !strings.Contains(out.FailureShort, "interrupted 1 time") {
		t.Errorf("RunTask calls = %d, failure = %q", len(h.ecs.runCalls), out.FailureShort)
	}
	t.Run("a retry starts another task", func(t *testing.T) {
		h := newTaskHarness(t)
		h.ecs.scripts = []script{spotInterrupted(), exited(0)}
		task := goodTask()
		task.Retries = 1
		res, out := h.runTask(task)
		wantTaskState(t, out, "succeeded")
		if res.Tasks != 2 {
			t.Errorf("tasks = %d, want 2", res.Tasks)
		}
	})
}

func TestRunTaskReportsExitStatus(t *testing.T) {
	h := newTaskHarness(t)
	h.ecs.scripts = []script{exited(3)}
	res, out := h.runTask(goodTask())
	wantTaskState(t, out, "failed")
	if out.FailureShort != "the code exited with status 3" {
		t.Errorf("failure = %q", out.FailureShort)
	}
	if res.ExitStatus == nil || *res.ExitStatus != 3 {
		t.Errorf("exit status = %v", res.ExitStatus)
	}
}

func TestRunTaskKeepsWhatTheTaskLeft(t *testing.T) {
	h := newTaskHarness(t)
	h.step.Keep = []string{"out"}
	task := goodTask()
	task.Keep = []string{"out"}
	res, out := h.runTask(task)
	wantTaskState(t, out, "succeeded")
	if len(res.Kept) != 1 || res.Kept[0].Path != "out" || res.Kept[0].ETag == "" {
		t.Errorf("kept = %+v", res.Kept)
	}
}

func TestRunTaskRefusesAWSVar(t *testing.T) {
	h := newTaskHarness(t)
	task := goodTask()
	task.Vars = []Var{{"AWS_SECRET_ACCESS_KEY", "x"}}
	_, out := h.runTask(task)
	wantTaskState(t, out, "failed")
	if !strings.Contains(out.FailureShort, "AWS_SECRET_ACCESS_KEY") || len(h.ecs.runCalls) != 0 {
		t.Errorf("failure = %q, runs = %d", out.FailureShort, len(h.ecs.runCalls))
	}
}

func TestRunTaskRefusesAnInvalidTask(t *testing.T) {
	for name, change := range map[string]func(*Task){
		"phase":  func(t *Task) { t.Phase = "Plan1" },
		"image":  func(t *Task) { t.Image = "" },
		"code":   func(t *Task) { t.Code = "" },
		"size":   func(t *Task) { t.CPU = 300 },
		"memory": func(t *Task) { t.Memory = 100 },
	} {
		t.Run(name, func(t *testing.T) {
			h := newTaskHarness(t)
			task := goodTask()
			change(&task)
			_, out := h.runTask(task)
			wantTaskState(t, out, "failed")
			if len(h.ecs.runCalls) != 0 {
				t.Error("a task was started")
			}
		})
	}
}
