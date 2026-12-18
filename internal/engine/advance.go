package engine

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"slices"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/rcss-labs/yumdrake/internal/auth"
	"github.com/rcss-labs/yumdrake/internal/awsx"
	"github.com/rcss-labs/yumdrake/internal/manifest"
	"github.com/rcss-labs/yumdrake/internal/notify"
	"github.com/rcss-labs/yumdrake/internal/spec"
	"github.com/rcss-labs/yumdrake/internal/store"
	"github.com/rcss-labs/yumdrake/internal/wake"
)

var (
	// ErrForbidden means the person may not do this to this run.
	ErrForbidden = errors.New("not allowed")
	// ErrNotRunnable means the job has problems or no inventory is active.
	ErrNotRunnable = errors.New("job is not runnable")
	// ErrWrongState means the run (or leg) is not in a state that allows the action.
	ErrWrongState = errors.New("run is not in a state that allows this")
	// ErrTooManyRuns means creating the run would exceed a cap on open runs.
	ErrTooManyRuns = errors.New("too many open runs")
)

// TooManyRunsError says which cap a refused run hit and how many runs are open.
type TooManyRunsError struct {
	Environment string // empty when the person's own cap was hit
	Open, Limit int
}

func (e *TooManyRunsError) Error() string {
	if e.Environment != "" {
		return fmt.Sprintf("too many open runs: %d runs in %s are still resolving, planned, waiting for approval or queued (the limit is %d); wait for them to start or finish, or cancel some", e.Open, e.Environment, e.Limit)
	}
	return fmt.Sprintf("too many open runs: you have %d runs that are still resolving, planned, waiting for approval or queued (the limit is %d); start, finish or cancel some first", e.Open, e.Limit)
}

func (e *TooManyRunsError) Is(target error) bool { return target == ErrTooManyRuns }

// NotRequesterError is ErrForbidden for starting a planned run somebody else planned.
type NotRequesterError struct{ RunID int64 }

func (e *NotRequesterError) Error() string {
	return fmt.Sprintf("only the person who planned run %d can start it; plan your own", e.RunID)
}

func (e *NotRequesterError) Is(target error) bool { return target == ErrForbidden }

// SelectionError reports every problem with a selection (Build's problems).
type SelectionError struct{ Problems spec.Problems }

func (e *SelectionError) Error() string { return e.Problems.Error() }

const (
	// plannedRunLifetime is how long a planned run waits for a person to start it.
	plannedRunLifetime = time.Hour
	// defaultApprovalExpiry applies when the job's approval block sets none.
	defaultApprovalExpiry = 24 * time.Hour

	defaultLimitPerEnvironment = 10
	defaultLimitPerAccount     = 20

	defaultOpenRunsPerUser        = 20
	defaultOpenRunsPerEnvironment = 100
)

// Publisher announces that something changed, so sleepers need not wait for
// their next poll. The id is the run the news is about.
type Publisher interface {
	Publish(ctx context.Context, topic string, id int64)
}

// Deps is what an Engine needs.
type Deps struct {
	DB     store.DBTX // a pool; every action opens its own transaction
	Quotas RunQuotas  // caps on open runs; zero fields mean 20 per person and 100 per environment
	Limits Limits     // zero value means the defaults, 10 per environment and 20 per account
	Now    func() time.Time
	Log    *slog.Logger
	// Publisher is optional: nil means no wake-ups.
	Publisher Publisher
	// AWS carries the deployment's AWS settings; an endpoint override lets
	// Create read the ECR repository URIs of a local emulator.
	AWS awsx.Options
	// PublicURL is the address notifications link to (config.PublicURL).
	PublicURL string
	// OnRunFinal is called, best effort and in the background, after a run has
	// reached a final state and the change is committed. The workspace cleanup
	// uses it. Optional.
	OnRunFinal func(ctx context.Context, runID int64)
	// Versions lists the versions new-version triggers watch. Optional: without
	// it no trigger is looked at.
	Versions VersionLister
	// MarkerMetric queues a Deployments or Restores metric marker; on when the
	// EMF output is on.
	MarkerMetric bool
}

