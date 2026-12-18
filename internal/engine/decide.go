package engine

import (
	"encoding/json"
	"fmt"
	"regexp"
	"slices"
	"sort"
	"strings"
	"time"

	"github.com/rcss-labs/yumdrake/internal/notify"
	"github.com/rcss-labs/yumdrake/internal/spec"
	"github.com/rcss-labs/yumdrake/internal/store"
)

// View is everything Decide may look at: no database, no clock.
type View struct {
	Run   store.Run
	Steps []store.RunStep
	Legs  []store.Leg // every leg of the run
	// LocksHeld reports whether the run currently holds its locks.
	LocksHeld bool
	// IntendedLegs holds the ids of legs that have an operation in the intended
	// state: a change may have been made and its outcome is not recorded.
	IntendedLegs map[int64]bool
	// Frozen is a non-empty reason when a freeze blocks the run's job in its
	// environment. Only filled for queued runs.
	Frozen string
	// OutsideWindow is a non-empty wait reason (it starts with
	// changewindow.ReasonPrefix) when the run's change windows are closed and no
	// confirmed emergency start lets it through. A freeze is reported first.
	// Only filled for queued runs.
	OutsideWindow string
	// RequesterProblem is non-empty when a queued run's requester may no
	// longer run it (permission removed, or disabled): the reason to end it with.
	RequesterProblem string
	// RequiresProblem is non-empty when a queued run's pinned job has requires
	// entries that its own legs no longer meet: the lines of the refusal joined
	// with "; ", the reason to end it with. Only filled for queued runs.
	RequiresProblem string
	// ForeignApprovalRequired is true when the run's pinned job and inventory
	// show it changes an AWS account with an environment that needs approval.
	// The view builder recomputes it, so a run stored before that rule
	// existed (approval_required false) still waits for approval. Only filled
	// for an auto-starting resolving run, where it decides the next state.
	ForeignApprovalRequired bool
	// RunningInEnv and RunningInAccount count legs of OTHER runs that are
	// queued, claimed or running.
	RunningInEnv, RunningInAccount int
	// RunningInOtherAccounts counts the same legs per AWS account other than the
	// run's own, for the accounts its steps change (RunStep.ChangedAccounts): a
	// leg counts against its run's account and against every account its step
	// changes.
	RunningInOtherAccounts map[string]int
	Limits                 Limits
	// Now is the time a leg waiting for its next try is compared against.
	Now time.Time
	// DBNow is the database's time, the clock that stamps the finish of a leg a
	// runner ended; the batch wait is compared against it. Zero means use Now.
	DBNow time.Time
	// Children says how the run each running run-job leg started stands, by the
	// id of the leg. Only filled for a run that has such a leg.
	Children map[int64]ChildState
	// StepApprovals is the request of each running approval leg, by the id of the leg.
	StepApprovals map[int64]store.StepApproval
}

// batchNow is the clock the batch wait is compared with: the database's, which
// stamps a runner's finish, or Now when the view carries none.
func (v View) batchNow() time.Time {
	if v.DBNow.IsZero() {
		return v.Now
	}
	return v.DBNow
}

// ChildState is how the run a run-job leg started stands: what Decide needs to
// end the leg when the child ends.
type ChildState struct {
	RunID            int64
	Job              string
	State, EndReason string
}

// Limits caps the legs in flight. A value of 0 or less means no limit.
//
// The limits are soft across orchestrators: two orchestrators advancing two
// runs of one environment or account at the same moment each see the other's
// legs as they were before the transaction, so the total may overshoot
// transiently. There is deliberately no extra advisory lock; the overshoot is
// bounded by the number of concurrently advancing runs and corrects itself as
// legs finish.
type Limits struct{ PerEnvironment, PerAccount int }

// RunQuotas cap the runs that have been asked for but have not started
// executing steps (see store.OpenRunStates). Zero means the default.
type RunQuotas struct{ PerUser, PerEnvironment int }

