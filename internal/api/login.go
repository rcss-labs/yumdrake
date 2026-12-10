package api

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/jackc/pgx/v5"
	valkey "github.com/valkey-io/valkey-go"

	"github.com/rcss-labs/yumdrake/internal/audit"
	"github.com/rcss-labs/yumdrake/internal/auth"
	"github.com/rcss-labs/yumdrake/internal/notify"
	"github.com/rcss-labs/yumdrake/internal/session"
	"github.com/rcss-labs/yumdrake/internal/store"
)

const (
	// maxLoginFailures sign-in attempts for one email from one source within
	// lockoutWindow lock that email for that source.
	maxLoginFailures = 5
	// maxLoginFailuresAllSources is the backstop for one email across all sources.
	maxLoginFailuresAllSources = 100
	// maxLoginsPerSource sign-in requests (any outcome) from one source within
	// lockoutWindow are answered; later ones are refused until the window ends.
	maxLoginsPerSource   = 20
	defaultLockoutWindow = 15 * time.Minute
	// defaultConcurrentLogins password checks at once use at most 4 x 64 MiB.
	defaultConcurrentLogins = 4
	defaultVerifyWait       = time.Second
	maxEmailLength          = 254
	maxPasswordLength       = 1024
)

type grantView struct {
	Action      string `json:"action"`
	Label       string `json:"label"`
	Environment string `json:"environment"`
	FolderID    int64  `json:"folder_id"`
}

type principalResponse struct {
	ID     int64       `json:"id"`
	Email  string      `json:"email"`
	Name   string      `json:"name"`
	Admin  bool        `json:"admin"`
	Source string      `json:"source"`
	Grants []grantView `json:"grants"`
	// Token is what the token behind the request may do; absent for a session.
	// Admin and Grants above stay the owner's own, except that Admin is false for
	// a limited token: that is what the request can rely on.
	Token *meToken `json:"token,omitempty"`
}

type meToken struct {
	ID       int64       `json:"id"`
	Access   string      `json:"access"`
	ReadOnly bool        `json:"read_only"`
	Grants   []grantView `json:"grants"`
}

func principalView(p auth.Principal) principalResponse {
	out := principalResponse{ID: p.UserID, Email: p.Email, Name: p.Name, Admin: p.Admin, Source: p.Source, Grants: grantViews(p.Grants)}
	if p.Token != nil {
		out.Token = &meToken{ID: p.TokenID, Access: accessName(p.Token.Full), ReadOnly: p.Token.ReadOnly, Grants: grantViews(p.Token.Grants)}
	}
	return out
}

func (s *server) me(w http.ResponseWriter, r *http.Request) {
	principal, _ := PrincipalFrom(r.Context())
	writeJSON(w, http.StatusOK, principalView(principal))
}

// reserveScript counts one sign-in attempt for the key atomically, before the
// password is checked. The expiry is (re)set only while the count is within
// the limit (ARGV[2]), so attempts made while locked never push the unlock
// time out. It returns the count and the remaining lifetime in milliseconds.
var reserveScript = valkey.NewLuaScript(`
local n = redis.call('INCR', KEYS[1])
if n <= tonumber(ARGV[2]) or redis.call('PTTL', KEYS[1]) < 0 then
  redis.call('PEXPIRE', KEYS[1], ARGV[1])
end
return {n, redis.call('PTTL', KEYS[1])}
`)

// reserveAttempt counts the attempt and reports whether it may go on. When it
// may not, wait is how long the lock lasts.
func (s *server) reserveAttempt(ctx context.Context, key string, limit int) (allowed bool, wait time.Duration, err error) {
	return s.reserveAttemptFor(ctx, key, limit, s.LockoutWindow)
}

