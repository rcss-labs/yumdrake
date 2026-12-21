package api

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"slices"
	"sort"
	"strings"
	"time"

	"github.com/rcss-labs/yumdrake/internal/auth"
	"github.com/rcss-labs/yumdrake/internal/engine"
	"github.com/rcss-labs/yumdrake/internal/spec"
	"github.com/rcss-labs/yumdrake/internal/store"
)

// maxSilentLegs bounds how many silent legs one answer lists, longest silent first.
const maxSilentLegs = 5

// Kinds of blocker: what a run that has not finished may be waiting for.
const (
	blockerLock                = "lock"
	blockerApproval            = "approval"
	blockerStepApproval        = "step_approval"
	blockerFreeze              = "freeze"
	blockerChangeWindow        = "change_window"
	blockerCapacity            = "capacity"
	blockerNoRunner            = "no_runner"
	blockerSilentStep          = "silent_step"
	blockerRetryWait           = "retry_wait"
	blockerWaveWait            = "wave_wait"
	blockerChildRun            = "child_run"
	blockerCancelling          = "cancelling"
	blockerNeedsReconciliation = "needs_reconciliation"
	blockerPlannedNotStarted   = "planned_not_started"
)

type approversView struct {
	Groups []string `json:"groups"`
	Users  []string `json:"users"`
}

// blockerView is one thing a run is waiting for. Only the fields of its kind are set.
type blockerView struct {
	Kind    string     `json:"kind"`
	Summary string     `json:"summary"`
	Since   *time.Time `json:"since"`

	// lock
	BlockingRunID *int64   `json:"blocking_run_id,omitempty"`
	Resources     []string `json:"resources,omitempty"`

	// approval and step_approval
	Rule        string         `json:"rule,omitempty"`
	Approvers   *approversView `json:"approvers,omitempty"`
	Required    int            `json:"required,omitempty"`
	RequestedAt *time.Time     `json:"requested_at,omitempty"`
	ExpiresAt   *time.Time     `json:"expires_at,omitempty"`

	// change_window, retry_wait, wave_wait
	NextOpensAt *time.Time `json:"next_opens_at,omitempty"`
	ResumesAt   *time.Time `json:"resumes_at,omitempty"`
	Windows     []string   `json:"windows,omitempty"`

	// silent_step and the other kinds that concern one leg
	LegID            int64      `json:"leg_id,omitempty"`
	Step             string     `json:"step,omitempty"`
	Service          string     `json:"service,omitempty"`
	RunnerID         string     `json:"runner_id,omitempty"`
	RunnerLastSeenAt *time.Time `json:"runner_last_seen_at,omitempty"`
	LastLogAt        *time.Time `json:"last_log_at,omitempty"`
	SilentSeconds    *int64     `json:"silent_seconds,omitempty"`
	LeaseUntil       *time.Time `json:"lease_until,omitempty"`
	LeaseExpiries    int        `json:"lease_expiries,omitempty"`

	// child_run
	ChildRunID *int64 `json:"child_run_id,omitempty"`
}

// runBlockersView answers GET /api/v1/runs/{id}/blockers.
type runBlockersView struct {
	RunID                  int64         `json:"run_id"`
	State                  string        `json:"state"`
	WaitReason             string        `json:"wait_reason"`
	StateChangedAt         time.Time     `json:"state_changed_at"`
	InStateSeconds         int64         `json:"in_state_seconds"`
	LegsAhead              int           `json:"legs_ahead"`
	Blockers               []blockerView `json:"blockers"`
	Runners                []runnerView  `json:"runners"`
	FreeSlots              int           `json:"free_slots"`
	QueuedLegs             int           `json:"queued_legs"`
	OldestQueuedAt         *time.Time    `json:"oldest_queued_at"`
	RunnerGoneAfterSeconds int64         `json:"runner_gone_after_seconds"`
}