// Decision is what Advance should apply to a run in one transaction.
type Decision struct {
	QueueLegs, SkipLegs, CancelLegs []int64
	// LegSkips are pending legs of a batched step that an earlier wave stopped:
	// each is skipped with the reason it carries. BatchStops hold the run log line
	// for each step they belong to, written once and only when a skip moved.
	LegSkips   []LegSkip
	BatchStops []BatchStop
	// PostLegs are ready legs of actions the orchestrator carries out itself
	// (slack-message): they are settled in the decision's transaction instead of
	// being queued for a runner, and take no runner capacity.
	PostLegs            []int64
	MarkCancelRequested []int64 // in-flight legs to flag
	// StartChildLegs are ready run-job legs: Advance creates the run each starts,
	// in the decision's transaction. SettleChildLegs end the run-job legs whose
	// child has ended. CancelChildLegs are run-job legs whose child is to be
	// cancelled because the leg timed out, with the reason the leg ends with.
	StartChildLegs []int64
	// OpenApprovalLegs are ready approval legs: Advance opens the request each
	// asks for and sets the leg running. SettleApprovalLegs end the approval legs
	// whose request ended.
	OpenApprovalLegs    []int64
	SettleApprovalLegs  []ApprovalSettlement
	SettleChildLegs     []ChildSettlement
	CancelChildLegs     []ChildCancel
	CreateRevalidateLeg bool
	TryAcquireLocks     bool
	// NewState and WaitReason: "" means unchanged. For a queued run, Advance
	// applies NewState and CreateRevalidateLeg only if the locks were acquired.
	// Advance clears the run's WaitReason whenever NewState is set (unless
	// WaitReason is also set), so a stale reason such as a freeze never
	// outlives the state it explained.
	NewState, WaitReason string
	// ClearWaitReason empties the run's wait reason without a state change (a
	// reason Decide set earlier, such as waiting for capacity, no longer holds).
	ClearWaitReason bool
	// Reason says in plain words why NewState was chosen when it is a final
	// state that needs explaining (for example a resolve that ended unknown).
	Reason       string
	ReleaseLocks bool
	// FailUnauthorized asks Advance to audit the failure as run.fail_unauthorized.
	FailUnauthorized bool
	// FailRequires asks Advance to audit the failure as run.fail_requires.
	FailRequires bool
	// RetryLegs are failed legs of steps with tries left: each is reset to a
	// clean pending leg that waits for its next try. GiveUpLegs are legs that
	// failed their last try.
	RetryLegs  []LegRetry
	GiveUpLegs []LegGiveUp
	// StartFailureSteps says the run would end failed and has steps to run
	// first: Advance records that they were released (once), and the legs this
	// decision queues are the first of them.
	StartFailureSteps bool
	// StartPhase is the phase whose steps this decision releases (the phase
	// constants of package store); "" when it releases none. StartFailureSteps is
	// true exactly when it is PhaseOnFailure.
	StartPhase string
	// RestoreAutomatically asks Advance to create the restore run of the job's
	// on_failure.restore in the transaction that ends the run as failed.
	RestoreAutomatically bool
}

// ChildSettlement says a run-job leg ends because its child ended: the leg's new
// state (succeeded, failed or cancelled), the reason, and the fixed outputs.
type ChildSettlement struct {
	LegID   int64
	State   string
	Reason  string
	Outputs map[string]string
	// Detail is, for a child that succeeded with warnings, the reason it gave.
	Detail string
}

// ChildCancel says the child of a run-job leg is to be cancelled and why the leg
// then ends failed.
type ChildCancel struct {
	LegID   int64
	ChildID int64
	Reason  string
}

// ChildReconcileText is the wait reason of a run whose run-job leg waits for a
// child that needs reconciliation.
func ChildReconcileText(childID int64) string {
	return fmt.Sprintf("a run it started needs reconciliation: #%d", childID)
}

const childReconcilePrefix = "a run it started needs reconciliation: #"

// FailureStepsText is the wait reason of a run while it runs the steps of the
// job's on_failure block.
const FailureStepsText = "Running the steps for a run that failed or partly failed"

// FinishedRunStepsText is the wait reason of a run while it runs the steps of
// the job's on_success or always block.
const FinishedRunStepsText = "Running the steps for a finished run"

// AlwaysDidNotRunNote ends the end reason of a run that a person cancelled while
// the steps of its outcome ran, when its always steps were left unrun.
const AlwaysDidNotRunNote = notify.AlwaysDidNotRunNote

// FailedAfterwardsPrefix starts the end reason of a run whose steps all
// succeeded and that ends failed because a step of on_success or always failed;
// the names of the steps follow.
const FailedAfterwardsPrefix = "Failed afterwards: "

// LegRetry says a failed leg gets another try.
type LegRetry struct {
	LegID int64
	// Try is the try that failed; the leg moves to Try+1 of Of.
	Try, Of int
	Wait    time.Duration
	Reason  string
}

// LegGiveUp says a leg failed its last of Of tries.
type LegGiveUp struct {
	LegID   int64
	Try, Of int
}

// GiveUpPrefix starts the failure reason of a leg that used all its tries.
func GiveUpPrefix(tries int) string { return fmt.Sprintf("after %d tries: ", tries) }

const (
	legPending   = "pending"
	legQueued    = "queued"
	legClaimed   = "claimed"
	legRunning   = "running"
	legSucceeded = "succeeded"
	legFailed    = "failed"
	legSkipped   = "skipped"
	legCancelled = "cancelled"
	legUnknown   = "unknown"
)

func legSettled(state string) bool {
	switch state {
	case legSucceeded, legFailed, legSkipped, legCancelled, legUnknown:
		return true
	}
	return false
}

func legActive(state string) bool {
	return state == legQueued || state == legClaimed || state == legRunning
}

func isFinalRunState(state string) bool {
	switch state {
	case "succeeded", "partially_succeeded", "failed", "cancelled", "rejected", "expired", "invalidated":
		return true
	}
	return false
}

// Decide computes a run's next transitions. It is pure and never changes v.
func Decide(v View) Decision {
	v, children := settleChildren(v)
	v, approvals := settleApprovals(v)
	d := decide(v)
	d.SettleApprovalLegs = approvals
	d.SettleChildLegs, d.CancelChildLegs = children.settled, children.cancel
	children.explain(v, &d)
	if v.Run.State == "running" && v.Run.CancelRequestedAt == nil && v.Run.CancelRequestedBy == nil {
		return d // decideRunning tells the tries itself, as it is the only state that retries
	}
	// In every other state a failed leg is never tried again, so a retried leg
	// that failed is final: its reason says how many tries it had.
	d.GiveUpLegs = append(d.GiveUpLegs, finalFailures(v)...)
	return d
}

