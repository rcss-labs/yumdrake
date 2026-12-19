package lambdadeploy

import (
	"context"
	"fmt"
	"strconv"

	"github.com/rcss-labs/yumdrake/internal/manifest"
	"github.com/rcss-labs/yumdrake/internal/queue"
	"github.com/rcss-labs/yumdrake/internal/runner"
	"github.com/rcss-labs/yumdrake/internal/steps/resolve"
)

// restoreExecutor is the "restore-lambda" executor: it points a function's
// alias back at the version it pointed at before a lambda-deploy, but only when
// the alias still points at the version that deploy set. An alias somebody
// moved since is left where it is.
//
// IAM actions called: lambda:GetAlias and lambda:UpdateAlias.
type restoreExecutor struct{ x *executor }

// NewRestore returns the "restore-lambda" executor. It takes the same Deps as New.
func NewRestore(d Deps) runner.Executor { return &restoreExecutor{x: New(d).(*executor)} }

// Execute runs the step for one service.
func (r *restoreExecutor) Execute(ctx context.Context, env runner.Env, task queue.Claimed) queue.Outcome {
	x := r.x
	l := &leg{x: x, ctx: ctx, env: env, task: task, timeout: x.d.DefaultTimeout, pending: map[string]bool{}}
	if !l.readPlan() || l.plan.Unreadable || l.plan.RestoreLambda == nil || l.plan.RestoreLambda.Function == "" ||
		l.plan.RestoreLambda.Alias == "" || l.plan.RestoreLambda.BackTo == "" || l.plan.RestoreLambda.SetVersion == "" {
		env.Log("error", "The run's plan has no usable entry for this step.")
		return l.end("failed", "the run's plan has no usable entry for this step", "")
	}
	pin := *l.plan.RestoreLambda
	// The shared parts of the leg read the function and alias from the plan's lambda entry.
	l.plan.Lambda = &manifest.PlannedLambda{Function: pin.Function, Region: pin.Region, Alias: pin.Alias, AliasVersion: pin.SetVersion}

	ops, err := env.Ops(ctx)
	if err != nil {
		env.Log("error", "The leg's earlier operations could not be read.")
		return l.end("unknown", "could not read the leg's earlier operations", resolve.ErrorDetail("reading operations", err))
	}
	l.ops = ops
	l.started = x.d.Clock.Now()
	for _, op := range ops {
		if op.State == "intended" {
			l.pending[op.Name] = true
		}
	}
	if len(ops) > 0 {
		l.started = ops[0].At
	}
	if len(ops) == 0 && env.CancelRequested(ctx) {
		env.Log("warn", "Cancelled before anything was changed.")
		return l.end("cancelled", "cancelled before the alias was moved", "")
	}
	cfg, err := x.d.AWS(ctx, task.Run.AWSAccount, pin.Region, sessionPrefix+strconv.FormatInt(task.Run.ID, 10))
	if err != nil {
		env.Log("error", fmt.Sprintf("Could not get credentials for account %s.", task.Run.AWSAccount))
		return l.end("failed", "could not get credentials for account "+task.Run.AWSAccount, resolve.ErrorDetail("sign-in", err))
	}
	l.cl = x.d.Clients(cfg)

	res := Result{Function: pin.Function, Region: pin.Region, Alias: pin.Alias, Version: pin.BackTo, PreviousVersion: pin.SetVersion, Package: fmt.Sprintf("restore of run #%d", pin.SourceRun)}
	aliasNow, err := l.readAlias(pin.Function, pin.Alias)
	if err != nil {
		return *l.readFailed("alias "+pin.Alias, "lambda:GetAlias", err)
	}
	live := aliasNow.version
	if aliasNow.split {
		return *l.splitFailure()
	}
	switch live {
	case pin.BackTo:
		env.Log("ok", fmt.Sprintf("Alias %s already points at version %s; nothing was changed.", pin.Alias, pin.BackTo))
		return l.finish(res)
	case pin.SetVersion:
	default:
		short := fmt.Sprintf("alias %q points at version %s now, not at version %s that run #%d set: it was changed since, so it was left as it is", pin.Alias, live, pin.SetVersion, pin.SourceRun)
		env.Log("error", short+".")
		return l.end("failed", short, "")
	}

	needed := func() (bool, error) {
		now, err := l.readAlias(pin.Function, pin.Alias)
		switch {
		case err != nil:
			return false, err
		case now.version == pin.SetVersion && now.split:
			return false, errAliasSplit
		case now.version == pin.SetVersion:
			return true, nil
		case now.version == pin.BackTo:
			return false, nil
		}
		return false, errAliasMoved
	}
	call := func(ctx context.Context) (any, error) {
		_, err := l.cl.Lambda.UpdateAlias(ctx, l.aliasInput(pin.Function, pin.Alias, pin.BackTo), singleAttempt)
		return map[string]string{"version": pin.BackTo}, err
	}
	// from and to are as for a deploy's move, so that this step can be restored too.
	intent := map[string]string{"function": pin.Function, "region": pin.Region, "alias": pin.Alias, "from": pin.SetVersion, "to": pin.BackTo}
	if _, out := l.change(1, OpUpdateAlias, "move of the alias", "lambda:UpdateAlias", intent, needed, call); out != nil {
		return *out
	}
	env.Log("ok", fmt.Sprintf("Alias %s of %s points at version %s again.", pin.Alias, pin.Function, pin.BackTo))
	return l.finish(res)
}
