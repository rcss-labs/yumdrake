package engine

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/jackc/pgx/v5"

	"github.com/rcss-labs/yumdrake/internal/auth"
	"github.com/rcss-labs/yumdrake/internal/changewindow"
	"github.com/rcss-labs/yumdrake/internal/spec"
	"github.com/rcss-labs/yumdrake/internal/store"
)

// Errors of the emergency start. The API turns each into a 409 with its text,
// but ErrSecondPersonRequired, which is a 403.
var (
	// ErrNoChangeWindow: no enabled change window applies to the run, so there
	// is nothing to start outside of.
	ErrNoChangeWindow = errors.New("no change window applies to this run")
	// ErrEmergencyAlreadyRequested: the run already has an emergency start request.
	ErrEmergencyAlreadyRequested = errors.New("an emergency start was already asked for this run")
	// ErrNoEmergencyRequest: there is no unconfirmed emergency start to confirm.
	ErrNoEmergencyRequest = errors.New("no emergency start waits for a second person on this run")
	// ErrSecondPersonRequired: the person confirming is the one who asked.
	ErrSecondPersonRequired = errors.New("an emergency start needs a second person: someone other than the one who asked must confirm it")
)

// MaxEmergencyReasonRunes bounds the reason of an emergency start.
const MaxEmergencyReasonRunes = 300

// windowEvaluation is how the change windows stand for a run: the evaluations
// of its own environment, of the foreign environments it changes and of those
// the jobs it starts change, united.
type windowEvaluation struct {
	// Governed is true when any enabled window applies to any of them.
	Governed bool
	// Open is false when a governing evaluation is closed.
	Open bool
	// NextOpensAt is the latest of the next openings of the closed evaluations:
	// the run needs all of them open, so it cannot start before. Zero when one
	// of them opens in none of the next eight days (unknown), or when Open.
	NextOpensAt time.Time
	// neverOpens is true when a closed evaluation has no opening in sight.
	neverOpens bool
	// Windows are the windows that apply, without repeats, own environment first.
	Windows []changewindow.Window
	// ClosedReason is the wait reason of the first closed evaluation, "" when Open.
	ClosedReason string
}

// evaluateWindows judges the windows for a run, looking at its own environment
// first, then the foreign environments it changes, then those the jobs it
// starts change, as freezes cover them. The reason of a foreign evaluation
// names where it applies.
func evaluateWindows(windows []changewindow.Window, run store.Run, changes []spec.ForeignChange, jobs []TreeJob, now time.Time) windowEvaluation {
	result := windowEvaluation{Open: true}
	seen := map[int64]bool{}
	add := func(st changewindow.Status, where string) {
		if !st.Governed {
			return
		}
		result.Governed = true
		for _, w := range st.Windows {
			if !seen[w.ID] {
				seen[w.ID] = true
				result.Windows = append(result.Windows, w)
			}
		}
		if st.Open {
			return
		}
		result.Open = false
		if result.ClosedReason == "" {
			result.ClosedReason = changewindow.Reason(st) + where
		}
		switch {
		case st.NextOpensAt.IsZero():
			result.neverOpens = true
		case st.NextOpensAt.After(result.NextOpensAt):
			result.NextOpensAt = st.NextOpensAt
		}
	}
	add(changewindow.Evaluate(windows, run.Environment, run.Label, now), "")
	foreign := func(changes []spec.ForeignChange, prefix string) {
		for _, c := range changes {
			for _, env := range c.Environments {
				add(changewindow.Evaluate(windows, env.Name, env.Label, now), fmt.Sprintf(" (%senvironment %s, account %s)", prefix, env.Name, c.Account))
			}
		}
	}
	foreign(changes, "")
	for _, job := range jobs {
		foreign(job.Changes, fmt.Sprintf("job %s, started by step %s; ", job.PlannedChild.Job, job.Step))
	}
	if result.neverOpens {
		result.NextOpensAt = time.Time{}
	}
	return result
}

// ChangeWindowState is how the change windows stand for a run, as the gate
// that holds queued runs sees it.
type ChangeWindowState struct {
	// Governed is true when an enabled window applies to the run, to a foreign
	// environment it changes or to one a job it starts changes. A restore and a
	// run a parent started are never governed: neither is ever held.
	Governed bool
	// Open is true when no governing window is closed (by a window alone, not
	// counting an emergency start).
	Open bool
	// NextOpensAt is the earliest the windows can let the run start: the latest
	// next opening among its closed environments. Zero when Open or when one of
	// them opens in none of the next eight days.
	NextOpensAt time.Time
	// Windows are the windows that apply, without repeats, in order.
	Windows []changewindow.Window
	// EmergencyStartConfirmed is true when a second person confirmed an
	// emergency start for the run.
	EmergencyStartConfirmed bool
}

