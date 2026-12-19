package lambdadeploy

import (
	"context"
	"encoding/json"
	"fmt"
	"maps"
	"slices"
	"strconv"
	"strings"

	"github.com/rcss-labs/yumdrake/internal/approval"
	"github.com/rcss-labs/yumdrake/internal/manifest"
	"github.com/rcss-labs/yumdrake/internal/queue"
	"github.com/rcss-labs/yumdrake/internal/runner"
	"github.com/rcss-labs/yumdrake/internal/spec"
	"github.com/rcss-labs/yumdrake/internal/steps/resolve"
	"github.com/rcss-labs/yumdrake/internal/steps/taskleg"
	"github.com/rcss-labs/yumdrake/internal/store"
)

// aliasExecutor is the "lambda-alias" executor: it points an existing alias of
// each function the step acts on at an existing version (the plan's
// TargetVersion), only while the alias still points where the plan saw it
// (AliasVersion and AliasWeights; the move is guarded by the RevisionId of the
// leg's own read). A split alias is reset to the one version, which is how a
// stuck canary is rolled back. An alias already on the target alone is left
// as it is and the step succeeds without asking for an approval. Each move is
// one "update-alias" operation with the intent {function, region, alias,
// from, to, from_weights}, which a restore undoes.
//
// When the step acts on several functions they are moved one after the other,
// in the order of the block. When a later move fails, the aliases already
// moved are put back (one "revert-alias" operation each, to the version and
// weights the plan saw) and then the step fails; an alias somebody else moved
// meanwhile is left as it is.
//
// IAM actions called: lambda:GetAlias and lambda:UpdateAlias.
type aliasExecutor struct{ x *executor }

// NewAlias returns the "lambda-alias" executor. It takes the same Deps as New.
func NewAlias(d Deps) runner.Executor { return &aliasExecutor{x: New(d).(*executor)} }

const aliasApprovalKey = "move"

// aliasIntent is the intent of an "update-alias" operation.
type aliasIntent struct {
	Function    string             `json:"function"`
	Region      string             `json:"region"`
	Alias       string             `json:"alias"`
	From        string             `json:"from"`
	To          string             `json:"to"`
	FromWeights map[string]float64 `json:"from_weights,omitempty"`
}

// aliasNoCancel hides a cancel from change: the moves back after a failure
// are made even when the leg was cancelled, so no alias is left half moved.
type aliasNoCancel struct{ runner.Env }

func (aliasNoCancel) CancelRequested(context.Context) bool { return false }

// aliasRun is one execution of the step: the leg and the functions it moves.
type aliasRun struct {
	l       *leg
	targets []manifest.PlannedLambda
	several bool
	clients map[string]Clients // by region
	// pend is, per function, what an earlier attempt left intended and this one
	// has not settled; l.pending points at the entry of the function at hand.
	pend []map[string]bool
}

// at points the leg at function i: its plan entry, clients and operation keys.
func (r *aliasRun) at(i int) manifest.PlannedLambda {
	t := r.targets[i]
	r.l.plan.Lambda = &r.targets[i]
	r.l.cl = r.clients[t.Region]
	if i < len(r.pend) {
		r.l.pending = r.pend[i]
	}
	r.l.keySuffix = ""
	if r.several {
		r.l.keySuffix = ":" + t.Function
	}
	return t
}

// aliasVerdict is what a read of an alias says about a function.
type aliasVerdict int

const (
	aliasInPlace aliasVerdict = iota // on the target version alone
	aliasToMove                      // where the plan saw it
	aliasMoved                       // anywhere else
)

func aliasJudge(t manifest.PlannedLambda, st aliasState) aliasVerdict {
	switch {
	case st.version == t.TargetVersion && !st.split:
		return aliasInPlace
	case st.version == t.AliasVersion && maps.Equal(st.weights, t.AliasWeights):
		return aliasToMove
	}
	return aliasMoved
}