// finalFailures are the failed legs of a retried step that have used more than
// one try and are not going to get another, whose reason does not yet say so.
func finalFailures(v View) []LegGiveUp {
	retried := map[int64]bool{}
	for _, s := range v.Steps {
		if s.RetryAttempts > 0 {
			retried[s.ID] = true
		}
	}
	var out []LegGiveUp
	for _, l := range v.Legs {
		if l.Kind == "step" && l.State == legFailed && l.StepID != nil && retried[*l.StepID] && l.Try > 1 && !hasGiveUpPrefix(l.FailureShort) {
			out = append(out, LegGiveUp{LegID: l.ID, Try: l.Try, Of: l.Try})
		}
	}
	return out
}

var giveUpPrefixPattern = regexp.MustCompile(`^after \d+ tries: `)

func hasGiveUpPrefix(reason string) bool { return giveUpPrefixPattern.MatchString(reason) }

func decide(v View) Decision {
	cancelRequested := v.Run.CancelRequestedAt != nil || v.Run.CancelRequestedBy != nil

	switch state := v.Run.State; {
	case isFinalRunState(state):
		return Decision{}

	case state == "resolving":
		if cancelRequested {
			return cancelBeforeStart(v)
		}
		return decideResolving(v)

	case state == "planned", state == "waiting_approval":
		if cancelRequested {
			return cancelBeforeStart(v)
		}
		return Decision{}

	case state == "queued":
		if cancelRequested {
			return cancelBeforeStart(v)
		}
		if v.RequesterProblem != "" {
			return Decision{NewState: "failed", Reason: v.RequesterProblem, FailUnauthorized: true, ReleaseLocks: v.LocksHeld}
		}
		if v.RequiresProblem != "" {
			// Unlike a freeze, the run does not wait: nothing says the missing run will ever come, and a
			// run that sits in the queue and starts by itself days later is a surprise.
			return Decision{NewState: "failed", Reason: v.RequiresProblem, FailRequires: true, ReleaseLocks: v.LocksHeld}
		}
		if v.Frozen != "" {
			var d Decision
			if reason := "frozen: " + v.Frozen; reason != v.Run.WaitReason {
				d.WaitReason = reason
			}
			return d
		}
		if v.OutsideWindow != "" {
			var d Decision
			if v.OutsideWindow != v.Run.WaitReason {
				d.WaitReason = v.OutsideWindow
			}
			return d
		}
		return Decision{TryAcquireLocks: true, NewState: "running", CreateRevalidateLeg: true}

	case state == "running":
		if cancelRequested {
			if allSettled(v.Legs) {
				return finish(v, true)
			}
			d := stopLegs(v)
			d.NewState = "cancelling"
			return d
		}
		return decideRunning(v)

	case state == "cancelling":
		if allSettled(v.Legs) {
			return finish(v, true)
		}
		return stopLegs(v)

	case state == "needs_reconciliation":
		return decideReconciling(v, cancelRequested)
	}
	return Decision{}
}

// latestLeg returns the leg of the given kind with the highest id.
func latestLeg(legs []store.Leg, kind string) (store.Leg, bool) {
	var found store.Leg
	ok := false
	for _, l := range legs {
		if l.Kind == kind && (!ok || l.ID > found.ID) {
			found, ok = l, true
		}
	}
	return found, ok
}

func allSettled(legs []store.Leg) bool {
	for _, l := range legs {
		if !legSettled(l.State) {
			return false
		}
	}
	return true
}

func anyUnknown(legs []store.Leg) bool {
	for _, l := range legs {
		if l.State == legUnknown {
			return true
		}
	}
	return false
}

// stopLegs cancels every pending leg and every queued leg without an intended
// operation, and flags every claimed or running leg, and every queued leg with
// an intended operation, that is not flagged yet. Nothing is queued.
//
// A queued leg with an intended operation may have changed something whose
// outcome nobody knows (the runner died and the sweep requeued it). Settling it
// as cancelled would end the run and release its locks with the outcome still
// uncertain, so it stays queued, flagged: a runner claims it, reconciles and
// settles it as succeeded, failed or unknown. A queued leg without one (never
// claimed, or claimed and released or lost before its first operation) has
// changed nothing, whatever its attempt count, and is cancelled directly so no
// executor runs for it.
func stopLegs(v View) Decision {
	return stopLegsWith(v, true)
}

// stopLegsWith is stopLegs; reconcileAttempted false cancels every queued leg
// whatever its operations, for a run that has not started running and so has
// made no external change (its only leg is the read-only resolve).
func stopLegsWith(v View, reconcileAttempted bool) Decision {
	var d Decision
	for _, l := range v.Legs {
		switch {
		case l.State == legPending, l.State == legQueued && (!v.IntendedLegs[l.ID] || !reconcileAttempted):
			d.CancelLegs = append(d.CancelLegs, l.ID)
		case l.State == legQueued, l.State == legClaimed, l.State == legRunning:
			if !l.CancelRequested {
				d.MarkCancelRequested = append(d.MarkCancelRequested, l.ID)
			}
		}
	}
	return d
}

