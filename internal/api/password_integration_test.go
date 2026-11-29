//go:build integration

package api

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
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
	if got := h.auditWith("user.password_change_failed"); len(got) != 1 {
		t.Errorf("user.password_change_failed rows = %d, want 1", len(got))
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

func TestChangePasswordSameAsCurrentRefused(t *testing.T) {
	h := newHarness(t)
	user := h.newUser("samepassword")
	sid := h.newSession(user.ID)
	before := h.storedHash(user.ID)

	rec := h.changePassword(sid, testPassword, testPassword)
	h.expect(rec, http.StatusBadRequest, "invalid")
	if !strings.Contains(rec.Body.String(), "the new password must differ from the current one") {
		t.Errorf("message = %s", failure(rec))
	}
	if h.storedHash(user.ID) != before {
		t.Error("the hash changed")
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

func TestChangePasswordSAMLUserRefused(t *testing.T) {
	h := newHarness(t)
	saml, err := store.UpsertSAMLUser(context.Background(), h.pool, uniqueEmail(t, "samlchange"), "Saml", time.Now())
	if err != nil {
		t.Fatalf("UpsertSAMLUser: %v", err)
	}
	sid := h.newSession(saml.ID)

	rec := h.changePassword(sid, testPassword, newTestPassword)
	h.expect(rec, http.StatusBadRequest, "invalid")
	if !strings.Contains(rec.Body.String(), "your password is managed by your identity provider") {
		t.Errorf("message = %s", failure(rec))
	}
	if got := h.auditWith("user.password_change_refused"); len(got) != 1 {
		t.Errorf("refused audit rows = %d, want 1", len(got))
	}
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
		d.Sessions = session.NewManager(failingSMEMBERS{h.valkey}, time.Now, session.WithKeyPrefix(h.deps.KeyPrefix))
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

func TestChangePasswordCrossOriginRefused(t *testing.T) {
	h := newHarness(t)
	user := h.newUser("crossorigin")
	sid := h.newSession(user.ID)
	before := h.storedHash(user.ID)

	rec := h.changePassword(sid, testPassword, newTestPassword, func(r *sent) { r.origin = "https://evil.test" })
	h.expect(rec, http.StatusForbidden, "")
	if h.storedHash(user.ID) != before {
		t.Error("a cross-origin request changed the password")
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
