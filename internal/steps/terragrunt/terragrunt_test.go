package terragrunt

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/rcss-labs/yumdrake/internal/approval"
	"github.com/rcss-labs/yumdrake/internal/queue"
	"github.com/rcss-labs/yumdrake/internal/spec"
	"github.com/rcss-labs/yumdrake/internal/steps/runcode"
)

func intp(n int) *int { return &n }

func mustState(t *testing.T, h *harness) legState {
	t.Helper()
	var s legState
	if err := json.Unmarshal(h.env.Resumed, &s); err != nil {
		t.Fatalf("checkpoint: %v", err)
	}
	return s
}

func wantState(t *testing.T, out queue.Outcome, state string) {
	t.Helper()
	if out.State != state {
		t.Fatalf("outcome = %s (%s / %s), want %s", out.State, out.FailureShort, out.FailureDetail, state)
	}
}

func TestPlanSucceededShowsTheView(t *testing.T) {
	h := newHarness(t, false)
	h.units = map[string]string{".": showJSON(2, 1, 0)}
	out := h.execute()
	wantState(t, out, "succeeded")
	view, tasks := viewOf(t, out)
	if view.Phase != PhasePlanned || view.Summary == nil || view.Summary.Add != 2 || view.Summary.Change != 1 || view.Commit != h.tg.Commit {
		t.Errorf("view = %+v", view)
	}
	if tasks != 1 {
		t.Errorf("tasks = %d, want 1", tasks)
	}
	if got := h.tasks.phases(); len(got) != 1 || got[0] != "plan" {
		t.Fatalf("phases = %v", got)
	}
	task := h.tasks.task("plan")
	if task.Retries != 2 || task.Timeout != h.tg.PlanTimeout || task.Image != h.tg.Image || task.RunIn != "builds" || task.CPU != 1024 || task.Memory != 2048 {
		t.Errorf("plan task = %+v", task)
	}
	if len(task.Reads) != 1 || task.Reads[0] != "repo" || len(task.Keep) != 1 || task.Keep[0] != h.plansPath() {
		t.Errorf("reads %v keep %v", task.Reads, task.Keep)
	}
	if len(task.Masks) != 1 || task.Masks[0] != h.seenKey || len(task.Vars) != 1 || task.Vars[0].Name != KeyVar {
		t.Errorf("vars %v masks %d", task.Vars, len(task.Masks))
	}
	if strings.Contains(task.Code, h.seenKey) {
		t.Error("the key is in the script")
	}
	var checkpoint map[string]json.RawMessage
	if err := json.Unmarshal(h.env.Resumed, &checkpoint); err != nil || len(checkpoint["terragrunt"]) == 0 {
		t.Errorf("the checkpoint has no terragrunt block: %s", h.env.Resumed)
	}
	h.checkKeyHidden(out)
}

func TestPlanExpectNoChanges(t *testing.T) {
	h := newHarness(t, false)
	h.tg.Expect = "no-changes"
	h.units = map[string]string{".": showJSON(1, 1, 0)}
	out := h.execute()
	wantState(t, out, "failed")
	if out.FailureShort != "the plan changes 2 resources; expect: no-changes" {
		t.Errorf("failure = %q", out.FailureShort)
	}
	if view, _ := viewOf(t, out); view.Phase != PhaseFailed || view.Summary == nil {
		t.Errorf("view = %+v", view)
	}

	h = newHarness(t, false)
	h.tg.Expect = "no-changes"
	h.units = map[string]string{".": showJSON(0, 0, 0)}
	out = h.execute()
	wantState(t, out, "succeeded")
	if view, _ := viewOf(t, out); view.Phase != PhaseNoChanges {
		t.Errorf("view = %+v", view)
	}
}