// ChangeWindowStatus is the one place that says how the windows stand for run
// at now: own, foreign and tree environments exactly as the gate looks at them.
// When what the run pinned cannot be read, only its own environment is judged
// (the gate itself fails such a run for another reason).
func (e *Engine) ChangeWindowStatus(ctx context.Context, db store.DBTX, run store.Run, now time.Time) (ChangeWindowState, error) {
	if run.Kind == "restore" || run.StartedByRunID != nil {
		return ChangeWindowState{Open: true}, nil
	}
	windows, err := store.ListChangeWindows(ctx, db)
	if err != nil {
		return ChangeWindowState{}, err
	}
	changes, _, err := RunForeignChanges(ctx, db, run)
	var jobs []TreeJob
	if err == nil {
		jobs, err = TreeJobs(ctx, db, run)
	}
	if err != nil {
		var unreadable *pinnedDataError
		if !errors.As(err, &unreadable) {
			return ChangeWindowState{}, err
		}
		changes, jobs = nil, nil
	}
	evaluation := evaluateWindows(windows, run, changes, jobs, now)
	state := ChangeWindowState{
		Governed: evaluation.Governed, Open: evaluation.Open,
		NextOpensAt: evaluation.NextOpensAt, Windows: evaluation.Windows,
	}
	if evaluation.Governed && !evaluation.Open {
		emergency, found, err := store.GetEmergencyStart(ctx, db, run.ID)
		if err != nil {
			return ChangeWindowState{}, err
		}
		state.EmergencyStartConfirmed = found && emergency.Confirmed()
	}
	return state, nil
}

// windowCheck fills view.OutsideWindow for a queued run that no freeze or
// requester problem already holds: the run waits when a window governs its
// environment, an environment of a foreign change account, or one of the jobs
// it starts, and is closed, unless a second person confirmed an emergency
// start for it.
func (e *Engine) windowCheck(ctx context.Context, tx pgx.Tx, view *View, changes []spec.ForeignChange, jobs []TreeJob) error {
	run := view.Run
	windows, err := store.ListChangeWindows(ctx, tx)
	if err != nil {
		return err
	}
	closed := evaluateWindows(windows, run, changes, jobs, e.now()).ClosedReason
	if closed == "" {
		return nil
	}
	emergency, found, err := store.GetEmergencyStart(ctx, tx, run.ID)
	if err != nil {
		return err
	}
	if found && emergency.Confirmed() {
		return nil
	}
	view.OutsideWindow = closed
	return nil
}

// emergencyStartableState says whether an emergency start may be asked for or confirmed in state.
func emergencyStartableState(state string) bool {
	return state == "planned" || state == "waiting_approval" || state == "queued"
}

// RequestEmergencyStart asks for the run to start outside its change windows.
// A second person must confirm before the run may start. In order: permission
// to run, restores (never held), whether a window governs the run, its state,
// the reason, and whether a request already exists.
func (e *Engine) RequestEmergencyStart(ctx context.Context, p auth.Principal, runID int64, reason string) error {
	return e.inTx(ctx, runID, func(tx pgx.Tx, o *outcome) error {
		run, err := store.LockRun(ctx, tx, runID)
		if err != nil {
			return fmt.Errorf("request emergency start of run %d: %w", runID, err)
		}
		if !p.Can(runAction(run), targetOf(run)) {
			return fmt.Errorf("request emergency start of run %d: %w", runID, ErrForbidden)
		}
		if run.Kind == "restore" {
			return fmt.Errorf("request emergency start of run %d: %w: a restore is never held by a change window", runID, ErrNoChangeWindow)
		}
		if !emergencyStartableState(run.State) {
			return fmt.Errorf("request emergency start of run %d: %w: it is %s", runID, ErrWrongState, run.State)
		}
		reason = strings.TrimSpace(reason)
		if n := utf8.RuneCountInString(reason); n < 1 || n > MaxEmergencyReasonRunes {
			return fmt.Errorf("request emergency start of run %d: %w: an emergency start needs a reason of 1 to %d characters", runID, store.ErrInvalid, MaxEmergencyReasonRunes)
		}
		changes, _, err := RunForeignChanges(ctx, tx, run)
		if err != nil {
			var unreadable *pinnedDataError
			if errors.As(err, &unreadable) {
				return fmt.Errorf("request emergency start of run %d: %w", runID, &ForeignChangeError{Message: "could not work out which AWS accounts the run changes: " + err.Error()})
			}
			return err
		}
		if err := checkForeignRun(p, runAction(run), run.FolderID, changes); err != nil {
			return fmt.Errorf("request emergency start of run %d: %w", runID, err)
		}
		jobs, err := TreeJobs(ctx, tx, run)
		if err != nil {
			var unreadable *pinnedDataError
			if errors.As(err, &unreadable) {
				return fmt.Errorf("request emergency start of run %d: %w", runID, &ForeignChangeError{Message: "could not work out which AWS accounts the jobs the run starts change: " + err.Error()})
			}
			return err
		}
		if err := treeForeignRun(jobs, p, runAction(run)); err != nil {
			return fmt.Errorf("request emergency start of run %d: %w", runID, err)
		}
		if err := checkTreeAuthority(p, auth.Run, run); err != nil {
			return fmt.Errorf("request emergency start of run %d: %w", runID, err)
		}
		windows, err := store.ListChangeWindows(ctx, tx)
		if err != nil {
			return err
		}
		if !evaluateWindows(windows, run, changes, jobs, e.now()).Governed {
			return fmt.Errorf("request emergency start of run %d: %w", runID, ErrNoChangeWindow)
		}
		now := e.now()
		if _, err := store.RequestEmergencyStart(ctx, tx, store.EmergencyStart{RunID: runID, RequestedBy: p.UserID, Reason: reason, RequestedAt: now}); err != nil {
			if errors.Is(err, store.ErrDuplicate) {
				return fmt.Errorf("request emergency start of run %d: %w", runID, ErrEmergencyAlreadyRequested)
			}
			return fmt.Errorf("request emergency start of run %d: %w", runID, err)
		}
		if err := e.record(ctx, tx, &p, "run.emergency_start_request", runID, map[string]any{"reason": reason}); err != nil {
			return err
		}
		line := fmt.Sprintf("%s asked to start this run outside its change windows: %s. A second person must confirm.", displayName(p), reason)
		if err := store.AppendRunLine(ctx, tx, runID, "info", line, now); err != nil {
			return err
		}
		o.runChanged = true
		return nil
	})
}

