//go:build integration

package api

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"net/netip"
	"strconv"
	"strings"
	gosync "sync"
	"testing"
	"time"

	valkey "github.com/valkey-io/valkey-go"

	"github.com/rcss-labs/yumdrake/internal/auth"
	"github.com/rcss-labs/yumdrake/internal/session"
	"github.com/rcss-labs/yumdrake/internal/store"
)

const newTestPassword = "another correct horse staple"

func (h *harness) changePassword(sessionID, current, next string, extra ...func(*sent)) *httptest.ResponseRecorder {
	h.t.Helper()
	r := sent{method: "POST", path: "/api/v1/me/password", sessionID: sessionID, origin: publicURL,
		body: map[string]string{"current_password": current, "new_password": next}}
	for _, change := range extra {
		change(&r)
	}
	return h.send(r)
}

func (h *harness) storedHash(userID int64) string {
	h.t.Helper()
	hash, err := store.PasswordHash(context.Background(), h.pool, userID)
	if err != nil {
		h.t.Fatalf("PasswordHash: %v", err)
	}
	return hash
}

// failureCounters returns the values of the failed sign-in counters of an
// email (every source, then the backstop), keyed by Valkey key.
func (h *harness) failureCounters(email string) map[string]int64 {
	h.t.Helper()
	ctx := context.Background()
	pattern, backstop := LoginFailureKeys(h.deps.KeyPrefix, email)
	keys := []string{backstop}
	var cursor uint64
	for {
		entry, err := h.valkey.Do(ctx, h.valkey.B().Scan().Cursor(cursor).Match(pattern).Count(500).Build()).AsScanEntry()
		if err != nil {
			h.t.Fatalf("scan counters: %v", err)
		}
		keys = append(keys, entry.Elements...)
		if cursor = entry.Cursor; cursor == 0 {
			break
		}
	}
	out := map[string]int64{}
	for _, key := range keys {
		n, err := h.valkey.Do(ctx, h.valkey.B().Get().Key(key).Build()).AsInt64()
		if valkey.IsValkeyNil(err) {
			continue
		}
		if err != nil {
			h.t.Fatalf("read counter: %v", err)
		}
		out[key] = n
	}
	return out
}

func (h *harness) auditWith(action string) []store.AuditEntry {
	h.t.Helper()
	var out []store.AuditEntry
	for _, e := range h.auditEntries() {
		if e.Action == action {
			out = append(out, e)
		}
	}
	return out
}

func TestChangePasswordWrongCurrentRefusedAndCounted(t *testing.T) {
	h := newHarness(t)
	user := h.newUser("wrongcurrent")
	sid := h.newSession(user.ID)
	if n := len(h.failureCounters(user.Email)); n != 0 {
		t.Fatalf("counters before = %d, want 0", n)
	}

	rec := h.changePassword(sid, "not the current one", newTestPassword)
	h.expect(rec, http.StatusBadRequest, "invalid")
	if !strings.Contains(rec.Body.String(), "the current password is wrong") {
		t.Errorf("message = %s", failure(rec))
	}
	var perSource int64
	for key, n := range h.failureCounters(user.Email) {
		if strings.Contains(key, "login-failures:") {
			perSource += n
		}
	}
	if perSource != 1 {
		t.Errorf("per-email counter = %d, want 1", perSource)
	}
	got := h.auditWith("user.password_change_refused")
	if len(got) != 1 || !strings.Contains(string(got[0].Detail), "bad_credentials") {
		t.Errorf("user.password_change_refused rows = %v, want one with reason bad_credentials", got)
	}
	h.expect(h.login(user.Email, testPassword), http.StatusOK, "")
}

func TestChangePasswordRefusesToken(t *testing.T) {
	h := newHarness(t)
	user := h.newUser("tokenchange")
	token, _ := h.newToken(user.ID)
	before := h.storedHash(user.ID)

	rec := h.send(sent{method: "POST", path: "/api/v1/me/password", bearer: token,
		body: map[string]string{"current_password": testPassword, "new_password": newTestPassword}})
	h.expect(rec, http.StatusForbidden, "forbidden")
	if !strings.Contains(rec.Body.String(), "password change needs a browser session") {
		t.Errorf("message = %s", failure(rec))
	}
	if h.storedHash(user.ID) != before {
		t.Error("a token changed the password")
	}
	if got := h.auditWith("user.password_change_refused"); len(got) != 1 {
		t.Errorf("refused audit rows = %d, want 1", len(got))
	}
}

