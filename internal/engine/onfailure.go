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
	var reason string
	requester, err := auth.Resolve(ctx, tx, run.RequestedBy, "")
	switch {
	case errors.Is(err, auth.ErrDisabled):
		reason = "the person who asked for the run is disabled"
	case errors.Is(err, store.ErrNotFound):
		reason = "the person who asked for the run no longer exists"
	case err != nil:
		return fmt.Errorf("restore run %d automatically: %w", run.ID, err)
	}
	if reason == "" {
		prepared, err := e.planRestore(ctx, tx, requester, run.ID, nil, ViaOnFailure, true)
		var created store.Run
		if err == nil {
			// The audit entry names Yumdrake as the actor: the person asked for the
			// run, not for this restore. The run is theirs, so is its permission check.
			created, err = e.insertRestore(ctx, tx, nil, prepared)
		}
		switch {
		case err == nil:
			o.extraRuns = append(o.extraRuns, created.ID)
			return store.AppendRunLine(ctx, tx, run.ID, "info",
				fmt.Sprintf("Restore run #%d started automatically for the services this run changed.", created.ID), now)
		case errors.Is(err, errNothingToRestore):
			return nil
		default:
			var refused bool
			reason, refused = restoreRefusal(err)
			if !refused {
				return fmt.Errorf("restore run %d automatically: %w", run.ID, err)
			}
		}
	}
	note := RestoreNotePrefix + reason
	if err := store.SetRestoreNote(ctx, tx, run.ID, note); err != nil {
		return err
	}
	return store.AppendRunLine(ctx, tx, run.ID, "warn", note, now)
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
