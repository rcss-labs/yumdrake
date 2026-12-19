package lambdadeploy

import (
	"context"
	"encoding/json"
	"fmt"
	"maps"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/rcss-labs/yumdrake/internal/approval"
	"github.com/rcss-labs/yumdrake/internal/lambdametrics"
	"github.com/rcss-labs/yumdrake/internal/manifest"
	"github.com/rcss-labs/yumdrake/internal/queue"
	"github.com/rcss-labs/yumdrake/internal/runner"
	"github.com/rcss-labs/yumdrake/internal/spec"
	"github.com/rcss-labs/yumdrake/internal/steps/resolve"
	"github.com/rcss-labs/yumdrake/internal/steps/taskleg"
)

// shiftExecutor is the "lambda-shift" executor: it moves an alias's traffic
// from the version it points at to a target version through the step's
// percentages, all functions of the step in lockstep, waiting one interval at
// each and evaluating the check on the new version (lambdametrics, with the
// ExecutedVersion dimension) during it. A failed check, an alarm, a cancel or
// the timeout puts every alias back on the old version alone before the leg
// ends; when every step passes the aliases end on the new version alone. An
// alias is never left split when the leg ends, except when the runner dies, and
// then the next attempt finishes or reverts from what the operations and the
// checkpoint recorded. It never changes a function's code or configuration:
// only GetAlias and UpdateAlias (and CloudWatch reads) are called.
//
// # Operations and keys
//
// The weight moves are "shift-alias" operations (the steps below 100%), the
// last step (100%) one "update-alias" per function with the intent
// {function, region, alias, from, to}, which a restore undoes, and the move
// back after a failure "revert-alias" with the intent {function, region,
// alias, from: new, to: old}; a revert-alias recorded after an update-alias of
// the same function undoes it, so it is not a restore source. The keys are
// "<name>:<leg id><suffix>" with the suffix, for the i-th entry of steps
// (1-based, the 100% entry included):
//
//	single-function service:  ":s<i>"            and ":revert"
//	several functions:        ":<function>:s<i>" and ":<function>:revert"
//
// (a throttled move walks on to ":t2" and so on, as every change of the
// package does). Every move reads the alias first and is made only from a state
// this leg can have left it in, with the RevisionId of that read.
//
// # Checkpoint
//
// shiftCheckpoint, saved before the first change and after the moves of each
// step: Versions (function to the new version, pinned so a takeover judges the
// same version), Started (the first change: the timeout counts from it, after
// any approval), Step and StepStarted (the 1-based entry whose moves are all
// done and when its interval began), and Reverting (why the leg is putting the
// aliases back, saved before the first revert so a takeover ends the same way).
//
// # States and takeover
//
// Each function's alias is on old alone (A), old with weight on new (S) or new
// alone (N). A fresh attempt (no operation, no step in the checkpoint) needs
// every alias on A, or every alias on N already (it then succeeds without a
// change and without an approval); anything else fails with nothing changed.
// The approval, when the step asks for one, is asked once before the first
// change (a request is idempotent per leg, so a takeover that finds no
// operation asks again and re-attaches). A taking-over attempt resumes at the
// highest step recorded in the operations or the checkpoint: that step's moves
// are replayed (a move already in place is not made again, one left intended is
// reconciled against the alias, one recorded but no longer in place ends the
// leg with a revert) and the interval continues from the recorded StepStarted,
// so the interval is not restarted and no weight is moved twice. A takeover
// that finds Reverting in the checkpoint, or any revert-alias operation,
// finishes the revert and ends the way the first attempt meant to. A revert
// puts an alias that is on S or N back on A; one on A is left; one anywhere
// else (somebody moved it to a third version) is left as it is and named in the
// outcome. A revert that cannot be confirmed ends unknown (the locks stay held)
// and names the aliases. A runner that lost its lease stops without a revert (it
// could not make one): the next attempt finishes or reverts.
//
// The check is judged on the new version with Target{Function, Qualifier:
// alias, ExecutedVersion: new} over [StepStarted, StepStarted+interval), after
// the interval and spec.LambdaMetricsLag more when the check has a metric
// condition; alarms are read at every poll during the interval and once more
// at the judgement. A check with only alarms reads no metrics. When CloudWatch
// cannot be read the poll is repeated until the timeout, then the aliases are
// put back and the leg fails saying the check could not be evaluated.
//
// IAM actions called: lambda:GetAlias, lambda:UpdateAlias,
// cloudwatch:GetMetricData and cloudwatch:DescribeAlarms.
type shiftExecutor struct{ x *executor }

