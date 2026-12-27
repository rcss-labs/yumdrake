//go:build integration

package api

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/rcss-labs/yumdrake/internal/auth"
	"github.com/rcss-labs/yumdrake/internal/db"
	"github.com/rcss-labs/yumdrake/internal/session"
	"github.com/rcss-labs/yumdrake/internal/store"
)

// send runs one request through the handler. Zero-value arguments are left
// out: no bearer token, no cookie, no Origin.
type sent struct {
	method, path, bearer, sessionID, origin string
	// forwardedFor is sent as X-Forwarded-For, to play a client behind a proxy.
	forwardedFor string
	body         any
}

func (h *harness) send(r sent) *httptest.ResponseRecorder {
	h.t.Helper()
	var reader *bytes.Reader
	if r.body != nil {
		raw, err := json.Marshal(r.body)
		if err != nil {
			h.t.Fatalf("encode body: %v", err)
		}
		reader = bytes.NewReader(raw)
	} else {
		reader = bytes.NewReader(nil)
	}
	req := httptest.NewRequest(r.method, r.path, reader)
	if r.bearer != "" {
		req.Header.Set("Authorization", "Bearer "+r.bearer)
	}
	if r.sessionID != "" {
		req.AddCookie(&http.Cookie{Name: session.CookieName, Value: r.sessionID})
	}
	if r.origin != "" {
		req.Header.Set("Origin", r.origin)
	}
	if r.forwardedFor != "" {
		req.Header.Set("X-Forwarded-For", r.forwardedFor)
	}
	rec := httptest.NewRecorder()
	h.handler.ServeHTTP(rec, req)
	h.bodiesMu.Lock()
	h.bodies = append(h.bodies, rec.Body.String())
	h.bodiesMu.Unlock()
	return rec
}

// failure describes a response without printing its body, which could hold a
// credential: only the status and the error code.
func failure(rec *httptest.ResponseRecorder) string {
	var body map[string]any
	_ = json.Unmarshal(rec.Body.Bytes(), &body)
	e, _ := body["error"].(map[string]any)
	code, _ := e["code"].(string)
	return http.StatusText(rec.Code) + " (" + code + ")"
}

func errorCodeOf(rec *httptest.ResponseRecorder) string {
	var body map[string]any
	_ = json.Unmarshal(rec.Body.Bytes(), &body)
	e, _ := body["error"].(map[string]any)
	code, _ := e["code"].(string)
	return code
}

func (h *harness) expect(rec *httptest.ResponseRecorder, status int, code string) {
	h.t.Helper()
	if rec.Code != status || (code != "" && errorCodeOf(rec) != code) {
		h.t.Fatalf("got status %d %s, want %d %s", rec.Code, failure(rec), status, code)
	}
}

func TestNoCredentialsIs401(t *testing.T) {
	h := newHarness(t)
	for _, path := range []string{"/api/v1/folders", "/api/v1/me", "/api/v1/no-such-route"} {
		rec := h.send(sent{method: "GET", path: path})
		h.expect(rec, http.StatusUnauthorized, "unauthorized")
	}
	// A cookie with a well-formed but unknown id and a malformed bearer token
	// are no better than nothing.
	h.expect(h.send(sent{method: "GET", path: "/api/v1/folders", sessionID: validLookingSessionID()}), http.StatusUnauthorized, "unauthorized")
	h.expect(h.send(sent{method: "GET", path: "/api/v1/folders", bearer: "ymd_not-a-token"}), http.StatusUnauthorized, "unauthorized")
}

func validLookingSessionID() string { return strings.Repeat("A", 43) }