func TestApplyHappyPath(t *testing.T) {
	h := newHarness(t, true)
	h.tg.Outputs = []string{"vpc_id"}
	h.tg.Path = "live/vpc"
	h.units = map[string]string{"live/vpc": showJSON(2, 1, 0)}
	h.outputs = `{"vpc_id":{"value":"vpc-1","sensitive":false},"other":{"value":"x","sensitive":false}}`
	out := h.execute()
	wantState(t, out, "succeeded")
	if out.Outputs["vpc_id"] != "vpc-1" || len(out.Outputs) != 1 {
		t.Errorf("outputs = %v", out.Outputs)
	}
	view, tasks := viewOf(t, out)
	if view.Phase != PhaseApplied || tasks != 2 || len(view.ApprovedBy) != 1 || view.ApprovedBy[0] != "Approver" {
		t.Errorf("view = %+v tasks %d", view, tasks)
	}
	opened := h.fake.Opened()
	if len(opened) != 1 {
		t.Fatalf("opened %d requests", len(opened))
	}
	req := opened[0].Request
	if req.Key != "apply" || req.Expires != h.tg.ApprovalTimeout || len(req.From.Groups) != 1 || req.From.Groups[0] != "ops" {
		t.Errorf("request = %+v", req)
	}
	if req.Title != "Apply 2 to add, 1 to change, 0 to destroy in live/vpc (0123456)" {
		t.Errorf("title = %q", req.Title)
	}
	if req.Summary != "live/vpc: 2 to add, 1 to change, 0 to destroy" {
		t.Errorf("summary = %q", req.Summary)
	}
	if opened[0].Leg.RunID != 5 || opened[0].Leg.LegID != 77 {
		t.Errorf("leg = %+v", opened[0].Leg)
	}
	apply := h.tasks.task("apply")
	if apply.Retries != 0 || !apply.FinishOnCancel || apply.Timeout != h.tg.ApplyTimeout {
		t.Errorf("apply task = %+v", apply)
	}
	state := mustState(t, h)
	if len(apply.Own) != 1 || state.Plan == nil || apply.Own[0] != *state.Plan || apply.Own[0].Path != h.plansPath() {
		t.Errorf("own = %+v, plan = %+v", apply.Own, state.Plan)
	}
	if len(apply.Keep) != 1 || apply.Keep[0] != h.outputsPath() || len(apply.Reads) != 1 || apply.Reads[0] != "repo" {
		t.Errorf("keep %v reads %v", apply.Keep, apply.Reads)
	}
	if got := h.tasks.phases(); strings.Join(got, ",") != "plan,apply" {
		t.Errorf("phases = %v", got)
	}
	h.checkKeyHidden(out)
	for _, text := range []string{req.Title, req.Summary, h.lines(), string(out.Result)} {
		if strings.Contains(text, "s3cret-value") {
			t.Error("a plan value leaked")
		}
	}
}

func TestApplyWithoutOutputsKeepsNothing(t *testing.T) {
	h := newHarness(t, true)
	out := h.execute()
	wantState(t, out, "succeeded")
	if apply := h.tasks.task("apply"); len(apply.Keep) != 0 || strings.Contains(apply.Code, "outputs.json.enc") {
		t.Errorf("apply keeps %v", apply.Keep)
	}
}

func TestDestroyRefusedOpensNothing(t *testing.T) {
	h := newHarness(t, true)
	h.units = map[string]string{".": showJSON(0, 0, 1)}
	out := h.execute()
	wantState(t, out, "failed")
	if view, _ := viewOf(t, out); view.Phase != PhaseDestroyRefused {
		t.Errorf("view = %+v", view)
	}
	if len(h.fake.Opened()) != 0 || strings.Join(h.tasks.phases(), ",") != "plan" {
		t.Errorf("opened %d, phases %v", len(h.fake.Opened()), h.tasks.phases())
	}
}

func TestDestroyAllowedProceeds(t *testing.T) {
	h := newHarness(t, true)
	h.tg.AllowDestroy = true
	h.units = map[string]string{".": showJSON(1, 0, 1)}
	out := h.execute()
	wantState(t, out, "succeeded")
	if len(h.fake.Opened()) != 1 || !strings.Contains(h.fake.Opened()[0].Request.Title, "1 to destroy") {
		t.Errorf("opened = %+v", h.fake.Opened())
	}
}

func TestNoChangesAsksNothingAndAppliesNothing(t *testing.T) {
	h := newHarness(t, true)
	h.units = map[string]string{".": showJSON(0, 0, 0)}
	out := h.execute()
	wantState(t, out, "succeeded")
	if view, _ := viewOf(t, out); view.Phase != PhaseNoChanges {
		t.Errorf("view = %+v", view)
	}
	if len(h.fake.Opened()) != 0 || strings.Join(h.tasks.phases(), ",") != "plan" {
		t.Errorf("opened %d, phases %v", len(h.fake.Opened()), h.tasks.phases())
	}
}