// NewShift returns the "lambda-shift" executor. It takes the same Deps as New.
func NewShift(d Deps) runner.Executor { return &shiftExecutor{x: New(d).(*executor)} }

const (
	// shiftApprovalKey names the leg's one approval request.
	shiftApprovalKey = "shift"
	// minShiftPoll and maxShiftPoll bound how often a wait reads the alarms and
	// looks for a cancel, whatever Deps.PollEvery is.
	minShiftPoll = 10 * time.Second
	maxShiftPoll = time.Minute
)

// shiftCheckpoint is what the leg saves for a later attempt.
type shiftCheckpoint struct {
	Started     time.Time         `json:"started"`
	Versions    map[string]string `json:"versions,omitempty"`
	Step        int               `json:"step,omitempty"`
	StepStarted time.Time         `json:"step_started,omitzero"`
	Reverting   *shiftReverting   `json:"reverting,omitempty"`
}

// shiftReverting is how the leg ends once the aliases are back.
type shiftReverting struct {
	State  string `json:"state"`
	Short  string `json:"short"`
	Detail string `json:"detail,omitempty"`
}

// shiftTarget is one function the step shifts.
type shiftTarget struct {
	function string
	planned  manifest.PlannedLambda
	old, new string
}

type shiftLeg struct {
	*leg
	// real is the leg's Env. leg.env (and rev's) is wrapped to never report a
	// cancel: a revert goes through whatever is asked, and the shift looks for a
	// cancel itself between moves.
	real    runner.Env
	rev     *leg // makes the reverts; shares pending with leg
	step    spec.Step
	check   *spec.LambdaCheck
	steps   []int
	every   time.Duration
	alias   string
	sc      shiftCheckpoint
	targets []*shiftTarget // every function of the step, in order
	active  []*shiftTarget // those whose alias has a version to shift to
	multi   bool
	ev      lambdametrics.Evaluator
	gap     time.Duration
}

// noCancelEnv is an Env that never reports a cancel.
type noCancelEnv struct{ runner.Env }

func (noCancelEnv) CancelRequested(context.Context) bool { return false }

var shiftStepKey = regexp.MustCompile(`^s(\d+)$`)

