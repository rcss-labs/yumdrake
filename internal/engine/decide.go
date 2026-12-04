package engine

import (
	"encoding/json"
	"fmt"
	"regexp"
	"sort"
	"strings"
	"time"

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
	// RequesterProblem is non-empty when a queued run's requester may no
	// longer run it (permission removed, or disabled): the reason to end it with.
	RequesterProblem string
	// ForeignApprovalRequired is true when the run's pinned job and inventory
	// show it changes an AWS account with an environment that needs approval.
	// The view builder recomputes it, so a run stored before that rule
	// existed (approval_required false) still waits for approval. Only filled
	// for an auto-starting resolving run, where it decides the next state.
	ForeignApprovalRequired bool
	// RunningInEnv and RunningInAccount count legs of OTHER runs that are
	// queued, claimed or running.
	RunningInEnv, RunningInAccount int
	Limits                         Limits
	// Now is the time a leg waiting for its next try is compared against.
	Now time.Time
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
	// PostLegs are ready legs of actions the orchestrator carries out itself
	// (slack-message): they are settled in the decision's transaction instead of
	// being queued for a runner, and take no runner capacity.
	PostLegs            []int64
	MarkCancelRequested []int64 // in-flight legs to flag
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
	// RetryLegs are failed legs of steps with tries left: each is reset to a
	// clean pending leg that waits for its next try. GiveUpLegs are legs that
	// failed their last try.
	RetryLegs  []LegRetry
	GiveUpLegs []LegGiveUp
	// StartFailureSteps says the run would end failed and has steps to run
	// first: Advance records that they were released (once), and the legs this
	// decision queues are the first of them.
	StartFailureSteps bool
	// RestoreAutomatically asks Advance to create the restore run of the job's
	// on_failure.restore in the transaction that ends the run as failed.
	RestoreAutomatically bool
}