// Execute runs the step for one service.
func (a *aliasExecutor) Execute(ctx context.Context, env runner.Env, task queue.Claimed) queue.Outcome {
	x := a.x
	l := &leg{x: x, ctx: ctx, env: env, task: task, timeout: x.d.DefaultTimeout, pending: map[string]bool{}}
	if task.Step != nil && task.Step.Timeout > 0 {
		l.timeout = task.Step.Timeout
	}
	usable := l.readPlan() && !l.plan.Unreadable
	var targets []manifest.PlannedLambda
	if usable {
		targets = slices.Clone(l.plan.LambdaTargets())
		usable = len(targets) > 0
	}
	for _, t := range targets {
		usable = usable && t.Function != "" && t.Region != "" && t.Alias != "" && t.TargetVersion != ""
	}
	if !usable {
		env.Log("error", "The run's plan has no usable entry for this step.")
		return l.end("failed", "the run's plan has no usable entry for this step", "")
	}
	r := &aliasRun{l: l, targets: targets, several: len(l.plan.Lambdas) > 0, clients: map[string]Clients{}}

	approvers := aliasStepApprovers(task.Run.JobSnapshot, task.Step.Name)
	asks := approvers != nil && !approvers.Empty()
	if asks && x.d.Approvals == nil {
		env.Log("error", "There is no approval engine on this runner.")
		return l.end("failed", "no approval engine on this runner", "nothing was changed; this step asks for an approval")
	}

	ops, err := env.Ops(ctx)
	if err != nil {
		env.Log("error", "The leg's earlier operations could not be read.")
		return l.end("unknown", "could not read the leg's earlier operations", resolve.ErrorDetail("reading operations", err))
	}
	l.ops = ops
	for i, t := range targets {
		r.pend = append(r.pend, map[string]bool{})
		for _, op := range r.opsOf(i, t) {
			if op.State == "intended" {
				r.pend[i][op.Name] = true
			}
		}
	}
	l.pending = r.pend[0]
	l.started = x.d.Clock.Now()
	if len(ops) > 0 {
		l.started = ops[0].At
	}
	if len(ops) == 0 && env.CancelRequested(ctx) {
		env.Log("warn", "Cancelled before anything was changed.")
		return l.end("cancelled", "cancelled before any alias was moved", "")
	}
	for _, t := range targets {
		if _, have := r.clients[t.Region]; have {
			continue
		}
		cfg, err := x.d.AWS(ctx, task.Run.AWSAccount, t.Region, sessionPrefix+strconv.FormatInt(task.Run.ID, 10))
		if err != nil {
			env.Log("error", fmt.Sprintf("Could not get credentials for account %s.", task.Run.AWSAccount))
			return l.end("failed", "could not get credentials for account "+task.Run.AWSAccount, resolve.ErrorDetail("sign-in", err))
		}
		r.clients[t.Region] = x.d.Clients(cfg)
	}

	if len(ops) == 0 {
		// Nothing was changed yet: look at every alias, and ask for the approval
		// only when one is to move. An earlier attempt's moves were approved.
		lines, anyMove, out := r.gate()
		if out != nil {
			return *out
		}
		if anyMove && asks {
			verdict := taskleg.Approve(ctx, env, taskleg.ApprovalDeps{Waiter: x.d.Approvals, Clock: x.d.Clock, PollEvery: x.d.PollEvery},
				approval.Leg{RunID: task.Run.ID, LegID: task.Leg.ID},
				approval.Request{Key: aliasApprovalKey, From: *approvers, Title: r.title(), Summary: strings.Join(lines, "\n")},
				nil, "the alias move")
			if !verdict.Approved {
				return verdict.Outcome
			}
			// The approval may have taken long: the aliases are read again.
			if _, _, out := r.gate(); out != nil {
				return *out
			}
		}
	}

	// The timeout covers the moves, not the approval.
	l.started = x.d.Clock.Now()
	if len(ops) > 0 {
		l.started = ops[0].At
	}
	return r.moveAll()
}