// cancelBeforeStart handles a cancel request in a state before running: the
// run is cancelled and its legs are stopped. No locks are held yet, but the
// release is requested if they somehow are.
func cancelBeforeStart(v View) Decision {
	d := stopLegsWith(v, false)
	d.NewState = "cancelled"
	d.ReleaseLocks = v.LocksHeld
	return d
}

func decideResolving(v View) Decision {
	resolve, ok := latestLeg(v.Legs, "resolve")
	if !ok {
		return Decision{}
	}
	switch resolve.State {
	case legPending:
		return Decision{QueueLegs: []int64{resolve.ID}}
	case legSucceeded:
		switch {
		case !v.Run.AutoStart:
			return Decision{NewState: "planned"}
		case v.Run.ApprovalRequired || v.ForeignApprovalRequired:
			return Decision{NewState: "waiting_approval"}
		default:
			return Decision{NewState: "queued"}
		}
	case legUnknown:
		return Decision{NewState: "failed", Reason: "the resolve step's outcome could not be determined; nothing was changed"}
	case legFailed, legSkipped, legCancelled:
		return Decision{NewState: "failed"}
	}
	return Decision{} // claimed or running: wait
}

// RevalidateDriftReason is the short failure reason of a revalidate leg that
// found the targets changed since planning. Any other failed revalidate leg
// could not re-check the targets, which is not drift.
const RevalidateDriftReason = "changed since planning"

// RevalidateCouldNotCheckReason starts the short failure reason of a
// revalidate leg that could not tell whether the targets changed.
const RevalidateCouldNotCheckReason = "could not re-check the targets"

func couldNotCheckReason(short string) string {
	if strings.HasPrefix(short, RevalidateCouldNotCheckReason) {
		return short
	}
	if short == "" {
		return RevalidateCouldNotCheckReason
	}
	return RevalidateCouldNotCheckReason + ": " + short
}

func decideRunning(v View) Decision {
	revalidate, ok := latestLeg(v.Legs, "revalidate")
	if !ok {
		return Decision{} // Advance creates it in the same transaction that starts the run
	}
	switch revalidate.State {
	case legPending:
		return Decision{QueueLegs: []int64{revalidate.ID}}
	case legQueued, legClaimed, legRunning:
		return Decision{}
	case legUnknown:
		// Keep the locks; the pending step legs will never run.
		d := stopLegs(v)
		d.NewState = "needs_reconciliation"
		return d
	case legFailed, legSkipped, legCancelled:
		// Nothing ran. Pending legs will never run.
		d := stopLegs(v)
		d.ReleaseLocks = true
		if revalidate.State == legFailed && revalidate.FailureShort != RevalidateDriftReason {
			// The targets could not be re-checked: that is not drift, so the
			// plan may still be valid, but this run cannot go on.
			d.NewState = "failed"
			d.Reason = couldNotCheckReason(revalidate.FailureShort)
			return d
		}
		d.NewState = "invalidated"
		return d
	}
	// A failed leg whose step has tries left is not settled: it waits for its
	// next try, so dependents neither start nor are skipped and the run does
	// not end. The view Decide goes on with shows it as the pending leg it is
	// about to become.
	retries, giveUps, legs := planRetries(v)
	v.Legs = legs
	var d Decision
	if allSettled(decidingLegs(v)) {
		d = finish(v, false)
	} else {
		d = scheduleStepLegs(v)
	}
	d.RetryLegs, d.GiveUpLegs = retries, giveUps
	return d
}

// planRetries finds the failed step legs that have tries left and those that
// failed their last try without it being recorded in their reason yet. The
// returned legs are v.Legs with each retried leg replaced by its next state:
// pending, on the next try, ready at the end of its wait.
func planRetries(v View) (retries []LegRetry, giveUps []LegGiveUp, legs []store.Leg) {
	attempts := map[int64]store.RunStep{}
	for _, s := range v.Steps {
		if s.RetryAttempts > 0 {
			attempts[s.ID] = s
		}
	}
	if len(attempts) == 0 {
		return nil, nil, v.Legs
	}
	legs = make([]store.Leg, len(v.Legs))
	copy(legs, v.Legs)
	for i, l := range legs {
		if l.Kind != "step" || l.State != legFailed || l.StepID == nil {
			continue
		}
		step, ok := attempts[*l.StepID]
		if !ok {
			continue
		}
		switch {
		case l.Try < step.RetryAttempts:
			retries = append(retries, LegRetry{LegID: l.ID, Try: l.Try, Of: step.RetryAttempts, Wait: step.RetryWait, Reason: l.FailureShort})
			next := v.Now.Add(step.RetryWait)
			legs[i].State, legs[i].Try, legs[i].RetryAt = legPending, l.Try+1, &next
		case !hasGiveUpPrefix(l.FailureShort):
			giveUps = append(giveUps, LegGiveUp{LegID: l.ID, Try: l.Try, Of: step.RetryAttempts})
		}
	}
	return retries, giveUps, legs
}

// afterStepPhases maps the id of each of the run's steps that belongs to a block
// running after the ordinary steps (on_failure, on_success or always) to its
// phase. It is nil when the run has none.
func afterStepPhases(steps []store.RunStep) map[int64]string {
	var phases map[int64]string
	for _, s := range steps {
		if s.Phase != "" && s.Phase != store.PhaseRun {
			if phases == nil {
				phases = map[int64]string{}
			}
			phases[s.ID] = s.Phase
		}
	}
	return phases
}

