package lambdadeploy

import (
	"context"
	"encoding/json"
	"fmt"
	"strconv"
	"strings"

	"github.com/rcss-labs/yumdrake/internal/manifest"
	"github.com/rcss-labs/yumdrake/internal/queue"
	"github.com/rcss-labs/yumdrake/internal/runner"
	"github.com/rcss-labs/yumdrake/internal/steps/resolve"
)

// restoreExecutor is the "restore-lambda" executor: it points a function's
// alias back at the version it pointed at before a lambda-deploy (with the
// weights it had, when it was split), but only when the alias still points at
// the version that deploy set. An alias somebody moved since is left where it
// is. For a service with several functions each alias is handled on its own:
// one that was moved since is left, the others are still restored, and the leg
// fails at the end naming it.
//
// IAM actions called: lambda:GetAlias and lambda:UpdateAlias.
type restoreExecutor struct{ x *executor }

// NewRestore returns the "restore-lambda" executor. It takes the same Deps as New.
func NewRestore(d Deps) runner.Executor { return &restoreExecutor{x: New(d).(*executor)} }

// Execute runs the step for one service.
func (r *restoreExecutor) Execute(ctx context.Context, env runner.Env, task queue.Claimed) queue.Outcome {
	x := r.x
	l := &leg{x: x, ctx: ctx, env: env, task: task, timeout: x.d.DefaultTimeout, pending: map[string]bool{}}
	if !l.readPlan() || l.plan.Unreadable || !usableRestorePins(l.plan) {
		env.Log("error", "The run's plan has no usable entry for this step.")
		return l.end("failed", "the run's plan has no usable entry for this step", "")
	}
	pins := l.plan.RestoreLambdaTargets()
	pin := pins[0]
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
	if len(l.plan.RestoreLambdas) > 0 {
		return r.restoreMany(l, pins)
	}

	res := Result{Function: pin.Function, Region: pin.Region, Alias: pin.Alias, Version: pin.BackTo, PreviousVersion: pin.SetVersion, Package: fmt.Sprintf("restore of run #%d", pin.SourceRun)}
	_, _, out := l.restoreOne(pin, false)
	if out != nil {
		return *out
	}
	return l.finish(res)
}

// usableRestorePins says the plan names what to restore: every entry is
// complete, in one region, and no function twice.
func usableRestorePins(plan manifest.StepPlan) bool {
	pins := plan.RestoreLambdaTargets()
	seen := map[string]bool{}
	for _, pin := range pins {
		if pin.Function == "" || pin.Alias == "" || pin.BackTo == "" || pin.SetVersion == "" || pin.Region != pins[0].Region || seen[pin.Function] {
			return false
		}
		seen[pin.Function] = true
	}
	return len(pins) > 0
}

// restoreKind is what became of one alias of a restore.
type restoreKind int

const (
	// restoreDone: the alias was put back by this leg (or an earlier attempt).
	restoreDone restoreKind = iota
	// restoreAlready: the alias pointed at the version to go back to already.
	restoreAlready
	// restoreLeft: the alias was moved since the run set it, and was left as it is.
	restoreLeft
)

// restoreOne points one alias back at pin.BackTo, only while it points at
// pin.SetVersion. It returns what became of the alias; for restoreLeft the
// text that says why, and for a leg of one function (several false) the
// outcome that ends the leg instead. An outcome is also returned for every
// failure that is not "moved since".
func (l *leg) restoreOne(pin manifest.RestoreLambda, several bool) (restoreKind, string, *queue.Outcome) {
	env := l.env
	aliasNow, err := l.readAlias(pin.Function, pin.Alias)
	if err != nil {
		return restoreDone, "", l.readFailed("alias "+pin.Alias, "lambda:GetAlias", err)
	}
	live := aliasNow.version
	if aliasNow.split {
		out := l.splitFailure()
		if several {
			return restoreLeft, out.FailureShort, nil
		}
		return restoreDone, "", out
	}
	switch live {
	case pin.BackTo:
		env.Log("ok", fmt.Sprintf("Alias %s already points at version %s; nothing was changed.", pin.Alias, pin.BackTo))
		return restoreAlready, "", nil
	case pin.SetVersion:
	default:
		short := fmt.Sprintf("alias %q points at version %s now, not at version %s that run #%d set: it was changed since, so it was left as it is", pin.Alias, live, pin.SetVersion, pin.SourceRun)
		env.Log("error", short+".")
		if several {
			return restoreLeft, short, nil
		}
		return restoreDone, "", l.stopped("failed", short, "")
	}

	raced := false
	needed := func() (bool, error) {
		now, err := l.readAlias(pin.Function, pin.Alias)
		switch {
		case err != nil:
			return false, err
		case now.version == pin.SetVersion && now.split:
			raced = true
			return false, errAliasSplit
		case now.version == pin.SetVersion:
			return true, nil
		case now.version == pin.BackTo:
			return false, nil
		}
		raced = true
		return false, errAliasMoved
	}
	call := func(ctx context.Context) (any, error) {
		input := l.aliasInput(pin.Function, pin.Alias, pin.BackTo)
		if len(pin.BackToWeights) > 0 {
			input = l.routingInput(pin.Function, pin.Alias, pin.BackTo, pin.BackToWeights)
		}
		_, err := l.cl.Lambda.UpdateAlias(ctx, input, singleAttempt)
		return map[string]string{"version": pin.BackTo}, err
	}
	// from and to are as for a deploy's move, so that this step can be restored too.
	intent := map[string]string{"function": pin.Function, "region": pin.Region, "alias": pin.Alias, "from": pin.SetVersion, "to": pin.BackTo}
	if _, out := l.change(1, OpUpdateAlias, "move of the alias", "lambda:UpdateAlias", intent, needed, call); out != nil {
		if several && raced && out.State == "failed" {
			return restoreLeft, out.FailureShort, nil
		}
		return restoreDone, "", out
	}
	env.Log("ok", fmt.Sprintf("Alias %s of %s points at version %s again.", pin.Alias, pin.Function, pin.BackTo))
	return restoreDone, "", nil
}