func TestChangePasswordEndsOtherSessionsKeepsCurrent(t *testing.T) {
	h := newHarness(t)
	user := h.newUser("othersessions")
	a, b := h.newSession(user.ID), h.newSession(user.ID)
	token, _ := h.newToken(user.ID)

	h.expect(h.changePassword(a, testPassword, newTestPassword), http.StatusNoContent, "")

	h.expect(h.send(sent{method: "GET", path: "/api/v1/me", sessionID: a}), http.StatusOK, "")
	h.expect(h.send(sent{method: "GET", path: "/api/v1/me", sessionID: b}), http.StatusUnauthorized, "unauthorized")
	h.expect(h.send(sent{method: "GET", path: "/api/v1/me", bearer: token}), http.StatusOK, "")
	h.expect(h.login(user.Email, newTestPassword), http.StatusOK, "")
	h.expect(h.login(user.Email, testPassword), http.StatusUnauthorized, "unauthorized")
	if got := h.auditWith("user.password_change"); len(got) != 1 {
		t.Errorf("user.password_change rows = %d, want 1", len(got))
	}
}

func TestChangePasswordClearsLockoutCounters(t *testing.T) {
	h := newHarness(t)
	user := h.newUser("clearcounters")
	sid := h.newSession(user.ID)
	ctx := context.Background()
	perSource := loginFailureKey(h.deps.KeyPrefix, user.Email, "203.0.113.9")
	_, backstop := LoginFailureKeys(h.deps.KeyPrefix, user.Email)
	for _, key := range []string{perSource, backstop} {
		if err := h.valkey.Do(ctx, h.valkey.B().Set().Key(key).Value("3").Build()).Error(); err != nil {
			t.Fatalf("seed counter: %v", err)
		}
	}

	h.expect(h.changePassword(sid, testPassword, newTestPassword), http.StatusNoContent, "")

	if left := h.failureCounters(user.Email); len(left) != 0 {
		t.Errorf("counters left after the change: %d, want none", len(left))
	}
}

func TestChangePasswordWeakAfterCorrectCurrentNotCounted(t *testing.T) {
	h := newHarness(t)
	user := h.newUser("weakuncounted")
	sid := h.newSession(user.ID)

	h.expect(h.changePassword(sid, testPassword, "short"), http.StatusBadRequest, "invalid")
	for key, n := range h.failureCounters(user.Email) {
		// Like sign-in, only the email's counter for this source is reset; the
		// all-sources backstop is left to expire.
		if n != 0 && !strings.Contains(key, "login-failures-all:") {
			t.Errorf("counter %s = %d after a correct current password, want 0 (or gone)", key, n)
		}
	}
}

// The hashing of the new password takes a verify slot like a sign-in does, so
// password changes cannot push the number of 64 MiB hashes past the cap.
func TestChangePasswordHashRespectsVerifySlots(t *testing.T) {
	h := newHarness(t)
	user := h.newUser("hashslots")
	sid := h.newSession(user.ID)
	before := h.storedHash(user.ID)

	deps := h.deps
	deps.Now = time.Now
	deps.VerifyWait = 20 * time.Millisecond
	s := &server{Deps: deps, verifySlots: make(chan struct{}, 1), sourceGate: newSourceGate()}
	// The current password is checked with the slot free; then the slot is taken.
	s.afterCurrentPasswordCheck = func() { s.verifySlots <- struct{}{} }
	handler := s.authenticate(s.authenticatedMux(nil))

	body, _ := json.Marshal(map[string]string{"current_password": testPassword, "new_password": newTestPassword})
	req := httptest.NewRequest("POST", "/api/v1/me/password", bytes.NewReader(body))
	req.Header.Set("Origin", publicURL)
	req.AddCookie(&http.Cookie{Name: session.CookieName, Value: sid})
	rec := httptest.NewRecorder()
	handler.ServeHTTP(rec, req)

	if rec.Code != http.StatusServiceUnavailable || rec.Header().Get("Retry-After") != "1" {
		t.Fatalf("status %d, Retry-After %q; want 503 and 1", rec.Code, rec.Header().Get("Retry-After"))
	}
	if h.storedHash(user.ID) != before {
		t.Error("the password changed without a hashing slot")
	}
}