// ConfirmEmergencyStart is the second person's confirmation of the run's
// emergency start request. The confirmer needs approve on the run, and in the
// foreign environments and jobs the run changes, as approving the run does:
// the confirmation lets the run change those accounts outside their windows.
func (e *Engine) ConfirmEmergencyStart(ctx context.Context, p auth.Principal, runID int64) error {
	return e.inTx(ctx, runID, func(tx pgx.Tx, o *outcome) error {
		run, err := store.LockRun(ctx, tx, runID)
		if err != nil {
			return fmt.Errorf("confirm emergency start of run %d: %w", runID, err)
		}
		if !p.Can(auth.Approve, targetOf(run)) {
			return fmt.Errorf("confirm emergency start of run %d: %w", runID, ErrForbidden)
		}
		request, found, err := store.GetEmergencyStart(ctx, tx, runID)
		if err != nil {
			return err
		}
		if !found || request.Confirmed() {
			return fmt.Errorf("confirm emergency start of run %d: %w", runID, ErrNoEmergencyRequest)
		}
		if p.UserID == request.RequestedBy {
			return fmt.Errorf("confirm emergency start of run %d: %w", runID, ErrSecondPersonRequired)
		}
		if !emergencyStartableState(run.State) {
			return fmt.Errorf("confirm emergency start of run %d: %w: it is %s", runID, ErrWrongState, run.State)
		}
		foreign, job, err := RunForeignChanges(ctx, tx, run)
		if err != nil {
			var unreadable *pinnedDataError
			if errors.As(err, &unreadable) {
				return fmt.Errorf("confirm emergency start of run %d: %w", runID, &ForeignChangeError{Message: "could not work out which AWS accounts the run changes: " + err.Error()})
			}
			return err
		}
		if missing, ok := MayApproveForeign(p, run.FolderID, job, foreign); !ok {
			return fmt.Errorf("confirm emergency start of run %d: %w", runID, &ForeignChangeError{Message: "this run changes AWS accounts that need approval in " + missing + ", and you may not approve there"})
		}
		if err := checkTreeAuthority(p, auth.Approve, run); err != nil {
			return fmt.Errorf("confirm emergency start of run %d: %w", runID, err)
		}
		now := e.now()
		if _, err := store.ConfirmEmergencyStart(ctx, tx, runID, p.UserID, now); err != nil {
			return fmt.Errorf("confirm emergency start of run %d: %w", runID, err)
		}
		if err := e.record(ctx, tx, &p, "run.emergency_start_confirm", runID, map[string]any{"requested_by": request.RequestedBy, "reason": request.Reason}); err != nil {
			return err
		}
		line := fmt.Sprintf("%s confirmed the emergency start asked for: %s. The run no longer waits for its change windows.", displayName(p), request.Reason)
		if err := store.AppendRunLine(ctx, tx, runID, "warn", line, now); err != nil {
			return err
		}
		o.runChanged = true
		if run.State == "queued" {
			// Advance now, in this transaction, so the run does not wait for the sweep.
			return e.advanceAfterAction(ctx, tx, runID, o)
		}
		return nil
	})
}
