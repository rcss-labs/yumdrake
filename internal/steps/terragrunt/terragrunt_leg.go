package terragrunt

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"

	"github.com/rcss-labs/yumdrake/internal/manifest"
	"github.com/rcss-labs/yumdrake/internal/queue"
	"github.com/rcss-labs/yumdrake/internal/runner"
	"github.com/rcss-labs/yumdrake/internal/spec"
	"github.com/rcss-labs/yumdrake/internal/steps/runcode"
	"github.com/rcss-labs/yumdrake/internal/steps/taskleg"
	"github.com/rcss-labs/yumdrake/internal/workspace"
)

// maxPlanRetries is how often a plan task Spot reclaimed is started again;
// replanning is always safe. The apply task is never retried.
const maxPlanRetries = 2

// approvalKey names the leg's one approval request.
const approvalKey = "apply"

// legRun is one attempt at one leg.
type legRun struct {
	x       *executor
	ctx     context.Context
	env     runner.Env
	claimed queue.Claimed
	tg      manifest.PlannedTerragrunt
	step    spec.Step
	st      *taskleg.State[legState]
	ws      *workspace.Workspace
	key     PlanKey
	// plansPath and outputsPath are the workspace entries of this step and try.
	plansPath, outputsPath string
}

// Execute runs the step for one service.
func (x *executor) Execute(ctx context.Context, env runner.Env, task queue.Claimed) queue.Outcome {
	l := &legRun{x: x, ctx: ctx, env: env, claimed: task, st: &taskleg.State[legState]{}}
	if out := l.setup(); out != nil {
		return *out
	}
	out := l.run()
	if out.State != "unknown" {
		l.cleanup()
	}
	return l.finish(out)
}

// setup finds what the leg works on and reads the checkpoint.
func (l *legRun) setup() *queue.Outcome {
	fail := func(log, short, detail string) *queue.Outcome {
		l.env.Log("error", log)
		out := taskleg.End("failed", short, detail)
		return &out
	}
	task := l.claimed
	if task.Step == nil {
		out := taskleg.End("failed", "the leg has no step", "")
		return &out
	}
	var m manifest.Manifest
	if json.Unmarshal(task.Run.Manifest, &m) != nil {
		return fail("The run's manifest could not be read.", "the run's manifest could not be read", "")
	}
	var plan *manifest.StepPlan
	for _, service := range m.Services {
		if service.Name != task.Leg.Service {
			continue
		}
		for i := range service.Steps {
			if service.Steps[i].Name == task.Step.Name {
				plan = &service.Steps[i]
			}
		}
	}
	if plan == nil {
		return fail("The run's plan has nothing for this step and service.", "the run's plan has no plan for this step and service", "")
	}
	if plan.Unreadable {
		return fail("The plan could not read what this step works on.", "the plan could not read what this step works on", "see the plan's failed checks")
	}
	if plan.Terragrunt == nil {
		return fail("The run's plan has no Terragrunt block for this step.", "the run's plan has no Terragrunt block for this step", "run the plan again")
	}
	l.tg = *plan.Terragrunt
	l.step = stepParameters(task.Run.JobSnapshot, task.Step.Name)
	l.ws = workspace.New(l.x.d.Store, l.x.d.Workspace.Bucket, l.x.d.Workspace.Prefix, task.Run.ID, task.Leg.Service, l.x.d.Workspace.Limits)
	base := fmt.Sprintf(".yumdrake/terragrunt/%s/t%d", task.Step.Name, max(task.Leg.Try, 1))
	l.plansPath, l.outputsPath = base+"/plans", base+"/outputs.json.enc"
	var resumeErr error
	l.st.Update(func(s *legState) { _, resumeErr = l.env.Resume(s) })
	if resumeErr != nil {
		return fail("The leg's checkpoint could not be read.", "the leg's checkpoint could not be read", "")
	}
	return nil
}

func stepParameters(snapshot []byte, name string) spec.Step {
	var job spec.Job
	if json.Unmarshal(snapshot, &job) != nil {
		return spec.Step{}
	}
	for _, s := range job.AllSteps() {
		if s.Name == name {
			return s
		}
	}
	return spec.Step{}
}

// save changes the state and checkpoints it.
func (l *legRun) save(change func(*legState)) *queue.Outcome {
	state := l.st.Update(change)
	if err := l.env.Checkpoint(l.ctx, state); err != nil {
		out := taskleg.SaveFailed(l.ctx, err)
		return &out
	}
	return nil
}