func TestChangePasswordRefusals(t *testing.T) {
	for name, tc := range map[string]struct {
		// setup makes the user and returns their session, and a check run after the refusal.
		setup   func(t *testing.T, h *harness) (sessionID string, after func(t *testing.T))
		current string
		next    string
		message string
	}{
		"the new password is the current one": {
			setup: func(t *testing.T, h *harness) (string, func(*testing.T)) {
				user := h.newUser("samepassword")
				before := h.storedHash(user.ID)
				return h.newSession(user.ID), func(t *testing.T) {
					if h.storedHash(user.ID) != before {
						t.Error("the hash changed")
					}
				}
			},
			current: testPassword, next: testPassword,
			message: "the new password must differ from the current one",
		},
		"a SAML user's password is managed by the identity provider": {
			setup: func(t *testing.T, h *harness) (string, func(*testing.T)) {
				saml, err := store.UpsertSAMLUser(context.Background(), h.pool, uniqueEmail(t, "samlchange"), "Saml", time.Now())
				if err != nil {
					t.Fatalf("UpsertSAMLUser: %v", err)
				}
				return h.newSession(saml.ID), func(t *testing.T) {
					if got := h.auditWith("user.password_change_refused"); len(got) != 1 {
						t.Errorf("refused audit rows = %d, want 1", len(got))
					}
				}
			},
			current: testPassword, next: newTestPassword,
			message: "your password is managed by your identity provider",
		},
	} {
		t.Run(name, func(t *testing.T) {
			h := newHarness(t)
			sid, after := tc.setup(t, h)
			rec := h.changePassword(sid, tc.current, tc.next)
			h.expect(rec, http.StatusBadRequest, "invalid")
			if !strings.Contains(rec.Body.String(), tc.message) {
				t.Errorf("message = %s", failure(rec))
			}
			after(t)
		})
	}
}

func TestChangePasswordWeakRefused(t *testing.T) {
	h := newHarness(t)
	user := h.newUser("weakchange")
	sid := h.newSession(user.ID)
	before := h.storedHash(user.ID)

	rec := h.changePassword(sid, testPassword, "short")
	h.expect(rec, http.StatusBadRequest, "invalid")
	if !strings.Contains(rec.Body.String(), auth.ErrWeakPassword.Error()) {
		t.Errorf("message = %s", failure(rec))
	}
	if h.storedHash(user.ID) != before {
		t.Error("the hash changed")
	}
	// Both fields are required.
	h.expect(h.changePassword(sid, "", newTestPassword), http.StatusBadRequest, "invalid")
	h.expect(h.changePassword(sid, testPassword, ""), http.StatusBadRequest, "invalid")
}

// failingSMEMBERS is a Valkey client that works except that listing a user's
// sessions fails, which is the first step of ending them.
type failingSMEMBERS struct{ valkey.Client }

func (f failingSMEMBERS) Do(ctx context.Context, cmd valkey.Completed) valkey.ValkeyResult {
	if c := cmd.Commands(); len(c) > 0 && strings.EqualFold(c[0], "SMEMBERS") {
		return valkey.NewErrorResult(context.DeadlineExceeded)
	}
	return f.Client.Do(ctx, cmd)
}

func TestChangePasswordValkeyDownChangesNothing(t *testing.T) {
	h := newHarness(t)
	shortenValkeyTimeout(t)
	user := h.newUser("valkeydownchange")
	sid := h.newSession(user.ID)
	before := h.storedHash(user.ID)

	// Signed in and counting work; ending the other sessions does not.
	h.rebuild(func(d *Deps) {
		d.Sessions = session.NewManager(failingSMEMBERS{h.valkey}, time.Now, session.TestRecordKey(), session.WithKeyPrefix(h.deps.KeyPrefix))
	})
	rec := h.changePassword(sid, testPassword, newTestPassword)
	h.expect(rec, http.StatusServiceUnavailable, "unavailable")
	if h.storedHash(user.ID) != before {
		t.Error("the password changed although the sessions could not be ended")
	}
	if got := h.auditWith("user.password_change"); len(got) != 0 {
		t.Errorf("user.password_change rows = %d, want none", len(got))
	}
}

func TestChangePasswordAuditHasNoSecret(t *testing.T) {
	h := newHarness(t)
	user := h.newUser("auditsecret")
	sid := h.newSession(user.ID)
	const wrong = "a wrong password value"

	h.expect(h.changePassword(sid, wrong, newTestPassword), http.StatusBadRequest, "invalid")
	h.expect(h.changePassword(sid, testPassword, newTestPassword), http.StatusNoContent, "")

	entries := h.auditEntries()
	if len(entries) == 0 {
		t.Fatal("no audit entries")
	}
	for _, e := range entries {
		text := e.Action + e.TargetID + string(e.Detail)
		for _, secret := range []string{testPassword, newTestPassword, wrong} {
			if strings.Contains(text, secret) {
				t.Errorf("audit entry %s (%s) holds a password", e.Action, strconv.FormatInt(e.ID, 10))
			}
		}
	}
}

// ---- reset links ----