// blockersInput is everything computeBlockers reads; the handler gathers it.
type blockersInput struct {
	Run   store.Run
	Steps []store.RunStep
	Legs  []store.Leg
	Waits []store.RunWait
	// Locks are all held locks; Freezes are all active freezes.
	Locks   []store.HeldLock
	Freezes []store.Freeze
	// Approval is the run's open approval; ApprovalFrom the job's approval.from entry that covers the run's label.
	Approval     *store.Approval
	ApprovalFrom *spec.ApprovalFrom
	// StepApprovals are the open mid-run approvals.
	StepApprovals []store.StepApproval
	ChangeWindow  *changeWindowStatusView
	// Children are the runs the run's run-job steps started, as the viewer may see them.
	Children  []startedRunView
	LastLogAt map[int64]time.Time

	Runners         []runnerView
	FreeSlots       int
	QueuedLegs      int
	OldestQueued    *time.Time
	LegsAhead       int
	RunnerGoneAfter time.Duration
}

func timePtr(t time.Time) *time.Time {
	t = t.UTC()
	return &t
}

func legActive(l store.Leg) bool { return l.State == "claimed" || l.State == "running" }

// computeBlockers says what the run waits for, from the stored facts alone.
func computeBlockers(in blockersInput, now time.Time) runBlockersView {
	run := in.Run
	view := runBlockersView{
		RunID: run.ID, State: run.State, WaitReason: run.WaitReason, StateChangedAt: run.StateChangedAt.UTC(),
		InStateSeconds: max(int64(now.Sub(run.StateChangedAt).Seconds()), 0), LegsAhead: in.LegsAhead,
		Blockers: []blockerView{}, Runners: in.Runners, FreeSlots: in.FreeSlots, QueuedLegs: in.QueuedLegs,
		OldestQueuedAt: in.OldestQueued, RunnerGoneAfterSeconds: int64(in.RunnerGoneAfter.Seconds()),
	}
	if view.Runners == nil {
		view.Runners = []runnerView{}
	}
	if strings.Contains(store.FinalRunStatesSQL, "'"+run.State+"'") {
		return view
	}
	b := &blockerBuilder{in: in, now: now, view: &view}
	b.runLevel()
	b.legLevel()
	return view
}

type blockerBuilder struct {
	in   blockersInput
	now  time.Time
	view *runBlockersView
}

func (b *blockerBuilder) add(blocker blockerView) { b.view.Blockers = append(b.view.Blockers, blocker) }

// since is when the open wait of kind began, else when the run entered its state.
func (b *blockerBuilder) since(kind string) *time.Time {
	for _, w := range b.in.Waits {
		if w.Kind == kind && w.EndedAt == nil {
			return timePtr(w.StartedAt)
		}
	}
	return timePtr(b.in.Run.StateChangedAt)
}

func (b *blockerBuilder) runLevel() {
	run := b.in.Run
	switch run.State {
	case "planned":
		b.add(blockerView{Kind: blockerPlannedNotStarted, Since: timePtr(run.StateChangedAt),
			Summary: "The run is planned but nobody has started it. A planned run expires if it is not started in time."})
	case "waiting_approval":
		b.approval()
	case "cancelling":
		b.add(blockerView{Kind: blockerCancelling, Since: timePtr(run.StateChangedAt),
			Summary: "A cancel was requested; the run waits for the legs that are still running to stop."})
	case "needs_reconciliation":
		b.add(blockerView{Kind: blockerNeedsReconciliation, Since: timePtr(run.StateChangedAt),
			Summary: "A step may have changed something and its outcome is unknown; a person has to decide how to settle it (restore, or accept and fail the run)."})
	}
	switch store.WaitKindOf(run.State, run.WaitReason) {
	case store.WaitLock:
		b.lock()
	case store.WaitFreeze:
		b.freeze()
	case store.WaitCapacity:
		b.add(blockerView{Kind: blockerCapacity, Summary: run.WaitReason, Since: b.since(store.WaitCapacity)})
	}
	if w := b.in.ChangeWindow; w != nil && w.Governed && !w.Open && slices.Contains([]string{"planned", "waiting_approval", "queued"}, run.State) {
		blocker := blockerView{Kind: blockerChangeWindow, Since: timePtr(run.StateChangedAt), NextOpensAt: w.NextOpensAt,
			Summary: "The change window is closed, so the run may not start."}
		if w.NextOpensAt == nil {
			blocker.Summary = "The change window is closed and does not open in the next eight days."
		}
		for _, window := range w.Windows {
			blocker.Windows = append(blocker.Windows, window.Name+": "+window.Description)
		}
		b.add(blocker)
	}
	for _, ap := range b.in.StepApprovals {
		blocker := blockerView{Kind: blockerStepApproval, Step: ap.StepName, Required: ap.Required, Since: timePtr(ap.RequestedAt),
			RequestedAt: timePtr(ap.RequestedAt), ExpiresAt: timePtr(ap.ExpiresAt),
			Summary: fmt.Sprintf("Step %q is paused for an approval (%d needed).", ap.StepName, max(ap.Required, 1))}
		if len(ap.ApproverGroups)+len(ap.ApproverUsers) > 0 {
			blocker.Approvers = &approversView{Groups: nonNilStrings(ap.ApproverGroups), Users: nonNilStrings(ap.ApproverUsers)}
		}
		b.add(blocker)
	}
}

