package k8s

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"strconv"
	"time"

	"github.com/rcss-labs/yumdrake/internal/approval"
	"github.com/rcss-labs/yumdrake/internal/manifest"
	"github.com/rcss-labs/yumdrake/internal/queue"
	"github.com/rcss-labs/yumdrake/internal/runner"
	"github.com/rcss-labs/yumdrake/internal/spec"
	"github.com/rcss-labs/yumdrake/internal/steps/runcode"
	"github.com/rcss-labs/yumdrake/internal/steps/taskleg"
	"github.com/rcss-labs/yumdrake/internal/workspace"
)

const (
	// maxInspectRetries is how often an inspect task Spot reclaimed is started
	// again; inspecting is always safe. The act task is never retried (but
	// k8s-wait's, which changes nothing).
	maxInspectRetries = 2
	maxWaitRetries    = 2
	// cleanupTimeout bounds the cleanup task; it retries once.
	cleanupTimeout = 5 * time.Minute
	// approvalKey names the leg's one approval request.
	approvalKey = "change"

	// maxReportBytes and maxObjectsBytes bound the files the leg reads.
	maxReportBytes  = 64 << 10
	maxObjectsBytes = 8 << 20
)

type executor struct {
	d   Deps
	use string
	tk  toolkit
}

func newExecutor(d Deps, use string) *executor {
	if d.Clock == nil {
		d.Clock = taskleg.RealClock()
	}
	if d.PollEvery <= 0 {
		d.PollEvery = 5 * time.Second
	}
	return &executor{d: d, use: use, tk: realToolkit()}
}

// legRun is one attempt at one leg.
type legRun struct {
	x       *executor
	ctx     context.Context
	env     runner.Env
	claimed queue.Claimed
	pl      manifest.PlannedK8s
	step    spec.Step
	st      *taskleg.State[legState]
	ws      *workspace.Workspace
	// jobName is the Job a k8s-job or trigger creates.
	jobName string
	// inspectPath, actPath and cleanupPath are the workspace entries of this step and try.
	inspectPath, actPath, cleanupPath string
}