func TestSensitiveOutputFailsBeforeApproval(t *testing.T) {
	h := newHarness(t, true)
	h.tg.Outputs = []string{"password", "vpc_id"}
	h.units = map[string]string{".": showJSON(1, 0, 0, "password")}
	out := h.execute()
	wantState(t, out, "failed")
	if !strings.Contains(out.FailureShort, "password") || len(h.fake.Opened()) != 0 {
		t.Errorf("failure %q, opened %d", out.FailureShort, len(h.fake.Opened()))
	}
}

func TestRejectedAndExpired(t *testing.T) {
	for name, tc := range map[string]struct {
		outcome approval.Outcome
		phase   string
		short   string
	}{
		"rejected": {approval.Rejected, PhaseRejected, "the apply was rejected by Rita"},
		"expired":  {approval.Expired, PhaseExpired, "the approval expired before anyone decided"},
	} {
		t.Run(name, func(t *testing.T) {
			h := newHarness(t, true)
			h.fake.Decide = func(approval.Request) approval.Decision {
				return approval.Decision{Outcome: tc.outcome, By: []approval.Person{{Name: "Rita"}}, Comment: "not now"}
			}
			out := h.execute()
			wantState(t, out, "failed")
			if view, _ := viewOf(t, out); view.Phase != tc.phase {
				t.Errorf("view = %+v", view)
			}
			if !strings.HasPrefix(out.FailureShort, tc.short[:20]) {
				t.Errorf("failure = %q", out.FailureShort)
			}
			if tc.outcome == approval.Rejected && (out.FailureShort != tc.short || out.FailureDetail != "not now") {
				t.Errorf("failure = %q / %q", out.FailureShort, out.FailureDetail)
			}
			if strings.Join(h.tasks.phases(), ",") != "plan" {
				t.Errorf("phases = %v", h.tasks.phases())
			}
		})
	}
}

func TestCancelWhileWaitingWithdraws(t *testing.T) {
	h := newHarness(t, true)
	h.fake.Block = true
	go func() {
		for len(h.fake.Opened()) == 0 {
			time.Sleep(time.Millisecond)
		}
		h.env.SetCancel(true)
	}()
	out := h.execute()
	wantState(t, out, "cancelled")
	opened := h.fake.Opened()
	if len(opened) != 1 || opened[0].Withdrawn != "the leg was cancelled" {
		t.Errorf("opened = %+v", opened)
	}
	if view, _ := viewOf(t, out); view.Phase != PhaseCancelled {
		t.Errorf("view = %+v", view)
	}
	if strings.Join(h.tasks.phases(), ",") != "plan" {
		t.Errorf("phases = %v", h.tasks.phases())
	}
}

func TestContextEndWhileWaitingIsUnknownAndNextAttemptReattaches(t *testing.T) {
	h := newHarness(t, true)
	h.fake.Block = true
	ctx, cancel := context.WithCancel(context.Background())
	go func() {
		for len(h.fake.Opened()) == 0 {
			time.Sleep(time.Millisecond)
		}
		cancel()
	}()
	out := h.executeCtx(ctx)
	wantState(t, out, "unknown")
	if o := h.fake.Opened(); len(o) != 1 || o[0].Withdrawn != "" {
		t.Fatalf("opened = %+v", o)
	}
	if strings.Join(h.tasks.phases(), ",") != "plan" {
		t.Fatalf("phases = %v", h.tasks.phases())
	}
	h.fake.Block = false
	out = h.execute()
	wantState(t, out, "succeeded")
	if h.waiter.opens != 2 || len(h.fake.Opened()) != 1 {
		t.Errorf("Open called %d times, %d requests", h.waiter.opens, len(h.fake.Opened()))
	}
	if h.fake.Opened()[0].Request.Key != "apply" {
		t.Errorf("key = %q", h.fake.Opened()[0].Request.Key)
	}
	if strings.Join(h.tasks.phases(), ",") != "plan,apply" {
		t.Errorf("the takeover planned again: %v", h.tasks.phases())
	}
	h.checkKeyHidden(out)
}

func lostFirstApply(t runcode.Task, call int) (runcode.TaskResult, *queue.Outcome, bool) {
	if t.Phase == taskApply && call == 1 {
		return runcode.TaskResult{Tasks: 1}, &queue.Outcome{State: "unknown", FailureShort: "lost"}, true
	}
	return runcode.TaskResult{}, nil, false
}