// Execute runs the step for one service.
func (s *shiftExecutor) Execute(ctx context.Context, env runner.Env, task queue.Claimed) queue.Outcome {
	x := s.x
	l := &leg{x: x, ctx: ctx, env: env, task: task, timeout: x.d.DefaultTimeout, pending: map[string]bool{}}
	sl := &shiftLeg{leg: l, real: env}
	if !l.readPlan() || l.plan.Unreadable || len(l.plan.LambdaTargets()) == 0 {
		env.Log("error", "The run's plan has no usable entry for this step.")
		return l.end("failed", "the run's plan has no usable entry for this step", "")
	}
	sl.step = shiftStepParameters(task.Run.JobSnapshot, task.Step.Name)
	if sl.step.Lambda == nil || len(sl.step.Lambda.Steps) == 0 || sl.step.Lambda.Steps[len(sl.step.Lambda.Steps)-1] != 100 {
		env.Log("error", "The run's job has no usable lambda-shift step.")
		return l.end("failed", "the run's job has no usable lambda-shift step", "")
	}
	sl.check, sl.steps, sl.every = sl.step.Lambda.Check, sl.step.Lambda.Steps, sl.step.Lambda.EffectiveInterval()
	l.timeout = sl.step.EffectiveShiftTimeout()
	sl.multi = len(l.plan.Lambdas) > 0
	for _, planned := range l.plan.LambdaTargets() {
		if planned.Function == "" || planned.Region == "" || planned.Alias == "" || (planned.TargetVersion == "" && planned.TargetStep == "") {
			env.Log("error", "The run's plan has no usable entry for this step.")
			return l.end("failed", "the run's plan has no usable entry for this step", "")
		}
		sl.targets = append(sl.targets, &shiftTarget{function: planned.Function, planned: planned, old: planned.AliasVersion})
	}
	sl.alias = sl.targets[0].planned.Alias
	sl.gap = min(max(x.d.PollEvery, minShiftPoll), maxShiftPoll)

	ops, err := env.Ops(ctx)
	if err != nil {
		env.Log("error", "The leg's earlier operations could not be read.")
		return l.end("unknown", "could not read the leg's earlier operations", resolve.ErrorDetail("reading operations", err))
	}
	l.ops = ops
	earlier := false
	for _, op := range ops {
		if op.State == "intended" {
			l.pending[op.Name] = true
		}
		if op.Name == OpShiftAlias || op.Name == OpUpdateAlias || op.Name == OpRevertAlias {
			earlier = true
		}
	}
	if _, err := env.Resume(&sl.sc); err != nil {
		env.Log("error", "The checkpoint of an earlier attempt cannot be read.")
		return l.end("failed", "the checkpoint of an earlier attempt cannot be read", resolve.ErrorDetail("reading the checkpoint", err))
	}
	fresh := !earlier && sl.sc.Step == 0 && sl.sc.Reverting == nil
	if fresh && env.CancelRequested(ctx) {
		env.Log("warn", "Cancelled before anything was changed.")
		return l.end("cancelled", "cancelled before the alias was moved", "")
	}
	if out := sl.resolveVersions(); out != nil {
		return *out
	}
	if len(sl.active) == 0 {
		return sl.success() // every alias is on the target already
	}

	cfg, err := x.d.AWS(ctx, task.Run.AWSAccount, sl.targets[0].planned.Region, sessionPrefix+strconv.FormatInt(task.Run.ID, 10))
	if err != nil {
		env.Log("error", fmt.Sprintf("Could not get credentials for account %s.", task.Run.AWSAccount))
		return l.end("failed", "could not get credentials for account "+task.Run.AWSAccount, resolve.ErrorDetail("sign-in", err))
	}
	l.cl = x.d.Clients(cfg)
	sl.ev = x.d.Evaluator(l.cl.CloudWatch)

	if fresh {
		inPlace, out := sl.begin()
		if out != nil {
			return *out
		}
		if inPlace {
			return sl.success()
		}
	} else if sl.sc.Started.IsZero() {
		sl.sc.Started = x.d.Clock.Now()
		if len(ops) > 0 {
			sl.sc.Started = ops[0].At
		}
	}
	l.started = sl.sc.Started
	l.env = noCancelEnv{env}
	rev := *l
	sl.rev = &rev
	return sl.shift(fresh)
}

// resolveVersions fixes the version each function is shifted to: the plan's, or
// the one the lambda-deploy step of the run published. A takeover uses what the
// first attempt pinned.
func (s *shiftLeg) resolveVersions() *queue.Outcome {
	for _, t := range s.targets {
		switch {
		case s.sc.Versions[t.function] != "":
			t.new = s.sc.Versions[t.function]
		case t.planned.TargetVersion != "":
			t.new = t.planned.TargetVersion
		default:
			result, found, err := s.env.LegResult(s.ctx, t.planned.TargetStep, s.task.Leg.Service)
			if err != nil {
				s.env.Log("error", "The result of step "+t.planned.TargetStep+" could not be read.")
				return s.stopped("failed", "could not read the result of step "+t.planned.TargetStep+": nothing was changed", resolve.ErrorDetail("reading the result", err))
			}
			versions, err := PublishedVersions(result)
			if !found || err != nil || versions[t.function] == "" {
				short := fmt.Sprintf("step %s published no version of function %q: nothing was changed", t.planned.TargetStep, t.function)
				s.env.Log("error", short+".")
				return s.stopped("failed", short, "")
			}
			t.new = versions[t.function]
		}
		if t.new != t.old {
			s.active = append(s.active, t)
		}
	}
	return nil
}