// setPhase changes the View in memory only (finish puts it in the result).
func (l *legRun) setPhase(phase string) {
	l.st.Update(func(s *legState) {
		if s.View == nil {
			s.View = &View{Commit: l.tg.Commit}
		}
		s.View.Phase = phase
	})
}

// publish changes the phase and checkpoints it, so the run page shows it.
func (l *legRun) publish(phase string, more func(*legState)) *queue.Outcome {
	return l.save(func(s *legState) {
		if s.View == nil {
			s.View = &View{Commit: l.tg.Commit}
		}
		s.View.Phase = phase
		if more != nil {
			more(s)
		}
	})
}

func (l *legRun) fail(phase, short, detail string) queue.Outcome {
	l.setPhase(phase)
	return taskleg.End("failed", short, detail)
}

// run is the leg.
func (l *legRun) run() queue.Outcome {
	d := l.x.d
	if l.x.apply && d.Approvals == nil {
		l.env.Log("error", "There is no approval engine on this runner.")
		return l.fail(PhaseFailed, "no approval engine on this runner", "terragrunt-apply cannot ask for an approval, so it does not plan")
	}
	if l.x.apply && l.step.Approvers.Empty() {
		l.env.Log("error", "The step has no approvers.")
		return l.fail(PhaseFailed, "terragrunt-apply needs approve:", "nothing was planned; name who may approve the apply")
	}
	if out := l.loadKey(); out != nil {
		return *out
	}
	if started := l.st.Get(); l.x.apply && started.ApplyStarted && started.Plan != nil {
		// The apply may still be running: the plans were checked and approved
		// by an earlier attempt, and the checkpoint holds the summary, so do
		// not read them again.
		l.env.Log("info", "Taking over the apply an earlier attempt started.")
		return l.applyPhase()
	}
	plans, out := l.planPhase()
	if out != nil {
		return *out
	}
	units := make([]Unit, 0, len(plans))
	for _, p := range plans {
		unit, err := ParsePlan(p.Unit, p.ShowJSON)
		if err != nil {
			l.env.Log("error", err.Error()+".")
			return l.fail(PhaseFailed, err.Error(), "")
		}
		units = append(units, unit)
	}
	summary := Summarize(units)
	l.env.Log("info", fmt.Sprintf("The plan: %d to add, %d to change, %d to destroy.", summary.Add, summary.Change, summary.Destroy))
	if !l.x.apply {
		return l.finishPlan(summary)
	}
	return l.applyLeg(plans, summary)
}

// loadKey makes the leg's plan key on the first attempt, or unwraps it.
func (l *legRun) loadKey() *queue.Outcome {
	state := l.st.Get()
	if len(state.WrappedKey) > 0 {
		key, err := UnwrapKey(l.ctx, l.x.d.Cipher, state.WrappedKey)
		if err != nil {
			l.env.Log("error", "The plan key could not be unwrapped.")
			out := l.fail(PhaseFailed, "the plan key could not be unwrapped", "")
			return &out
		}
		l.key = key
		return nil
	}
	key, err := NewPlanKey()
	if err == nil {
		var wrapped []byte
		if wrapped, err = WrapKey(l.ctx, l.x.d.Cipher, key); err == nil {
			l.key = key
			return l.save(func(s *legState) { s.WrappedKey = wrapped })
		}
	}
	l.env.Log("error", "The plan key could not be made.")
	out := l.fail(PhaseFailed, "the plan key could not be made", "")
	return &out
}

func (l *legRun) scriptInput(withOutputs bool) ScriptInput {
	in := ScriptInput{From: l.tg.From, Path: l.tg.Path, All: l.tg.All, Parallelism: l.tg.Parallelism, Plans: l.plansPath}
	if withOutputs {
		in.Outputs = l.outputsPath
	}
	return in
}

func (l *legRun) task(phase, code string) runcode.Task {
	return runcode.Task{
		Phase: phase, Image: l.tg.Image, CPU: l.tg.CPU, Memory: l.tg.Memory, RunIn: l.tg.RunIn,
		Code: code, Reads: []string{l.tg.From},
		Vars: []runcode.Var{{Name: KeyVar, Value: l.key.Hex()}}, Masks: []string{l.key.Hex()},
	}
}