const (
	genericRedeemMessage = "this reset link is invalid, used or expired"
	redeemPath           = "/api/v1/auth/password-reset"
)

func (h *harness) createReset(sessionID string, userID int64, extra ...func(*sent)) *httptest.ResponseRecorder {
	h.t.Helper()
	r := sent{method: "POST", path: "/api/v1/admin/users/" + strconv.FormatInt(userID, 10) + "/password-reset",
		sessionID: sessionID, origin: publicURL}
	for _, change := range extra {
		change(&r)
	}
	return h.send(r)
}

// resetTokenFor has the admin make a link for the user and returns its token.
func (h *harness) resetTokenFor(userID int64) string {
	h.t.Helper()
	rec := h.createReset(h.newSession(h.admin.ID), userID)
	h.expect(rec, http.StatusCreated, "")
	var body struct {
		Link string `json:"link"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &body); err != nil {
		h.t.Fatalf("decode: %v", err)
	}
	_, fragment, ok := strings.Cut(body.Link, "#")
	if !ok {
		h.t.Fatalf("link has no fragment")
	}
	return fragment
}

func (h *harness) redeem(token, newPassword string, extra ...func(*sent)) *httptest.ResponseRecorder {
	h.t.Helper()
	r := sent{method: "POST", path: redeemPath, origin: publicURL,
		body: map[string]string{"token": token, "new_password": newPassword}}
	for _, change := range extra {
		change(&r)
	}
	return h.send(r)
}

func (h *harness) expectGenericRedeemRefusal(rec *httptest.ResponseRecorder) {
	h.t.Helper()
	h.expect(rec, http.StatusBadRequest, "invalid")
	if !strings.Contains(rec.Body.String(), genericRedeemMessage) {
		h.t.Fatalf("message = %s, want the generic one", rec.Body.String())
	}
}

func (h *harness) resetRows(userID int64) int {
	h.t.Helper()
	var n int
	if err := h.pool.QueryRow(context.Background(), `SELECT count(*) FROM password_resets WHERE user_id = $1`, userID).Scan(&n); err != nil {
		h.t.Fatalf("count resets: %v", err)
	}
	return n
}

func TestResetTokenWorksOnce(t *testing.T) {
	h := newHarness(t)
	user := h.newUser("resetonce")
	token := h.resetTokenFor(user.ID)

	rec := h.redeem(token, newTestPassword)
	h.expect(rec, http.StatusNoContent, "")
	h.expectGenericRedeemRefusal(h.redeem(token, newTestPassword))
	h.expect(h.login(user.Email, newTestPassword), http.StatusOK, "")
	h.expect(h.login(user.Email, testPassword), http.StatusUnauthorized, "unauthorized")
	got := h.auditWith("user.password_reset_create")
	if len(got) != 1 {
		t.Fatalf("create audit rows = %d, want 1", len(got))
	}
	var detail map[string]any
	if err := json.Unmarshal(got[0].Detail, &detail); err != nil || detail["via"] != "api" || detail["email"] != user.Email {
		t.Errorf("create audit detail = %s, want via api and the email", got[0].Detail)
	}
}

func TestResetTokenExpired(t *testing.T) {
	h := newHarness(t)
	user := h.newUser("resetexpired")
	token := h.resetTokenFor(user.ID)

	h.rebuild(func(d *Deps) { d.Now = func() time.Time { return time.Now().Add(auth.ResetTokenTTL + time.Second) } })
	h.expectGenericRedeemRefusal(h.redeem(token, newTestPassword))
	h.expect(h.login(user.Email, testPassword), http.StatusOK, "")
}

func TestSecondResetVoidsFirst(t *testing.T) {
	h := newHarness(t)
	user := h.newUser("resettwice")
	first := h.resetTokenFor(user.ID)
	second := h.resetTokenFor(user.ID)

	h.expectGenericRedeemRefusal(h.redeem(first, newTestPassword))
	h.expect(h.redeem(second, newTestPassword), http.StatusNoContent, "")
}

func TestResetStoredValueIsNotToken(t *testing.T) {
	h := newHarness(t)
	user := h.newUser("resetstored")
	token := h.resetTokenFor(user.ID)

	var stored []byte
	if err := h.pool.QueryRow(context.Background(), `SELECT token_hash FROM password_resets WHERE user_id = $1`, user.ID).Scan(&stored); err != nil {
		t.Fatalf("read the reset row: %v", err)
	}
	raw, err := base64.RawURLEncoding.DecodeString(token)
	if err != nil {
		t.Fatalf("token is not base64url: %v", err)
	}
	sum := sha256.Sum256(raw)
	if bytes.Equal(stored, raw) || bytes.Equal(stored, []byte(token)) {
		t.Error("the stored value is the token itself")
	}
	if !bytes.Equal(stored, sum[:]) {
		t.Error("the stored value is not sha256 of the token")
	}
	h.expect(h.redeem(token, newTestPassword), http.StatusNoContent, "")
	for _, e := range h.auditEntries() {
		if strings.Contains(e.Action+e.TargetID+string(e.Detail), token) || strings.Contains(string(e.Detail), base64.RawURLEncoding.EncodeToString(sum[:])) {
			t.Errorf("audit entry %s holds the token or its hash", e.Action)
		}
	}
	if strings.Contains(h.logs.String(), token) {
		t.Error("the log holds the token")
	}
}

func TestResetPowerRule(t *testing.T) {
	h := newHarness(t)
	adminSession := h.newSession(h.admin.ID)
	ctx := context.Background()

	manager := h.newUser("resetmanager")
	h.grant(manager.ID, "manage_access")
	managerSession := h.newSession(manager.ID)

	t.Run("manage_access caller cannot reset any other user", func(t *testing.T) {
		plain := h.newUser("resetplain")
		rec := h.createReset(managerSession, plain.ID)
		h.expect(rec, http.StatusForbidden, "forbidden")
		if !strings.Contains(rec.Body.String(), errAdminRequired.Error()) {
			t.Errorf("message = %s", failure(rec))
		}
		if h.resetRows(plain.ID) != 0 {
			t.Error("a refused reset left a row")
		}
		if got := h.auditWith("user.password_reset_refused"); len(got) == 0 {
			t.Error("no refused audit row")
		}
	})
	t.Run("an administrator resets a plain user", func(t *testing.T) {
		plain := h.newUser("resetplainbyadmin")
		h.expect(h.createReset(adminSession, plain.ID), http.StatusCreated, "")
	})
	t.Run("manage_access caller cannot reset a user in a group with wider grants", func(t *testing.T) {
		wide := h.newUser("resetwide")
		h.grant(wide.ID, "manage_jobs") // the manager does not hold manage_jobs
		rec := h.createReset(managerSession, wide.ID)
		h.expect(rec, http.StatusForbidden, "forbidden")
		if h.resetRows(wide.ID) != 0 {
			t.Error("a refused reset left a row")
		}
		if got := h.auditWith("user.password_reset_refused"); len(got) == 0 {
			t.Error("no refused audit row")
		}
	})
	t.Run("manage_access caller cannot reset an administrator", func(t *testing.T) {
		rec := h.createReset(managerSession, h.admin.ID)
		h.expect(rec, http.StatusForbidden, "forbidden")
		if !strings.Contains(rec.Body.String(), errAdminRequired.Error()) {
			t.Errorf("message = %s", failure(rec))
		}
		if h.resetRows(h.admin.ID) != 0 {
			t.Error("a refused reset left a row")
		}
	})
	t.Run("an administrator resets an administrator", func(t *testing.T) {
		other := h.newUser("resetotheradmin")
		groups, err := store.ListGroups(ctx, h.pool)
		if err != nil {
			t.Fatal(err)
		}
		for _, g := range groups {
			if g.Admin {
				if err := store.SetManualMembership(ctx, h.pool, other.ID, g.ID, true); err != nil {
					t.Fatal(err)
				}
			}
		}
		h.expect(h.createReset(adminSession, other.ID), http.StatusCreated, "")
	})
	t.Run("nobody resets themselves", func(t *testing.T) {
		rec := h.createReset(adminSession, h.admin.ID)
		h.expect(rec, http.StatusForbidden, "forbidden")
		if !strings.Contains(rec.Body.String(), "use the change password form on your profile for your own password") {
			t.Errorf("message = %s", failure(rec))
		}
		if h.resetRows(h.admin.ID) != 0 {
			t.Error("a self reset left a row")
		}
	})
}

func TestResetRefusedForUsersWhoCannotGetAResetLink(t *testing.T) {
	for name, tc := range map[string]struct {
		// make creates the user and returns their id, and a check run after the refusal.
		make    func(t *testing.T, h *harness) (userID int64, after func(t *testing.T))
		message string
	}{
		"disabled": {
			make: func(t *testing.T, h *harness) (int64, func(*testing.T)) {
				disabled := h.newUser("resetdisabled")
				if err := store.SetDisabled(context.Background(), h.pool, disabled.ID, true); err != nil {
					t.Fatal(err)
				}
				return disabled.ID, nil
			},
			message: "this user is disabled",
		},
		"service": {
			make: func(t *testing.T, h *harness) (int64, func(*testing.T)) {
				service, err := store.CreateLocalUser(context.Background(), h.pool, uniqueEmail(t, "resetservice"), "svc", "service", "")
				if err != nil {
					t.Fatal(err)
				}
				return service.ID, nil
			},
			message: "only local users can be given a reset link",
		},
		"SAML": {
			make: func(t *testing.T, h *harness) (int64, func(*testing.T)) {
				saml, err := store.UpsertSAMLUser(context.Background(), h.pool, uniqueEmail(t, "samlreset"), "Saml", time.Now())
				if err != nil {
					t.Fatalf("UpsertSAMLUser: %v", err)
				}
				return saml.ID, func(t *testing.T) {
					if got := h.auditWith("user.password_reset_refused"); len(got) != 1 {
						t.Errorf("refused audit rows = %d, want 1", len(got))
					}
				}
			},
			message: "this user signs in through the identity provider; their password is managed there",
		},
	} {
		t.Run(name, func(t *testing.T) {
			h := newHarness(t)
			userID, after := tc.make(t, h)
			rec := h.createReset(h.newSession(h.admin.ID), userID)
			h.expect(rec, http.StatusUnprocessableEntity, "invalid")
			if !strings.Contains(rec.Body.String(), tc.message) {
				t.Errorf("message = %s", failure(rec))
			}
			if h.resetRows(userID) != 0 {
				t.Error("a refused reset left a row")
			}
			if after != nil {
				after(t)
			}
		})
	}
}

func TestResetRefusesToken(t *testing.T) {
	h := newHarness(t)
	user := h.newUser("resettoken")
	rec := h.send(sent{method: "POST", path: "/api/v1/admin/users/" + strconv.FormatInt(user.ID, 10) + "/password-reset", bearer: h.adminToken})
	h.expect(rec, http.StatusForbidden, "forbidden")
	if h.resetRows(user.ID) != 0 {
		t.Error("a token made a reset link")
	}
}

func TestResetLinkFormat(t *testing.T) {
	h := newHarness(t)
	user := h.newUser("resetformat")
	before := time.Now()
	rec := h.createReset(h.newSession(h.admin.ID), user.ID)
	h.expect(rec, http.StatusCreated, "")
	var body struct {
		Link      string `json:"link"`
		ExpiresAt string `json:"expires_at"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &body); err != nil {
		t.Fatal(err)
	}
	fragment, ok := strings.CutPrefix(body.Link, publicURL+"/reset-password#")
	if !ok || len(fragment) != 43 {
		t.Errorf("link = %q, want %s/reset-password# and 43 characters", body.Link, publicURL)
	}
	expires, err := time.Parse(time.RFC3339, body.ExpiresAt)
	if err != nil {
		t.Fatalf("expires_at %q is not RFC 3339: %v", body.ExpiresAt, err)
	}
	if d := expires.Sub(before); d < 23*time.Hour+59*time.Minute || d > 24*time.Hour+time.Minute {
		t.Errorf("expires in %v, want about 24h", d)
	}
}