// gate reads every alias. It ends the step, before anything is changed, for an
// alias that is neither where the plan saw it nor already on the target.
func (r *aliasRun) gate() (lines []string, anyMove bool, out *queue.Outcome) {
	for i := range r.targets {
		t := r.at(i)
		st, err := r.l.readAlias(t.Function, t.Alias)
		if err != nil {
			return nil, false, r.named(i, r.l.readFailed("alias "+t.Alias, "lambda:GetAlias", err))
		}
		switch aliasJudge(t, st) {
		case aliasInPlace:
			lines = append(lines, fmt.Sprintf("%s: alias %s already points at version %s", t.Function, t.Alias, t.TargetVersion))
		case aliasToMove:
			anyMove = true
			line := fmt.Sprintf("%s: alias %s version %s -> %s", t.Function, t.Alias, st.version, t.TargetVersion)
			if st.split {
				line += " (the split " + aliasWeightsText(st.weights) + " is reset)"
			}
			lines = append(lines, line)
		default:
			short := fmt.Sprintf("alias %q of %s points at version %s%s, not as planned: nothing was changed", t.Alias, t.Function, st.version, aliasSplitText(st))
			r.l.env.Log("error", short+".")
			return nil, false, r.l.stopped("failed", short, "")
		}
	}
	return lines, anyMove, nil
}

func (r *aliasRun) title() string {
	if !r.several {
		t := r.targets[0]
		return fmt.Sprintf("Point alias %s of %s at version %s", t.Alias, t.Function, t.TargetVersion)
	}
	return fmt.Sprintf("Point the aliases of %d functions at new versions", len(r.targets))
}

// opsOf are the operations of the leg that belong to function i.
func (r *aliasRun) opsOf(i int, t manifest.PlannedLambda) []store.Op {
	if !r.several {
		return r.l.ops
	}
	return opsOfFunction(r.l.ops, r.l.task.Leg.ID, t.Function)
}

// revertBegun says an earlier attempt began to put an alias back.
func (r *aliasRun) revertBegun() bool {
	return r.l.hasOp(OpRevertAlias)
}

// finishRevert completes what an earlier attempt began: every alias it moved is
// put back (only while it is still on the target) and the step fails. It never
// moves an alias forward again.
func (r *aliasRun) finishRevert() queue.Outcome {
	cancelled := r.l.env.CancelRequested(r.l.ctx)
	r.l.env = aliasNoCancel{r.l.env}
	results := make([]FunctionResult, len(r.targets))
	var notes []string
	for j, t := range r.targets {
		results[j] = FunctionResult{Function: t.Function, Alias: t.Alias, State: "not moved"}
		touched := false
		for _, op := range r.opsOf(j, t) {
			touched = touched || op.Name == OpUpdateAlias
		}
		if !touched {
			continue
		}
		state, detail := r.revert(j)
		results[j].State, results[j].Detail = state, detail
		if state != "moved back" {
			notes = append(notes, t.Function+": "+detail)
		}
	}
	state := "failed"
	if cancelled {
		state = "cancelled"
	}
	short := "an earlier attempt moved the aliases back"
	if len(notes) > 0 {
		state = "unknown"
		short += "; " + strings.Join(notes, "; ")
	}
	out := r.settled(queue.Outcome{State: state, FailureShort: short})
	out.Result, _ = json.Marshal(Result{Region: r.targets[0].Region, Functions: results})
	r.l.env.Log("error", short+".")
	return out
}

// settled makes a failure unknown while any function still has a change of an
// earlier attempt unresolved.
func (r *aliasRun) settled(out queue.Outcome) queue.Outcome {
	if out.State == "failed" {
		for _, pending := range r.pend {
			if len(pending) > 0 {
				out.State = "unknown"
			}
		}
	}
	return out
}