// begin runs what comes before the first change of a fresh leg: the start
// check, the approval, the start check again, and the checkpoint. inPlace says
// every alias is on the new version already.
func (s *shiftLeg) begin() (inPlace bool, out *queue.Outcome) {
	inPlace, out = s.startCheck()
	if out != nil || inPlace {
		return inPlace, out
	}
	if s.step.Approvers != nil && !s.step.Approvers.Empty() {
		if s.x.d.Approvals == nil {
			s.env.Log("error", "There is no approval engine on this runner.")
			return false, s.stopped("failed", "no approval engine on this runner", "nothing was changed; this step asks for an approval")
		}
		verdict := taskleg.Approve(s.ctx, s.env, taskleg.ApprovalDeps{Waiter: s.x.d.Approvals, Clock: s.x.d.Clock, PollEvery: s.x.d.PollEvery},
			approval.Leg{RunID: s.task.Run.ID, LegID: s.task.Leg.ID},
			approval.Request{Key: shiftApprovalKey, From: *s.step.Approvers, Title: s.title(), Summary: s.summary()},
			nil, "the shift")
		if !verdict.Approved {
			return false, &verdict.Outcome
		}
		// The approval may have taken long: the aliases are read again.
		if inPlace, out = s.startCheck(); out != nil || inPlace {
			return inPlace, out
		}
	}
	// The timeout counts from the first change, after the approval.
	s.sc.Started = s.x.d.Clock.Now()
	s.sc.Versions = map[string]string{}
	for _, t := range s.targets {
		s.sc.Versions[t.function] = t.new
	}
	s.save()
	return false, nil
}

// startCheck reads every active alias: each must be on the old version alone
// (the shift can start) or all on the new version alone (nothing to do).
func (s *shiftLeg) startCheck() (inPlace bool, out *queue.Outcome) {
	onNew := 0
	for _, t := range s.active {
		live, err := s.readAlias(t.function, s.alias)
		if err != nil {
			return false, s.readFailed("start of the shift", "lambda:GetAlias", err)
		}
		switch {
		case live.version == t.old && !live.split:
		case live.version == t.new && !live.split:
			onNew++
		default:
			short := fmt.Sprintf("alias %q of function %q points at %s, not at version %s alone as planned: nothing was changed", s.alias, t.function, describeAlias(live), t.old)
			s.env.Log("error", short+".")
			return false, s.stopped("failed", short, "")
		}
	}
	if onNew > 0 && onNew < len(s.active) {
		short := "some aliases are on the new version already and others are not: nothing was changed; point them together with lambda-alias first"
		s.env.Log("error", short+".")
		return false, s.stopped("failed", short, "")
	}
	return onNew == len(s.active), nil
}

// shift is the forward path: moves, intervals, and the end. A leg that took
// over (not fresh) resumes where the operations and the checkpoint say.
func (s *shiftLeg) shift(fresh bool) queue.Outcome {
	if s.sc.Reverting != nil || s.hasOp(OpRevertAlias) {
		r := s.sc.Reverting
		if r == nil {
			r = &shiftReverting{State: "failed", Short: "an earlier attempt was putting the aliases back"}
		}
		return s.revert(r.State, r.Short, r.Detail)
	}
	resume := 1
	if !fresh {
		resume = max(s.sc.Step, s.highestStepOp(), 1)
	}
	for i := resume; i <= len(s.steps); i++ {
		percent := s.steps[i-1]
		if out := s.moveStep(i, percent); out != nil {
			return s.abort(*out)
		}
		if percent == 100 {
			return s.success()
		}
		if s.sc.Step != i || s.sc.StepStarted.IsZero() {
			s.sc.Step, s.sc.StepStarted = i, s.x.d.Clock.Now()
			s.save()
		}
		if out := s.interval(percent); out != nil {
			return *out
		}
	}
	return s.success()
}

// highestStepOp is the highest step an operation of this leg recorded a move for.
func (s *shiftLeg) highestStepOp() int {
	highest, at := 0, 2
	if s.multi {
		at = 3
	}
	for _, op := range s.ops {
		if op.Name != OpShiftAlias && op.Name != OpUpdateAlias {
			continue
		}
		if parts := strings.Split(op.Key, ":"); len(parts) > at {
			if m := shiftStepKey.FindStringSubmatch(parts[at]); m != nil {
				n, _ := strconv.Atoi(m[1])
				highest = max(highest, n)
			}
		}
	}
	return highest
}

func (s *shiftLeg) save() {
	if err := s.real.Checkpoint(s.ctx, s.sc); err != nil {
		s.env.Log("warn", "The checkpoint could not be saved.")
	}
}

func (s *shiftLeg) suffix(t *shiftTarget, tail string) string {
	if s.multi {
		return ":" + t.function + tail
	}
	return tail
}

func onlyWeightOn(weights map[string]float64, version string) bool {
	return len(weights) == 1 && weights[version] > 0
}

func describeAlias(a aliasState) string {
	if !a.split {
		return "version " + a.version
	}
	var parts []string
	for _, version := range slices.Sorted(maps.Keys(a.weights)) {
		parts = append(parts, fmt.Sprintf("%s at %.4g%%", version, a.weights[version]*100))
	}
	return "version " + a.version + " with " + strings.Join(parts, ", ")
}