func TestTakeoverAfterApprovalGoesStraightToApply(t *testing.T) {
	h := newHarness(t, true)
	h.tasks.onTask = lostFirstApply
	wantState(t, h.execute(), "unknown")
	out := h.execute()
	wantState(t, out, "succeeded")
	if h.waiter.opens != 1 {
		t.Errorf("Open called %d times, want 1", h.waiter.opens)
	}
	if got := strings.Join(h.tasks.phases(), ","); got != "plan,apply,apply" {
		t.Errorf("phases = %s", got)
	}
	h.checkKeyHidden(out)
}

func TestTakeoverAfterApplyStartedNeverReopensApproval(t *testing.T) {
	h := newHarness(t, true)
	h.tasks.onTask = lostFirstApply
	wantState(t, h.execute(), "unknown")
	state := mustState(t, h)
	if !state.ApplyStarted {
		t.Fatal("apply start was not recorded")
	}
	state.Decision = nil // the apply marker alone is enough
	raw, _ := json.Marshal(state)
	h.env.Resumed = raw
	h.fake.Decide = func(approval.Request) approval.Decision {
		return approval.Decision{Outcome: approval.Rejected}
	}
	wantState(t, h.execute(), "succeeded")
	if h.waiter.opens != 1 {
		t.Errorf("Open called %d times, want 1", h.waiter.opens)
	}
}

func TestApplyStartIsCheckpointedBeforeTheApplyTask(t *testing.T) {
	h := newHarness(t, true)
	h.tasks.onTask = func(task runcode.Task, _ int) (runcode.TaskResult, *queue.Outcome, bool) {
		if task.Phase == taskApply {
			if s := mustState(t, h); !s.ApplyStarted || s.Plan == nil || s.Decision == nil {
				t.Errorf("state when the apply task starts: %+v", s)
			}
		}
		return runcode.TaskResult{}, nil, false
	}
	wantState(t, h.execute(), "succeeded")
}

func TestTheKeyIsCheckpointedWrappedBeforeAnyTask(t *testing.T) {
	h := newHarness(t, false)
	h.tasks.onTask = func(runcode.Task, int) (runcode.TaskResult, *queue.Outcome, bool) {
		s := mustState(t, h)
		if len(s.WrappedKey) == 0 || strings.Contains(string(h.env.Resumed), h.seenKey) && h.seenKey != "" {
			t.Errorf("the wrapped key is not alone in the checkpoint: %s", h.env.Resumed)
		}
		return runcode.TaskResult{}, nil, false
	}
	wantState(t, h.execute(), "succeeded")
	first := mustState(t, h).WrappedKey
	// A second attempt unwraps the same key instead of making another.
	firstKey := h.seenKey
	wantState(t, h.execute(), "succeeded")
	if h.seenKey != firstKey || string(mustState(t, h).WrappedKey) != string(first) {
		t.Error("a later attempt made another key")
	}
}

func TestExitStatusesAreWorded(t *testing.T) {
	for name, tc := range map[string]struct {
		phase  string
		status int
		want   string
	}{
		"old":        {taskPlan, ExitTooOld, "Terragrunt is older than 1.0.0, the oldest Yumdrake supports"},
		"no unit":    {taskPlan, ExitNoUnit, ". is not a Terragrunt unit"},
		"plan":       {taskPlan, ExitPlanFailed, "terragrunt plan failed; see the log"},
		"tool":       {taskPlan, ExitMissingTool, "the image lacks terragrunt, terraform or tofu, or openssl"},
		"seal":       {taskPlan, ExitSeal, "the task could not encrypt or decrypt the plan files; see the log"},
		"stale":      {taskApply, ExitStalePlan, "the saved plan is stale: Terraform refused it, and Yumdrake never plans again in the same leg; run the job again"},
		"apply":      {taskApply, ExitApplyFailed, "terragrunt apply failed; see the log"},
		"other exit": {taskPlan, 99, "the code failed"},
	} {
		t.Run(name, func(t *testing.T) {
			h := newHarness(t, true)
			h.tasks.onTask = func(task runcode.Task, _ int) (runcode.TaskResult, *queue.Outcome, bool) {
				if task.Phase != tc.phase {
					return runcode.TaskResult{}, nil, false
				}
				return runcode.TaskResult{Tasks: 1, ExitStatus: intp(tc.status)}, &queue.Outcome{State: "failed", FailureShort: "the code failed", FailureDetail: "exit"}, true
			}
			out := h.execute()
			wantState(t, out, "failed")
			if out.FailureShort != tc.want || out.FailureDetail != "exit" {
				t.Errorf("failure = %q / %q", out.FailureShort, out.FailureDetail)
			}
			if view, _ := viewOf(t, out); view.Phase != PhaseFailed {
				t.Errorf("view = %+v", view)
			}
		})
	}
}