// isAfterLeg says the leg is a step leg of one of the blocks after the run.
func isAfterLeg(l store.Leg, after map[int64]string) bool {
	if l.Kind != "step" || l.StepID == nil {
		return false
	}
	_, ok := after[*l.StepID]
	return ok
}

// phaseReleased says the run has started the steps of the phase.
func phaseReleased(v View, phase string) bool { return v.Run.PhaseStartedAt(phase) != nil }

// isHeld says the leg belongs to a phase the run has not released: it waits,
// never runs, and is skipped when the run ends without releasing it.
func isHeld(v View, l store.Leg, after map[int64]string) bool {
	if l.Kind != "step" || l.StepID == nil {
		return false
	}
	phase, ok := after[*l.StepID]
	return ok && !phaseReleased(v, phase)
}

// decidingLegs are the legs whose states decide whether the run is finished:
// every leg, except that the legs of a phase after the run count only once the
// phase has been released (before that they wait, held back, and never block the
// end of the run).
func decidingLegs(v View) []store.Leg {
	after := afterStepPhases(v.Steps)
	if len(after) == 0 {
		return v.Legs
	}
	legs := make([]store.Leg, 0, len(v.Legs))
	for _, l := range v.Legs {
		if !isHeld(v, l, after) {
			legs = append(legs, l)
		}
	}
	return legs
}

// heldLegs are the pending legs of phases that were never released and so will
// never run once the run ends some other way: they are skipped.
func heldLegs(v View) []int64 {
	return heldLegsOf(v, nil)
}

// heldLegsOf is heldLegs limited to the given phases (all of them when none).
func heldLegsOf(v View, phases []string) []int64 {
	after := afterStepPhases(v.Steps)
	var ids []int64
	for _, l := range v.Legs {
		if l.State != legPending || !isHeld(v, l, after) {
			continue
		}
		if len(phases) > 0 && !slices.Contains(phases, after[*l.StepID]) {
			continue
		}
		ids = append(ids, l.ID)
	}
	return ids
}

// restoresOnFailure says whether a failed deploy run restores itself: its job
// asks for it. A restore run never does, whatever the job it belongs to says.
func restoresOnFailure(run store.Run) bool {
	if run.Kind != "deploy" {
		return false
	}
	var job spec.Job
	if err := json.Unmarshal(run.JobSnapshot, &job); err != nil {
		return false
	}
	return job.RestoresOnFailure()
}

// finish applies the result precedence to a run whose legs are all settled
// (the legs that decide, see decidingLegs).
//
// The ordinary legs give the outcome the run would end in. Before it ends, the
// run releases the steps that run after it: on_success when it would end
// succeeded, on_failure when it would end failed or partially_succeeded, then
// always, one phase at a time and each only when the one before it has settled.
// A cancelled run releases none; a leg still unknown holds the run back.
func finish(v View, cancelRequested bool) Decision {
	legs := decidingLegs(v)
	after := afterStepPhases(v.Steps)
	switch {
	case anyUnknown(legs):
		return Decision{NewState: "needs_reconciliation"} // keeps its locks
	case !v.Run.AnyPhaseStarted() && cancelRequested:
		return Decision{NewState: "cancelled", ReleaseLocks: true, SkipLegs: heldLegs(v)}
	}
	allowed := allowedStepIDs(v.Steps)
	end := ordinaryOutcome(legs, after, allowed)
	if !cancelRequested {
		if phase := nextPhase(v, end); phase != "" {
			return startPhase(v, phase, end)
		}
	}
	if v.Run.AnyPhaseStarted() {
		// The run's after-steps have run (or were cancelled): it ends in the state
		// its ordinary legs give it, whatever happened since, a cancel included.
		return endAfterSteps(v, after, end, cancelRequested)
	}
	if end == "succeeded" { // also a run with no step legs
		d := Decision{NewState: "succeeded", ReleaseLocks: true, SkipLegs: heldLegs(v)}
		// A run whose only failures were allowed says so: it is not a plain success.
		if warnings := AllowedFailures(v.Steps, legs); len(warnings) > 0 {
			d.Reason = AllowedWarningsReason(warnings)
		}
		return d
	}
	return Decision{NewState: end, ReleaseLocks: true, SkipLegs: heldLegs(v), RestoreAutomatically: restoresOnFailure(v.Run)}
}

// outcomePhase is the phase that runs for a run that would end in state end.
func outcomePhase(end string) string {
	if end == "succeeded" {
		return store.PhaseOnSuccess
	}
	return store.PhaseOnFailure
}

// nextPhase is the phase to release now: the one of the run's outcome, then
// always, each when it has steps held back and was not released yet. "" when
// nothing is left to release.
func nextPhase(v View, end string) string {
	for _, phase := range []string{outcomePhase(end), store.PhaseAlways} {
		if !phaseReleased(v, phase) && len(heldLegsOf(v, []string{phase})) > 0 {
			return phase
		}
	}
	return ""
}