// moveAll moves the aliases one after the other.
func (r *aliasRun) moveAll() queue.Outcome {
	l := r.l
	if r.revertBegun() {
		return r.finishRevert()
	}
	moved := make([]bool, len(r.targets))
	for i := range r.targets {
		t := r.at(i)
		var todoSeen, called bool
		needed := func() (bool, error) {
			st, err := l.readAlias(t.Function, t.Alias)
			todoSeen = false
			switch {
			case err != nil:
				return false, err
			case aliasJudge(t, st) == aliasInPlace:
				return false, nil
			case aliasJudge(t, st) == aliasToMove:
				todoSeen = true
				return true, nil
			}
			return false, errAliasMoved
		}
		call := func(ctx context.Context) (any, error) {
			called = true
			_, err := l.cl.Lambda.UpdateAlias(ctx, l.routingInput(t.Function, t.Alias, t.TargetVersion, nil), singleAttempt)
			return map[string]string{"version": t.TargetVersion}, err
		}
		intent := aliasIntent{Function: t.Function, Region: t.Region, Alias: t.Alias, From: t.AliasVersion, To: t.TargetVersion, FromWeights: t.AliasWeights}
		op, out := l.change(1, OpUpdateAlias, "move of the alias", "lambda:UpdateAlias", intent, needed, call)
		if out != nil {
			return r.fail(i, moved, *out)
		}
		delete(l.pending, OpUpdateAlias)
		if todoSeen && !called {
			// The move is recorded as made, yet the alias is not where it left it.
			short := fmt.Sprintf("alias %q of %s is not where this run moved it", t.Alias, t.Function)
			l.env.Log("error", short+".")
			return r.fail(i, moved, *l.stopped("failed", short, ""))
		}
		moved[i] = op.Key != "" || r.earlierMove(i)
		if moved[i] {
			l.env.Log("ok", fmt.Sprintf("Alias %s of %s points at version %s.", t.Alias, t.Function, t.TargetVersion))
		}
	}
	return r.succeeded()
}

// earlierMove says an earlier attempt recorded the move of function i.
func (r *aliasRun) earlierMove(i int) bool {
	r.at(i)
	base := r.l.keyBase(OpUpdateAlias)
	for _, op := range r.l.ops {
		if op.Name == OpUpdateAlias && (op.Key == base || strings.HasPrefix(op.Key, base+":t")) {
			return true
		}
	}
	return false
}

func (r *aliasRun) succeeded() queue.Outcome {
	var res Result
	out := r.l.end("succeeded", "", "")
	if !r.several {
		t := r.targets[0]
		res = Result{Function: t.Function, Region: t.Region, Alias: t.Alias, Version: t.TargetVersion, PreviousVersion: t.AliasVersion}
		out.Outputs = map[string]string{"version": t.TargetVersion, "previous": t.AliasVersion}
	} else {
		var versions strings.Builder
		versions.WriteString("{")
		res.Region = r.targets[0].Region
		for i, t := range r.targets {
			res.Functions = append(res.Functions, FunctionResult{Function: t.Function, Alias: t.Alias, Version: t.TargetVersion, PreviousVersion: t.AliasVersion, State: "succeeded"})
			if i > 0 {
				versions.WriteString(",")
			}
			name, _ := json.Marshal(t.Function)
			version, _ := json.Marshal(t.TargetVersion)
			versions.Write(name)
			versions.WriteString(":")
			versions.Write(version)
		}
		versions.WriteString("}")
		out.Outputs = map[string]string{"versions": versions.String()}
	}
	out.Result, _ = json.Marshal(res)
	return out
}