// reserveAttemptFor is reserveAttempt with a window of its own.
func (s *server) reserveAttemptFor(ctx context.Context, key string, limit int, window time.Duration) (allowed bool, wait time.Duration, err error) {
	reply, err := reserveScript.Exec(ctx, s.Valkey, []string{key},
		[]string{strconv.FormatInt(window.Milliseconds(), 10), strconv.Itoa(limit)}).AsIntSlice()
	if err != nil {
		return false, 0, fmt.Errorf("reserve sign-in attempt: %w", err)
	}
	if len(reply) != 2 {
		return false, 0, errors.New("reserve sign-in attempt: unexpected reply")
	}
	if reply[0] <= int64(limit) {
		return true, 0, nil
	}
	return false, max(time.Duration(reply[1])*time.Millisecond, time.Second), nil
}

// refundScript decrements only a counter that still exists and is above zero:
// a plain DECR would create a key of -1 with no expiry if the counter was
// deleted (sign-in success) or expired in the meantime.
var refundScript = valkey.NewLuaScript(`
local n = tonumber(redis.call('GET', KEYS[1]))
if n and n > 0 then return redis.call('DECR', KEYS[1]) end
return 0
`)

// refundAttempt takes back a reserved attempt that was never checked (the
// request was refused for lack of capacity), best effort. It does not depend
// on the request context, which ends when the client gives up waiting.
func (s *server) refundAttempt(r *http.Request, keys ...string) {
	ctx, cancel := context.WithTimeout(context.WithoutCancel(r.Context()), valkeyTimeout)
	defer cancel()
	for _, key := range keys {
		if err := refundScript.Exec(ctx, s.Valkey, []string{key}, nil).Error(); err != nil {
			s.Log.Error("refund sign-in attempt", "error", err.Error())
		}
	}
}

// tooManySignIns answers 429 with the Retry-After of a lock that lasts wait. what says what was counted: the
// source's limit counts every sign-in, the email's counts the failed ones.
func tooManySignIns(w http.ResponseWriter, wait time.Duration, what string) {
	seconds := int64((wait + time.Second - 1) / time.Second)
	w.Header().Set("Retry-After", strconv.FormatInt(seconds, 10))
	minutes := max(1, (seconds+59)/60)
	unit := "minutes"
	if minutes == 1 {
		unit = "minute"
	}
	writeError(w, http.StatusTooManyRequests, codeTooMany, fmt.Sprintf("%s; try again in %d %s", what, minutes, unit))
}

const (
	tooManyFromAddress = "too many sign-ins from this address"
	tooManyFailures    = "too many failed sign-ins for this email"
)

// valkeyContext gives each Valkey call its own timeout, so a slow password
// check cannot use up the budget of the calls that follow it.
func (s *server) valkeyContext(r *http.Request) (context.Context, context.CancelFunc) {
	return context.WithTimeout(r.Context(), valkeyTimeout)
}

func (s *server) valkeyFailed(w http.ResponseWriter, what string, err error) {
	s.Log.Error(what, "error", err.Error())
	signInUnavailable(w)
}

func (s *server) login(w http.ResponseWriter, r *http.Request) {
	if !session.SameOrigin(r, s.PublicURL) {
		writeError(w, http.StatusForbidden, codeForbidden, "cross-origin request refused")
		return
	}
	var req struct {
		Email    string `json:"email"`
		Password string `json:"password"`
	}
	if !decodeBodyUnchecked(w, r, &req) {
		return
	}
	email := strings.ToLower(strings.TrimSpace(req.Email))
	if email == "" || req.Password == "" || len(email) > maxEmailLength || len(req.Password) > maxPasswordLength {
		invalid(w, "email and password are required")
		return
	}

	check, done := s.throttledPasswordCheck(w, r, email, req.Password)
	if done {
		return
	}
	if !check.OK {
		s.recordFailedLogin(r, email, check.Reason, check.Exists, check.ClientAddress)
		writeError(w, http.StatusUnauthorized, codeUnauthorized, "invalid email or password")
		return
	}
	user, clientAddress := check.User, check.ClientAddress

	ctx, cancel := s.valkeyContext(r)
	err := s.Valkey.Do(ctx, s.Valkey.B().Del().Key(check.FailureKey).Build()).Error()
	cancel()
	if err != nil {
		s.valkeyFailed(w, "reset sign-in failure counter", err)
		return
	}
	principal, err := s.startSession(w, r, user.ID, map[string]any{"method": "password", "client_ip": clientAddress})
	switch {
	case errors.Is(err, session.ErrUnavailable):
		s.valkeyFailed(w, "start session", err)
		return
	case errors.Is(err, auth.ErrDisabled):
		writeError(w, http.StatusUnauthorized, codeUnauthorized, "invalid email or password")
		return
	case err != nil:
		s.internalError(w, r, err)
		return
	}
	if user.Source == "local" {
		s.announceBreakGlass(r, user.Email)
	}
	writeJSON(w, http.StatusOK, principalView(principal))
}