// ordinaryOutcome is the state a run ends in from the legs of its ordinary
// steps (not those of the steps after the run): succeeded when all of them
// succeeded, failed when none did, partially_succeeded otherwise. A failed leg
// of a step with allow_failure is neither: it does not make the run fail, and
// it is not a success that keeps a failed run from being "failed".
func ordinaryOutcome(legs []store.Leg, after map[int64]string, allowed map[int64]bool) string {
	succeeded, problems := 0, 0
	for _, l := range legs {
		if l.Kind != "step" || isAfterLeg(l, after) || isAllowedFailure(l, allowed) {
			continue
		}
		if l.State == legSucceeded {
			succeeded++
		} else {
			problems++
		}
	}
	switch {
	case problems == 0:
		return "succeeded"
	case succeeded > 0:
		return "partially_succeeded"
	}
	return "failed"
}

// startPhase releases the steps of a phase: the run stays open (running,
// holding its locks) with the phase's first legs queued. Pending legs of the
// outcome the run did not have are skipped at once. A run that was waiting for a
// person to settle an unknown leg is running again for this.
func startPhase(v View, phase, end string) Decision {
	released := v
	at := v.Now
	switch phase {
	case store.PhaseOnFailure:
		released.Run.FailureStepsStartedAt = &at
	case store.PhaseOnSuccess:
		released.Run.SuccessStepsStartedAt = &at
	case store.PhaseAlways:
		released.Run.AlwaysStepsStartedAt = &at
	}
	d := scheduleStepLegs(released)
	d.StartPhase = phase
	d.StartFailureSteps = phase == store.PhaseOnFailure
	d.WaitReason = FinishedRunStepsText
	if phase == store.PhaseOnFailure {
		d.WaitReason = FailureStepsText
	}
	d.ClearWaitReason = false
	if other := otherOutcomePhase(end); !phaseReleased(v, other) {
		d.SkipLegs = append(d.SkipLegs, heldLegsOf(v, []string{other})...)
	}
	if v.Run.State == "needs_reconciliation" {
		d.NewState = "running"
	}
	return d
}

// otherOutcomePhase is the outcome phase a run that would end in state end does
// not have.
func otherOutcomePhase(end string) string {
	if end == "succeeded" {
		return store.PhaseOnFailure
	}
	return store.PhaseOnSuccess
}

// endAfterSteps ends a run whose after-steps are settled.
//
// A run whose ordinary legs failed or partly failed ends in that state, with
// its reason and the names of the after-steps that failed added, and restores
// itself when its job says so.
//
// A run whose ordinary legs all succeeded and whose on_success or always step
// failed ends failed with "Failed afterwards: <steps>": a deploy that went out
// is not reported as a plain success when a step that ought to follow it did
// not. That is not a failed deploy, so it neither starts on_failure steps (they
// are skipped for good) nor a restore.
//
// A failed leg of an after-step with allow_failure is no failure: it does not
// turn a succeeded run into "Failed afterwards" (the run says "Succeeded with
// warnings" instead) and it is named apart, as "Allowed to fail afterwards",
// when the run failed.
func endAfterSteps(v View, after map[int64]string, end string, cancelRequested bool) Decision {
	var failedSteps, allowedSteps []store.RunStep
	seen := map[int64]bool{}
	allowed := allowedStepIDs(v.Steps)
	for _, l := range v.Legs {
		if !isAfterLeg(l, after) || l.State != legFailed || seen[*l.StepID] {
			continue
		}
		seen[*l.StepID] = true
		for _, s := range v.Steps {
			if s.ID != *l.StepID {
				continue
			}
			// A failure step that is allowed to fail is not a failure: it is named apart.
			if allowed[s.ID] {
				allowedSteps = append(allowedSteps, s)
			} else {
				failedSteps = append(failedSteps, s)
			}
		}
	}
	byPosition := func(steps []store.RunStep) []string {
		sort.Slice(steps, func(i, j int) bool { return steps[i].Position < steps[j].Position })
		names := make([]string, len(steps))
		for i, s := range steps {
			names[i] = s.Name
		}
		return names
	}
	failedNames, allowedNames := byPosition(failedSteps), byPosition(allowedSteps)
	d := Decision{NewState: end, ReleaseLocks: true, SkipLegs: heldLegs(v)}
	if end == "succeeded" && phaseReleased(v, store.PhaseOnFailure) {
		end, d.NewState = "failed", "failed" // cannot happen: failure steps are released only for a run with a leg that did not succeed
	}
	switch end {
	case "succeeded":
		switch {
		case len(failedNames) > 0:
			d.NewState = "failed"
			d.Reason = FailedAfterwardsPrefix + strings.Join(failedNames, ", ")
		default:
			if warnings := AllowedFailures(v.Steps, v.Legs); len(warnings) > 0 {
				d.Reason = AllowedWarningsReason(warnings)
			}
		}
	default:
		d.RestoreAutomatically = restoresOnFailure(v.Run)
		if len(failedNames) > 0 || len(allowedNames) > 0 {
			d.Reason = defaultEndReason(end)
		}
		if len(failedNames) > 0 {
			d.Reason += AlsoFailedAfterwards + strings.Join(failedNames, ", ")
		}
	}
	if len(allowedNames) > 0 && d.NewState != "succeeded" {
		d.Reason = strings.TrimSpace(firstNonEmpty(d.Reason, defaultEndReason(d.NewState))) + AllowedToFailAfterwards + strings.Join(allowedNames, ", ")
	}
	if cancelRequested && alwaysCutShort(v, after) {
		d.Reason = strings.TrimSpace(firstNonEmpty(d.Reason, defaultEndReason(d.NewState)) + " " + AlwaysDidNotRunNote)
	}
	return d
}