func (b *blockerBuilder) approval() {
	run, approval := b.in.Run, b.in.Approval
	blocker := blockerView{Kind: blockerApproval, Since: b.since(store.WaitApproval),
		Summary: "The run waits for someone to approve its plan."}
	rule := "Anyone with the approve permission in " + run.Label + " may approve, except the person who started the run."
	if from := b.in.ApprovalFrom; from != nil && !from.Empty() {
		blocker.Approvers = &approversView{Groups: nonNilStrings(from.Groups), Users: nonNilStrings(from.Users)}
		rule = "Only the groups and people the job's approval.from names may approve, and they also need the approve permission in " +
			run.Label + "; the person who started the run may not."
	}
	blocker.Rule = rule
	if approval != nil {
		blocker.RequestedAt, blocker.ExpiresAt = timePtr(approval.RequestedAt), timePtr(approval.ExpiresAt)
		blocker.Since = timePtr(approval.RequestedAt)
	}
	b.add(blocker)
}

func (b *blockerBuilder) lock() {
	run := b.in.Run
	holder := blockingRun(run.WaitReason)
	blocker := blockerView{Kind: blockerLock, BlockingRunID: holder, Since: b.since(store.WaitLock),
		Summary: run.WaitReason, Resources: []string{}}
	for _, l := range b.in.Locks {
		if l.RunID != run.ID && (holder == nil || l.RunID == *holder) && slices.Contains(run.LockResources, l.Resource) {
			blocker.Resources = append(blocker.Resources, l.Resource)
		}
	}
	b.add(blocker)
}

func (b *blockerBuilder) freeze() {
	run := b.in.Run
	blocker := blockerView{Kind: blockerFreeze, Summary: run.WaitReason, Since: b.since(store.WaitFreeze)}
	var latest *store.Freeze
	for i, f := range b.in.Freezes {
		if f.Covers(run) && (latest == nil || f.ExpiresAt.After(latest.ExpiresAt)) {
			latest = &b.in.Freezes[i]
		}
	}
	if latest != nil {
		blocker.ExpiresAt = timePtr(latest.ExpiresAt)
	}
	b.add(blocker)
}