func TestBearerTokenAuthenticates(t *testing.T) {
	h := newHarness(t)
	user := h.newUser("bearer")
	token, _ := h.newToken(user.ID)

	rec := h.send(sent{method: "GET", path: "/api/v1/me", bearer: token})
	h.expect(rec, http.StatusOK, "")
	var me struct {
		ID     int64  `json:"id"`
		Email  string `json:"email"`
		Name   string `json:"name"`
		Admin  bool   `json:"admin"`
		Grants []any  `json:"grants"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &me); err != nil || me.ID != user.ID || me.Email != user.Email || me.Admin || me.Grants == nil {
		t.Fatalf("/me for a plain user = %+v (decode error %v)", me, err)
	}

	// A bearer request is not a cookie request: no SameOrigin check, even with a
	// foreign Origin, and a valid cookie next to it is ignored.
	h.grant(user.ID, "manage_access")
	rec = h.send(sent{method: "POST", path: "/api/v1/admin/groups", bearer: token, origin: "https://evil.test", body: map[string]string{"name": "from-cli"}})
	h.expect(rec, http.StatusCreated, "")

	cookieOfAdmin := h.newSession(h.admin.ID)
	rec = h.send(sent{method: "GET", path: "/api/v1/me", bearer: "ymd_wrong", sessionID: cookieOfAdmin})
	h.expect(rec, http.StatusUnauthorized, "unauthorized")
}

func TestRevokedTokenIs401(t *testing.T) {
	h := newHarness(t)
	user := h.newUser("revoked")
	token, tok := h.newToken(user.ID)
	h.expect(h.send(sent{method: "GET", path: "/api/v1/me", bearer: token}), http.StatusOK, "")
	if err := store.RevokeToken(context.Background(), h.pool, tok.ID, user.ID, time.Now()); err != nil {
		t.Fatalf("RevokeToken: %v", err)
	}
	h.expect(h.send(sent{method: "GET", path: "/api/v1/me", bearer: token}), http.StatusUnauthorized, "unauthorized")
}

func TestSessionCookieAuthenticates(t *testing.T) {
	h := newHarness(t)
	user := h.newUser("cookie")
	id := h.newSession(user.ID)
	rec := h.send(sent{method: "GET", path: "/api/v1/me", sessionID: id})
	h.expect(rec, http.StatusOK, "")
	if !strings.Contains(rec.Body.String(), user.Email) {
		t.Fatalf("/me did not return the signed-in user (%s)", failure(rec))
	}
	h.expect(h.send(sent{method: "GET", path: "/api/v1/jobs", sessionID: id}), http.StatusOK, "")
}

func TestCookiePostFromOtherOriginIsForbidden(t *testing.T) {
	h := newHarness(t)
	id := h.newSession(h.admin.ID)
	body := map[string]string{"name": "csrf-group"}

	groupsBefore := len(h.mustDo("GET", "/api/v1/admin/groups", nil, http.StatusOK)["groups"].([]any))
	for _, origin := range []string{"https://evil.test", "null", "http://yumdrake.test"} {
		rec := h.send(sent{method: "POST", path: "/api/v1/admin/groups", sessionID: id, origin: origin, body: body})
		h.expect(rec, http.StatusForbidden, "forbidden")
	}
	// No Origin and no Sec-Fetch-Site: not provably same-origin either.
	h.expect(h.send(sent{method: "POST", path: "/api/v1/admin/groups", sessionID: id, body: body}), http.StatusForbidden, "forbidden")

	if list := h.mustDo("GET", "/api/v1/admin/groups", nil, http.StatusOK); len(list["groups"].([]any)) != groupsBefore {
		t.Fatalf("a forbidden request created a group: %v", list["groups"])
	}
	// Reads do not need an Origin, and the right Origin may write.
	h.expect(h.send(sent{method: "GET", path: "/api/v1/folders", sessionID: id, origin: "https://evil.test"}), http.StatusOK, "")
	h.expect(h.send(sent{method: "POST", path: "/api/v1/admin/groups", sessionID: id, origin: publicURL, body: body}), http.StatusCreated, "")
}

func TestDisabledUserIsRefusedAndSessionDeleted(t *testing.T) {
	h := newHarness(t)
	user := h.newUser("disabled")
	id := h.newSession(user.ID)
	h.expect(h.send(sent{method: "GET", path: "/api/v1/me", sessionID: id}), http.StatusOK, "")

	if err := store.SetDisabled(context.Background(), h.pool, user.ID, true); err != nil {
		t.Fatalf("SetDisabled: %v", err)
	}
	h.expect(h.send(sent{method: "GET", path: "/api/v1/me", sessionID: id}), http.StatusUnauthorized, "unauthorized")
	if _, err := h.sessions.Get(context.Background(), id); !errors.Is(err, session.ErrNoSession) {
		t.Fatalf("session after the refusal: Get = %v, want ErrNoSession", err)
	}
	// Enabling the user again does not bring the old session back.
	if err := store.SetDisabled(context.Background(), h.pool, user.ID, false); err != nil {
		t.Fatalf("SetDisabled: %v", err)
	}
	h.expect(h.send(sent{method: "GET", path: "/api/v1/me", sessionID: id}), http.StatusUnauthorized, "unauthorized")
}

func TestValkeyDownCookieIs503AndTokenStillWorks(t *testing.T) {
	h := newHarness(t)
	shortenValkeyTimeout(t)
	dead := openValkey(t, "127.0.0.1:1")
	h.rebuild(func(d *Deps) {
		d.Sessions = session.NewManager(dead, time.Now, session.TestRecordKey())
		d.Valkey = dead
	})

	rec := h.send(sent{method: "GET", path: "/api/v1/me", sessionID: validLookingSessionID()})
	h.expect(rec, http.StatusServiceUnavailable, "unavailable")
	if !strings.Contains(rec.Body.String(), "Sign-in is temporarily unavailable") {
		t.Errorf("message of the 503 = %s", failure(rec))
	}
	h.expect(h.send(sent{method: "GET", path: "/api/v1/me", bearer: h.adminToken}), http.StatusOK, "")
}

func TestBootstrapTokenNoLongerWorks(t *testing.T) {
	h := newHarness(t)
	// What used to be the shared secret of every route is now just a bad token.
	for _, old := range []string{"test-bootstrap-token-0123456789-abcdef", "e2e-bootstrap-token-0123456789abcdef"} {
		h.expect(h.send(sent{method: "GET", path: "/api/v1/folders", bearer: old}), http.StatusUnauthorized, "unauthorized")
	}
}

// Every Plan 2 write leaves an audit entry made by the caller, and none of
// them holds a secret.
func TestPlan2WritesRecordAuditEntries(t *testing.T) {
	h := newHarness(t)
	h.pushInventory("c1")
	h.pushJob("j1")
	h.setInventorySource()
	h.registerJob()
	const secret = "ghp_audit-must-not-hold-this"
	h.mustDo("POST", "/api/v1/admin/github-connections", map[string]any{"owner": "acme", "method": "token", "token": secret}, http.StatusCreated)

	// Registering makes the file's folder, as the caller, and pins the job in it: the sync that follows moves nothing.
	want := []string{"inventory.source_set", "folder.create", "job.register", "connection.create"}
	if got := h.auditActions(); strings.Join(got, ",") != strings.Join(want, ",") {
		t.Fatalf("audit actions = %v, want %v", got, want)
	}
	for _, e := range h.auditEntries() {
		if e.Actor != h.admin.Email || e.ActorID == nil || *e.ActorID != h.admin.ID {
			t.Errorf("entry %s has actor %q, want the admin", e.Action, e.Actor)
		}
		if strings.Contains(string(e.Detail), secret) || strings.Contains(strings.ToLower(string(e.Detail)), "private_key") {
			t.Errorf("entry %s detail holds a secret-looking value", e.Action)
		}
	}
}

// A write whose audit entry cannot be stored does not happen.
func TestWriteIsUndoneWhenItsAuditEntryFails(t *testing.T) {
	h := newHarness(t)
	if _, err := h.pool.Exec(context.Background(), "ALTER TABLE audit_log ADD CONSTRAINT refuse_all CHECK (false) NOT VALID"); err != nil {
		t.Fatalf("make audit inserts fail: %v", err)
	}
	h.expect(h.send(sent{method: "PUT", path: "/api/v1/admin/inventory-source", bearer: h.adminToken,
		body: map[string]string{"repo": invRepo, "branch": "main", "path": invPath}}), http.StatusInternalServerError, "internal")
	if _, err := h.pool.Exec(context.Background(), "ALTER TABLE audit_log DROP CONSTRAINT refuse_all"); err != nil {
		t.Fatalf("restore audit table: %v", err)
	}
	if _, ok, _ := store.GetInventorySource(context.Background(), h.pool); ok {
		t.Error("inventory source is stored although its audit entry failed")
	}
}

// A database failure while checking a token is the server's problem, not a bad credential.
func TestTokenCheckDatabaseFailureIs503Not401(t *testing.T) {
	h := newHarness(t)
	broken, err := db.Open(context.Background(), h.dbURL)
	if err != nil {
		t.Fatalf("open pool: %v", err)
	}
	broken.Close()
	h.rebuild(func(d *Deps) { d.Pool = broken })
	h.expect(h.send(sent{method: "GET", path: "/api/v1/me", bearer: h.adminToken}), http.StatusServiceUnavailable, "unavailable")
}

// Every registered route: without credentials 401; without the grant 403 (or
// allowed, for view); with the grant never 403. A route added without a
// decision, or wired to the wrong action, shows up here.
// adminOnlyRoutes need Admin on top of their action.
var adminOnlyRoutes = map[string]bool{
	"PUT /api/v1/admin/sso":                        true,
	"POST /api/v1/admin/users/{id}/tokens":         true,
	"POST /api/v1/admin/users/{id}/password-reset": true, // session only: a token gets 403
	"POST /api/v1/admin/change-windows":            true,
	"PUT /api/v1/admin/change-windows/{id}":        true,
	"DELETE /api/v1/admin/change-windows/{id}":     true,
}

// sessionOnlyRoutes answer 403 to any request made with a token.
var sessionOnlyRoutes = map[string]bool{
	"POST /api/v1/cli/login/confirm":   true,
	"GET /api/v1/cli/login/request":    true,
	"POST /api/v1/tokens":              true,
	"POST /api/v1/calendar/feed":       true, // TestCalendarFeedNeedsABrowserSessionToCreate
	"PATCH /api/v1/tokens/{id}":        true,
	"DELETE /api/v1/tokens/{id}":       true,
	"POST /api/v1/me/password":         true,
	"GET /api/v1/admin/tokens":         true,
	"PATCH /api/v1/admin/tokens/{id}":  true,
	"DELETE /api/v1/admin/tokens/{id}": true,
}

func TestEveryRouteEnforcesItsAction(t *testing.T) {
	h := newHarness(t)
	h.withSyncer(stubSyncer{})
	routes := (&server{}).routes()
	// Written from the task brief, independently of the code's own table: a
	// route given the wrong action, or added or dropped, makes this differ.
	expected := map[string]auth.Action{
		"GET /api/v1/me":                               auth.View,
		"POST /api/v1/me/password":                     auth.View,
		"POST /api/v1/auth/logout":                     auth.View,
		"GET /api/v1/inventory":                        auth.View,
		"GET /api/v1/inventory/services/{name}":        auth.ViewInventory,
		"POST /api/v1/inventory/sync":                  auth.ManageInventory,
		"GET /api/v1/admin/inventory-source":           auth.ManageConnections,
		"PUT /api/v1/admin/inventory-source":           auth.ManageConnections,
		"GET /api/v1/admin/github-connections":         auth.ManageConnections,
		"POST /api/v1/admin/github-connections":        auth.ManageConnections,
		"GET /api/v1/admin/aws-accounts":               auth.ManageConnections,
		"POST /api/v1/admin/aws-accounts":              auth.ManageConnections,
		"PUT /api/v1/admin/aws-accounts/{id}":          auth.ManageConnections,
		"PUT /api/v1/admin/github-connections/{id}":    auth.ManageConnections,
		"POST /api/v1/admin/aws-accounts/{id}/test":    auth.ManageConnections,
		"GET /api/v1/admin/sso":                        auth.ManageAccess,
		"PUT /api/v1/admin/sso":                        auth.ManageAccess,
		"POST /api/v1/admin/sso/test":                  auth.ManageAccess,
		"GET /api/v1/folders":                          auth.View,
		"GET /api/v1/jobs":                             auth.View,
		"POST /api/v1/jobs":                            auth.ManageJobs,
		"GET /api/v1/jobs/{id}":                        auth.View,
		"PUT /api/v1/jobs/{id}":                        auth.ManageJobs,
		"DELETE /api/v1/jobs/{id}":                     auth.ManageJobs,
		"POST /api/v1/jobs/{id}/sync":                  auth.ManageJobs,
		"GET /api/v1/jobs/{id}/versions":               auth.View,
		"GET /api/v1/jobs/{id}/config-branches":        auth.View,
		"GET /api/v1/versions/running":                 auth.View,
		"GET /api/v1/admin/users":                      auth.ManageAccess,
		"POST /api/v1/admin/users":                     auth.ManageAccess,
		"POST /api/v1/admin/users/{id}/tokens":         auth.ManageAccess,
		"PATCH /api/v1/admin/tokens/{id}":              auth.ManageAccess,
		"POST /api/v1/admin/users/{id}/password-reset": auth.ManageAccess,
		"GET /api/v1/admin/tokens":                     auth.ManageAccess,
		"DELETE /api/v1/admin/tokens/{id}":             auth.ManageAccess,
		"PATCH /api/v1/admin/users/{id}":               auth.ManageAccess,
		"DELETE /api/v1/admin/users/{id}":              auth.ManageAccess,
		"GET /api/v1/admin/groups":                     auth.ManageAccess,
		"POST /api/v1/admin/groups":                    auth.ManageAccess,
		"PATCH /api/v1/admin/groups/{id}":              auth.ManageAccess,
		"GET /api/v1/admin/idp-mappings":               auth.ManageAccess,
		"GET /api/v1/admin/idp-mappings/{idpGroup}":    auth.ManageAccess,
		"PUT /api/v1/admin/idp-mappings/{idpGroup}":    auth.ManageAccess,
		"DELETE /api/v1/admin/idp-mappings/{idpGroup}": auth.ManageAccess,
		"GET /api/v1/admin/grants":                     auth.ManageAccess,
		"POST /api/v1/admin/grants":                    auth.ManageAccess,
		"DELETE /api/v1/admin/grants/{id}":             auth.ManageAccess,
		"GET /api/v1/admin/audit":                      auth.ViewAudit,
		"GET /api/v1/admin/audit/filters":              auth.ViewAudit,
		"GET /api/v1/tokens":                           auth.View,
		"POST /api/v1/tokens":                          auth.View,
		"PATCH /api/v1/tokens/{id}":                    auth.View,
		"DELETE /api/v1/tokens/{id}":                   auth.View,
		"POST /api/v1/cli/login/confirm":               auth.View,
		"GET /api/v1/cli/login/request":                auth.View,
		// Run permissions depend on the run's target (a grant may be scoped),
		// so they are checked in the handlers; the route itself needs view.
		"POST /api/v1/jobs/{id}/runs":                           auth.View,
		"GET /api/v1/runs":                                      auth.View,
		"GET /api/v1/runs/filters":                              auth.View,
		"GET /api/v1/runs/{id}":                                 auth.View,
		"GET /api/v1/runs/{id}/log":                             auth.View,
		"GET /api/v1/runs/{id}/plan":                            auth.View,
		"GET /api/v1/runs/{id}/changes":                         auth.View,
		"GET /api/v1/runs/{id}/handoff":                         auth.View,
		"GET /api/v1/runs/{id}/blockers":                        auth.View,
		"GET /api/v1/runs/{id}/events":                          auth.View,
		"POST /api/v1/runs/{id}/start":                          auth.View,
		"POST /api/v1/runs/{id}/cancel":                         auth.View,
		"POST /api/v1/runs/{id}/restore":                        auth.View,
		"POST /api/v1/runs/{id}/rerun-failed":                   auth.View,
		"GET /api/v1/approvals":                                 auth.View,
		"POST /api/v1/runs/{id}/approve":                        auth.View,
		"GET /api/v1/step-approvals":                            auth.View,
		"GET /api/v1/runs/{id}/step-approvals":                  auth.View,
		"POST /api/v1/step-approvals/{id}/approve":              auth.View,
		"POST /api/v1/step-approvals/{id}/reject":               auth.View,
		"POST /api/v1/runs/{id}/reject":                         auth.View,
		"POST /api/v1/runs/{id}/legs/{leg}/reconcile":           auth.View,
		"POST /api/v1/runs/{id}/legs/{leg}/check-again":         auth.View,
		"POST /api/v1/admin/runs/{id}/release-locks":            auth.ManageAccess,
		"GET /api/v1/calendar":                                  auth.View,
		"GET /api/v1/change-windows":                            auth.View,
		"POST /api/v1/admin/change-windows":                     auth.ManageConnections,
		"PUT /api/v1/admin/change-windows/{id}":                 auth.ManageConnections,
		"DELETE /api/v1/admin/change-windows/{id}":              auth.ManageConnections,
		"POST /api/v1/runs/{id}/emergency-start":                auth.View,
		"POST /api/v1/runs/{id}/emergency-start/confirm":        auth.View,
		"GET /api/v1/calendar/feed":                             auth.View,
		"POST /api/v1/calendar/feed":                            auth.View,
		"DELETE /api/v1/calendar/feed":                          auth.View,
		"GET /api/v1/freezes":                                   auth.View,
		"POST /api/v1/admin/freezes":                            auth.Freeze,
		"DELETE /api/v1/admin/freezes/{id}":                     auth.LiftFreeze,
		"GET /api/v1/schedules":                                 auth.View,
		"GET /api/v1/schedules/{id}":                            auth.View,
		"POST /api/v1/schedules":                                auth.ManageSchedules,
		"PUT /api/v1/schedules/{id}":                            auth.ManageSchedules,
		"POST /api/v1/schedules/{id}/pause":                     auth.ManageSchedules,
		"POST /api/v1/schedules/{id}/resume":                    auth.ManageSchedules,
		"DELETE /api/v1/schedules/{id}":                         auth.ManageSchedules,
		"GET /api/v1/jobs/{id}/triggers":                        auth.View,
		"GET /api/v1/jobs/{id}/triggers/{name}":                 auth.View,
		"POST /api/v1/jobs/{id}/triggers/{name}/enable":         auth.View,
		"POST /api/v1/jobs/{id}/triggers/{name}/disable":        auth.View,
		"POST /api/v1/jobs/{id}/triggers/{name}/pause":          auth.View,
		"POST /api/v1/jobs/{id}/triggers/{name}/resume":         auth.View,
		"GET /api/v1/admin/slack":                               auth.ManageConnections,
		"PUT /api/v1/admin/slack":                               auth.ManageConnections,
		"POST /api/v1/admin/slack/test":                         auth.ManageConnections,
		"GET /api/v1/admin/digests":                             auth.ManageConnections,
		"PUT /api/v1/admin/digests/{name}":                      auth.ManageConnections,
		"DELETE /api/v1/admin/digests/{name}":                   auth.ManageConnections,
		"GET /api/v1/settings/general":                          auth.View,
		"PUT /api/v1/settings/general":                          auth.ManageConnections,
		"GET /api/v1/settings/terragrunt":                       auth.ManageConnections,
		"PUT /api/v1/settings/terragrunt":                       auth.ManageConnections,
		"GET /api/v1/settings/helm":                             auth.ManageConnections,
		"PUT /api/v1/settings/helm":                             auth.ManageConnections,
		"GET /api/v1/admin/helm-repositories":                   auth.ManageConnections,
		"POST /api/v1/admin/helm-repositories":                  auth.ManageConnections,
		"PUT /api/v1/admin/helm-repositories/{id}":              auth.ManageConnections,
		"DELETE /api/v1/admin/helm-repositories/{id}":           auth.ManageConnections,
		"GET /api/v1/analytics/overview":                        auth.View,
		"GET /api/v1/analytics/step-health":                     auth.View,
		"GET /api/v1/analytics/step-health/failures":            auth.View,
		"GET /api/v1/analytics/step-health/types":               auth.View,
		"GET /api/v1/analytics/step-health/breakdown":           auth.View,
		"GET /api/v1/analytics/step-health/runs":                auth.View,
		"GET /api/v1/queue":                                     auth.View,
		"GET /api/v1/services/{name}":                           auth.View,
		"GET /api/v1/system/health":                             auth.ManageConnections,
		"GET /api/v1/admin/secrets":                             auth.ViewSecrets,
		"POST /api/v1/admin/secrets":                            auth.ManageSecrets,
		"PATCH /api/v1/admin/secrets/{id}":                      auth.ManageSecrets,
		"DELETE /api/v1/admin/secrets/{id}":                     auth.ManageSecrets,
		"GET /api/v1/assistant/status":                          auth.View,
		"POST /api/v1/assistant/chat":                           auth.View,
		"POST /api/v1/assistant/palette":                        auth.View,
		"GET /api/v1/assistant/conversations":                   auth.View,
		"GET /api/v1/assistant/conversations/{id}":              auth.View,
		"DELETE /api/v1/assistant/conversations/{id}":           auth.View,
		"PUT /api/v1/assistant/requests/{id}/feedback":          auth.View,
		"POST /api/v1/assistant/cards/{id}/opened":              auth.View,
		"GET /api/v1/admin/assistant":                           auth.ManageConnections,
		"PUT /api/v1/admin/assistant":                           auth.ManageConnections,
		"POST /api/v1/admin/assistant/test":                     auth.ManageConnections,
		"POST /api/v1/admin/assistant/prices/refresh":           auth.ManageConnections,
		"GET /api/v1/admin/assistant/changes":                   auth.ManageConnections,
		"GET /api/v1/admin/assistant/usage":                     auth.ManageConnections,
		"GET /api/v1/admin/assistant/usage/people/{id}":         auth.ManageConnections,
		"GET /api/v1/admin/assistant/usage/groups/{id}":         auth.ManageConnections,
		"GET /api/v1/admin/assistant/activity":                  auth.ManageConnections,
		"GET /api/v1/admin/assistant/activity.csv":              auth.ManageConnections,
		"GET /api/v1/admin/terraducktel-connections":            auth.ManageConnections,
		"POST /api/v1/admin/terraducktel-connections":           auth.ManageConnections,
		"PUT /api/v1/admin/terraducktel-connections/{id}":       auth.ManageConnections,
		"DELETE /api/v1/admin/terraducktel-connections/{id}":    auth.ManageConnections,
		"POST /api/v1/admin/terraducktel-connections/{id}/test": auth.ManageConnections,
		"GET /api/v1/services/{name}/live/health":               auth.View,
		"GET /api/v1/services/{name}/live/stopped-tasks":        auth.View,
		"GET /api/v1/services/{name}/live/logs":                 auth.View, // view_logs on the environment is checked in the handler
		"GET /api/v1/admin/snyk-connection":                     auth.ManageConnections,
		"PUT /api/v1/admin/snyk-connection":                     auth.ManageConnections,
		"DELETE /api/v1/admin/snyk-connection":                  auth.ManageConnections,
		"POST /api/v1/admin/snyk-connection/test":               auth.ManageConnections,
	}
	if len(routes) != len(expected) {
		t.Fatalf("routes() has %d routes, the expected table %d", len(routes), len(expected))
	}
	for _, route := range routes {
		if want, ok := expected[route.pattern]; !ok || want != route.action {
			t.Errorf("route %q has action %q; the brief says %q (listed: %v)", route.pattern, route.action, want, ok)
		}
	}
	// An unlisted path is not served, even to an admin.
	h.expect(h.send(sent{method: "GET", path: "/api/v1/not-in-the-table", bearer: h.adminToken}), http.StatusNotFound, "not_found")
	plain := h.newUser("routeplain")
	plainToken, _ := h.newToken(plain.ID)
	granted := map[auth.Action]string{}
	for _, route := range routes {
		method, pattern, _ := strings.Cut(route.pattern, " ")
		path := strings.NewReplacer("{name}", "x", "{idpGroup}", "x", "{id}", "999999", "{leg}", "999999").Replace(pattern)
		name := route.pattern

		if rec := h.send(sent{method: method, path: path}); rec.Code != http.StatusUnauthorized {
			t.Errorf("%s without credentials: %s, want 401", name, failure(rec))
		}
		bearer := plainToken
		if route.pattern == "POST /api/v1/auth/logout" {
			// Logging out with a token revokes it: use a throwaway one.
			bearer, _ = h.newToken(plain.ID)
		}
		rec := h.send(sent{method: method, path: path, bearer: bearer})
		if route.action == auth.View {
			// Confirming a device sign-in and minting or revoking a token need a
			// browser session: a token gets 403 by design.
			if rec.Code == http.StatusForbidden && !sessionOnlyRoutes[route.pattern] {
				t.Errorf("%s needs only view but a plain user got 403", name)
			}
			continue
		}
		if rec.Code != http.StatusForbidden {
			t.Errorf("%s without a grant: %s, want 403", name, failure(rec))
		}
		token, ok := granted[route.action]
		if !ok {
			u := h.newUser("route" + string(route.action))
			h.grant(u.ID, string(route.action))
			token, _ = h.newToken(u.ID)
			granted[route.action] = token
		}
		// Changing the SSO settings needs Admin on top of manage_access; session-only routes refuse any token.
		if rec := h.send(sent{method: method, path: path, bearer: token}); rec.Code == http.StatusForbidden && !adminOnlyRoutes[route.pattern] && !sessionOnlyRoutes[route.pattern] {
			t.Errorf("%s with %s granted still got 403", name, route.action)
		}
	}
}

// A pattern registered next to the table, without a permission decision, must
// never reach its handler.
func TestRouteOutsideTheTableIsNeverServed(t *testing.T) {
	h := newHarness(t)
	reached := false
	deps := h.deps
	deps.Now = time.Now
	s := &server{Deps: deps}
	handler := s.authenticate(s.authenticatedMux(func(mux *http.ServeMux) {
		mux.HandleFunc("GET /api/v1/sneaky", func(w http.ResponseWriter, _ *http.Request) {
			reached = true
			w.WriteHeader(http.StatusOK)
		})
	}))
	req := httptest.NewRequest("GET", "/api/v1/sneaky", nil)
	req.Header.Set("Authorization", "Bearer "+h.adminToken)
	rec := httptest.NewRecorder()
	handler.ServeHTTP(rec, req)
	if reached || rec.Code != http.StatusNotFound {
		t.Fatalf("a route outside the table: reached=%v, %s; want it refused with 404", reached, failure(rec))
	}
}
