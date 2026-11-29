package api

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"strconv"
	"time"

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
	detail := map[string]any{"reason": reason}
	if email != "" {
		detail["email"] = truncate(email, maxEmailLength)
	}
	err := audit.Record(context.WithoutCancel(r.Context()), s.Pool, &principal, s.Now(), audit.Event{
		Action: action, TargetType: "user", TargetID: idString(targetID), Detail: detail})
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
		s.auditRefusal(r, principal, "user.password_change_refused", principal.UserID, principal.Email, check.Reason)
		invalid(w, messageCurrentPasswordWrong)
		return
	}
	// The right password was proven: like a sign-in, reset this source's counter,
	// so a weak new password afterwards is not counted as a failure.
	ctx, cancel := s.valkeyContext(r)
	err := s.Valkey.Do(ctx, s.Valkey.B().Del().Key(check.FailureKey).Build()).Error()
	cancel()
	if err != nil {
		s.valkeyFailed(w, "reset password change failure counter", err)
		return
	}
	if s.afterCurrentPasswordCheck != nil {
		s.afterCurrentPasswordCheck()
	}
	// The new password is hashed under a verify slot too, so changes cannot
	// exceed the cap on concurrent 64 MiB hashes.
	release, ok := s.acquireVerifySlot(r.Context())
	if !ok {
		w.Header().Set("Retry-After", "1")
		signInUnavailable(w)
		return
	}
	hash, err := hashPasswordHoldingSlot(release, req.NewPassword)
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
		// A link made earlier must not outlive the password it was meant to replace.
		if err := store.DeletePasswordReset(ctx, tx, principal.UserID); err != nil {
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

// ---- reset links ----

const (
	messageResetNeedsSession = "creating a reset link needs a browser session"
	messageResetSelf         = "use the change password form on your profile for your own password"
	messageResetSAML         = "this user signs in through the identity provider; their password is managed there"
	messageResetService      = "only local users can be given a reset link"
	messageResetDisabled     = "this user is disabled"
	messageResetLinkInvalid  = "this reset link is invalid, used or expired"
)

// resetRefusal is a rule that stops a reset link from being made. It rolls the
// write back and is audited as user.password_reset_refused.
type resetRefusal struct {
	reason, message string
}

func (e *resetRefusal) Error() string { return e.message }

// PasswordResetRefusal says why the user cannot be given a reset link: reason
// is for the audit log and message is for the person. Both are empty when the
// user can. The web API and the break-glass command share it.
func PasswordResetRefusal(u store.User) (reason, message string) {
	switch {
	case u.Source == "saml":
		return "saml", messageResetSAML
	case u.Source != "local":
		return "service", messageResetService
	case u.Disabled:
		return "disabled", messageResetDisabled
	}
	return "", ""
}

// errResetLinkUnusable is a redeem that must look like any other bad link.
var errResetLinkUnusable = errors.New("reset link unusable")

// checkResetAllowed is the power rule for a reset link, applied when it is made
// and again when it is redeemed. It is the same rule as disabling the user: an
// administrator, or a user in a group wider than the caller's own, is out of
// reach of a caller who is not an administrator.
func checkResetAllowed(ctx context.Context, tx pgx.Tx, caller auth.Principal, targetID int64) error {
	if caller.Admin {
		return nil
	}
	if err := refuseAdminPowerInUserChange(ctx, tx, targetID, true, nil, nil); err != nil {
		return err
	}
	groups, err := store.GroupsOfUser(ctx, tx, targetID)
	if err != nil {
		return err
	}
	for _, g := range groups {
		if err := checkGroupWithinPower(ctx, tx, caller, g.ID); err != nil {
			return err
		}
	}
	return nil
}

// checkResetCreatorStillAllowed re-authorises a link that a person made: the
// creator must still be enabled, still able to manage access and still within
// power over the user. A link with no creator came from the command line.
// Failures wrap errResetLinkUnusable, and the reason holds no secret.
func checkResetCreatorStillAllowed(ctx context.Context, tx pgx.Tx, createdBy *int64, targetID int64) error {
	if createdBy == nil {
		return nil
	}
	creator, err := auth.Resolve(ctx, tx, *createdBy, viaSession)
	switch {
	case errors.Is(err, auth.ErrDisabled), errors.Is(err, store.ErrNotFound):
		return fmt.Errorf("%w: creator disabled or missing", errResetLinkUnusable)
	case err != nil:
		return err
	}
	if !creator.Admin && !creator.Can(auth.ManageAccess, auth.Target{}) {
		return fmt.Errorf("%w: creator cannot manage access", errResetLinkUnusable)
	}
	if err := checkResetAllowed(ctx, tx, creator, targetID); err != nil {
		if errors.Is(err, errAdminRequired) || errors.Is(err, errGrantTooWide) {
			return fmt.Errorf("%w: creator lacks power over the user", errResetLinkUnusable)
		}
		return err
	}
	return nil
}

// createPasswordReset makes a one-time link for a local user. It mints a
// credential, so like token creation it needs a browser session.
func (s *server) createPasswordReset(w http.ResponseWriter, r *http.Request) {
	principal, _ := PrincipalFrom(r.Context())
	id, ok := pathID(r)
	if !ok {
		notFound(w, "user")
		return
	}
	const action = "user.password_reset_refused"
	if principal.Via != viaSession {
		s.auditRefusal(r, principal, action, id, "", "token")
		writeError(w, http.StatusForbidden, codeForbidden, messageResetNeedsSession)
		return
	}
	if id == principal.UserID {
		s.auditRefusal(r, principal, action, id, principal.Email, "self")
		writeError(w, http.StatusForbidden, codeForbidden, messageResetSelf)
		return
	}

	var target store.User
	var plaintext string
	var expiresAt time.Time
	err := s.auditedWrite(r, func(ctx context.Context, tx pgx.Tx) (audit.Event, error) {
		user, err := store.UserByID(ctx, tx, id)
		if err != nil {
			return audit.Event{}, err
		}
		target = user
		if reason, message := PasswordResetRefusal(user); reason != "" {
			return audit.Event{}, &resetRefusal{reason, message}
		}
		if err := checkResetAllowed(ctx, tx, principal, id); err != nil {
			return audit.Event{}, err
		}
		var hash []byte
		plaintext, hash, err = auth.NewResetToken()
		if err != nil {
			return audit.Event{}, err
		}
		now := s.Now()
		expiresAt = now.Add(auth.ResetTokenTTL)
		if err := store.PutPasswordReset(ctx, tx, id, hash, &principal.UserID, now, expiresAt); err != nil {
			return audit.Event{}, err
		}
		return audit.Event{Action: "user.password_reset_create", TargetType: "user", TargetID: idString(id),
			Detail: map[string]any{"email": user.Email, "expires_at": expiresAt.UTC().Format(time.RFC3339), "via": "api"}}, nil
	})
	var refusal *resetRefusal
	switch {
	case errors.As(err, &refusal):
		s.auditRefusal(r, principal, action, id, target.Email, refusal.reason)
		writeError(w, http.StatusUnprocessableEntity, codeInvalid, refusal.message)
		return
	case errors.Is(err, errAdminRequired), errors.Is(err, errGrantTooWide):
		s.auditRefusal(r, principal, action, id, target.Email, "power")
		s.writeAccessError(w, r, err, "user")
		return
	case err != nil:
		s.writeAccessError(w, r, err, "user")
		return
	}
	w.Header().Set("Cache-Control", "no-store")
	writeJSON(w, http.StatusCreated, struct {
		Link      string `json:"link"`
		ExpiresAt string `json:"expires_at"`
	}{auth.ResetLink(s.PublicURL, plaintext), expiresAt.UTC().Format(time.RFC3339)})
}

// refuseResetLink answers every bad link the same way, whatever was wrong with it.
func refuseResetLink(w http.ResponseWriter) { invalid(w, messageResetLinkInvalid) }

// redeemPasswordReset sets a new password from a reset link. It is open to
// everyone, so it has its own origin check, its own per-source counter (guessing
// tokens must never lock anybody out of signing in) and the same limits on
// password hashing as sign-in. It does not sign the user in.
func (s *server) redeemPasswordReset(w http.ResponseWriter, r *http.Request) {
	if !session.SameOrigin(r, s.PublicURL) {
		writeError(w, http.StatusForbidden, codeForbidden, "cross-origin request refused")
		return
	}
	var req struct {
		Token       string `json:"token"`
		NewPassword string `json:"new_password"`
	}
	if !decodeBodyUnchecked(w, r, &req) {
		return
	}

	addr := clientIP(r, s.TrustedProxies)
	source := sourceKey(addr)
	clientAddress := unknownSource
	if addr.IsValid() {
		clientAddress = addr.String()
	}
	counterKey := resetSourceKey(s.KeyPrefix, source)
	ctx, cancel := s.valkeyContext(r)
	allowed, wait, err := s.reserveAttempt(ctx, counterKey, maxLoginsPerSource)
	cancel()
	if err != nil {
		s.valkeyFailed(w, "count password reset attempt", err)
		return
	}
	if !allowed {
		seconds := int64((wait + time.Second - 1) / time.Second)
		w.Header().Set("Retry-After", strconv.FormatInt(seconds, 10))
		writeError(w, http.StatusTooManyRequests, codeTooMany, "too many attempts; try again later")
		return
	}

	tokenHash, wellFormed := auth.HashResetToken(req.Token)
	if !wellFormed {
		s.Log.Warn("password reset refused", "reason", "malformed", "client_ip", clientAddress)
		refuseResetLink(w)
		return
	}
	if req.NewPassword == "" || len(req.NewPassword) > maxPasswordLength {
		invalid(w, fmt.Sprintf("new_password is required and at most %d characters", maxPasswordLength))
		return
	}

	// Hashing costs 64 MiB, so it takes a place at the source gate and a verify
	// slot like a sign-in; a request refused for lack of capacity says nothing
	// about the link and is not counted.
	releaseSource, ok := s.sourceGate.tryAcquire(source)
	if !ok {
		s.refundAttempt(r, counterKey)
		w.Header().Set("Retry-After", "1")
		writeError(w, http.StatusTooManyRequests, codeTooMany, "too many attempts; try again later")
		return
	}
	defer releaseSource()
	release, ok := s.acquireVerifySlot(r.Context())
	if !ok {
		s.refundAttempt(r, counterKey)
		w.Header().Set("Retry-After", "1")
		signInUnavailable(w)
		return
	}
	passwordHash, err := hashPasswordHoldingSlot(release, req.NewPassword)
	switch {
	case errors.Is(err, auth.ErrWeakPassword):
		invalid(w, err.Error()) // the link is untouched
		return
	case err != nil:
		s.internalError(w, r, err)
		return
	}

	err = s.anonymousAuditedWrite(r, func(ctx context.Context, tx pgx.Tx) (audit.Event, error) {
		userID, createdBy, err := store.ConsumePasswordReset(ctx, tx, tokenHash, s.Now())
		if err != nil {
			return audit.Event{}, err
		}
		user, err := store.UserByID(ctx, tx, userID)
		if err != nil {
			return audit.Event{}, err
		}
		if user.Disabled || user.Source != "local" {
			// Rolls the consume back too: the link works again if the user is enabled.
			return audit.Event{}, fmt.Errorf("%w: user disabled or not local", errResetLinkUnusable)
		}
		// The creator's authority is checked again now: it may have changed since
		// the link was made. A refusal rolls the consume back; the link can never
		// pass while the creator lacks the power, so it is left to expire.
		if err := checkResetCreatorStillAllowed(ctx, tx, createdBy, user.ID); err != nil {
			return audit.Event{}, err
		}
		if err := store.SetPasswordHash(ctx, tx, user.ID, passwordHash); err != nil {
			return audit.Event{}, err
		}
		if err := s.endSessionsAndLockouts(ctx, user.ID, "", user.Email); err != nil {
			return audit.Event{}, err
		}
		return audit.Event{Action: "user.password_reset_redeem", TargetType: "user", TargetID: idString(user.ID),
			Detail: map[string]any{"email": user.Email, "client_ip": clientAddress}}, nil
	})
	switch {
	case errors.Is(err, errResetLinkUnusable):
		s.Log.Warn("password reset refused", "reason", err.Error(), "client_ip", clientAddress)
		refuseResetLink(w)
		return
	case errors.Is(err, store.ErrNotFound):
		s.Log.Warn("password reset refused", "reason", "unknown or expired", "client_ip", clientAddress)
		refuseResetLink(w)
		return
	case isSignInStoreError(err):
		s.valkeyFailed(w, "end sessions after a password reset", err)
		return
	case err != nil:
		s.internalError(w, r, err)
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

// hashPasswordHoldingSlot hashes the password and always gives the slot back.
func hashPasswordHoldingSlot(release func(), password string) (string, error) {
	defer release()
	return auth.HashPassword(password)
}