// restoreMany puts the aliases of several functions back, one after the other,
// each as a leg of its own with operation keys of its function.
func (r *restoreExecutor) restoreMany(l *leg, pins []manifest.RestoreLambda) queue.Outcome {
	res := Result{Region: pins[0].Region, Package: fmt.Sprintf("restore of run #%d", pins[0].SourceRun)}
	for _, pin := range pins {
		res.Functions = append(res.Functions, FunctionResult{Function: pin.Function, Alias: pin.Alias, Version: pin.BackTo, PreviousVersion: pin.SetVersion, State: "not restored"})
	}
	subs := make([]*leg, len(pins))
	for i := range pins {
		pin := pins[i]
		sub := *l
		sub.plan.Lambda = &manifest.PlannedLambda{Function: pin.Function, Region: pin.Region, Alias: pin.Alias, AliasVersion: pin.SetVersion}
		sub.plan.RestoreLambda = &pin
		sub.keySuffix = ":" + pin.Function
		sub.ops = opsOfFunction(l.ops, l.task.Leg.ID, pin.Function)
		sub.pending = map[string]bool{}
		for _, op := range sub.ops {
			if op.State == "intended" {
				sub.pending[op.Name] = true
			}
		}
		sub.env = &subEnv{Env: l.env, prefix: pin.Function + ": ", save: func(context.Context) error { return nil }}
		subs[i] = &sub
	}
	end := func(state, short, detail string) queue.Outcome {
		if state == "failed" {
			for _, sub := range subs {
				if len(sub.pending) > 0 {
					state = "unknown"
				}
			}
		}
		out := queue.Outcome{State: state, FailureShort: short, FailureDetail: detail}
		out.Result, _ = json.Marshal(res)
		return out
	}
	var left []string
	var restored []string
	for i, pin := range pins {
		kind, short, out := subs[i].restoreOne(pin, true)
		switch {
		case out != nil:
			res.Functions[i].State, res.Functions[i].Detail = "failed", out.FailureShort
			if out.State != "failed" {
				res.Functions[i].State = out.State
			}
			text := out.FailureShort
			if out.State != "cancelled" && !strings.Contains(text, pin.Function) {
				text = fmt.Sprintf("function %s: %s", pin.Function, text)
			}
			if len(restored) > 0 {
				text += "; " + aliasesText(restored, "restored")
			}
			l.env.Log("error", text+".")
			return end(out.State, text, out.FailureDetail)
		case kind == restoreLeft:
			res.Functions[i].State, res.Functions[i].Detail = "left as it is", short
			left = append(left, pin.Function)
		default:
			res.Functions[i].State = "succeeded"
			restored = append(restored, pin.Function)
		}
	}
	versions := make([]string, 0, len(pins))
	for _, pin := range pins {
		name, _ := json.Marshal(pin.Function)
		version, _ := json.Marshal(pin.BackTo)
		versions = append(versions, string(name)+":"+string(version))
	}
	if len(left) > 0 {
		short := fmt.Sprintf("%s changed since run #%d set it, so it was left as it is", aliasesOf(left), pins[0].SourceRun)
		l.env.Log("error", short+".")
		return end("failed", short, "")
	}
	out := end("succeeded", "", "")
	out.Outputs = map[string]string{"versions": "{" + strings.Join(versions, ",") + "}"}
	return out
}

// aliasesOf says "the alias of a" or "the aliases of a, b".
func aliasesOf(names []string) string {
	if len(names) == 1 {
		return "the alias of " + names[0]
	}
	return "the aliases of " + strings.Join(names, ", ")
}