// Engine creates runs, advances them under a run row lock and carries out
// people's actions on them.
type Engine struct {
	db     store.DBTX
	limits Limits
	quotas RunQuotas
	now    func() time.Time
	log    *slog.Logger
	pub    Publisher
	aws    awsx.Options
	// onRunFinal is Deps.OnRunFinal.
	onRunFinal func(ctx context.Context, runID int64)
	versions   VersionLister
	// markerMetric is Deps.MarkerMetric.
	markerMetric bool
	// publicURL is the base of the run links in notifications.
	publicURL string
	// lastPruned is when the loop last deleted old runner rows and system
	// events. Only the loop goroutine touches it.
	lastPruned time.Time
	// enqueueStepApproval queues the Slack message of a mid-run approval event
	// (notify.EnqueueStepApproval; a test may replace it).
	enqueueStepApproval enqueueStepApprovalFunc
	// dbClock is set when no clock was given: the batch wait then reads the
	// database's time. A test that gives a clock moves the database's time too.
	dbClock bool
}

// New builds an Engine, filling defaults for the clock, logger and limits.
func New(deps Deps) *Engine {
	e := &Engine{db: deps.DB, limits: deps.Limits, now: deps.Now, log: deps.Log, quotas: deps.Quotas, pub: deps.Publisher, aws: deps.AWS, publicURL: deps.PublicURL, onRunFinal: deps.OnRunFinal, versions: deps.Versions, markerMetric: deps.MarkerMetric, enqueueStepApproval: notify.EnqueueStepApproval}
	if e.limits == (Limits{}) {
		e.limits = Limits{PerEnvironment: defaultLimitPerEnvironment, PerAccount: defaultLimitPerAccount}
	}
	if e.quotas.PerUser == 0 {
		e.quotas.PerUser = defaultOpenRunsPerUser
	}
	if e.quotas.PerEnvironment == 0 {
		e.quotas.PerEnvironment = defaultOpenRunsPerEnvironment
	}
	if e.now == nil {
		e.now = time.Now
		e.dbClock = true
	}
	if e.log == nil {
		e.log = slog.New(slog.DiscardHandler)
	}
	return e
}

// ApprovalExpiry is how long a run may wait for approval: the job snapshot's
// approval.expires, 24 hours when the job does not say.
func ApprovalExpiry(r store.Run) time.Duration {
	var job spec.Job
	if err := json.Unmarshal(r.JobSnapshot, &job); err == nil && job.Approval != nil && job.Approval.Expires > 0 {
		return job.Approval.Expires
	}
	return defaultApprovalExpiry
}

// outcome collects what to announce once a transaction has committed.
type outcome struct {
	runChanged, legsQueued bool
	// finished is set when the run reached a final state.
	finished bool
	// extraRuns are other runs the transaction created (the automatic restore of
	// a failed run); they are announced like the run itself.
	extraRuns []int64
}

func (e *Engine) publish(ctx context.Context, runID int64, o outcome) {
	if o.finished && e.onRunFinal != nil {
		// Detached from the caller's context: the caller may be gone when this runs.
		go e.onRunFinal(context.WithoutCancel(ctx), runID)
	}
	if e.pub == nil {
		return
	}
	if o.legsQueued {
		e.pub.Publish(ctx, wake.TopicLegs, runID)
	}
	if o.runChanged {
		e.pub.Publish(ctx, wake.TopicRuns, runID)
	}
	for _, id := range o.extraRuns {
		e.pub.Publish(ctx, wake.TopicLegs, id)
		e.pub.Publish(ctx, wake.TopicRuns, id)
	}
}

// inTx runs fn in a transaction and publishes what it reports after commit.
func (e *Engine) inTx(ctx context.Context, runID int64, fn func(tx pgx.Tx, o *outcome) error) error {
	tx, err := e.db.Begin(ctx)
	if err != nil {
		return fmt.Errorf("begin: %w", err)
	}
	defer func() { _ = tx.Rollback(ctx) }()
	var o outcome
	if err := fn(tx, &o); err != nil {
		return err
	}
	if err := tx.Commit(ctx); err != nil {
		return fmt.Errorf("commit: %w", err)
	}
	e.publish(ctx, runID, o)
	return nil
}

func targetOf(r store.Run) auth.Target {
	return auth.Target{Label: r.Label, Environment: r.Environment, FolderID: r.FolderID}
}

func displayName(p auth.Principal) string {
	if p.Name != "" {
		return p.Name
	}
	return p.Email
}

// Advance moves a run as far as one decision takes it: in one transaction it
// locks the run row, looks at its legs, decides and applies. Any number of
// orchestrators may call it for one run at once; the row lock makes them take
// turns, and each sees the result of the one before. Calling it on a final run
// does nothing.
func (e *Engine) Advance(ctx context.Context, runID int64) error {
	return e.inTx(ctx, runID, func(tx pgx.Tx, o *outcome) error {
		run, err := store.LockRun(ctx, tx, runID)
		if err != nil {
			return fmt.Errorf("advance run %d: %w", runID, err)
		}
		return e.advanceLocked(ctx, tx, run, o)
	})
}