// FailureStepsText is the wait reason of a run while it runs the steps of the
// job's on_failure block.
const FailureStepsText = "Running the steps for a run that failed or partly failed"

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
	d := decide(v)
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
		if v.Frozen != "" {
			var d Decision
			if reason := "frozen: " + v.Frozen; reason != v.Run.WaitReason {
				d.WaitReason = reason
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

// failureStepIDs are the ids of the run's steps of the on_failure phase.
func failureStepIDs(steps []store.RunStep) map[int64]bool {
	var ids map[int64]bool
	for _, s := range steps {
		if s.Phase == store.PhaseOnFailure {
			if ids == nil {
				ids = map[int64]bool{}
			}
			ids[s.ID] = true
		}
	}
	return ids
}

func isFailureLeg(l store.Leg, failure map[int64]bool) bool {
	return l.Kind == "step" && l.StepID != nil && failure[*l.StepID]
}

// failureStepsReleased says the run has started the steps of its on_failure block.
func failureStepsReleased(v View) bool { return v.Run.FailureStepsStartedAt != nil }

// decidingLegs are the legs whose states decide whether the run is finished:
// every leg, except that the legs of the failure steps count only once they
// have been released (before that they wait, held back, and never block the end
// of the run).
func decidingLegs(v View) []store.Leg {
	failure := failureStepIDs(v.Steps)
	if len(failure) == 0 || failureStepsReleased(v) {
		return v.Legs
	}
	legs := make([]store.Leg, 0, len(v.Legs))
	for _, l := range v.Legs {
		if !isFailureLeg(l, failure) {
			legs = append(legs, l)
		}
	}
	return legs
}

// heldLegs are the legs of failure steps that were never released and so will
// never run once the run ends some other way: they are skipped.
func heldLegs(v View) []int64 {
	failure := failureStepIDs(v.Steps)
	if len(failure) == 0 || failureStepsReleased(v) {
		return nil
	}
	var ids []int64
	for _, l := range v.Legs {
		if isFailureLeg(l, failure) && l.State == legPending {
			ids = append(ids, l.ID)
		}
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
func finish(v View, cancelRequested bool) Decision {
	legs := decidingLegs(v)
	failure := failureStepIDs(v.Steps)
	held := heldLegs(v)
	switch {
	case anyUnknown(legs):
		return Decision{NewState: "needs_reconciliation"} // keeps its locks
	case failureStepsReleased(v):
		// The run already failed and its failure steps have run: it ends failed
		// whatever happened since, a cancel included.
		return endAfterFailureSteps(v, failure)
	case cancelRequested:
		return Decision{NewState: "cancelled", ReleaseLocks: true, SkipLegs: held}
	}
	allowed := allowedStepIDs(v.Steps)
	end := ordinaryOutcome(legs, failure, allowed)
	switch {
	case end == "succeeded": // also a run with no step legs
		d := Decision{NewState: "succeeded", ReleaseLocks: true, SkipLegs: held}
		// A run whose only failures were allowed says so: it is not a plain success.
		// (legs holds no failure-step legs here: they were never released.)
		if warnings := AllowedFailures(v.Steps, legs); len(warnings) > 0 {
			d.Reason = AllowedWarningsReason(warnings)
		}
		return d
	case len(held) > 0:
		// Some service did not get through: this is what the failure steps are for.
		return startFailureSteps(v)
	}
	return Decision{NewState: end, ReleaseLocks: true, RestoreAutomatically: restoresOnFailure(v.Run)}
}

// ordinaryOutcome is the state a run ends in from the legs of its ordinary
// steps (not those of the failure steps): succeeded when all of them
// succeeded, failed when none did, partially_succeeded otherwise. A failed leg
// of a step with allow_failure is neither: it does not make the run fail, and
// it is not a success that keeps a failed run from being "failed".
func ordinaryOutcome(legs []store.Leg, failure, allowed map[int64]bool) string {
	succeeded, problems := 0, 0
	for _, l := range legs {
		if l.Kind != "step" || isFailureLeg(l, failure) || isAllowedFailure(l, allowed) {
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

// startFailureSteps releases the failure steps of a run that would end failed
// or partially_succeeded:
// the run stays open (running, holding its locks) with the failure steps'
// first legs queued. A run that was waiting for a person to settle an unknown
// leg is running again for this.
func startFailureSteps(v View) Decision {
	released := v
	at := v.Now
	released.Run.FailureStepsStartedAt = &at
	d := scheduleStepLegs(released)
	d.StartFailureSteps = true
	d.WaitReason = FailureStepsText
	d.ClearWaitReason = false
	if v.Run.State == "needs_reconciliation" {
		d.NewState = "running"
	}
	return d
}

// endAfterFailureSteps ends a run whose failure steps are settled: in the state
// its ordinary legs say (failed or partially_succeeded), with that state's
// reason and the names of the failure steps that failed added. The run
// restores itself when its job says so.
func endAfterFailureSteps(v View, failure map[int64]bool) Decision {
	var failedSteps, allowedSteps []store.RunStep
	seen := map[int64]bool{}
	allowed := allowedStepIDs(v.Steps)
	for _, l := range v.Legs {
		if !isFailureLeg(l, failure) || l.State != legFailed || seen[*l.StepID] {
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
	end := ordinaryOutcome(v.Legs, failure, allowed)
	if end == "succeeded" {
		end = "failed" // cannot happen: the steps are released only for a run with a leg that did not succeed
	}
	d := Decision{NewState: end, ReleaseLocks: true, RestoreAutomatically: restoresOnFailure(v.Run)}
	if len(failedNames) > 0 || len(allowedNames) > 0 {
		d.Reason = defaultEndReason(end)
		if len(failedNames) > 0 {
			d.Reason += AlsoFailedAfterwards + strings.Join(failedNames, ", ")
		}
		if len(allowedNames) > 0 {
			d.Reason += AllowedToFailAfterwards + strings.Join(allowedNames, ", ")
		}
	}
	return d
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
		if l.StepID != nil {
			legsByStep[*l.StepID] = append(legsByStep[*l.StepID], l)
			if legActive(l.State) {
				activeByStep[*l.StepID]++
			}
		}
		if legActive(l.State) {
			activeOwn++
		}
	}

	var d Decision
	var ready []store.Leg
	failure := failureStepIDs(v.Steps)
	released := failureStepsReleased(v)
	for _, l := range v.Legs {
		if l.Kind != "step" || l.State != legPending || l.StepID == nil {
			continue
		}
		if !released && failure[*l.StepID] {
			continue // held back until the run has failed
		}
		if l.RetryAt != nil && l.RetryAt.After(v.Now) {
			continue // waiting for its next try
		}
		step, ok := stepsByID[*l.StepID]
		if !ok {
			continue
		}
		switch judgeLeg(l, step, stepsByName, legsByStep) {
		case needsSkip:
			d.SkipLegs = append(d.SkipLegs, l.ID)
		case needsReady:
			ready = append(ready, l)
		}
	}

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
		if spec.RunsOnOrchestrator(stepsByID[*l.StepID].Use) {
			d.PostLegs = append(d.PostLegs, l.ID)
			continue
		}
		runnable = append(runnable, l)
	}
	ready = runnable

	envRoom := room(v.Limits.PerEnvironment, v.RunningInEnv+activeOwn)
	accountRoom := room(v.Limits.PerAccount, v.RunningInAccount+activeOwn)
	heldBack := false
	for _, l := range ready {
		if envRoom == 0 || accountRoom == 0 {
			heldBack = true
			break
		}
		step := stepsByID[*l.StepID]
		if step.MaxParallel > 0 && activeByStep[step.ID] >= step.MaxParallel {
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
	}

	if released {
		return d // the run's wait reason says it runs its failure steps
	}
	// Say why the run is idle when a limit alone holds its ready legs back, and
	// take the reason away as soon as a leg is queued or none is held back.
	capacityReason := "waiting for capacity in " + v.Run.Environment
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
