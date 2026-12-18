package engine

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/rcss-labs/yumdrake/internal/spec"
	"github.com/rcss-labs/yumdrake/internal/store"
)

// stepApprovalKey is the key of the request an approval step's leg opens: a
// leg has exactly one.
const stepApprovalKey = "approval"

// ApprovalSettlement says an approval step's leg ends because its request
// ended: the leg's new state and reason. Close is set when the request is
// still open and the leg ends it (the run or the leg was cancelled).
type ApprovalSettlement struct {
	LegID  int64
	State  string
	Reason string
	Close  bool
	// ApprovalID is the request to close when Close is set.
	ApprovalID int64
}

// isApprovalUse says the step is an approval step: the orchestrator opens its
// request and settles its leg, and no runner ever sees it.
func isApprovalUse(use string) bool { return use == "approval" }

// holdsNoRunner says a running leg of the step waits for something other than a
// runner (the run a run-job step started, the people an approval step asked).
func holdsNoRunner(use string) bool { return use == "run-job" || isApprovalUse(use) }

// singleLegStep says the step belongs to no service: it has one leg for the run.
func singleLegStep(use string) bool { return use == "run-job" || isApprovalUse(use) }

// settleApprovals looks at the running approval legs. A leg whose request has
// ended is settled now: the returned view shows it settled, so the decision
// goes on as it will be once the settlement is stored. A leg that was asked to
// cancel (or whose run was) ends its request and is cancelled.
func settleApprovals(v View) (View, []ApprovalSettlement) {
	if len(v.StepApprovals) == 0 {
		return v, nil
	}
	stepsByID := make(map[int64]store.RunStep, len(v.Steps))
	for _, s := range v.Steps {
		stepsByID[s.ID] = s
	}
	cancelRequested := v.Run.CancelRequestedAt != nil || v.Run.CancelRequestedBy != nil
	legs := make([]store.Leg, len(v.Legs))
	copy(legs, v.Legs)
	var out []ApprovalSettlement
	for i, l := range legs {
		if l.Kind != "step" || l.State != legRunning || l.StepID == nil || !isApprovalUse(stepsByID[*l.StepID].Use) {
			continue
		}
		ap, found := v.StepApprovals[l.ID]
		var s ApprovalSettlement
		switch {
		case !found:
			s = ApprovalSettlement{LegID: l.ID, State: legFailed, Reason: "the approval request of this step is missing"}
		case ap.State == store.StepApprovalOpen && (cancelRequested || l.CancelRequested):
			s = ApprovalSettlement{LegID: l.ID, State: legCancelled, Reason: "the approval was cancelled", Close: true, ApprovalID: ap.ID}
		case ap.State == store.StepApprovalOpen:
			continue
		default:
			s = ApprovalSettlement{LegID: l.ID}
			s.State, s.Reason = approvalLegOutcome(ap)
		}
		out = append(out, s)
		legs[i].State, legs[i].FailureShort = s.State, s.Reason
	}
	v.Legs = legs
	return v, out
}

// approvalLegOutcome maps an ended request to the end of its leg.
func approvalLegOutcome(ap store.StepApproval) (state, reason string) {
	switch ap.State {
	case store.StepApprovalApproved:
		return legSucceeded, ""
	case store.StepApprovalRejected:
		who := "an approver"
		if len(ap.DecidedBy) > 0 {
			who = personName(ap.DecidedBy[0])
		}
		reason = "rejected by " + who
		if ap.Comment != "" {
			reason += ": " + ap.Comment
		}
		return legFailed, reason
	case store.StepApprovalExpired:
		return legFailed, "nobody approved within " + ap.ExpiresAt.Sub(ap.RequestedAt).String()
	}
	return legCancelled, "the approval was cancelled"
}