// advanceLocked decides and applies for a run whose row the caller has locked.
func (e *Engine) advanceLocked(ctx context.Context, tx pgx.Tx, run store.Run, o *outcome) error {
	if isFinalRunState(run.State) {
		return nil
	}
	steps, err := store.StepsOfRun(ctx, tx, run.ID)
	if err != nil {
		return err
	}
	legs, err := store.LegsOfRun(ctx, tx, run.ID)
	if err != nil {
		return err
	}
	if err := e.alertApprovedOutside(ctx, tx, run, steps, legs); err != nil {
		return err
	}
	locks, err := store.LocksOfRun(ctx, tx, run.ID)
	if err != nil {
		return err
	}
	intended, err := store.LegsWithIntendedOperation(ctx, tx, run.ID)
	if err != nil {
		return err
	}
	view := View{Run: run, Steps: steps, Legs: legs, LocksHeld: len(locks) > 0, IntendedLegs: intended, Limits: e.limits, Now: e.now()}
	if view.DBNow, err = e.databaseNow(ctx, tx); err != nil {
		return err
	}
	if view.Children, err = e.childStates(ctx, tx, steps, legs); err != nil {
		return err
	}
	if view.StepApprovals, err = e.stepApprovalStates(ctx, tx, steps, legs); err != nil {
		return err
	}
	if run.State == "running" || run.State == "needs_reconciliation" {
		// A run leaving needs_reconciliation may queue its failure legs: they count
		// against the same capacity.
		accounts := []string{run.AWSAccount}
		for _, step := range steps {
			for _, account := range otherAccountsOf(step, run.AWSAccount) {
				if !slices.Contains(accounts, account) {
					accounts = append(accounts, account)
				}
			}
		}
		var byAccount map[string]int
		view.RunningInEnv, byAccount, err = store.ActiveLegsOfOtherRuns(ctx, tx, run.ID, run.Environment, accounts)
		if err != nil {
			return err
		}
		view.RunningInAccount = byAccount[run.AWSAccount]
		view.RunningInOtherAccounts = byAccount
	}
	if run.State == "resolving" && run.AutoStart {
		if view.ForeignApprovalRequired, err = foreignApprovalRequired(ctx, tx, run); err != nil {
			return err
		}
	}
	if run.State == "queued" {
		if err := e.checkQueuedRun(ctx, tx, &view); err != nil {
			return err
		}
	}
	return e.apply(ctx, tx, run, legs, Decide(view), o)
}

