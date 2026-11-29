package api

import (
	"context"
	"errors"
	"fmt"
	"net/http"

	"github.com/jackc/pgx/v5"

	"github.com/rcss-labs/yumdrake/internal/audit"
	"github.com/rcss-labs/yumdrake/internal/auth"
	"github.com/rcss-labs/yumdrake/internal/session"
	"github.com/rcss-labs/yumdrake/internal/store"
)

const (
	messageCurrentPasswordWrong = "the current password is wrong"
	messagePasswordNeedsSession = "password change needs a browser session"
	messageSAMLPassword         = "your password is managed by your identity provider"
	messageLocalOnlyPassword    = "password change is for local users only"
)

// errSignInStore marks a failure to reach the Valkey data that sign-in depends
// on (sessions, lockout counters) in the middle of a password write.
var errSignInStore = errors.New("sign-in store unavailable")

// refusePasswordChange records a refused password change (the action was
// permitted but did nothing, so there is no state to roll back with it).
func (s *server) refusePasswordChange(r *http.Request, principal auth.Principal, reason string) {
	s.auditRefusal(r, principal, "user.password_change_refused", principal.UserID, principal.Email, reason)
}

// auditRefusal writes an audit entry for a refused action. Its failure is
// logged and never changes the answer.
func (s *server) auditRefusal(r *http.Request, principal auth.Principal, action string, targetID int64, email, reason string) {
	err := audit.Record(context.WithoutCancel(r.Context()), s.Pool, &principal, s.Now(), audit.Event{
		Action: action, TargetType: "user", TargetID: idString(targetID),
		Detail: map[string]any{"email": truncate(email, maxEmailLength), "reason": reason}})
	if err != nil {
		s.Log.Error("audit refused password action", "action", action, "error", err.Error())
	}
}

// endSessionsAndLockouts ends the user's sessions (all but keepSessionID, which
// may be empty) and clears their failed sign-in counters. It runs inside the
// password write's transaction, before commit: when Valkey fails the write rolls
// back, so a changed password never leaves old sessions alive.
func (s *server) endSessionsAndLockouts(ctx context.Context, userID int64, keepSessionID, email string) error {
	sessionCtx, cancel := context.WithTimeout(ctx, valkeyTimeout)
	err := s.Sessions.DeleteAllForUserExcept(sessionCtx, userID, keepSessionID)
	cancel()
	if err != nil {
		return err
	}
	counterCtx, cancel := context.WithTimeout(ctx, valkeyTimeout)
	defer cancel()
	if err := ClearLoginFailureCounters(counterCtx, s.Valkey, s.KeyPrefix, email); err != nil {
		return fmt.Errorf("%w: clear failure counters: %v", errSignInStore, err) //nolint:errorlint // the cause may name a key
	}
	return nil
}

func isSignInStoreError(err error) bool {
	return errors.Is(err, session.ErrUnavailable) || errors.Is(err, errSignInStore)
}

// changePassword lets a signed-in local user change their own password.
func (s *server) changePassword(w http.ResponseWriter, r *http.Request) {
	principal, _ := PrincipalFrom(r.Context())
	if principal.Via != viaSession {
		s.refusePasswordChange(r, principal, "token")
		writeError(w, http.StatusForbidden, codeForbidden, messagePasswordNeedsSession)
		return
	}
	switch principal.Source {
	case "local":
	case "saml":
		s.refusePasswordChange(r, principal, "saml")
		invalid(w, messageSAMLPassword)
		return
	default:
		s.refusePasswordChange(r, principal, "service")
		invalid(w, messageLocalOnlyPassword)
		return
	}
	var req struct {
		CurrentPassword string `json:"current_password" text:"any"`
		NewPassword     string `json:"new_password" text:"any"`
	}
	if !decodeBody(w, r, &req) {
		return
	}
	if req.CurrentPassword == "" || req.NewPassword == "" ||
		len(req.CurrentPassword) > maxPasswordLength || len(req.NewPassword) > maxPasswordLength {
		invalid(w, fmt.Sprintf("current_password and new_password are required and at most %d characters", maxPasswordLength))
		return
	}
	if req.NewPassword == req.CurrentPassword {
		invalid(w, "the new password must differ from the current one")
		return
	}

	check, done := s.throttledPasswordCheck(w, r, principal.Email, req.CurrentPassword)
	if done {
		return
	}
	if !check.OK {
		// Counted like a failed sign-in: the counters stay.
		s.auditRefusal(r, principal, "user.password_change_failed", principal.UserID, principal.Email, check.Reason)
		invalid(w, messageCurrentPasswordWrong)
		return
	}
	hash, err := auth.HashPassword(req.NewPassword)
	switch {
	case errors.Is(err, auth.ErrWeakPassword):
		invalid(w, err.Error())
		return
	case err != nil:
		s.internalError(w, r, err)
		return
	}

	sessionID, _ := session.IDFromRequest(r)
	err = s.auditedWrite(r, func(ctx context.Context, tx pgx.Tx) (audit.Event, error) {
		if err := store.SetPasswordHash(ctx, tx, principal.UserID, hash); err != nil {
			return audit.Event{}, err
		}
		if err := s.endSessionsAndLockouts(ctx, principal.UserID, sessionID, principal.Email); err != nil {
			return audit.Event{}, err
		}
		return audit.Event{Action: "user.password_change", TargetType: "user", TargetID: idString(principal.UserID),
			Detail: map[string]any{"email": principal.Email}}, nil
	})
	if err != nil {
		if isSignInStoreError(err) {
			s.valkeyFailed(w, "end sessions after a password change", err)
			return
		}
		s.writeAccessError(w, r, err, "user")
		return
	}
	w.WriteHeader(http.StatusNoContent)
}