// moveStep moves every active function to percent, one after the other. A
// returned outcome is why a move was not made (the caller reverts).
func (s *shiftLeg) moveStep(i, percent int) *queue.Outcome {
	for _, t := range s.active {
		if s.real.CancelRequested(s.ctx) {
			s.env.Log("warn", "A cancel was requested.")
			return &queue.Outcome{State: "cancelled", FailureShort: fmt.Sprintf("cancelled before the move to %d%%", percent)}
		}
		if out := s.moveOne(t, i, percent); out != nil {
			return out
		}
	}
	if percent < 100 {
		s.env.Log("info", fmt.Sprintf("Every alias is at %d%% on the new version.", percent))
	}
	return nil
}

// moveOne makes one function's move of step i (the weights, or the last move).
func (s *shiftLeg) moveOne(t *shiftTarget, i, percent int) *queue.Outcome {
	l := s.leg
	l.keySuffix = s.suffix(t, ":s"+strconv.Itoa(i))
	planned := t.planned
	l.plan.Lambda = &planned // the failure texts of change name the alias from it
	name, label := OpShiftAlias, fmt.Sprintf("move of the alias of %s to %d%%", t.function, percent)
	intent := map[string]any{"function": t.function, "region": planned.Region, "alias": s.alias, "from": t.old, "to": t.new, "percent": percent}
	if percent == 100 {
		name, label = OpUpdateAlias, fmt.Sprintf("move of the alias of %s to version %s", t.function, t.new)
		intent = map[string]any{"function": t.function, "region": planned.Region, "alias": s.alias, "from": t.old, "to": t.new}
	}
	var todoSeen, called bool
	needed := func() (bool, error) {
		live, err := l.readAlias(t.function, s.alias)
		if err != nil {
			return false, err
		}
		todoSeen = false
		switch {
		case percent == 100 && live.version == t.new && !live.split:
			return false, nil
		case live.version != t.old || (live.split && !onlyWeightOn(live.weights, t.new)):
			return false, errAliasMoved
		case percent < 100 && live.split && live.weights[t.new] == float64(percent)/100:
			return false, nil
		}
		todoSeen = true
		return true, nil
	}
	call := func(ctx context.Context) (any, error) {
		called = true
		input := l.routingInput(t.function, s.alias, t.new, nil)
		if percent < 100 {
			input = l.routingInput(t.function, s.alias, t.old, map[string]float64{t.new: float64(percent) / 100})
		}
		_, err := l.cl.Lambda.UpdateAlias(ctx, input, singleAttempt)
		return map[string]any{"version": t.new, "percent": percent}, err
	}
	if _, out := l.change(1, name, label, "lambda:UpdateAlias", intent, needed, call); out != nil {
		failed := *out
		failed.FailureShort = fmt.Sprintf("the move of %s to %d%% failed: %s", t.function, percent, out.FailureShort)
		return &failed
	}
	delete(l.pending, name) // an earlier attempt's unanswered move is settled by the read
	if todoSeen && !called {
		// The move is recorded as made, yet the alias is not where it left it.
		short := fmt.Sprintf("alias %q of function %q is not where this run moved it", s.alias, t.function)
		l.env.Log("error", short+".")
		return l.stopped("failed", short, "")
	}
	return nil
}

// abort reverts after a move that was not made.
func (s *shiftLeg) abort(out queue.Outcome) queue.Outcome {
	if s.ctx.Err() != nil {
		return out // the lease is gone: the next attempt finishes or reverts
	}
	state := "failed"
	if out.State == "cancelled" {
		state = "cancelled"
	}
	return s.revert(state, out.FailureShort, out.FailureDetail)
}