func (b *blockerBuilder) legLevel() {
	run, now := b.in.Run, b.now
	steps := map[int64]store.RunStep{}
	for _, st := range b.in.Steps {
		steps[st.ID] = st
	}
	runners := map[string]runnerView{}
	for _, r := range b.in.Runners {
		runners[r.ID] = r
	}
	pausedLegs := map[int64]bool{}
	for _, ap := range b.in.StepApprovals {
		pausedLegs[ap.LegID] = true
	}
	legsOfStep := map[int64][]store.Leg{}
	var queued []store.Leg
	var silent []blockerView
	for _, l := range b.in.Legs {
		if l.StepID != nil {
			legsOfStep[*l.StepID] = append(legsOfStep[*l.StepID], l)
		}
		step := steps[valueOr(l.StepID)]
		switch {
		case l.State == "queued":
			queued = append(queued, l)
		case l.State == "pending" && l.RetryAt != nil && now.Before(*l.RetryAt):
			b.add(blockerView{Kind: blockerRetryWait, LegID: l.ID, Step: step.Name, Service: l.Service, ResumesAt: timePtr(*l.RetryAt),
				Since: timePtr(run.StateChangedAt), Summary: fmt.Sprintf("Step %q waits to start try %d for %s.", step.Name, l.Try, l.Service)})
		case legActive(l) && step.Use == "run-job":
			b.add(b.childRun(l, step))
		case legActive(l) && !pausedLegs[l.ID]:
			silent = append(silent, b.silentLeg(l, step, runners))
		}
	}
	sort.SliceStable(silent, func(i, j int) bool { return *silent[i].SilentSeconds > *silent[j].SilentSeconds })
	if len(silent) > maxSilentLegs {
		silent = silent[:maxSilentLegs]
	}
	for _, blocker := range silent {
		b.add(blocker)
	}
	for _, st := range b.in.Steps {
		if st.BatchSize == 0 {
			continue
		}
		if next := engine.NextBatchAt(st, legsOfStep[st.ID], now); next != nil {
			b.add(blockerView{Kind: blockerWaveWait, Step: st.Name, ResumesAt: timePtr(*next), Since: timePtr(run.StateChangedAt),
				Summary: fmt.Sprintf("Step %q waits between waves of %d.", st.Name, st.BatchSize)})
		}
	}
	if len(queued) > 0 {
		oldest := *queued[0].QueuedAt
		for _, l := range queued {
			if l.QueuedAt != nil && l.QueuedAt.Before(oldest) {
				oldest = *l.QueuedAt
			}
		}
		switch {
		case len(b.in.Runners) == 0:
			b.add(blockerView{Kind: blockerNoRunner, Since: timePtr(oldest),
				Summary: fmt.Sprintf("%d leg(s) are queued and no runner has been seen in the last %d seconds.", len(queued), int64(b.in.RunnerGoneAfter.Seconds()))})
		case b.in.FreeSlots == 0:
			b.add(blockerView{Kind: blockerCapacity, Since: timePtr(oldest),
				Summary: fmt.Sprintf("%d leg(s) are queued and every runner is at its concurrency limit.", len(queued))})
		}
	}
}

// childRun says a run-job step waits for the run it started. The run is named only
// when the viewer may look into its job, as the run detail does for started_runs.
func (b *blockerBuilder) childRun(l store.Leg, step store.RunStep) blockerView {
	blocker := blockerView{Kind: blockerChildRun, LegID: l.ID, Step: step.Name, Since: timePtr(b.in.Run.StateChangedAt),
		Summary: fmt.Sprintf("Step %q waits for the run it started.", step.Name)}
	for _, child := range b.in.Children {
		if child.Step == step.Name && child.Visible && child.Run != 0 {
			id := child.Run
			blocker.ChildRunID = &id
			blocker.Summary = fmt.Sprintf("Step %q waits for run #%d, which is %s.", step.Name, child.Run, child.State)
		}
	}
	return blocker
}

func valueOr(id *int64) int64 {
	if id == nil {
		return 0
	}
	return *id
}

// silentLeg describes a leg a runner holds: how long since it last wrote a log line, and what the runner and lease say.
func (b *blockerBuilder) silentLeg(l store.Leg, step store.RunStep, runners map[string]runnerView) blockerView {
	var reference time.Time
	var lastLog *time.Time
	if at, ok := b.in.LastLogAt[l.ID]; ok {
		reference, lastLog = at, timePtr(at)
	} else if l.StartedAt != nil {
		reference = *l.StartedAt
	} else if l.QueuedAt != nil {
		reference = *l.QueuedAt
	} else {
		reference = b.in.Run.StateChangedAt
	}
	seconds := max(int64(b.now.Sub(reference).Seconds()), 0)
	blocker := blockerView{Kind: blockerSilentStep, LegID: l.ID, Step: step.Name, Service: l.Service, RunnerID: l.RunnerID,
		LastLogAt: lastLog, SilentSeconds: &seconds, LeaseExpiries: l.LeaseExpiries, Since: timePtr(reference)}
	if l.LeaseUntil != nil {
		blocker.LeaseUntil = timePtr(*l.LeaseUntil)
	}
	summary := fmt.Sprintf("Step %q for %s has written no log line for %d seconds", step.Name, l.Service, seconds)
	if lastLog == nil {
		summary = fmt.Sprintf("Step %q for %s has written no log line since it started %d seconds ago", step.Name, l.Service, seconds)
	}
	if r, ok := runners[l.RunnerID]; ok {
		blocker.RunnerLastSeenAt = timePtr(r.LastSeenAt)
		summary += fmt.Sprintf("; its runner was last seen %d seconds ago.", max(int64(b.now.Sub(r.LastSeenAt).Seconds()), 0))
	} else if l.RunnerID != "" {
		summary += fmt.Sprintf("; its runner %s has not been seen in the last %d seconds.", l.RunnerID, int64(b.in.RunnerGoneAfter.Seconds()))
	} else {
		summary += "."
	}
	blocker.Summary = summary
	return blocker
}