// planPhase runs the plan task unless an earlier attempt confirmed its plans,
// then reads them.
func (l *legRun) planPhase() ([]UnitPlan, *queue.Outcome) {
	if l.st.Get().Plan == nil {
		if out := l.publish(PhasePlanning, nil); out != nil {
			return nil, out
		}
		code, err := PlanScript(l.scriptInput(false))
		if err != nil {
			l.env.Log("error", "The plan script could not be made: "+err.Error()+".")
			out := l.fail(PhaseFailed, "the plan script could not be made: "+err.Error(), "")
			return nil, &out
		}
		t := l.task(taskPlan, code)
		t.Keep, t.Retries, t.Timeout = []string{l.plansPath}, maxPlanRetries, l.tg.PlanTimeout
		res, out := l.x.d.Tasks.RunTask(l.ctx, l.phaseEnv(taskPlan), l.claimed, t)
		l.st.Update(func(s *legState) { s.PlanTasks = res.Tasks })
		if out != nil {
			return nil, l.taskFailed(*out, res)
		}
		kept := keptAt(res.Kept, l.plansPath)
		if kept == nil {
			l.env.Log("error", "The plan task left no plans.")
			o := l.fail(PhaseFailed, "the plan task left no plans", "")
			return nil, &o
		}
		if out := l.save(func(s *legState) { s.Plan = kept }); out != nil {
			return nil, out
		}
	}
	plan := l.st.Get().Plan
	plans, err := ReadPlans(l.ctx, l.ws, *plan, l.key)
	if err != nil {
		if l.ctx.Err() != nil {
			out := taskleg.End("unknown", "the leg ended while reading the plans", "the next attempt takes over")
			return nil, &out
		}
		l.env.Log("error", "The saved plans could not be read: "+err.Error())
		out := l.fail(PhaseFailed, "the saved plans could not be read", err.Error())
		return nil, &out
	}
	return plans, nil
}

func keptAt(kept []runcode.KeptOutput, path string) *runcode.KeptOutput {
	for i := range kept {
		if kept[i].Path == path {
			return &kept[i]
		}
	}
	return nil
}

// taskFailed words the failure of a task whose code exited with one of the
// scripts' statuses, and keeps run-code's outcome otherwise.
func (l *legRun) taskFailed(out queue.Outcome, res runcode.TaskResult) *queue.Outcome {
	switch out.State {
	case "cancelled":
		l.setPhase(PhaseCancelled)
	case "failed":
		l.setPhase(PhaseFailed)
		if res.ExitStatus != nil {
			if text := l.exitText(*res.ExitStatus); text != "" {
				out.FailureShort = text
			}
		}
	}
	return &out
}

func (l *legRun) exitText(status int) string {
	switch status {
	case ExitTooOld:
		return "Terragrunt is older than " + MinVersion + ", the oldest Yumdrake supports"
	case ExitNoUnit:
		if l.tg.All {
			return "no unit under " + l.tg.Path
		}
		return l.tg.Path + " is not a Terragrunt unit"
	case ExitPlanFailed:
		return "terragrunt plan failed; see the log"
	case ExitMissingTool:
		return "the image lacks terragrunt, terraform or tofu, or openssl"
	case ExitSeal:
		return "the task could not encrypt or decrypt the plan files; see the log"
	case ExitStalePlan:
		return "the saved plan is stale: Terraform refused it, and Yumdrake never plans again in the same leg; run the job again"
	case ExitApplyFailed:
		return "terragrunt apply failed; see the log"
	case ExitOutput:
		return "terragrunt output failed; see the log"
	}
	return ""
}

// changedResources counts the resources a plan changes (a replace is one).
func changedResources(s Summary) int {
	n := 0
	for _, u := range s.Units {
		if u.Truncated {
			n += u.Add + u.Change + u.Destroy
		} else {
			n += len(u.Changes)
		}
	}
	return n
}

// finishPlan ends a terragrunt-plan leg.
func (l *legRun) finishPlan(summary Summary) queue.Outcome {
	l.st.Update(func(s *legState) { s.View = &View{Summary: &summary, Commit: l.tg.Commit} })
	if l.tg.Expect == "no-changes" && !summary.NoChanges() {
		n := changedResources(summary)
		return l.fail(PhaseFailed, fmt.Sprintf("the plan changes %d resources; expect: no-changes", n), "")
	}
	if summary.NoChanges() {
		l.setPhase(PhaseNoChanges)
	} else {
		l.setPhase(PhasePlanned)
	}
	return queue.Outcome{State: "succeeded"}
}

func counts(add, change, destroy int) string {
	return fmt.Sprintf("%d to add, %d to change, %d to destroy", add, change, destroy)
}