// apply carries out a decision. The caller holds the run row lock.
func (e *Engine) apply(ctx context.Context, tx pgx.Tx, run store.Run, legs []store.Leg, d Decision, o *outcome) error {
	now := e.now()

	if d.TryAcquireLocks {
		held, err := store.AcquireLocks(ctx, tx, run.ID, run.LockResources, now)
		if err != nil {
			return err
		}
		if len(held) > 0 {
			// Locks are all or nothing: nothing was taken. Stay queued and say who we wait for.
			reason := fmt.Sprintf("waiting for run #%d", lowestHolder(held))
			if reason == run.WaitReason {
				return nil
			}
			if err := store.UpdateRunState(ctx, tx, run.ID, run.State, reason, now); err != nil {
				return ignoreFinal(err)
			}
			o.runChanged = true
			return store.AppendRunLine(ctx, tx, run.ID, "info",
				fmt.Sprintf("Waiting: %s holds locks this run needs.", reason[len("waiting for "):]), now)
		}
		if err := store.AppendRunLine(ctx, tx, run.ID, "info",
			fmt.Sprintf("Took all %d locks this run needs.", len(run.LockResources)), now); err != nil {
			return err
		}
	}

	// A failed leg with tries left starts its next try; a leg that used its last
	// one says so in its reason. Both come before the legs are queued, so a try
	// with no wait can be queued in this very decision.
	retries := slices.Clone(d.RetryLegs)
	slices.SortFunc(retries, func(a, b LegRetry) int { return int(a.LegID - b.LegID) })
	for _, r := range retries {
		line := fmt.Sprintf("Try %d of %d failed: %s. Trying again %s.", r.Try, r.Of, strings.TrimRight(r.Reason, "."), retryWaitWords(r.Wait))
		if err := store.RetryLeg(ctx, tx, r.LegID, r.Try, r.Wait, now, line); err != nil {
			if errors.Is(err, store.ErrLegMoved) {
				continue
			}
			return err
		}
	}
	giveUps := slices.Clone(d.GiveUpLegs)
	slices.SortFunc(giveUps, func(a, b LegGiveUp) int { return int(a.LegID - b.LegID) })
	for _, g := range giveUps {
		if err := store.GiveUpLeg(ctx, tx, g.LegID, g.Try, GiveUpPrefix(g.Of)); err != nil {
			return err
		}
	}

	// Every multi-leg write goes in ascending id order, so two transactions
	// touching the same legs (an Advance and a sweep) never wait on each other
	// in a cycle.
	for _, id := range sortedIDs(d.QueueLegs) {
		if err := store.SetLegState(ctx, tx, id, legQueued, now); err != nil {
			if errors.Is(err, store.ErrLegMoved) {
				continue
			}
			return err
		}
		o.legsQueued = true
	}
	// A run-job leg whose child ended is settled before a message that reads its
	// outputs is posted: the decision treats the leg as settled, so such a
	// message is posted in this very transaction and must find them stored.
	for _, s := range d.SettleChildLegs {
		if err := e.settleChildLeg(ctx, tx, run, s, o, now); err != nil {
			return err
		}
	}
	for _, s := range d.SettleApprovalLegs {
		if err := e.settleApprovalLeg(ctx, tx, run, s, o, now); err != nil {
			return err
		}
	}
	if len(d.OpenApprovalLegs) > 0 {
		steps, err := store.StepsOfRun(ctx, tx, run.ID)
		if err != nil {
			return err
		}
		byID := make(map[int64]store.Leg, len(legs))
		for _, l := range legs {
			byID[l.ID] = l
		}
		for _, id := range sortedIDs(d.OpenApprovalLegs) {
			if err := e.openApprovalLeg(ctx, tx, run, steps, legs, byID[id], o, now); err != nil {
				return err
			}
		}
	}
	if run.CancelRequestedAt != nil || run.CancelRequestedBy != nil {
		// Whoever waits for a decision on a cancelled run waits for nothing: the
		// requests of the legs a runner holds end here too, and its waiter stops.
		if err := e.cancelStepApprovals(ctx, tx, run.ID, "the run was cancelled", now); err != nil {
			return err
		}
	}
	if len(d.PostLegs) > 0 {
		steps, err := store.StepsOfRun(ctx, tx, run.ID)
		if err != nil {
			return err
		}
		byID := make(map[int64]store.Leg, len(legs))
		for _, l := range legs {
			byID[l.ID] = l
		}
		for _, id := range sortedIDs(d.PostLegs) {
			if err := e.postMessageLeg(ctx, tx, run, steps, byID[id], now); err != nil {
				return err
			}
			o.runChanged = true
		}
	}
	if len(d.StartChildLegs) > 0 {
		steps, err := store.StepsOfRun(ctx, tx, run.ID)
		if err != nil {
			return err
		}
		byID := make(map[int64]store.Leg, len(legs))
		for _, l := range legs {
			byID[l.ID] = l
		}
		for _, id := range sortedIDs(d.StartChildLegs) {
			if err := e.startChildLeg(ctx, tx, run, steps, byID[id], o, now); err != nil {
				return err
			}
		}
	}
	for _, c := range d.CancelChildLegs {
		if err := e.cancelChildOfLeg(ctx, tx, run, c.LegID, "run-job step timed out", o, now); err != nil {
			return err
		}
		if err := store.SetLegFailureShort(ctx, tx, c.LegID, c.Reason); err != nil {
			return err
		}
	}
	for _, id := range sortedIDs(d.MarkCancelRequested) {
		if err := e.cancelChildOfLeg(ctx, tx, run, id, "the run was cancelled", o, now); err != nil {
			return err
		}
	}
	for _, id := range sortedIDs(d.SkipLegs) {
		if err := store.SetLegState(ctx, tx, id, legSkipped, now); err != nil && !errors.Is(err, store.ErrLegMoved) {
			return err
		}
	}
	if err := skipStoppedBatchLegs(ctx, tx, run.ID, d, now); err != nil {
		return err
	}
	for _, id := range sortedIDs(d.CancelLegs) {
		err := store.SetLegState(ctx, tx, id, legCancelled, now)
		if errors.Is(err, store.ErrLegMoved) {
			// A runner claimed the leg since we read it: ask it to stop instead.
			err = store.FlagLegCancel(ctx, tx, id)
		}
		if err != nil {
			return err
		}
	}
	for _, id := range sortedIDs(d.MarkCancelRequested) {
		if err := store.FlagLegCancel(ctx, tx, id); err != nil {
			return err
		}
	}
	if d.CreateRevalidateLeg {
		if _, err := store.InsertLeg(ctx, tx, store.Leg{RunID: run.ID, Kind: "revalidate", State: legQueued, QueuedAt: &now}); err != nil {
			return err
		}
		o.legsQueued = true
	}

	if d.StartPhase != "" {
		if err := e.recordPhaseStarted(ctx, tx, run, d.StartPhase, now); err != nil {
			return err
		}
		o.runChanged = true
	}

	if d.NewState != "" || d.WaitReason != "" || d.ClearWaitReason {
		// A run leaves resolving only with its plan stored. A result that cannot
		// be used ends the run instead of leaving it stuck.
		if run.State == "resolving" && d.NewState != "" {
			problem, err := copyManifest(ctx, tx, run, legs)
			if err != nil {
				return err
			}
			if problem != "" {
				d.NewState, d.Reason = "failed", problem
			}
		}
		newState, wait := run.State, d.WaitReason
		entersFinal := d.NewState != "" && isFinalRunState(d.NewState)
		o.finished = o.finished || entersFinal
		if entersFinal && run.StartedByRunID != nil {
			// The run that started this one waits for its end.
			o.extraRuns = append(o.extraRuns, *run.StartedByRunID)
		}
		if d.NewState != "" {
			newState = d.NewState
		}
		if entersFinal {
			wait = "" // a final run waits for nothing; its end reason says why it ended
		}
		if err := store.UpdateRunState(ctx, tx, run.ID, newState, wait, now); err != nil {
			return ignoreFinal(err)
		}
		if entersFinal {
			reason := d.Reason
			if reason == "" {
				reason = defaultEndReason(newState)
			}
			if err := store.SetEndReason(ctx, tx, run.ID, reason); err != nil {
				return err
			}
		}
		if entersFinal && (newState == "failed" || newState == "partially_succeeded") && d.RestoreAutomatically {
			// After the new state and the end reason are stored: a restore asks for a
			// finished run, and the notification below says what happened to it.
			if err := e.restoreAutomatically(ctx, tx, run, o, now); err != nil {
				return err
			}
		}
		o.runChanged = true
		if newState != run.State {
			// Running again to run the steps after the run is not a start of the run.
			if d.StartPhase == "" {
				if err := e.onEnterState(ctx, tx, run, newState, now); err != nil {
					return err
				}
			}
			level, text := transitionLine(run.State, newState, d.Reason)
			if d.StartFailureSteps {
				level, text = "warn", fmt.Sprintf("Run moved from %s to %s: the unknown outcome was settled and the run failed or partly failed, so its failure steps run. Locks stay held.", run.State, newState)
			} else if d.StartPhase != "" {
				level, text = "info", fmt.Sprintf("Run moved from %s to %s: the unknown outcome was settled, so the steps that run after the run go on. Locks stay held.", run.State, newState)
			}
			if err := store.AppendRunLine(ctx, tx, run.ID, level, text, now); err != nil {
				return err
			}
		}
	}

	if d.FailUnauthorized {
		if err := e.recordUnauthorizedEnd(ctx, tx, run, d.Reason); err != nil {
			return err
		}
	}
	if d.FailRequires {
		if err := e.recordRequiresEnd(ctx, tx, run, d.Reason); err != nil {
			return err
		}
	}
	if d.ReleaseLocks || (d.NewState != "" && isFinalRunState(d.NewState)) {
		if err := store.ReleaseLocks(ctx, tx, run.ID); err != nil {
			return err
		}
	}
	return nil
}