// approvalFromOf is the entry of the pinned job's approval.from that covers the
// run's label: the entry naming the label, else the one without labels.
func approvalFromOf(run store.Run) *spec.ApprovalFrom {
	var job spec.Job
	if err := json.Unmarshal(run.JobSnapshot, &job); err != nil || job.Approval == nil {
		return nil
	}
	var general *spec.ApprovalFrom
	for i, entry := range job.Approval.From {
		switch {
		case len(entry.Labels) == 0:
			general = &job.Approval.From[i]
		case slices.Contains(entry.Labels, run.Label):
			return &job.Approval.From[i]
		}
	}
	return general
}

// getRunBlockers says what a run that has not finished is waiting for.
func (s *server) getRunBlockers(w http.ResponseWriter, r *http.Request) {
	run, ok := s.runFromPath(w, r)
	if !ok {
		return
	}
	principal, ok := s.principal(w, r)
	if !ok {
		return
	}
	in, err := s.gatherBlockers(r.Context(), principal, run, s.Now().UTC())
	if err != nil {
		s.internalError(w, r, err)
		return
	}
	writeJSON(w, http.StatusOK, computeBlockers(in, s.Now().UTC()))
}

func (s *server) gatherBlockers(ctx context.Context, principal auth.Principal, run store.Run, now time.Time) (blockersInput, error) {
	in := blockersInput{Run: run, ApprovalFrom: approvalFromOf(run), RunnerGoneAfter: s.runnerGoneAfter()}
	var err error
	if in.Steps, err = store.StepsOfRun(ctx, s.Pool, run.ID); err != nil {
		return in, err
	}
	if in.Legs, err = store.LegsOfRun(ctx, s.Pool, run.ID); err != nil {
		return in, err
	}
	if in.Waits, err = store.RunWaitsOfRun(ctx, s.Pool, run.ID); err != nil {
		return in, err
	}
	if in.Locks, err = store.ListLocks(ctx, s.Pool); err != nil {
		return in, err
	}
	if in.Freezes, err = store.ActiveFreezes(ctx, s.Pool, now); err != nil {
		return in, err
	}
	if approval, open, err := store.OpenApproval(ctx, s.Pool, run.ID); err != nil {
		return in, err
	} else if open {
		in.Approval = &approval
	}
	stepApprovals, err := store.StepApprovalsOfRun(ctx, s.Pool, run.ID)
	if err != nil {
		return in, err
	}
	for _, ap := range stepApprovals {
		if ap.State == store.StepApprovalOpen {
			in.StepApprovals = append(in.StepApprovals, ap)
		}
	}
	if in.ChangeWindow, err = s.runChangeWindow(ctx, run, now); err != nil {
		return in, err
	}
	if in.Children, err = s.startedRuns(ctx, principal, run); err != nil {
		return in, err
	}
	if in.LastLogAt, err = store.LastLogAtByLeg(ctx, s.Pool, run.ID); err != nil {
		return in, err
	}
	if in.Runners, in.FreeSlots, err = s.activeRunners(ctx, now); err != nil {
		return in, err
	}
	if in.QueuedLegs, in.OldestQueued, err = store.QueueStats(ctx, s.Pool, now); err != nil {
		return in, err
	}
	var ownOldest *time.Time
	for _, l := range in.Legs {
		if l.State == "queued" && l.QueuedAt != nil && (ownOldest == nil || l.QueuedAt.Before(*ownOldest)) {
			ownOldest = l.QueuedAt
		}
	}
	if ownOldest != nil {
		if in.LegsAhead, err = store.QueuedLegsAhead(ctx, s.Pool, run.ID, *ownOldest); err != nil {
			return in, err
		}
	}
	return in, nil
}