// applyLeg is what terragrunt-apply does after its plan.
func (l *legRun) applyLeg(plans []UnitPlan, summary Summary) queue.Outcome {
	state := l.st.Get()
	l.st.Update(func(s *legState) {
		s.View = &View{Phase: PhasePlanning, Summary: &summary, Commit: l.tg.Commit}
		if state.View != nil {
			s.View.ApprovedBy = state.View.ApprovedBy
		}
	})
	if len(l.tg.Outputs) > 0 && len(plans) == 1 {
		sensitive, err := SensitiveOutputs(plans[0].ShowJSON, l.tg.Outputs)
		if err != nil {
			return l.fail(PhaseFailed, err.Error(), "")
		}
		if len(sensitive) > 0 {
			return l.fail(PhaseFailed, "the plan marks "+strings.Join(sensitive, ", ")+" sensitive; Yumdrake never gives a sensitive output", "remove it from outputs")
		}
	}
	if !state.ApplyStarted && state.Decision == nil {
		switch {
		case summary.NoChanges():
			l.setPhase(PhaseNoChanges)
			return l.noChangesOutputs()
		case summary.Destroys() && !l.tg.AllowDestroy:
			return l.fail(PhaseDestroyRefused, fmt.Sprintf("the plan destroys %d resources and allow_destroy is not set", summary.Destroy), "nothing was applied and no approval was asked")
		}
		if out := l.approve(summary); out != nil {
			return *out
		}
	}
	return l.applyPhase()
}

// noChangesOutputs gives the outputs of a plan that changes nothing: nothing is
// applied, so the output task reads them from the state, which a later step
// that uses them needs as much as after an apply.
func (l *legRun) noChangesOutputs() queue.Outcome {
	result := queue.Outcome{State: "succeeded"}
	if len(l.tg.Outputs) == 0 {
		return result
	}
	if l.st.Get().Outputs == nil {
		in := l.scriptInput(true)
		code, err := OutputScript(in)
		if err != nil {
			return l.fail(PhaseFailed, "the output script could not be made: "+err.Error(), "")
		}
		l.env.Log("info", "The plan changes nothing; reading the outputs.")
		t := l.task(taskOutput, code)
		t.Keep, t.Retries, t.Timeout = []string{l.outputsPath}, maxPlanRetries, l.tg.PlanTimeout
		res, out := l.x.d.Tasks.RunTask(l.ctx, l.phaseEnv(taskOutput), l.claimed, t)
		l.st.Update(func(s *legState) { s.OutputTasks = res.Tasks })
		if out != nil {
			return *l.taskFailed(*out, res)
		}
		kept := keptAt(res.Kept, l.outputsPath)
		if kept == nil {
			return l.fail(PhaseFailed, "the output task left no outputs", "")
		}
		if o := l.save(func(s *legState) { s.Outputs = kept }); o != nil {
			return *o
		}
	}
	return l.readOutputs(result)
}

// approve asks for the approval and waits for it; nil means approved.
func (l *legRun) approve(summary Summary) *queue.Outcome {
	d := l.x.d
	var from Approvers
	if l.step.Approvers != nil {
		from = *l.step.Approvers
	}
	title := "Apply " + counts(summary.Add, summary.Change, summary.Destroy) + " in " + l.tg.Path
	if len(l.tg.Commit) > 0 {
		title += " (" + l.tg.Commit[:min(7, len(l.tg.Commit))] + ")"
	}
	lines := make([]string, 0, len(summary.Units))
	for _, u := range summary.Units {
		lines = append(lines, u.Unit+": "+counts(u.Add, u.Change, u.Destroy))
	}
	verdict := taskleg.Approve(l.ctx, l.env, taskleg.ApprovalDeps{Waiter: d.Approvals, Clock: d.Clock, PollEvery: d.PollEvery},
		Leg{RunID: l.claimed.Run.ID, LegID: l.claimed.Leg.ID},
		Request{Key: approvalKey, From: from, Expires: l.tg.ApprovalTimeout, Title: title, Summary: strings.Join(lines, "\n")},
		func(pending Pending) *queue.Outcome {
			return l.publish(PhaseAwaitingApproval, func(s *legState) { s.Pending = &pendingRef{ID: pending.ID, Key: pending.Key} })
		}, "the apply")
	if !verdict.Approved {
		if verdict.Phase != "" {
			l.setPhase(verdict.Phase)
		}
		return &verdict.Outcome
	}
	return l.save(func(s *legState) {
		s.Decision = &decisionRef{ApprovedBy: verdict.ApprovedBy}
		s.View.ApprovedBy = verdict.ApprovedBy
	})
}