// alwaysCutShort says a cancel left always steps unrun: one of their legs was
// cancelled, or is still held and about to be skipped.
func alwaysCutShort(v View, after map[int64]string) bool {
	for _, l := range v.Legs {
		if !isAfterLeg(l, after) || after[*l.StepID] != store.PhaseAlways {
			continue
		}
		if l.State == legCancelled || (l.State == legPending && isHeld(v, l, after)) {
			return true
		}
	}
	return false
}

func firstNonEmpty(a, b string) string {
	if a != "" {
		return a
	}
	return b
}

// AlsoFailedAfterwards is added to the end reason of a failed run when a step
// of its on_failure block failed too; the names of the steps follow.
const AlsoFailedAfterwards = " Also failed afterwards: "

// AllowedToFailAfterwards is added to the end reason of a failed run when a
// step of its on_failure block with allow_failure failed: it did not fail the
// run, but the run's reader should not lose it. The names follow.
const AllowedToFailAfterwards = " Allowed to fail afterwards: "

// decideReconciling leaves needs_reconciliation only for a final state. While
// any leg is unknown or unsettled (a check-again leg was requeued) the run
// stays put: it never resumes running and never re-acquires locks.
func decideReconciling(v View, cancelRequested bool) Decision {
	legs := decidingLegs(v)
	if !allSettled(legs) || anyUnknown(legs) {
		return Decision{}
	}
	return finish(v, cancelRequested)
}

// needVerdict is how a step leg stands against its needs.
type needVerdict int

const (
	needsWait needVerdict = iota
	needsReady
	needsSkip
)

func scheduleStepLegs(v View) Decision {
	stepsByName := make(map[string]store.RunStep, len(v.Steps))
	stepsByID := make(map[int64]store.RunStep, len(v.Steps))
	for _, s := range v.Steps {
		stepsByName[s.Name] = s
		stepsByID[s.ID] = s
	}
	legsByStep := map[int64][]store.Leg{}
	activeByStep := map[int64]int{}
	activeOwn := 0
	for _, l := range v.Legs {
		waitingForChild := l.StepID != nil && holdsNoRunner(stepsByID[*l.StepID].Use)
		if l.StepID != nil {
			legsByStep[*l.StepID] = append(legsByStep[*l.StepID], l)
			if legActive(l.State) && !waitingForChild {
				activeByStep[*l.StepID]++
			}
		}
		// A run-job leg that waits for its child holds no runner: the child's own
		// legs count, so the wait must not take the room the child needs.
		if legActive(l.State) && !waitingForChild {
			activeOwn++
		}
	}

	var d Decision
	var ready []store.Leg
	var stops batchStops
	after := afterStepPhases(v.Steps)
	released := v.Run.AnyPhaseStarted()
	for _, l := range v.Legs {
		if l.Kind != "step" || l.State != legPending || l.StepID == nil {
			continue
		}
		if isHeld(v, l, after) {
			continue // held back until the run has finished its ordinary steps
		}
		if l.RetryAt != nil && l.RetryAt.After(v.Now) {
			continue // waiting for its next try
		}
		step, ok := stepsByID[*l.StepID]
		if !ok {
			continue
		}
		if l.Batch > 1 {
			// v.Legs is the view planRetries produced, so a failure with tries left
			// is pending here and keeps its wave unsettled.
			switch gate := JudgeBatch(step, legsByStep[step.ID], l.Batch, v.batchNow()); gate.Verdict {
			case BatchStopped:
				stops.add(step.Name, l, gate.Reason)
				continue
			case BatchWaiting:
				continue
			}
		}
		switch judgeLeg(l, step, stepsByName, legsByStep) {
		case needsSkip:
			d.SkipLegs = append(d.SkipLegs, l.ID)
		case needsReady:
			ready = append(ready, l)
		}
	}

	d.LegSkips, d.BatchStops = stops.skips, stops.lines()

	sort.Slice(ready, func(i, j int) bool {
		pi, pj := stepsByID[*ready[i].StepID].Position, stepsByID[*ready[j].StepID].Position
		if pi != pj {
			return pi < pj
		}
		return ready[i].ID < ready[j].ID
	})

	// Legs of orchestrator actions go first and out of the capacity count: no
	// runner will ever run them.
	runnable := ready[:0:0]
	for _, l := range ready {
		if stepsByID[*l.StepID].Use == "run-job" {
			d.StartChildLegs = append(d.StartChildLegs, l.ID)
			continue
		}
		if isApprovalUse(stepsByID[*l.StepID].Use) {
			d.OpenApprovalLegs = append(d.OpenApprovalLegs, l.ID)
			continue
		}
		if spec.RunsOnOrchestrator(stepsByID[*l.StepID].Use) {
			d.PostLegs = append(d.PostLegs, l.ID)
			continue
		}
		runnable = append(runnable, l)
	}
	ready = runnable

	envRoom := room(v.Limits.PerEnvironment, v.RunningInEnv+activeOwn)
	accountRoom := room(v.Limits.PerAccount, v.RunningInAccount+activeOwn)
	// Another account a step changes has its own room: the legs of other runs
	// that count there plus this run's own active legs whose step changes it.
	otherRoom := map[string]int{}
	roomIn := func(account string) int {
		if _, known := otherRoom[account]; !known {
			inUse := v.RunningInOtherAccounts[account]
			for _, l := range v.Legs {
				if l.StepID == nil || !legActive(l.State) {
					continue
				}
				if own := stepsByID[*l.StepID]; !holdsNoRunner(own.Use) && slices.Contains(own.ChangedAccounts, account) {
					inUse++
				}
			}
			otherRoom[account] = room(v.Limits.PerAccount, inUse)
		}
		return otherRoom[account]
	}
	heldBack := false
	capacityReason := "waiting for capacity in " + v.Run.Environment
	for _, l := range ready {
		if envRoom == 0 || accountRoom == 0 {
			heldBack = true
			break
		}
		step := stepsByID[*l.StepID]
		if step.MaxParallel > 0 && activeByStep[step.ID] >= step.MaxParallel {
			continue
		}
		changed := otherAccountsOf(step, v.Run.AWSAccount)
		if full := slices.IndexFunc(changed, func(account string) bool { return roomIn(account) == 0 }); full >= 0 {
			// Only that account is full: legs that need nothing there may still go.
			if !heldBack {
				capacityReason = "waiting for capacity in AWS account " + changed[full]
			}
			heldBack = true
			continue
		}
		d.QueueLegs = append(d.QueueLegs, l.ID)
		activeByStep[step.ID]++
		if envRoom > 0 {
			envRoom--
		}
		if accountRoom > 0 {
			accountRoom--
		}
		for _, account := range changed {
			if otherRoom[account] > 0 {
				otherRoom[account]--
			}
		}
	}

	if released {
		return d // the run's wait reason says it runs the steps after it
	}
	// Say why the run is idle when a limit alone holds its ready legs back, and
	// take the reason away as soon as a leg is queued or none is held back.
	switch {
	case heldBack && len(d.QueueLegs) == 0:
		if v.Run.WaitReason != capacityReason {
			d.WaitReason = capacityReason
		}
	case strings.HasPrefix(v.Run.WaitReason, "waiting for capacity in "):
		d.ClearWaitReason = true
	}
	return d
}