func resetSourceCount(t *testing.T, h *harness, address string) int64 {
	t.Helper()
	key := resetSourceKey(h.deps.KeyPrefix, sourceKey(netip.MustParseAddr(address)))
	n, err := h.valkey.Do(context.Background(), h.valkey.B().Get().Key(key).Build()).AsInt64()
	if valkey.IsValkeyNil(err) {
		return 0
	}
	if err != nil {
		t.Fatalf("read reset counter: %v", err)
	}
	return n
}

func TestRedeemThrottled(t *testing.T) {
	h := newHarness(t)
	h.trustTestProxy()
	user := h.newUser("redeemthrottle")
	const source = "198.51.100.7"
	from := func(r *sent) { r.forwardedFor = source }

	for i := range maxLoginsPerSource {
		rec := h.redeem("short", newTestPassword, from)
		if rec.Code != http.StatusBadRequest {
			t.Fatalf("attempt %d = %s, want 400", i+1, failure(rec))
		}
	}
	rec := h.redeem("short", newTestPassword, from)
	h.expect(rec, http.StatusTooManyRequests, "too_many_requests")
	if rec.Header().Get("Retry-After") == "" {
		t.Error("no Retry-After on the 429")
	}
	// Guessing reset tokens never locks anybody out of signing in.
	h.expect(h.loginFrom(source, user.Email, testPassword), http.StatusOK, "")
}

