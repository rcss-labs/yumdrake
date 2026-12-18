package runcode

import (
	"context"
	"regexp"
	"strings"
	"time"

	"github.com/rcss-labs/yumdrake/internal/queue"
	"github.com/rcss-labs/yumdrake/internal/runner"
	"github.com/rcss-labs/yumdrake/internal/spec"
)

// Task is a one-off task another step's executor runs with run-code's
// machinery: the same task definitions, run locations, presigned links,
// bootstrap script, Spot handling, log copy and kept-path checks. The step's
// own code, image and paths come from the caller, not from a run-code step of
// the job snapshot.
type Task struct {
	// Phase tells the tasks of one leg apart. It is part of the startedBy tag,
	// the operation keys and the script's key, so two phases of one leg never
	// adopt each other's task. 1 to 8 lower-case letters.
	Phase string
	// Image, CPU and Memory as for run-code (CPU and memory form a Fargate size).
	Image       string
	CPU, Memory int
	// RunIn is the run location of the run's account; "" runs the task in
	// Yumdrake's own account with the runner's settings.
	RunIn string
	// Code is the shell script the task runs (sh -e), as a run-code step's code.
	Code string
	// Dir is the workspace path the code runs in; "" is the workspace root.
	Dir string
	// Reads are workspace entries that a step this step needs wrote. Each is
	// pinned to what its producing step recorded (pin.Verify) and given to the
	// task through a link signed for exactly that object. An entry no needed
	// step wrote fails the leg before any task starts.
	Reads []string
	// Own are entries this leg kept in an earlier phase, given to the task
	// pinned to what that phase confirmed (TaskResult.Kept).
	Own []KeptOutput
	// Keep are the workspace paths the task keeps, as run-code's keep.
	Keep []string
	// Vars are environment variables added after the built-in YD_* ones. A
	// name that starts with AWS_ is refused.
	Vars []Var
	// Masks are values replaced with *** in every log line copied from the
	// task and in the outcome (for example a key given in Vars).
	Masks []string
	// Timeout bounds the task; it counts from the phase's first start, so a
	// takeover keeps the deadline. 0 means the run-code default.
	Timeout time.Duration
	// Retries is how many times a task Spot reclaimed is started again; 0
	// means a reclaimed task fails the leg.
	Retries int
	// FinishOnCancel keeps a started task running when a person cancels: the
	// leg waits for its end. A cancel before the task starts still cancels.
	FinishOnCancel bool
}

// TaskResult is what a task that exited 0 left behind.
type TaskResult struct {
	// Tasks is how many tasks were started (more than one after Spot interruptions).
	Tasks int
	// ExitStatus is the code's exit status: 0 on success, the code's own
	// status when the outcome is a failure because the code failed (nil when
	// no exit status is known).
	ExitStatus *int
	// Kept pins each kept entry as the task left it.
	Kept []KeptOutput
}

// Tasks is run-code's task machinery for other executors.
type Tasks interface {
	// RunTask starts the phase's task, or adopts the one an earlier attempt of
	// the leg started, waits for it and checks its kept paths. A nil outcome
	// means the code exited 0 and every kept path is in the workspace. A
	// non-nil outcome is the leg's outcome as run-code words it; when the code
	// itself exited non-zero, the result's ExitStatus says with what, so the
	// caller may word the failure itself.
	//
	// env must keep the phase's progress apart from the caller's own: RunTask
	// calls env.Resume and env.Checkpoint with its own state, so the caller
	// passes a wrapper that stores that state inside its own checkpoint.
	RunTask(ctx context.Context, env runner.Env, claimed queue.Claimed, t Task) (TaskResult, *queue.Outcome)
}

// NewTasks returns run-code's task machinery over the same dependencies as New.
func NewTasks(d Deps) Tasks {
	return &tasks{x: newExecutor(d)}
}

type tasks struct{ x *executor }

var phasePattern = regexp.MustCompile(`^[a-z]{1,8}$`)

// problem is what is wrong with the task as given, or "".
func (t Task) problem() string {
	switch {
	case !phasePattern.MatchString(t.Phase):
		return "the task's phase must be 1 to 8 lower-case letters"
	case t.Image == "":
		return "the task has no image"
	case t.Code == "":
		return "the task has no code"
	}
	if p := spec.FargateSizeProblem(t.CPU, t.Memory); p != "" {
		return p
	}
	for _, v := range t.Vars {
		if strings.HasPrefix(v.Name, "AWS_") {
			return "the task sets " + v.Name + ", a name Yumdrake reserves"
		}
	}
	return ""
}

func (ts *tasks) RunTask(ctx context.Context, env runner.Env, claimed queue.Claimed, t Task) (TaskResult, *queue.Outcome) {
	fail := func(out queue.Outcome) (TaskResult, *queue.Outcome) { return TaskResult{}, &out }
	if claimed.Step == nil {
		return fail(end("failed", "the leg has no step", ""))
	}
	if problem := t.problem(); problem != "" {
		env.Log("error", "The task was refused: "+problem+".")
		return fail(end("failed", "the task was refused: "+problem, ""))
	}
	l := &leg{
		x: ts.x, ctx: ctx, env: env, task: claimed,
		stepName: claimed.Step.Name, image: t.Image, cpu: t.CPU, memory: t.Memory, runIn: t.RunIn,
		code: t.Code, dir: t.Dir, keep: t.Keep, retries: max(t.Retries, 0), phase: t.Phase,
		asTask: true, reads: t.Reads, own: t.Own, taskVars: t.Vars, finishOnCancel: t.FinishOnCancel,
	}
	if len(t.Masks) > 0 {
		l.masks = newMasker(t.Masks)
	}
	if out := l.checkConfigured(); out != nil {
		return fail(*out)
	}
	timeout := ts.x.d.DefaultTimeout
	if t.Timeout > 0 {
		timeout = t.Timeout
	}
	if out := l.begin(timeout, false); out != nil {
		return fail(l.scrub(*out))
	}
	out := l.scrub(l.run())
	l.removeScripts()
	result := TaskResult{Tasks: l.res.Tasks, ExitStatus: l.res.ExitStatus, Kept: l.res.KeptOutputs}
	if out.State != "succeeded" {
		return result, &out
	}
	return result, nil
}