// Execute runs the step for one service.
func (x *executor) Execute(ctx context.Context, env runner.Env, task queue.Claimed) queue.Outcome {
	l := &legRun{x: x, ctx: ctx, env: env, claimed: task, st: &taskleg.State[legState]{}}
	if out := l.setup(); out != nil {
		return *out
	}
	return l.finish(l.run())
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
	if plan.K8s == nil {
		return fail("The run's plan has no Kubernetes block for this step.", "the run's plan has no Kubernetes block for this step", "run the plan again")
	}
	l.pl = *plan.K8s
	l.step = stepParameters(task.Run.JobSnapshot, task.Step.Name)
	l.ws = workspace.New(l.x.d.Store, l.x.d.Workspace.Bucket, l.x.d.Workspace.Prefix, task.Run.ID, task.Leg.Service, l.x.d.Workspace.Limits)
	try := max(task.Leg.Try, 1)
	base := fmt.Sprintf(".yumdrake/k8s/%s/t%d", task.Step.Name, try)
	l.inspectPath, l.actPath, l.cleanupPath = base+"/inspect", base+"/act", base+"/cleanup"
	l.jobName = JobName(jobBase(l.pl, task.Step.Name), task.Run.ID, task.Leg.ID, try)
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

// phaseEnv is the Env a task phase gets: RunTask's own progress is kept
// inside the leg's checkpoint under the phase's name.
func (l *legRun) phaseEnv(env runner.Env, phase string) taskleg.PhaseEnv[legState] {
	return taskleg.PhaseEnv[legState]{Env: env, State: l.st, Slot: func(s *legState) *json.RawMessage {
		switch phase {
		case taskAct:
			return &s.ActPhase
		case taskCleanup:
			return &s.CleanupPhase
		}
		return &s.InspectPhase
	}}
}

// uncancelled is the leg's Env for the cleanup task: a cancel was already
// requested (that is why the Job is cleaned up), and run-code would refuse to
// start a task for it.
type uncancelled struct{ runner.Env }

func (uncancelled) CancelRequested(context.Context) bool { return false }

// save changes the state and checkpoints it.
func (l *legRun) save(change func(*legState)) *queue.Outcome {
	state := l.st.Update(change)
	if err := l.env.Checkpoint(l.ctx, state); err != nil {
		out := taskleg.SaveFailed(l.ctx, err)
		return &out
	}
	return nil
}

func (l *legRun) newView() *View {
	return &View{
		Use: l.pl.Use, Cluster: l.pl.Cluster, Namespace: l.pl.Namespace,
		Target: targetOf(l.pl), Commit: l.pl.Commit,
	}
}

// edit changes the View in memory only (finish puts it in the result).
func (l *legRun) edit(change func(*View)) {
	l.st.Update(func(s *legState) {
		if s.View == nil {
			s.View = l.newView()
		}
		change(s.View)
	})
}

func (l *legRun) setPhase(phase string) { l.edit(func(v *View) { v.Phase = phase }) }

// publish changes the phase and checkpoints it, so the run page shows it.
func (l *legRun) publish(phase string, more func(*legState)) *queue.Outcome {
	return l.save(func(s *legState) {
		if s.View == nil {
			s.View = l.newView()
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

// unknown is the outcome of a leg whose context ended: the next attempt takes over.
func unknown(what string) queue.Outcome {
	return taskleg.End("unknown", "the leg ended while "+what, "the next attempt takes over")
}

// asks says whether the step carries an approval; k8s-wait never asks.
func (l *legRun) asks() bool {
	return l.pl.Use != spec.ActionK8sWait && l.step.Approvers != nil && !l.step.Approvers.Empty()
}

// run is the leg.
func (l *legRun) run() queue.Outcome {
	d := l.x.d
	if state := l.st.Get(); state.ActStarted {
		// The act task may still be running: its inspection was checked and
		// approved by an earlier attempt, and the checkpoint holds it.
		l.env.Log("info", "Taking over the change an earlier attempt started.")
		l.edit(func(v *View) {})
		return l.actPhase()
	}
	if l.asks() && d.Approvals == nil {
		l.env.Log("error", "There is no approval engine on this runner.")
		return l.fail(PhaseFailed, "no approval engine on this runner", "this step asks for an approval, so it does not start any task")
	}
	l.edit(func(v *View) {})
	if HasInspect(l.pl.Use) {
		if out := l.inspectPhase(); out != nil {
			return *out
		}
		if out := l.afterInspect(); out != nil {
			return *out
		}
	}
	if l.asks() && l.st.Get().Decision == nil {
		if out := l.approve(); out != nil {
			return *out
		}
	}
	return l.actPhase()
}

// afterInspect shows the inspection and ends the leg when there is nothing to
// change (or the step expects nothing); nil means carry on.
func (l *legRun) afterInspect() *queue.Outcome {
	inspection := l.st.Get().Inspection
	changes, ok := reportInt(inspection.Report, KeyChanges)
	if !ok {
		l.env.Log("error", "The inspect report has no count of changes.")
		out := l.fail(PhaseFailed, "the inspect report lacks the number of changes", "")
		return &out
	}
	add, change, remove, _, _ := counts(inspection)
	l.edit(func(v *View) {
		v.Objects, v.Truncated = inspection.Objects, inspection.Truncated
		if l.pl.Use == spec.ActionK8sApply {
			v.Add, v.Change, v.Remove = add, change, remove
		}
	})
	l.env.Log("info", fmt.Sprintf("The inspection: %d objects to change.", changes))
	if changes == 0 {
		l.setPhase(PhaseNoChanges)
		return &queue.Outcome{State: "succeeded", Outputs: l.noChangeOutputs(inspection)}
	}
	if l.pl.Use == spec.ActionK8sApply && l.pl.Expect == "no-changes" {
		out := l.fail(PhaseFailed, fmt.Sprintf("the diff changes %d objects; expect: no-changes", changes), "nothing was changed")
		return &out
	}
	return nil
}

func (l *legRun) noChangeOutputs(inspection *Inspection) map[string]string {
	switch l.pl.Use {
	case spec.ActionK8sApply:
		return map[string]string{"add": "0", "change": "0", "remove": "0", "changed": "false"}
	case spec.ActionK8sShutdown, spec.ActionK8sResume:
		return map[string]string{"workloads": "0", "cronjobs": "0"}
	case spec.ActionK8sScale:
		return pickOutputs(l.pl.Use, l.pl.Do, inspection.Report)
	}
	return nil
}

func (l *legRun) task(phase, code string) runcode.Task {
	t := runcode.Task{
		Phase: phase, Image: l.pl.Image, CPU: l.pl.CPU, Memory: l.pl.Memory, RunIn: l.pl.RunIn, Code: code,
	}
	if l.pl.From != "" {
		t.Reads = []string{l.pl.From}
	}
	return t
}

func (l *legRun) scriptInput(out string) ScriptInput {
	return ScriptInput{
		Plan: l.pl, Out: out, JobName: l.jobName, RunID: l.claimed.Run.ID, StepName: l.claimed.Step.Name,
		Inspected: l.st.Get().Inspection,
	}
}

func keptAt(kept []runcode.KeptOutput, path string) *runcode.KeptOutput {
	for i := range kept {
		if kept[i].Path == path {
			return &kept[i]
		}
	}
	return nil
}

// inspectPhase runs the inspect task unless an earlier attempt confirmed its
// folder, then reads the inspection from it.
func (l *legRun) inspectPhase() *queue.Outcome {
	if l.st.Get().Inspection != nil {
		return nil
	}
	if l.st.Get().Inspect == nil {
		if out := l.publish(PhaseInspecting, nil); out != nil {
			return out
		}
		code, err := l.x.tk.InspectScript(l.scriptInput(l.inspectPath))
		if err != nil {
			l.env.Log("error", "The inspect script could not be made: "+err.Error()+".")
			out := l.fail(PhaseFailed, "the inspect script could not be made: "+err.Error(), "")
			return &out
		}
		t := l.task(taskInspect, code)
		t.Keep, t.Retries, t.Timeout = []string{l.inspectPath}, maxInspectRetries, l.pl.InspectTimeout
		res, out := l.x.d.Tasks.RunTask(l.ctx, l.phaseEnv(l.env, taskInspect), l.claimed, t)
		l.st.Update(func(s *legState) { s.InspectTasks += res.Tasks })
		if out != nil {
			return l.taskFailed(*out, res)
		}
		kept := keptAt(res.Kept, l.inspectPath)
		if kept == nil {
			l.env.Log("error", "The inspect task left nothing.")
			o := l.fail(PhaseFailed, "the inspect task left no result", "")
			return &o
		}
		if out := l.save(func(s *legState) { s.Inspect = kept }); out != nil {
			return out
		}
	}
	inspection, err := l.readFolder(*l.st.Get().Inspect)
	if err != nil {
		if l.ctx.Err() != nil {
			out := unknown("reading the inspection")
			return &out
		}
		l.env.Log("error", "The inspect task's result could not be read: "+err.Error())
		out := l.fail(PhaseFailed, "the inspect task's result could not be read", err.Error())
		return &out
	}
	return l.save(func(s *legState) { s.Inspection = &inspection })
}

// readFolder reads the report and the objects of a task's folder through the
// workspace pinned to what the task confirmed.
func (l *legRun) readFolder(kept runcode.KeptOutput) (Inspection, error) {
	if kept.Kind != string(workspace.Folder) {
		return Inspection{}, fmt.Errorf("%s is not a folder", kept.Path)
	}
	var report, objects []byte
	err := l.ws.ReadFolderAt(l.ctx, kept.Path, workspace.At{ETag: kept.ETag, VersionID: kept.VersionID},
		func(name string, _ int64, r io.Reader) error {
			var err error
			switch name {
			case ReportFile:
				report, err = readBounded(r, maxReportBytes)
			case ObjectsFile:
				objects, err = readBounded(r, maxObjectsBytes)
			}
			return err
		})
	if err != nil {
		return Inspection{}, err
	}
	if report == nil {
		return Inspection{}, errors.New("the folder lacks " + ReportFile)
	}
	var in Inspection
	if in.Report, err = l.x.tk.ParseReport(report); err != nil {
		return Inspection{}, err
	}
	if objects != nil {
		if in.Objects, in.Truncated, err = l.x.tk.ParseObjects(objects); err != nil {
			return Inspection{}, err
		}
	}
	return in, nil
}

func readBounded(r io.Reader, limit int64) ([]byte, error) {
	data, err := io.ReadAll(io.LimitReader(r, limit+1))
	if err != nil {
		return nil, err
	}
	if int64(len(data)) > limit {
		return nil, errors.New("a file of the task's folder is too large")
	}
	if data == nil {
		data = []byte{}
	}
	return data, nil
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
			if *res.ExitStatus == ExitJobFailed && CreatesJob(l.pl) {
				l.edit(func(v *View) { v.Status = "Failed" })
			}
		}
	}
	return &out
}

func (l *legRun) exitText(status int) string {
	timeout := l.pl.Timeout.String()
	switch status {
	case ExitMissingTool:
		return "the image lacks kubectl, aws, sha256sum or a shell tool"
	case ExitVersion:
		return "the image's kubectl is not version " + l.pl.KubectlVersion + ", the one Admin, Helm pins"
	case ExitCluster:
		return "the run location's task role could not reach cluster " + l.pl.Cluster + ": check its EKS access entry"
	case ExitNotFound:
		return "the namespace, workload, CronJob or HPA does not exist"
	case ExitRefused:
		return "the manifest was refused; see the log"
	case ExitStale:
		return "the cluster changed since the inspection; nothing was changed; run the job again"
	case ExitKubectl:
		return "a kubectl command failed; see the log"
	case ExitTimeout:
		switch l.pl.Use {
		case spec.ActionK8sJob, spec.ActionK8sCronJob:
			return "the Job did not finish within " + timeout
		case spec.ActionK8sRestart:
			return "the rollout did not finish within " + timeout
		case spec.ActionK8sWait:
			return "the workloads were not ready within " + timeout
		case spec.ActionK8sApply:
			return "the rollout did not finish within " + timeout + "; the change was made"
		}
		return "the workloads were not ready within " + timeout + "; the change was made"
	case ExitJobFailed:
		return "the Job failed; its last log lines are in the log"
	case ExitRender:
		return "the manifests could not be read or kustomize failed; see the log"
	case ExitPartial:
		return "the change stopped part way; see the log"
	}
	return ""
}

// approve asks for the approval and waits for it; nil means approved.
func (l *legRun) approve() *queue.Outcome {
	d := l.x.d
	inspection := l.st.Get().Inspection
	req := approval.Request{
		Key: approvalKey, From: *l.step.Approvers, Expires: l.pl.ApprovalTimeout,
		Title: approvalTitle(l.pl, inspection), Summary: approvalSummary(l.pl, inspection),
	}
	verdict := taskleg.Approve(l.ctx, l.env, taskleg.ApprovalDeps{Waiter: d.Approvals, Clock: d.Clock, PollEvery: d.PollEvery},
		approval.Leg{RunID: l.claimed.Run.ID, LegID: l.claimed.Leg.ID}, req,
		func(pending approval.Pending) *queue.Outcome {
			return l.publish(PhaseAwaitingApproval, func(s *legState) { s.Pending = &pendingRef{ID: pending.ID, Key: pending.Key} })
		}, "the change")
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

// finishesOnCancel says whether a cancel waits for the started act task:
// the steps that change replicas, suspension or manifests finish what they
// started; the ones that create a Job or restart are stopped.
func finishesOnCancel(p manifest.PlannedK8s) bool {
	switch p.Use {
	case spec.ActionK8sScale, spec.ActionK8sShutdown, spec.ActionK8sResume, spec.ActionK8sApply:
		return true
	case spec.ActionK8sCronJob:
		return p.Do != spec.K8sCronJobTrigger
	}
	return false
}

// actPhase runs the act task and reads its result.
func (l *legRun) actPhase() queue.Outcome {
	if !l.st.Get().Done {
		code, err := l.x.tk.ActScript(l.scriptInput(l.actPath))
		if err != nil {
			return l.fail(PhaseFailed, "the change script could not be made: "+err.Error(), "")
		}
		phase := PhaseChanging
		if l.pl.Use == spec.ActionK8sWait {
			phase = PhaseWaiting
		}
		// Recorded before the task starts: a takeover adopts it and never asks again.
		if out := l.publish(phase, func(s *legState) {
			s.ActStarted = true
			if CreatesJob(l.pl) {
				s.View.Job = l.jobName
			}
		}); out != nil {
			return *out
		}
		l.env.Log("info", "Changing the cluster.")
		t := l.task(taskAct, code)
		t.Keep, t.Retries, t.FinishOnCancel, t.Timeout = []string{l.actPath}, 0, finishesOnCancel(l.pl), l.pl.Timeout+actGrace
		if l.pl.Use == spec.ActionK8sWait {
			t.Retries = maxWaitRetries
		}
		res, out := l.x.d.Tasks.RunTask(l.ctx, l.phaseEnv(l.env, taskAct), l.claimed, t)
		l.st.Update(func(s *legState) { s.ActTasks += res.Tasks })
		if out != nil {
			return l.actFailed(*l.taskFailed(*out, res), res)
		}
		kept := keptAt(res.Kept, l.actPath)
		if kept == nil {
			return l.fail(PhaseFailed, "the change task left no result", "the change may have been made")
		}
		act, err := l.readFolder(*kept)
		if err != nil {
			if l.ctx.Err() != nil {
				return unknown("reading the result")
			}
			return l.fail(PhaseFailed, "the change's result could not be read; the change may have been made", err.Error())
		}
		if o := l.save(func(s *legState) { s.Done, s.Act = true, &act }); o != nil {
			if o.State == "unknown" {
				return *o
			}
			// The state is held in memory; a takeover that finds no Done adopts the finished task.
			l.env.Log("warn", "The leg could not save that the change was made; carrying on.")
		}
	}
	act := l.st.Get().Act
	l.edit(func(v *View) {
		v.Phase = PhaseDone
		if len(act.Objects) > 0 {
			v.Objects, v.Truncated = act.Objects, act.Truncated
		}
		if CreatesJob(l.pl) {
			if job := act.Report["job"]; job != "" {
				v.Job = job
			}
			v.Status = act.Report["status"]
			if code, err := strconv.Atoi(act.Report["exit_code"]); err == nil {
				v.ExitCode = &code
			}
		}
	})
	return queue.Outcome{State: "succeeded", Outputs: pickOutputs(l.pl.Use, l.pl.Do, act.Report)}
}

// actFailed deletes the Job a cancelled or timed-out act task created.
func (l *legRun) actFailed(out queue.Outcome, res runcode.TaskResult) queue.Outcome {
	timedOut := out.State == "failed" && res.ExitStatus != nil && *res.ExitStatus == ExitTimeout
	if !HasCleanup(l.pl) || (out.State != "cancelled" && (!timedOut || !CreatesJob(l.pl))) {
		return out
	}
	final := l.st.Get().View.Phase
	detail, unfinished := l.cleanup()
	if unfinished != nil {
		return *unfinished
	}
	l.setPhase(final)
	if out.FailureDetail != "" {
		detail = out.FailureDetail + "; " + detail
	}
	out.FailureDetail = detail
	return out
}

// cleanup runs the cleanup task and says whether the Job was deleted; the
// outcome is non-nil when the leg's context ended and the next attempt takes over.
func (l *legRun) cleanup() (string, *queue.Outcome) {
	if o := l.publish(PhaseCleaningUp, nil); o != nil && o.State == "unknown" {
		return "", o
	}
	notDeleted := "the Job " + l.jobName + " may still exist; Kubernetes deletes it an hour after it ends"
	code, err := l.x.tk.CleanupScript(l.scriptInput(l.cleanupPath))
	if err != nil {
		l.env.Log("error", "The cleanup script could not be made: "+err.Error()+".")
		return notDeleted, nil
	}
	l.env.Log("info", "Deleting the Job "+l.jobName+".")
	t := l.task(taskCleanup, code)
	t.Retries, t.FinishOnCancel, t.Timeout = 1, true, cleanupTimeout
	res, out := l.x.d.Tasks.RunTask(l.ctx, l.phaseEnv(uncancelled{l.env}, taskCleanup), l.claimed, t)
	l.st.Update(func(s *legState) { s.CleanupTasks += res.Tasks })
	if out != nil {
		if out.State == "unknown" || l.ctx.Err() != nil {
			o := unknown("deleting the Job")
			return "", &o
		}
		l.env.Log("error", "The Job could not be deleted.")
		return notDeleted, nil
	}
	return "the Job " + l.jobName + " was deleted", nil
}

// finish adds the View and the task count to the outcome as its result.
func (l *legRun) finish(out queue.Outcome) queue.Outcome {
	state := l.st.Get()
	view := state.View
	if view == nil {
		view = l.newView()
		view.Phase = PhaseFailed
	}
	switch out.State {
	case "failed":
		if inFlight(view.Phase) {
			view.Phase = PhaseFailed
		}
	case "cancelled":
		view.Phase = PhaseCancelled
	}
	result, err := json.Marshal(map[string]any{"k8s": view, "tasks": state.InspectTasks + state.ActTasks + state.CleanupTasks})
	if err == nil {
		out.Result = result
	}
	return out
}

func inFlight(phase string) bool {
	switch phase {
	case "", PhaseInspecting, PhaseAwaitingApproval, PhaseChanging, PhaseWaiting, PhaseCleaningUp:
		return true
	}
	return false
}