func TestRedeemEndsAllSessionsAndDoesNotSignIn(t *testing.T) {
	h := newHarness(t)
	user := h.newUser("redeemsessions")
	a, b := h.newSession(user.ID), h.newSession(user.ID)
	perSource := loginFailureKey(h.deps.KeyPrefix, user.Email, "203.0.113.9")
	_, backstop := LoginFailureKeys(h.deps.KeyPrefix, user.Email)
	for _, key := range []string{perSource, backstop} {
		if err := h.valkey.Do(context.Background(), h.valkey.B().Set().Key(key).Value("3").Build()).Error(); err != nil {
			t.Fatal(err)
		}
	}
	token := h.resetTokenFor(user.ID)

	rec := h.redeem(token, newTestPassword)
	h.expect(rec, http.StatusNoContent, "")
	if sessionCookie(rec) != nil || len(rec.Result().Cookies()) != 0 {
		t.Error("a redeem set a cookie")
	}
	for _, id := range []string{a, b} {
		h.expect(h.send(sent{method: "GET", path: "/api/v1/me", sessionID: id}), http.StatusUnauthorized, "unauthorized")
	}
	if left := h.failureCounters(user.Email); len(left) != 0 {
		t.Errorf("counters left after a redeem: %d", len(left))
	}
	redeems := h.auditWith("user.password_reset_redeem")
	if len(redeems) != 1 || !strings.Contains(string(redeems[0].Detail), user.Email) || !strings.Contains(string(redeems[0].Detail), "client_ip") {
		t.Errorf("redeem audit rows = %v", redeems)
	}
	if redeems[0].ActorID != nil {
		t.Error("the redeem audit row has an actor; it should be anonymous")
	}
}

