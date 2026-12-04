package engine

import (
	"context"
	"errors"
	"fmt"
	"regexp"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/rcss-labs/yumdrake/internal/auth"
	"github.com/rcss-labs/yumdrake/internal/store"
)

// RestoreNotePrefix starts the note of a failed run whose automatic restore was
// not made; the reason follows.
const RestoreNotePrefix = "Could not restore automatically: "

// ViaOnFailure is the via value of a restore run that a failed run asked for.
const ViaOnFailure = "on_failure"

// recordFailureStepsStarted stores, once, that the run released the steps of its
// on_failure block, and says so on the run's page.
func (e *Engine) recordFailureStepsStarted(ctx context.Context, tx pgx.Tx, run store.Run, now time.Time) error {
	if err := store.MarkFailureStepsStarted(ctx, tx, run.ID, now); err != nil {
		return err
	}
	steps, err := store.StepsOfRun(ctx, tx, run.ID)
	if err != nil {
		return err
	}
	var names []string
	for _, s := range steps {
		if s.Phase == store.PhaseOnFailure {
			names = append(names, s.Name)
		}
	}
	return store.AppendRunLine(ctx, tx, run.ID, "warn", fmt.Sprintf("%s: %s.", FailureStepsText, strings.Join(names, ", ")), now)
}

// restoreAutomatically creates the restore run that the Restore button would,
// as the run's requester, for a run that has just been stored as failed. It goes
// through every check of a manual restore at this moment: the requester's
// permission, approval, quotas and freezes (a freeze makes the restore wait
// when it is queued, as for any run). A restore that cannot be made is not an
// error of the run: the run stays failed and says why, in its restore note.
// A run with nothing to restore says nothing.
func (e *Engine) restoreAutomatically(ctx context.Context, tx pgx.Tx, run store.Run, o *outcome, now time.Time) error {
	// The attempt runs in a savepoint: whatever goes wrong in it (a plan that
	// cannot be read, a database error) is undone alone and must never roll back
	// the end of the run, which would leave it open and holding its locks.
	sp, err := tx.Begin(ctx)
	if err != nil {
		return err
	}
	created, reason, err := e.tryRestore(ctx, sp, run)
	var detail string
	switch {
	case err == nil && reason == "" && created.ID == 0:
		_ = sp.Rollback(ctx) // nothing to restore: nothing was written
		return nil
	case err != nil:
		_ = sp.Rollback(ctx)
		detail, reason = err.Error(), "internal error"
	case reason != "":
		_ = sp.Rollback(ctx)
	default:
		if err := sp.Commit(ctx); err != nil {
			return err
		}
		o.extraRuns = append(o.extraRuns, created.ID)
		return store.AppendRunLine(ctx, tx, run.ID, "info",
			fmt.Sprintf("Restore run #%d started automatically for the services this run changed.", created.ID), now)
	}
	note := RestoreNotePrefix + reason
	if err := store.SetRestoreNote(ctx, tx, run.ID, note); err != nil {
		return err
	}
	if detail != "" {
		if err := store.AppendRunLine(ctx, tx, run.ID, "error", "Automatic restore failed: "+detail, now); err != nil {
			return err
		}
	}
	return store.AppendRunLine(ctx, tx, run.ID, "warn", note, now)
}

// tryRestore makes the restore. It returns the new run; or a refusal as a
// reason for people; or neither when there is nothing to restore; or an error
// that is not a refusal.
func (e *Engine) tryRestore(ctx context.Context, tx pgx.Tx, run store.Run) (store.Run, string, error) {
	requester, err := auth.Resolve(ctx, tx, run.RequestedBy, "")
	switch {
	case errors.Is(err, auth.ErrDisabled):
		return store.Run{}, "the person who asked for the run is disabled", nil
	case errors.Is(err, store.ErrNotFound):
		return store.Run{}, "the person who asked for the run no longer exists", nil
	case err != nil:
		return store.Run{}, "", err
	}
	prepared, err := e.planRestore(ctx, tx, requester, run.ID, nil, ViaOnFailure, true)
	if err == nil {
		// The audit entry names Yumdrake as the actor: the person asked for the
		// run, not for this restore. The run is theirs, so is its permission check.
		var created store.Run
		created, err = e.insertRestore(ctx, tx, nil, prepared)
		if err == nil {
			return created, "", nil
		}
	}
	if errors.Is(err, errNothingToRestore) {
		return store.Run{}, "", nil
	}
	if reason, refused := restoreRefusal(err); refused {
		return store.Run{}, reason, nil
	}
	return store.Run{}, "", err
}

var restorePrefix = regexp.MustCompile(`^restore run \d+: `)

// restoreRefusal words a refused restore for people: ok is false for an error
// that is not a refusal (a database error, say), which must not be hidden.
func restoreRefusal(err error) (reason string, ok bool) {
	var tooMany *TooManyRunsError
	var foreign *ForeignChangeError
	switch {
	case errors.As(err, &tooMany):
		return tooMany.Error(), true
	case errors.As(err, &foreign):
		return foreign.Message, true
	case errors.Is(err, ErrForbidden):
		return "the person who asked for the run may no longer restore in this environment", true
	case errors.Is(err, ErrNotRunnable), errors.Is(err, ErrWrongState), errors.Is(err, store.ErrInvalid), errors.Is(err, store.ErrInvalidReference):
		return restorePrefix.ReplaceAllString(err.Error(), ""), true
	}
	return "", false
}

// LocksReleasedNote is the restore note of a run whose locks a person released
// by hand: its failure steps and its automatic restore were not run.
const LocksReleasedNote = "Failure steps and automatic restore were skipped: the run's locks were released by hand"

// LocksReleasedAfterStepsNote is the same for a run whose failure steps had
// already been released: only the restore was skipped.
const LocksReleasedAfterStepsNote = "Automatic restore was skipped: the run's locks were released by hand"

// skipHeldFailureLegs skips the failure legs that have not run, for a run that
// ends without them (its locks released by hand), and says so in the restore
// note when the job had failure steps or a restore to skip.
func (e *Engine) skipHeldFailureLegs(ctx context.Context, tx pgx.Tx, run store.Run, legs []store.Leg, now time.Time) error {
	steps, err := store.StepsOfRun(ctx, tx, run.ID)
	if err != nil {
		return err
	}
	failure := failureStepIDs(steps)
	skipped := false
	for _, l := range legs {
		if isFailureLeg(l, failure) && l.State == legPending {
			if err := store.SetLegState(ctx, tx, l.ID, legSkipped, now); err != nil && !errors.Is(err, store.ErrLegMoved) {
				return err
			}
			skipped = true
		}
	}
	if !skipped && !restoresOnFailure(run) {
		return nil
	}
	if run.FailureStepsStartedAt != nil {
		return store.SetRestoreNote(ctx, tx, run.ID, LocksReleasedAfterStepsNote)
	}
	return store.SetRestoreNote(ctx, tx, run.ID, LocksReleasedNote)
}