// interval waits out the interval of the step just moved to percent, reading
// the alarms at every poll and judging the new version at the end. A returned
// outcome ends the leg (the aliases are already back, or the runner stopped).
func (s *shiftLeg) interval(percent int) *queue.Outcome {
	clock := s.x.d.Clock
	start := s.sc.StepStarted
	end := start.Add(s.every)
	judgeAt := end
	metrics := s.check != nil && (s.check.MaxErrorRate != nil || s.check.MaxThrottles != nil || s.check.MaxP99Ms != nil || s.check.MaxIteratorAgeMs != nil)
	if metrics {
		judgeAt = end.Add(spec.LambdaMetricsLag)
	}
	alarms := s.check != nil && len(s.check.Alarms) > 0
	s.env.Log("info", fmt.Sprintf("Waiting %s at %d%%.", s.every, percent))
	var evalErr error // why the last poll could not judge
	revert := func(state, short, detail string) *queue.Outcome {
		out := s.revert(state, short, detail)
		return &out
	}
	for {
		if s.real.CancelRequested(s.ctx) {
			s.env.Log("warn", "A cancel was requested.")
			return revert("cancelled", fmt.Sprintf("cancelled at %d%%", percent), "")
		}
		now := clock.Now()
		if now.Sub(s.sc.Started) > s.timeout {
			if evalErr != nil {
				return revert("failed", fmt.Sprintf("the check could not be evaluated at %d%%: CloudWatch could not be read before the timeout of %s", percent, s.timeout), resolve.ErrorDetail("CloudWatch", evalErr))
			}
			return revert("failed", fmt.Sprintf("timed out after %s at %d%%", s.timeout, percent), "")
		}
		due := !now.Before(judgeAt)
		evalErr = nil
		if alarms {
			verdict, err := s.ev.Alarms(s.ctx, *s.check)
			switch {
			case err != nil:
				evalErr = err
				s.env.Log("warn", "The alarms could not be read; trying again.")
			case !verdict.Passed():
				return revert("failed", fmt.Sprintf("an alarm of the check fired at %d%%: %s", percent, strings.Join(verdict.Failures, "; ")), "")
			}
		}
		if due && metrics && evalErr == nil {
			for _, t := range s.active {
				target := lambdametrics.Target{Function: t.function, Qualifier: s.alias, ExecutedVersion: t.new}
				verdict, err := s.ev.Metrics(s.ctx, target, *s.check, start, end)
				if err != nil {
					evalErr = err
					s.env.Log("warn", "The metrics could not be read; trying again.")
					break
				}
				if !verdict.Passed() {
					return revert("failed", fmt.Sprintf("check failed on %s at %d%%: %s", t.function, percent, strings.Join(verdict.Failures, "; ")), "")
				}
			}
		}
		if due && evalErr == nil {
			if s.check != nil {
				s.env.Log("ok", fmt.Sprintf("The check passed at %d%%.", percent))
			}
			return nil
		}
		wait := s.gap
		if !due {
			wait = min(wait, judgeAt.Sub(now))
		}
		if err := clock.Sleep(s.ctx, wait); err != nil {
			s.env.Log("warn", "Stopped while waiting; the next attempt carries on.")
			return s.stopped("unknown", fmt.Sprintf("stopped while waiting at %d%%; the next attempt finishes or reverts the shift", percent), "")
		}
	}
}

// revert puts every active alias back on the old version alone, then ends the
// leg as state (failed or cancelled) with the reason and what became of each
// alias. A revert that cannot be confirmed ends unknown.
func (s *shiftLeg) revert(state, reason, detail string) queue.Outcome {
	s.sc.Reverting = &shiftReverting{State: state, Short: reason, Detail: detail}
	s.save()
	s.env.Log("warn", "Putting the aliases back on the old version: "+reason+".")
	var back, kept, unconfirmed []string
	var firstFailure *queue.Outcome
	for _, t := range s.active {
		left, out := s.revertOne(t)
		switch {
		case out != nil:
			unconfirmed = append(unconfirmed, t.function)
			if firstFailure == nil {
				firstFailure = out
			}
		case left != "":
			kept = append(kept, fmt.Sprintf("%s (%s)", t.function, left))
		default:
			back = append(back, t.function)
		}
	}
	if len(unconfirmed) > 0 {
		short := fmt.Sprintf("%s; the alias of %s could not be put back (%s): check it and put it back with lambda-alias", reason, strings.Join(unconfirmed, ", "), firstFailure.FailureShort)
		s.env.Log("error", short+".")
		return s.end("unknown", short, firstFailure.FailureDetail)
	}
	if len(kept) == 0 {
		// Every alias is confirmed back on the old version: an earlier attempt's
		// unanswered move is settled, so the leg ends failed, not unknown.
		delete(s.pending, OpShiftAlias)
		delete(s.pending, OpUpdateAlias)
	}
	short := reason
	switch {
	case len(back) > 0 && !s.multi:
		short += fmt.Sprintf("; alias %s of %s was put back on version %s", s.alias, back[0], s.active[0].old)
	case len(back) > 0:
		short += fmt.Sprintf("; the aliases of %s were put back on their old versions", strings.Join(back, ", "))
	}
	if len(kept) > 0 {
		short += "; left as it is: " + strings.Join(kept, ", ")
	}
	level := "error"
	if state == "cancelled" {
		level = "warn"
	}
	s.env.Log(level, short+".")
	return s.end(state, short, detail)
}