// fail ends the step after function i's move did not succeed (out says why):
// the aliases moved before it are put back, unless the outcome is unknown.
func (r *aliasRun) fail(i int, moved []bool, out queue.Outcome) queue.Outcome {
	l := r.l
	t := r.targets[i]
	if out.State == "cancelled" {
		out.FailureShort = fmt.Sprintf("cancelled before alias %s of %s was moved", t.Alias, t.Function)
	}
	if r.several && out.State != "cancelled" {
		out.FailureShort = t.Function + ": " + out.FailureShort
	}
	if !r.several {
		return out
	}
	results := make([]FunctionResult, len(r.targets))
	for j, other := range r.targets {
		results[j] = FunctionResult{Function: other.Function, Alias: other.Alias, State: "not moved"}
	}
	results[i].State, results[i].Detail = out.State, out.FailureShort
	if out.State == "unknown" {
		results[i].State = "unknown"
	}
	if out.State == "cancelled" {
		results[i].State, results[i].Detail = "not moved", ""
	}
	if out.State != "unknown" {
		l.env = aliasNoCancel{l.env}
		var notes []string
		for j := i - 1; j >= 0; j-- {
			if !moved[j] {
				continue
			}
			state, detail := r.revert(j)
			results[j].State, results[j].Detail = state, detail
			if state != "moved back" {
				notes = append(notes, r.targets[j].Function+": "+detail)
			}
		}
		if len(notes) > 0 {
			if out.State != "unknown" {
				out.State = "unknown"
			}
			out.FailureShort += "; " + strings.Join(notes, "; ")
		}
	}
	out.Result, _ = json.Marshal(Result{Region: r.targets[0].Region, Functions: results})
	return r.settled(out)
}

// revert puts function j's alias back where the plan saw it, unless somebody
// else moved it since, and says what became of it.
func (r *aliasRun) revert(j int) (state, detail string) {
	l := r.l
	t := r.at(j)
	needed := func() (bool, error) {
		st, err := l.readAlias(t.Function, t.Alias)
		switch {
		case err != nil:
			return false, err
		case aliasJudge(t, st) == aliasInPlace:
			return true, nil
		case aliasJudge(t, st) == aliasToMove:
			return false, nil
		}
		return false, errAliasMoved
	}
	call := func(ctx context.Context) (any, error) {
		_, err := l.cl.Lambda.UpdateAlias(ctx, l.routingInput(t.Function, t.Alias, t.AliasVersion, t.AliasWeights), singleAttempt)
		return map[string]string{"version": t.AliasVersion}, err
	}
	intent := aliasIntent{Function: t.Function, Region: t.Region, Alias: t.Alias, From: t.TargetVersion, To: t.AliasVersion}
	if _, out := l.change(1, OpRevertAlias, "move of the alias back", "lambda:UpdateAlias", intent, needed, call); out != nil {
		return "failed to move back", out.FailureShort
	}
	// The alias is back (or was never moved): no move of this function is unresolved.
	delete(l.pending, OpRevertAlias)
	delete(l.pending, OpUpdateAlias)
	l.env.Log("warn", fmt.Sprintf("Alias %s of %s was put back on version %s.", t.Alias, t.Function, t.AliasVersion))
	return "moved back", ""
}

// named prefixes an outcome of function i with the function's name when the
// step acts on several.
func (r *aliasRun) named(i int, out *queue.Outcome) *queue.Outcome {
	if r.several && out != nil {
		out.FailureShort = r.targets[i].Function + ": " + out.FailureShort
	}
	return out
}

func aliasSplitText(st aliasState) string {
	if !st.split {
		return ""
	}
	return " and splits traffic (" + aliasWeightsText(st.weights) + ")"
}

func aliasWeightsText(weights map[string]float64) string {
	keys := slices.Sorted(maps.Keys(weights))
	parts := make([]string, 0, len(keys))
	for _, version := range keys {
		parts = append(parts, fmt.Sprintf("version %s %s%%", version, strconv.FormatFloat(weights[version]*100, 'f', -1, 64)))
	}
	return strings.Join(parts, ", ")
}

// aliasStepApprovers are the approvers the job names for the step.
func aliasStepApprovers(snapshot []byte, name string) *spec.Approvers {
	var job spec.Job
	if json.Unmarshal(snapshot, &job) != nil {
		return nil
	}
	for _, s := range job.AllSteps() {
		if s.Name == name {
			return s.Approvers
		}
	}
	return nil
}