// otherAccountsOf lists the accounts a step changes besides the run's own,
// each once: the run's own account is counted by the run's own limit.
func otherAccountsOf(step store.RunStep, own string) []string {
	var others []string
	for _, account := range step.ChangedAccounts {
		if account != "" && account != own && !slices.Contains(others, account) {
			others = append(others, account)
		}
	}
	return others
}

// room is how many more legs fit under limit, or -1 for no limit.
func room(limit, inUse int) int {
	if limit <= 0 {
		return -1
	}
	if inUse >= limit {
		return 0
	}
	return limit - inUse
}

// judgeLeg checks every need of the leg's step. Any need that can no longer
// be met skips the leg; the leg is ready only when every need is met. A need
// naming a step with no row is ignored (a run made before dropped steps passed
// their needs on). A service-scoped need on a step with no leg for the service
// stands for what that step needed for the service. Unparseable needs never
// become ready.
func judgeLeg(l store.Leg, step store.RunStep, stepsByName map[string]store.RunStep, legsByStep map[int64][]store.Leg) needVerdict {
	var needs []spec.Need
	if len(step.Needs) > 0 {
		if err := json.Unmarshal(step.Needs, &needs); err != nil {
			return needsWait
		}
	}
	return judgeNeeds(l.Service, needs, true, stepsByName, legsByStep, map[string]bool{})
}

// judgeNeeds checks needs for the leg of service. A service-scoped need on a
// step that has no leg for the service (its when is false there) stands for
// what that step needed for the same service: the leg waits for that instead of
// starting at once. perService is false once an edge on the way is for the
// whole step.
func judgeNeeds(service string, needs []spec.Need, perService bool, stepsByName map[string]store.RunStep, legsByStep map[int64][]store.Leg, visiting map[string]bool) needVerdict {
	verdict := needsReady
	for _, need := range needs {
		needed, ok := stepsByName[need.Step]
		if !ok {
			continue
		}
		edgeService := perService && need.Scope == "service"
		var considered []store.Leg
		for _, nl := range legsByStep[needed.ID] {
			if edgeService && nl.Service != service {
				continue
			}
			considered = append(considered, nl)
		}
		if len(considered) == 0 && edgeService && !visiting[need.Step] {
			var inherited []spec.Need
			if len(needed.Needs) > 0 && json.Unmarshal(needed.Needs, &inherited) != nil {
				return needsWait
			}
			visiting[need.Step] = true
			sub := judgeNeeds(service, inherited, true, stepsByName, legsByStep, visiting)
			delete(visiting, need.Step)
			switch sub {
			case needsSkip:
				return needsSkip
			case needsWait:
				verdict = needsWait
			}
			continue
		}
		for _, nl := range considered {
			switch nl.State {
			case legFailed:
				if needed.AllowFailure {
					// Allowed to fail: whatever needs it runs as after a success.
					continue
				}
				return needsSkip
			case legSkipped, legCancelled, legUnknown:
				// An unknown needed leg skips its dependents like a failed
				// one, so the run settles into needs_reconciliation.
				return needsSkip
			case legSucceeded:
			default:
				verdict = needsWait
			}
		}
	}
	return verdict
}