// passwordCheck is the outcome of throttledPasswordCheck. FailureKey is the
// Valkey counter of this email from this source, which a successful sign-in
// deletes. ClientAddress is for audit detail.
type passwordCheck struct {
	User          store.User
	OK            bool
	Reason        string
	Exists        bool
	FailureKey    string
	ClientAddress string
}

// throttledPasswordCheck counts the attempt against the sign-in limits, takes a
// place at the source gate and a verify slot, and checks the password. Sign-in
// and password change share it so both are limited and counted the same way.
// When done is true it has already answered (429, 503 or 500).
func (s *server) throttledPasswordCheck(w http.ResponseWriter, r *http.Request, email, password string) (check passwordCheck, done bool) {
	// Every early return below has answered, so it reports done.
	done = true
	addr := clientIP(r, s.TrustedProxies)
	source := sourceKey(addr)
	clientAddress := unknownSource
	if addr.IsValid() {
		clientAddress = addr.String()
	}

	// Three counters, checked in this order: every request of the source (any
	// outcome), the email from this source, and the email from all sources.
	ctx, cancel := s.valkeyContext(r)
	allowed, wait, err := s.reserveAttempt(ctx, loginSourceKey(s.KeyPrefix, source), maxLoginsPerSource)
	cancel()
	if err != nil {
		s.valkeyFailed(w, "count sign-in request", err)
		return
	}
	if !allowed {
		tooManySignIns(w, wait, tooManyFromAddress)
		return
	}
	key := loginFailureKey(s.KeyPrefix, email, source)
	_, backstopKey := LoginFailureKeys(s.KeyPrefix, email)
	ctx, cancel = s.valkeyContext(r)
	allowed, wait, err = s.reserveAttempt(ctx, key, maxLoginFailures)
	cancel()
	if err != nil {
		s.valkeyFailed(w, "count sign-in attempt", err)
		return
	}
	if !allowed {
		tooManySignIns(w, wait, tooManyFailures)
		return
	}
	ctx, cancel = s.valkeyContext(r)
	allowed, wait, err = s.reserveAttempt(ctx, backstopKey, maxLoginFailuresAllSources)
	cancel()
	if err != nil {
		s.refundAttempt(r, key)
		s.valkeyFailed(w, "count sign-in attempt", err)
		return
	}
	if !allowed {
		s.refundAttempt(r, key)
		tooManySignIns(w, wait, tooManyFailures)
		return
	}

	// One password check per source at a time, so one source cannot hold the
	// slots of the others. A request refused here or for lack of a slot says
	// nothing about the account and is not counted against it.
	releaseSource, ok := s.sourceGate.tryAcquire(source)
	if !ok {
		s.refundAttempt(r, key, backstopKey)
		w.Header().Set("Retry-After", "1")
		writeError(w, http.StatusTooManyRequests, codeTooMany, "too many sign-ins at once from this address; try again in a moment")
		return
	}
	defer releaseSource()
	// Only a few password checks run at once.
	release, ok := s.acquireVerifySlot(r.Context())
	if !ok {
		s.refundAttempt(r, key, backstopKey)
		w.Header().Set("Retry-After", "1")
		signInUnavailable(w)
		return
	}
	user, ok, reason, exists, err := s.checkPasswordHoldingSlot(r.Context(), release, email, password)
	if err != nil {
		s.internalError(w, r, err)
		return
	}
	return passwordCheck{User: user, OK: ok, Reason: reason, Exists: exists, FailureKey: key, ClientAddress: clientAddress}, false
}