func TestNoUnitUnderAllPath(t *testing.T) {
	h := newHarness(t, false)
	h.tg.All, h.tg.Path = true, "live"
	h.tasks.onTask = func(runcode.Task, int) (runcode.TaskResult, *queue.Outcome, bool) {
		return runcode.TaskResult{ExitStatus: intp(ExitNoUnit)}, &queue.Outcome{State: "failed", FailureShort: "x"}, true
	}
	if out := h.execute(); out.FailureShort != "no unit under live" {
		t.Errorf("failure = %q", out.FailureShort)
	}
}

func TestTaskCancelledEndsCancelled(t *testing.T) {
	h := newHarness(t, false)
	h.tasks.onTask = func(runcode.Task, int) (runcode.TaskResult, *queue.Outcome, bool) {
		return runcode.TaskResult{}, &queue.Outcome{State: "cancelled", FailureShort: "cancelled while the code was running"}, true
	}
	out := h.execute()
	wantState(t, out, "cancelled")
	if view, _ := viewOf(t, out); view.Phase != PhaseCancelled {
		t.Errorf("view = %+v", view)
	}
}

func TestNilApprovalsFailsBeforePlanning(t *testing.T) {
	h := newHarness(t, true)
	h.noWaiter = true
	out := h.execute()
	wantState(t, out, "failed")
	if out.FailureShort != "no approval engine on this runner" || len(h.tasks.phases()) != 0 {
		t.Errorf("failure %q, phases %v", out.FailureShort, h.tasks.phases())
	}
	// terragrunt-plan needs no approval engine.
	p := newHarness(t, false)
	p.noWaiter = true
	wantState(t, p.execute(), "succeeded")
}

func TestRetention(t *testing.T) {
	for _, tc := range []struct {
		retention string
		kept      bool
	}{{"leg", false}, {"run", true}} {
		t.Run(tc.retention, func(t *testing.T) {
			h := newHarness(t, true)
			h.tg.Retention, h.tg.Outputs = tc.retention, []string{"id"}
			h.outputs = `{"id":{"value":"1","sensitive":false}}`
			wantState(t, h.execute(), "succeeded")
			_, plans := h.s3.objects[h.ws().FolderKey(h.plansPath())]
			_, outputs := h.s3.objects[h.ws().FileKey(h.outputsPath())]
			if plans != tc.kept || outputs != tc.kept {
				t.Errorf("plans kept %v, outputs kept %v, want %v", plans, outputs, tc.kept)
			}
		})
	}
}

func TestRetentionLegAlsoCleansAfterAFailure(t *testing.T) {
	h := newHarness(t, true)
	h.tg.Retention = "leg"
	h.fake.Decide = func(approval.Request) approval.Decision { return approval.Decision{Outcome: approval.Expired} }
	wantState(t, h.execute(), "failed")
	if _, there := h.s3.objects[h.ws().FolderKey(h.plansPath())]; there {
		t.Error("the plans were kept")
	}
}

func TestRetentionLegKeepsPlansWhenTheAttemptIsEnding(t *testing.T) {
	h := newHarness(t, true)
	h.tg.Retention = "leg"
	h.fake.Block = true
	ctx, cancel := context.WithCancel(context.Background())
	go func() {
		for len(h.fake.Opened()) == 0 {
			time.Sleep(time.Millisecond)
		}
		cancel()
	}()
	wantState(t, h.executeCtx(ctx), "unknown")
	if _, there := h.s3.objects[h.ws().FolderKey(h.plansPath())]; !there {
		t.Error("the next attempt needs the plans, but they were deleted")
	}
}

func TestRetentionLegKeepsPlansWhenTheApplyOutcomeIsUnknown(t *testing.T) {
	h := newHarness(t, true)
	h.tg.Retention = "leg"
	h.tasks.onTask = lostFirstApply
	wantState(t, h.execute(), "unknown")
	if _, there := h.s3.objects[h.ws().FolderKey(h.plansPath())]; !there {
		t.Fatal("an unknown apply outcome deleted the plans")
	}
	out := h.execute()
	wantState(t, out, "succeeded")
	if got := strings.Join(h.tasks.phases(), ","); got != "plan,apply,apply" {
		t.Errorf("phases = %s", got)
	}
	if _, there := h.s3.objects[h.ws().FolderKey(h.plansPath())]; there {
		t.Error("the plans were kept after the leg succeeded")
	}
}