// stepApprovalStates reads the request of each running approval leg.
func (e *Engine) stepApprovalStates(ctx context.Context, tx pgx.Tx, steps []store.RunStep, legs []store.Leg) (map[int64]store.StepApproval, error) {
	useOf := make(map[int64]string, len(steps))
	for _, s := range steps {
		useOf[s.ID] = s.Use
	}
	var states map[int64]store.StepApproval
	for _, l := range legs {
		if l.Kind != "step" || l.State != legRunning || l.StepID == nil || !isApprovalUse(useOf[*l.StepID]) {
			continue
		}
		ap, found, err := store.StepApprovalOfLeg(ctx, tx, l.ID, stepApprovalKey)
		if err != nil {
			return nil, err
		}
		if !found {
			continue
		}
		if states == nil {
			states = map[int64]store.StepApproval{}
		}
		states[l.ID] = ap
	}
	return states, nil
}

// settleApprovalLeg ends an approval step's leg because its request ended.
func (e *Engine) settleApprovalLeg(ctx context.Context, tx pgx.Tx, run store.Run, s ApprovalSettlement, o *outcome, now time.Time) error {
	if s.Close {
		if err := store.CloseStepApproval(ctx, tx, s.ApprovalID, store.StepApprovalCancelled, nil, s.Reason, now); err != nil && !errors.Is(err, store.ErrAlreadyDecided) {
			return err
		}
	}
	if err := store.SettleChildLeg(ctx, tx, s.LegID, s.State, s.Reason, "", nil, now); err != nil {
		return ignoreLegMoved(err)
	}
	o.runChanged = true
	level, text := "ok", "Approved."
	if s.State != legSucceeded {
		level, text = "error", strings.TrimRight(s.Reason, ".")+"."
		if s.State == legCancelled {
			level = "warn"
		}
	}
	return store.AppendLegLine(ctx, tx, run.ID, s.LegID, level, text, now)
}

// openApprovalLeg carries out a ready approval leg: it opens the request its
// step asks for, queues the "requested" message and sets the leg running, in
// the decision's transaction. The run keeps its locks while it waits.
func (e *Engine) openApprovalLeg(ctx context.Context, tx pgx.Tx, run store.Run, steps []store.RunStep, legs []store.Leg, leg store.Leg, o *outcome, now time.Time) error {
	var step store.RunStep
	for _, s := range steps {
		if leg.StepID != nil && s.ID == *leg.StepID {
			step = s
		}
	}
	fail := func(reason string) error {
		if err := store.SettleLeg(ctx, tx, leg.ID, legFailed, reason, now); err != nil {
			return ignoreLegMoved(err)
		}
		o.runChanged = true
		return store.AppendLegLine(ctx, tx, run.ID, leg.ID, "error", reason+".", now)
	}
	var job spec.Job
	if err := json.Unmarshal(run.JobSnapshot, &job); err != nil {
		return fail("the job definition of the run cannot be read")
	}
	var definition *spec.Step
	for _, s := range job.AllSteps() {
		if s.Name == step.Name && isApprovalUse(s.Use) {
			s := s
			definition = &s
		}
	}
	if definition == nil || definition.Approvers.Empty() {
		return fail("the approval step names nobody who may approve")
	}
	required, expires := definition.Required, definition.Expires
	if required == 0 {
		required = 1
	}
	if expires == 0 {
		expires = spec.DefaultApprovalExpires
	}
	if required < 0 || required > spec.MaxApprovalRequired || expires < 0 || expires > spec.MaxApprovalExpires {
		return fail("the approval step asks for more approvers or a longer wait than allowed")
	}
	if err := store.StartChildLeg(ctx, tx, leg.ID, now); err != nil {
		return ignoreLegMoved(err)
	}
	ap, err := store.OpenStepApproval(ctx, tx, store.StepApproval{
		RunID: run.ID, LegID: leg.ID, Key: stepApprovalKey, StepName: step.Name,
		Title:          fmt.Sprintf("Approve step %q", step.Name),
		Summary:        stepsSoFar(steps, legs, step),
		ApproverGroups: definition.Approvers.Groups, ApproverUsers: definition.Approvers.Users,
		Required: required, RequestedBy: run.RequestedBy, RequestedAt: now, ExpiresAt: now.Add(expires),
	})
	if err != nil {
		return err
	}
	if err := e.announceStepApproval(ctx, tx, ap, now); err != nil {
		return err
	}
	line := fmt.Sprintf("Waiting for %d %s to approve (until %s).", required, plural(required, "approval", "approvals"), ap.ExpiresAt.UTC().Format(time.RFC3339))
	o.runChanged = true
	return store.AppendLegLine(ctx, tx, run.ID, leg.ID, "info", line, now)
}