// announceBreakGlass tells people that a local account signed in: a warn line in
// the service log (the audit entry already exists) and a Slack message to every
// channel that hears about production runs. Single sign-on is the normal way
// in, so a local sign-in should be noticed. A failure here is logged and never
// stops the sign-in.
func (s *server) announceBreakGlass(r *http.Request, email string) {
	ctx := context.WithoutCancel(r.Context())
	s.Log.Warn("break-glass sign-in", "email", email)
	channels, err := store.ProductionNotificationChannels(ctx, s.Pool)
	if err == nil {
		err = notify.EnqueueBreakGlassSignIn(ctx, s.Pool, channels, email, s.Now())
	}
	if err != nil {
		s.Log.Error("announce break-glass sign-in", "error", err.Error())
	}
}

// recordFailedLogin audits a failed sign-in of an account that exists. Anyone
// can make unlimited failures with made-up addresses and the audit log cannot
// be pruned, so those are only logged. The answer and its timing are the same
// either way: the unknown case makes one database round trip too, and both are
// dwarfed by the password check.
func (s *server) recordFailedLogin(r *http.Request, email, reason string, accountExists bool, clientAddress string) {
	ctx := context.WithoutCancel(r.Context())
	if !accountExists {
		s.Log.Warn("failed sign-in for an unknown email", "reason", reason)
		_, _ = s.Pool.Exec(ctx, "SELECT 1")
		return
	}
	detail := map[string]any{"email": truncate(email, maxEmailLength), "reason": reason, "client_ip": clientAddress}
	if err := audit.Record(ctx, s.Pool, nil, s.Now(), audit.Event{
		Action: "auth.login_failed", TargetType: "user", TargetID: "", Detail: detail}); err != nil {
		s.Log.Error("audit failed sign-in", "error", err.Error())
	}
}

// startSession signs the user in whichever way they proved who they are: the
// session the client already holds ends, a new one with an id of our own making
// is created (a planted session id is never adopted), the sign-in is audited
// with detail and the cookie is set. It writes nothing but that cookie; the
// caller answers. Errors wrap session.ErrUnavailable (Valkey), auth.ErrDisabled
// or are internal.
func (s *server) startSession(w http.ResponseWriter, r *http.Request, userID int64, detail map[string]any) (auth.Principal, error) {
	ctx, cancel := context.WithTimeout(r.Context(), valkeyTimeout)
	defer cancel()
	if old, has := session.IDFromRequest(r); has {
		if err := s.Sessions.Delete(ctx, old); err != nil {
			return auth.Principal{}, err
		}
	}
	created, err := s.Sessions.Create(ctx, userID)
	if err != nil {
		return auth.Principal{}, err
	}
	principal, err := auth.Resolve(r.Context(), s.Pool, userID, viaSession)
	if err == nil {
		err = audit.Record(r.Context(), s.Pool, &principal, s.Now(), audit.Event{
			Action: "auth.login", TargetType: "user", TargetID: strconv.FormatInt(userID, 10), Detail: detail})
	}
	if err == nil {
		err = store.RecordSignIn(r.Context(), s.Pool, userID, s.Now())
	}
	if err != nil {
		s.deleteSession(r, created.ID)
		return auth.Principal{}, err
	}
	session.SetCookie(w, created)
	return principal, nil
}

