package engine

import (
	"context"
	"errors"

	"github.com/rcss-labs/yumdrake/internal/auth"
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

// RequestEmergencyStart asks for the run to start outside its change windows.
// See the plan (docs/superpowers/plans/2026-12-12-change-windows.md, task T3).
func (e *Engine) RequestEmergencyStart(ctx context.Context, p auth.Principal, runID int64, reason string) error {
	return errors.New("RequestEmergencyStart: not implemented yet")
}

// ConfirmEmergencyStart is the second person's confirmation of the run's
// emergency start request. See the plan, task T3.
func (e *Engine) ConfirmEmergencyStart(ctx context.Context, p auth.Principal, runID int64) error {
	return errors.New("ConfirmEmergencyStart: not implemented yet")
}