// applyPhase runs the apply task and reads the outputs.
func (l *legRun) applyPhase() queue.Outcome {
	state := l.st.Get()
	if !state.Applied {
		code, err := ApplyScript(l.scriptInput(len(l.tg.Outputs) > 0))
		if err != nil {
			return l.fail(PhaseFailed, "the apply script could not be made: "+err.Error(), "")
		}
		// Recorded before the task starts: a takeover adopts it and never asks again.
		if out := l.publish(PhaseApplying, func(s *legState) { s.ApplyStarted = true }); out != nil {
			return *out
		}
		l.env.Log("info", "Applying the saved plan.")
		t := l.task(taskApply, code)
		t.Own, t.Retries, t.FinishOnCancel, t.Timeout = []runcode.KeptOutput{*state.Plan}, 0, true, l.tg.ApplyTimeout
		if len(l.tg.Outputs) > 0 {
			t.Keep = []string{l.outputsPath}
		}
		res, out := l.x.d.Tasks.RunTask(l.ctx, l.phaseEnv(taskApply), l.claimed, t)
		l.st.Update(func(s *legState) { s.ApplyTasks = res.Tasks })
		if out != nil {
			return *l.taskFailed(*out, res)
		}
		outputsKept := keptAt(res.Kept, l.outputsPath)
		if o := l.save(func(s *legState) { s.Applied, s.Outputs = true, outputsKept }); o != nil {
			if o.State == "unknown" {
				return *o
			}
			// The state is held in memory; a takeover that finds no Applied adopts the finished task.
			l.env.Log("warn", "The leg could not save that the plan was applied; carrying on.")
		}
	}
	l.setPhase(PhaseApplied)
	result := queue.Outcome{State: "succeeded"}
	if len(l.tg.Outputs) == 0 {
		return result
	}
	if l.st.Get().Outputs == nil {
		return l.fail(PhaseFailed, "the apply task left no outputs", "the plan was applied")
	}
	return l.readOutputs(result)
}

// readOutputs reads the kept outputs file into the outcome.
func (l *legRun) readOutputs(result queue.Outcome) queue.Outcome {
	kept := l.st.Get().Outputs
	raw, err := ReadOutputs(l.ctx, l.ws, *kept, l.key)
	if err != nil {
		if l.ctx.Err() != nil {
			return taskleg.End("unknown", "the leg ended while reading the outputs", "the next attempt takes over")
		}
		return l.fail(PhaseFailed, "the outputs could not be read; the plan was applied", err.Error())
	}
	values, err := ParseOutputs(raw, l.tg.Outputs)
	if err != nil {
		return l.fail(PhaseFailed, "the outputs could not be used; the plan was applied", err.Error())
	}
	result.Outputs = values
	return result
}

// cleanup removes the plan files at the end of a leg whose plans are kept
// only for it. Execute calls it only when the outcome is final; an unknown
// outcome, or a leg whose context ended, is not over: the next attempt needs them.
func (l *legRun) cleanup() {
	if l.tg.Retention != "leg" || l.ctx.Err() != nil {
		return
	}
	for _, entry := range []struct {
		path string
		kind workspace.Kind
	}{{l.plansPath, workspace.Folder}, {l.outputsPath, workspace.File}} {
		if err := l.ws.RemoveKind(l.ctx, entry.path, entry.kind); err != nil {
			l.env.Log("warn", "The saved plan files could not be deleted from the workspace; they go with the run's workspace.")
		}
	}
}

// finish adds the View and the task count to the outcome as its result.
func (l *legRun) finish(out queue.Outcome) queue.Outcome {
	state := l.st.Get()
	view := state.View
	if view == nil {
		view = &View{Phase: PhaseFailed, Commit: l.tg.Commit}
	}
	switch out.State {
	case "failed":
		if inFlight(view.Phase) {
			view.Phase = PhaseFailed
		}
	case "cancelled":
		view.Phase = PhaseCancelled
	}
	result, err := json.Marshal(map[string]any{"terragrunt": view, "tasks": state.PlanTasks + state.ApplyTasks + state.OutputTasks})
	if err == nil {
		out.Result = result
	}
	return out
}

func inFlight(phase string) bool {
	switch phase {
	case "", PhasePlanning, PhaseAwaitingApproval, PhaseApplying:
		return true
	}
	return false
}