func TestRedeemMalformedTokenGeneric(t *testing.T) {
	h := newHarness(t)
	h.trustTestProxy()
	const source = "198.51.100.8"
	from := func(r *sent) { r.forwardedFor = source }
	unknown, _, err := auth.NewResetToken()
	if err != nil {
		t.Fatal(err)
	}
	tokens := []string{
		"", "short", strings.Repeat("A", 42), strings.Repeat("A", 44), strings.Repeat("!", 43),
		strings.Repeat("+", 43), unknown + "\n", unknown, // the last is well formed but unknown
	}
	var first string
	for i, token := range tokens {
		rec := h.redeem(token, newTestPassword, from)
		h.expectGenericRedeemRefusal(rec)
		if i == 0 {
			first = rec.Body.String()
		} else if rec.Body.String() != first {
			t.Errorf("token %q answered a different body from the others", token)
		}
	}
	if got := resetSourceCount(t, h, source); got != int64(len(tokens)) {
		t.Errorf("reset counter = %d, want %d: every attempt must be counted", got, len(tokens))
	}
}

func TestRedeemWeakPasswordKeepsToken(t *testing.T) {
	h := newHarness(t)
	user := h.newUser("redeemweak")
	token := h.resetTokenFor(user.ID)

	rec := h.redeem(token, "short")
	h.expect(rec, http.StatusBadRequest, "invalid")
	if !strings.Contains(rec.Body.String(), auth.ErrWeakPassword.Error()) {
		t.Errorf("message = %s", failure(rec))
	}
	if h.resetRows(user.ID) != 1 {
		t.Error("a weak password used up the token")
	}
	h.expect(h.redeem(token, newTestPassword), http.StatusNoContent, "")
}

func TestRedeemConcurrentOnlyOneWins(t *testing.T) {
	h := newHarness(t)
	h.trustTestProxy()
	user := h.newUser("redeemrace")
	token := h.resetTokenFor(user.ID)

	// Different sources, so the per-source gate does not serialise the two.
	codes := make([]int, 2)
	var wg gosync.WaitGroup
	start := make(chan struct{})
	for i, source := range []string{"198.51.100.21", "198.51.100.22"} {
		wg.Add(1)
		go func() {
			defer wg.Done()
			<-start
			codes[i] = h.redeem(token, newTestPassword+strconv.Itoa(i), func(r *sent) { r.forwardedFor = source }).Code
		}()
	}
	close(start)
	wg.Wait()
	wins, refused := 0, 0
	for _, code := range codes {
		switch code {
		case http.StatusNoContent:
			wins++
		case http.StatusBadRequest:
			refused++
		}
	}
	if wins != 1 || refused != 1 {
		t.Fatalf("codes = %v, want exactly one 204 and one 400", codes)
	}
}

func TestRedeemCrossOriginRefused(t *testing.T) {
	h := newHarness(t)
	user := h.newUser("redeemorigin")
	token := h.resetTokenFor(user.ID)

	h.expect(h.redeem(token, newTestPassword, func(r *sent) { r.origin = "https://evil.test" }), http.StatusForbidden, "")
	h.expect(h.redeem(token, newTestPassword, func(r *sent) { r.origin = "" }), http.StatusForbidden, "")
	if h.resetRows(user.ID) != 1 {
		t.Error("a cross-origin redeem used the token")
	}
	h.expect(h.redeem(token, newTestPassword), http.StatusNoContent, "")
}