// checkPassword reports whether email and password name an enabled user who
// signs in with a password. Every path, including an unknown email, a user
// without a password and a SAML user, verifies one argon2id hash (the dummy one
// when there is nothing real to check), so the cost does not reveal which case
// it was. reason is for the audit log only; accountExists tells whether the
// email belongs to a user at all (of any source), which decides if a failure is audited.
func (s *server) checkPassword(ctx context.Context, email, password string) (user store.User, ok bool, reason string, accountExists bool, err error) {
	hash, known := s.dummyHash, false
	if hasControlText(email, false) {
		// Such an address cannot exist (and PostgreSQL refuses to look for it):
		// it is an unknown email, verified against the dummy hash like one.
		err = store.ErrNotFound
	} else {
		user, err = store.UserByEmail(ctx, s.Pool, email)
	}
	switch {
	case err == nil:
		stored, hashErr := store.PasswordHash(ctx, s.Pool, user.ID)
		switch {
		case hashErr == nil:
			hash, known = stored, true
		case !errors.Is(hashErr, store.ErrNotFound):
			return store.User{}, false, "", false, hashErr
		}
	case !errors.Is(err, store.ErrNotFound):
		return store.User{}, false, "", false, err
	}
	accountExists = err == nil
	matches, verifyErr := auth.VerifyPassword(hash, password)
	if verifyErr != nil {
		// A stored hash that cannot be read: refuse, and say so in the log (the
		// error names no hash content).
		s.Log.Error("stored password hash is unusable", "user_id", user.ID, "error", verifyErr.Error())
		matches = false
	}
	switch {
	case !known || !matches:
		return store.User{}, false, "bad_credentials", accountExists, nil
	case user.Disabled:
		return store.User{}, false, "disabled", accountExists, nil
	}
	return user, true, "", true, nil
}

// checkPasswordHoldingSlot runs checkPassword and always gives the slot back,
// even if the check panics.
func (s *server) checkPasswordHoldingSlot(ctx context.Context, release func(), email, password string) (store.User, bool, string, bool, error) {
	defer release()
	return s.checkPassword(ctx, email, password)
}

// acquireVerifySlot waits briefly for permission to run a password check.
func (s *server) acquireVerifySlot(ctx context.Context) (release func(), ok bool) {
	timer := time.NewTimer(s.VerifyWait)
	defer timer.Stop()
	select {
	case s.verifySlots <- struct{}{}:
		return func() { <-s.verifySlots }, true
	case <-timer.C:
	case <-ctx.Done():
	}
	return nil, false
}

// truncate cuts s to at most n bytes without splitting a character (a split
// one is invalid UTF-8, which PostgreSQL refuses).
func truncate(s string, n int) string {
	if len(s) <= n {
		return s
	}
	for n > 0 && !utf8.RuneStart(s[n]) {
		n--
	}
	return s[:n]
}

func (s *server) logout(w http.ResponseWriter, r *http.Request) {
	principal, _ := PrincipalFrom(r.Context())
	if principal.Via == viaToken {
		// A token logs out by revoking itself, and only itself.
		err := s.auditedWrite(r, func(ctx context.Context, tx pgx.Tx) (audit.Event, error) {
			err := store.RevokeToken(ctx, tx, principal.TokenID, principal.UserID, s.Now())
			return audit.Event{Action: "token.revoke", TargetType: "token", TargetID: idString(principal.TokenID),
				Detail: map[string]any{"via": "logout"}}, err
		})
		if err != nil {
			s.writeAccessError(w, r, err, "token")
			return
		}
		w.WriteHeader(http.StatusNoContent)
		return
	}
	if principal.Via == viaSession {
		if id, ok := session.IDFromRequest(r); ok {
			ctx, cancel := context.WithTimeout(r.Context(), valkeyTimeout)
			defer cancel()
			if err := s.Sessions.Delete(ctx, id); err != nil {
				s.valkeyFailed(w, "delete session", err)
				return
			}
		}
		session.ClearCookie(w)
		if err := audit.Record(r.Context(), s.Pool, &principal, s.Now(), audit.Event{
			Action: "auth.logout", TargetType: "user", TargetID: strconv.FormatInt(principal.UserID, 10)}); err != nil {
			s.Log.Error("audit sign-out", "error", err.Error())
		}
	}
	w.WriteHeader(http.StatusNoContent)
}
