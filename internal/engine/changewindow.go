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

// windowStatus is how the change windows stand for a run: whether any enabled
// window governs it or one of the foreign environments it changes, and the
// wait reason of the first governing window that is closed ("" when none is).
// The run's own environment is looked at first.
func windowStatus(windows []changewindow.Window, run store.Run, changes []spec.ForeignChange, now time.Time) (governed bool, closedReason string) {
	own := changewindow.Evaluate(windows, run.Environment, run.Label, now)
	governed = own.Governed
	if reason := changewindow.Reason(own); reason != "" {
		closedReason = reason
	}
	for _, c := range changes {
		for _, env := range c.Environments {
			st := changewindow.Evaluate(windows, env.Name, env.Label, now)
			governed = governed || st.Governed
			if reason := changewindow.Reason(st); reason != "" && closedReason == "" {
				closedReason = fmt.Sprintf("%s (environment %s, account %s)", reason, env.Name, c.Account)
			}
		}
	}
	return governed, closedReason
}

// windowCheck fills view.OutsideWindow for a queued run that no freeze or
// requester problem already holds: the run waits when a window governs its
// environment, or an environment of a foreign change account, and is closed,
// unless a second person confirmed an emergency start for it.
func (e *Engine) windowCheck(ctx context.Context, tx pgx.Tx, view *View, changes []spec.ForeignChange) error {
	run := view.Run
	windows, err := store.ListChangeWindows(ctx, tx)
	if err != nil {
		return err
	}
	_, closed := windowStatus(windows, run, changes, e.now())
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
		windows, err := store.ListChangeWindows(ctx, tx)
		if err != nil {
			return err
		}
		if governed, _ := windowStatus(windows, run, changes, e.now()); !governed {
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