func TestRedeemDisabledUserGeneric(t *testing.T) {
	h := newHarness(t)
	user := h.newUser("redeemdisabled")
	token := h.resetTokenFor(user.ID)
	if err := store.SetDisabled(context.Background(), h.pool, user.ID, true); err != nil {
		t.Fatal(err)
	}
	h.expectGenericRedeemRefusal(h.redeem(token, newTestPassword))
	if err := store.SetDisabled(context.Background(), h.pool, user.ID, false); err != nil {
		t.Fatal(err)
	}
	h.expect(h.login(user.Email, testPassword), http.StatusOK, "")
}

// resetTokenBy has the caller make a link for the user and returns its token.
func (h *harness) resetTokenBy(callerSession string, userID int64) string {
	h.t.Helper()
	rec := h.createReset(callerSession, userID)
	h.expect(rec, http.StatusCreated, "")
	var body struct {
		Link string `json:"link"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &body); err != nil {
		h.t.Fatalf("decode: %v", err)
	}
	_, fragment, _ := strings.Cut(body.Link, "#")
	return fragment
}

// newAdminCreator makes a user in the admin group who can manage access, and
// returns the user and the admin group's id.
func (h *harness) newAdminCreator(label string) (store.User, int64) {
	h.t.Helper()
	ctx := context.Background()
	creator := h.newUser(label)
	groups, err := store.ListGroups(ctx, h.pool)
	if err != nil {
		h.t.Fatal(err)
	}
	var adminGroup int64
	for _, g := range groups {
		if g.Admin {
			adminGroup = g.ID
		}
	}
	if err := store.SetManualMembership(ctx, h.pool, creator.ID, adminGroup, true); err != nil {
		h.t.Fatal(err)
	}
	h.grant(creator.ID, "manage_access")
	return creator, adminGroup
}

// A link is honoured only while its creator is still an administrator.
func TestRedeemRefusedAfterCreatorLosesAdmin(t *testing.T) {
	h := newHarness(t)
	creator, adminGroup := h.newAdminCreator("redeemlostadmin")
	user := h.newUser("redeemcreatorlostadmin")
	token := h.resetTokenBy(h.newSession(creator.ID), user.ID)
	before := h.storedHash(user.ID)
	if err := store.SetManualMembership(context.Background(), h.pool, creator.ID, adminGroup, false); err != nil {
		t.Fatal(err)
	}

	h.expectGenericRedeemRefusal(h.redeem(token, newTestPassword))
	if h.storedHash(user.ID) != before {
		t.Error("the password changed")
	}
}

func TestRedeemRefusedAfterCreatorDisabled(t *testing.T) {
	h := newHarness(t)
	manager, _ := h.newAdminCreator("redeemdisabledcreator")
	user := h.newUser("redeemcreatordisabled")
	token := h.resetTokenBy(h.newSession(manager.ID), user.ID)
	before := h.storedHash(user.ID)
	if err := store.SetDisabled(context.Background(), h.pool, manager.ID, true); err != nil {
		t.Fatal(err)
	}

	h.expectGenericRedeemRefusal(h.redeem(token, newTestPassword))
	if h.storedHash(user.ID) != before {
		t.Error("the password changed")
	}
}

func TestRedeemCLILinkSkipsCreatorCheck(t *testing.T) {
	h := newHarness(t)
	user := h.newUser("redeemcli")
	token, hash, err := auth.NewResetToken()
	if err != nil {
		t.Fatal(err)
	}
	now := time.Now()
	if err := store.PutPasswordReset(context.Background(), h.pool, user.ID, hash, nil, now, now.Add(auth.ResetTokenTTL)); err != nil {
		t.Fatal(err)
	}
	h.expect(h.redeem(token, newTestPassword), http.StatusNoContent, "")
	h.expect(h.login(user.Email, newTestPassword), http.StatusOK, "")
}

func TestChangePasswordVoidsPendingReset(t *testing.T) {
	h := newHarness(t)
	user := h.newUser("changevoidsreset")
	token := h.resetTokenFor(user.ID)
	h.expect(h.changePassword(h.newSession(user.ID), testPassword, newTestPassword), http.StatusNoContent, "")
	if h.resetRows(user.ID) != 0 {
		t.Error("a pending reset row survived the change")
	}
	h.expectGenericRedeemRefusal(h.redeem(token, "yet another correct horse"))
}