func TestTakeoverAfterApplyStartedDoesNotReadThePlans(t *testing.T) {
	h := newHarness(t, true)
	h.tasks.onTask = lostFirstApply
	wantState(t, h.execute(), "unknown")
	delete(h.s3.objects, h.ws().FolderKey(h.plansPath()))
	wantState(t, h.execute(), "succeeded")
}

func TestNoChangesWithOutputsReadsThem(t *testing.T) {
	h := newHarness(t, true)
	h.tg.Outputs = []string{"vpc_id"}
	h.units = map[string]string{".": showJSON(0, 0, 0)}
	h.outputs = `{"vpc_id":{"value":"vpc-1","sensitive":false},"other":{"value":"x","sensitive":false}}`
	out := h.execute()
	wantState(t, out, "succeeded")
	if out.Outputs["vpc_id"] != "vpc-1" || len(out.Outputs) != 1 {
		t.Errorf("outputs = %v", out.Outputs)
	}
	if view, tasks := viewOf(t, out); view.Phase != PhaseNoChanges || tasks != 2 {
		t.Errorf("view = %+v tasks %d", view, tasks)
	}
	if len(h.fake.Opened()) != 0 || strings.Join(h.tasks.phases(), ",") != "plan,output" {
		t.Errorf("opened %d, phases %v", len(h.fake.Opened()), h.tasks.phases())
	}
	task := h.tasks.task("output")
	if task.Retries != 2 || task.Timeout != h.tg.PlanTimeout || len(task.Keep) != 1 || task.Keep[0] != h.outputsPath() ||
		len(task.Reads) != 1 || task.Reads[0] != "repo" || len(task.Own) != 0 || task.FinishOnCancel {
		t.Errorf("output task = %+v", task)
	}
	h.checkKeyHidden(out)
}

func TestAppliedNotSavedStillReadsTheOutputs(t *testing.T) {
	h := newHarness(t, true)
	h.tg.Outputs = []string{"vpc_id"}
	h.outputs = `{"vpc_id":{"value":"vpc-1","sensitive":false}}`
	h.checkpointErr = func(s legState) error {
		if s.Applied {
			return errors.New("database unavailable")
		}
		return nil
	}
	out := h.execute()
	wantState(t, out, "succeeded")
	if out.Outputs["vpc_id"] != "vpc-1" || !strings.Contains(h.lines(), "warn: ") {
		t.Errorf("outputs %v, log:\n%s", out.Outputs, h.lines())
	}
}

func TestAppliedNotSavedBecauseTheLeaseWasLostIsUnknown(t *testing.T) {
	h := newHarness(t, true)
	h.checkpointErr = func(s legState) error {
		if s.Applied {
			return queue.ErrLeaseLost
		}
		return nil
	}
	wantState(t, h.execute(), "unknown")
}

func TestApprovalWaitErrorFailsWithTheDetail(t *testing.T) {
	h := newHarness(t, true)
	h.waiter.Waiter = failingWaiter{Waiter: h.fake, err: errors.New("database unavailable")}
	out := h.execute()
	wantState(t, out, "failed")
	if out.FailureDetail != "database unavailable" || !strings.Contains(out.FailureShort, "approval") {
		t.Errorf("failure %q / %q", out.FailureShort, out.FailureDetail)
	}
	if strings.Join(h.tasks.phases(), ",") != "plan" {
		t.Errorf("phases = %v", h.tasks.phases())
	}
}

func TestApplyWithoutApproversFailsBeforePlanning(t *testing.T) {
	for name, approvers := range map[string]*spec.Approvers{"nil": nil, "empty": {}} {
		t.Run(name, func(t *testing.T) {
			h := newHarness(t, true)
			h.step.Approvers = approvers
			out := h.execute()
			wantState(t, out, "failed")
			if out.FailureShort != "terragrunt-apply needs approve:" || len(h.tasks.phases()) != 0 || len(h.fake.Opened()) != 0 {
				t.Errorf("failure %q, phases %v", out.FailureShort, h.tasks.phases())
			}
		})
	}
}