// copyManifest stores the resolve leg's result as the run's manifest when the
// leg settled, failed ones too: a failed plan is shown with its failed checks.
// The id is the manifest's own identity (a hash over the pinned inputs, see
// manifest.Identity), recomputed from the result rather than taken from its id
// field on trust: approvals bind to this value, so it must describe exactly
// what is stored.
//
// The manifest must name this run and its AWS account, and a succeeded leg's
// must have services; anything else is not this run's plan.
//
// A non-empty problem means a succeeded leg left no usable plan; the caller
// ends the run with it as the reason. On a failed leg an unusable result is
// only a diagnostic and is skipped.
func copyManifest(ctx context.Context, tx pgx.Tx, run store.Run, legs []store.Leg) (problem string, err error) {
	resolve, ok := latestLeg(legs, "resolve")
	if !ok || (resolve.State != legSucceeded && resolve.State != legFailed) {
		return "", nil
	}
	succeeded := resolve.State == legSucceeded
	if len(resolve.Result) == 0 {
		if succeeded {
			return "the resolve step reported no plan; nothing was changed", nil
		}
		return "", nil
	}
	var m manifest.Manifest
	if err := json.Unmarshal(resolve.Result, &m); err != nil {
		if succeeded {
			return "the resolve step's plan could not be read; nothing was changed", nil
		}
		return "", nil
	}
	identity := manifest.Identity(m)
	if m.ID != "" && m.ID != identity {
		if succeeded {
			return "the resolve step's plan does not match its identity; nothing was changed", nil
		}
		return "", nil
	}
	if m.RunID != run.ID || m.AWSAccount != run.AWSAccount || (succeeded && len(m.Services) == 0) {
		// Approvals and the writing steps trust this plan to be this run's.
		if succeeded {
			return "the resolve step's plan is not for this run; nothing was changed", nil
		}
		return "", nil
	}
	return "", store.SetManifest(ctx, tx, run.ID, resolve.Result, identity)
}