func plural(n int, one, many string) string {
	if n == 1 {
		return one
	}
	return many
}

// stepsSoFar lists, for the people asked to approve, how each step before this
// one went: the steps that have a leg that left pending, in the job's order.
func stepsSoFar(steps []store.RunStep, legs []store.Leg, current store.RunStep) string {
	type tally struct{ succeeded, failed, other int }
	byStep := map[int64]*tally{}
	for _, l := range legs {
		if l.Kind != "step" || l.StepID == nil || l.State == legPending {
			continue
		}
		t := byStep[*l.StepID]
		if t == nil {
			t = &tally{}
			byStep[*l.StepID] = t
		}
		switch l.State {
		case legSucceeded:
			t.succeeded++
		case legFailed:
			t.failed++
		default:
			t.other++
		}
	}
	var lines []string
	for _, s := range steps {
		t := byStep[s.ID]
		if t == nil || s.ID == current.ID || s.Position >= current.Position {
			continue
		}
		var parts []string
		for _, p := range []struct {
			n    int
			word string
		}{{t.succeeded, "succeeded"}, {t.failed, "failed"}, {t.other, "not finished or skipped"}} {
			if p.n > 0 {
				parts = append(parts, fmt.Sprintf("%d %s", p.n, p.word))
			}
		}
		lines = append(lines, fmt.Sprintf("%s: %s", s.Name, strings.Join(parts, ", ")))
	}
	if len(lines) == 0 {
		return "No step has run yet."
	}
	return "Steps so far:\n" + strings.Join(lines, "\n")
}

// cancelStepApprovals ends every open request of the run as cancelled, in the
// transaction that cancels or ends the run. The requests a runner holds are
// ended too: its waiter sees the end and its leg stops.
func (e *Engine) cancelStepApprovals(ctx context.Context, tx pgx.Tx, runID int64, reason string, now time.Time) error {
	_, err := store.CancelOpenStepApprovalsOfRun(ctx, tx, runID, reason, now)
	return err
}

// expireDueStepApprovals expires the requests whose time is up and advances their runs.
func (e *Engine) expireDueStepApprovals(ctx context.Context) {
	due, err := store.DueStepApprovals(ctx, e.db, e.now())
	if err != nil {
		if ctx.Err() == nil {
			e.log.Error("could not list expired step approvals", "error", err.Error())
		}
		return
	}
	for _, ap := range due {
		if ctx.Err() != nil {
			return
		}
		e.guard("expiring step approval", ap.RunID, func() {
			if err := e.ExpireStepApproval(ctx, ap.ID); err != nil && ctx.Err() == nil {
				e.log.Error("could not expire step approval", "approval_id", ap.ID, "run_id", ap.RunID, "error", err.Error())
			}
		})
	}
}

// announceStepApprovals queues the "requested" message of the requests a runner
// opened, which only the orchestrator may announce.
func (e *Engine) announceStepApprovals(ctx context.Context) {
	pending, err := store.UnannouncedStepApprovals(ctx, e.db)
	if err != nil {
		if ctx.Err() == nil {
			e.log.Error("could not list unannounced step approvals", "error", err.Error())
		}
		return
	}
	for _, ap := range pending {
		if ctx.Err() != nil {
			return
		}
		e.guard("announcing step approval", ap.RunID, func() {
			if err := e.AnnounceStepApproval(ctx, ap.ID); err != nil && ctx.Err() == nil {
				e.log.Error("could not announce step approval", "approval_id", ap.ID, "run_id", ap.RunID, "error", err.Error())
			}
		})
	}
}