// revertOne puts one alias back. left is "" when it was put back (or was on
// the old version alone already), and where the alias is when somebody moved it
// to another version and it was left as it is. An outcome means the revert
// could not be made or confirmed.
func (s *shiftLeg) revertOne(t *shiftTarget) (left string, out *queue.Outcome) {
	l := s.rev
	l.keySuffix = s.suffix(t, ":revert")
	planned := t.planned
	l.plan.Lambda = &planned
	needed := func() (bool, error) {
		live, err := l.readAlias(t.function, s.alias)
		if err != nil {
			return false, err
		}
		switch {
		case live.version == t.old && !live.split:
			return false, nil
		case live.version == t.old && onlyWeightOn(live.weights, t.new), live.version == t.new && !live.split:
			return true, nil
		}
		left = "now at " + describeAlias(live)
		return false, nil
	}
	call := func(ctx context.Context) (any, error) {
		_, err := l.cl.Lambda.UpdateAlias(ctx, l.routingInput(t.function, s.alias, t.old, nil), singleAttempt)
		return map[string]string{"version": t.old}, err
	}
	intent := map[string]string{"function": t.function, "region": planned.Region, "alias": s.alias, "from": t.new, "to": t.old}
	if _, out := l.change(1, OpRevertAlias, "move of the alias of "+t.function+" back", "lambda:UpdateAlias", intent, needed, call); out != nil {
		return "", out
	}
	delete(l.pending, OpRevertAlias)
	return left, nil
}

// success ends the leg: every alias is on the new version alone.
func (s *shiftLeg) success() queue.Outcome {
	res := Result{Alias: s.alias, Region: s.targets[0].planned.Region}
	out := s.end("succeeded", "", "")
	if !s.multi {
		t := s.targets[0]
		res.Function, res.Version, res.PreviousVersion = t.function, t.new, t.old
		out.Outputs = map[string]string{"version": t.new, "previous": t.old}
	} else {
		versions := make([]string, 0, len(s.targets))
		for _, t := range s.targets {
			res.Functions = append(res.Functions, FunctionResult{Function: t.function, Alias: s.alias, Version: t.new, PreviousVersion: t.old, State: "succeeded"})
			key, _ := json.Marshal(t.function)
			value, _ := json.Marshal(t.new)
			versions = append(versions, string(key)+":"+string(value))
		}
		out.Outputs = map[string]string{"versions": "{" + strings.Join(versions, ",") + "}"}
	}
	out.Result, _ = json.Marshal(res)
	s.env.Log("ok", "Every alias is on the new version.")
	return out
}

func (s *shiftLeg) title() string {
	var names []string
	for _, t := range s.active {
		names = append(names, fmt.Sprintf("%s (version %s to %s)", t.function, t.old, t.new))
	}
	return fmt.Sprintf("Shift alias %s of %s gradually", s.alias, strings.Join(names, ", "))
}

func (s *shiftLeg) summary() string {
	var percents []string
	for _, p := range s.steps {
		percents = append(percents, strconv.Itoa(p)+"%")
	}
	lines := []string{fmt.Sprintf("Traffic moves to the new version in steps of %s, %s apart.", strings.Join(percents, ", "), s.every)}
	if s.check != nil {
		lines = append(lines, "The new version is checked during each interval; a failed check, an alarm or the timeout puts the alias back.")
	} else {
		lines = append(lines, "There is no check: the alias moves on after each interval.")
	}
	return strings.Join(lines, "\n")
}

// shiftStepParameters reads the step from the run's job snapshot; the zero step
// when it cannot be found.
func shiftStepParameters(snapshot []byte, name string) spec.Step {
	var job spec.Job
	if json.Unmarshal(snapshot, &job) != nil {
		return spec.Step{}
	}
	for _, step := range job.AllSteps() {
		if step.Name == name {
			return step
		}
	}
	return spec.Step{}
}