func sortedIDs(ids []int64) []int64 {
	sorted := slices.Clone(ids)
	slices.Sort(sorted)
	return sorted
}

// defaultEndReason is the plain-words reason for a final state Decide gave no
// reason for.
func defaultEndReason(state string) string {
	switch state {
	case "invalidated":
		return "the targets changed since the plan was made, so nothing was run"
	case "cancelled":
		return "cancelled at a person's request"
	case "partially_succeeded":
		return "some steps did not succeed"
	case "failed":
		return "no step succeeded"
	}
	return ""
}

func lowestHolder(held map[string]int64) int64 {
	var lowest int64
	for _, id := range held {
		if lowest == 0 || id < lowest {
			lowest = id
		}
	}
	return lowest
}

// ignoreFinal treats "the run is already final" as success: nothing to change.
func ignoreFinal(err error) error {
	if errors.Is(err, store.ErrRunFinal) {
		return nil
	}
	return err
}

// transitionLine words a state change for the run's log.
func transitionLine(from, to, reason string) (level, text string) {
	text = fmt.Sprintf("Run moved from %s to %s: ", from, to)
	level = "info"
	switch to {
	case "planned":
		text += "the plan is ready and waits for a person to start it."
	case "waiting_approval":
		text += "the plan is ready and needs an approval before it can run. No locks are held."
	case "queued":
		text += "waiting for its turn to take locks."
	case "running":
		text += "checking that the plan still holds, then the steps run."
	case "cancelling":
		text += "cancel requested; waiting for the legs in flight to stop."
		level = "warn"
	case "needs_reconciliation":
		text += "at least one leg's outcome is unknown. Locks stay held until a person reconciles it."
		level = "warn"
	case "succeeded":
		text += "every step succeeded. Locks released."
		level = "ok"
		if strings.HasPrefix(reason, SucceededWithWarningsPrefix) {
			text = fmt.Sprintf("Run moved from %s to %s: no step failed except those allowed to. Locks released.", from, to)
			level = "warn"
		}
	case "partially_succeeded":
		text += "some steps succeeded and some did not. Locks released."
		level = "warn"
	case "failed":
		text += "the run failed. Locks released."
		level = "error"
	case "cancelled":
		text += "the run was cancelled. Locks released."
		level = "warn"
	case "rejected":
		text += "an approver rejected the plan."
		level = "warn"
	case "expired":
		text += "nobody acted in time."
		level = "warn"
	case "invalidated":
		text += "the targets changed since the plan was made, so nothing was run. Locks released. Plan again."
		level = "error"
	default:
		text += "state changed."
	}
	if reason != "" {
		text += " " + reason + "."
	}
	return level, text
}

// retryWaitWords says how long a leg waits for its next try: "in 30s", "in 2m"
// or "now" when it does not wait.
func retryWaitWords(wait time.Duration) string {
	if wait <= 0 {
		return "now"
	}
	text := wait.String()
	text = strings.TrimSuffix(text, "m0s")
	if text != wait.String() {
		text += "m"
	}
	return "in " + text
}
