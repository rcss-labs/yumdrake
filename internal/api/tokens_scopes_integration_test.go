//go:build integration

package api

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/rcss-labs/yumdrake/internal/auth"
	"github.com/rcss-labs/yumdrake/internal/spec"
	"github.com/rcss-labs/yumdrake/internal/store"
)

// limitedToken makes a token for userID that is limited to the given grants.
func (h *harness) limitedToken(userID int64, readOnly bool, grants ...store.Grant) (string, store.Token) {
	h.t.Helper()
	plaintext, tok, err := auth.NewToken(context.Background(), h.pool, userID, "scoped", time.Hour, time.Now(),
		store.TokenPermissions{ReadOnly: readOnly, Grants: grants})
	if err != nil {
		h.t.Fatalf("NewToken: %v", err)
	}
	return plaintext, tok
}

func (h *harness) readOnlyFullToken(userID int64) (string, store.Token) {
	h.t.Helper()
	plaintext, tok, err := auth.NewToken(context.Background(), h.pool, userID, "reader", time.Hour, time.Now(),
		store.TokenPermissions{FullAccess: true, ReadOnly: true})
	if err != nil {
		h.t.Fatalf("NewToken: %v", err)
	}
	return plaintext, tok
}

// sessionSend is a request made from the owner's browser session.
func (h *harness) sessionSend(sessionID, method, path string, body any) *httptest.ResponseRecorder {
	h.t.Helper()
	return h.send(sent{method: method, path: path, sessionID: sessionID, origin: publicURL, body: body})
}

func runGrant(label string) store.Grant { return store.Grant{Action: "run", Label: label} }

func grantsBody(grants ...store.Grant) []map[string]any {
	out := make([]map[string]any, 0, len(grants))
	for _, g := range grants {
		out = append(out, map[string]any{"action": g.Action, "label": g.Label, "environment": g.Environment, "folder_id": g.FolderID})
	}
	return out
}

func TestLimitedTokenWithNoGrantsReadsButCannotChangeAnything(t *testing.T) {
	f := newRunFixture(t)
	runID := f.newRun(f.jobID, devEnvironment, "s1")
	f.exec("UPDATE runs SET state = 'failed' WHERE id = $1", runID)
	// The owner is a global administrator: the token must not borrow that.
	limited, _ := f.limitedToken(f.admin.ID, false)

	for _, path := range []string{"/api/v1/jobs", "/api/v1/runs", "/api/v1/folders", "/api/v1/me", "/api/v1/tokens", "/api/v1/approvals", "/api/v1/queue"} {
		f.expect(f.send(sent{method: "GET", path: path, bearer: limited}), http.StatusOK, "")
	}
	// A route that needs a grant is refused, and so is every one that checks inside the handler.
	jobRuns := fmt.Sprintf("/api/v1/jobs/%d/runs", f.jobID)
	for name, req := range map[string]sent{
		"create a run":    {method: "POST", path: jobRuns, body: selectionBody(devEnvironment, false, "s1")},
		"start a run":     {method: "POST", path: runPath(runID, "/start")},
		"cancel a run":    {method: "POST", path: runPath(runID, "/cancel")},
		"restore a run":   {method: "POST", path: runPath(runID, "/restore")},
		"re-run failed":   {method: "POST", path: runPath(runID, "/rerun-failed")},
		"approve a run":   {method: "POST", path: runPath(runID, "/approve"), body: map[string]any{"manifest_id": "x"}},
		"reject a run":    {method: "POST", path: runPath(runID, "/reject"), body: map[string]any{}},
		"reconcile a leg": {method: "POST", path: runPath(runID, "/legs/1/reconcile"), body: map[string]any{"outcome": "succeeded"}},
		"check a leg":     {method: "POST", path: runPath(runID, "/legs/1/check-again")},
		"register a job":  {method: "POST", path: "/api/v1/jobs", body: map[string]any{}},
		"create a grant":  {method: "POST", path: "/api/v1/admin/grants", body: map[string]any{"group_id": 1, "action": "run"}},
		"create a group":  {method: "POST", path: "/api/v1/admin/groups", body: map[string]any{"name": "x"}},
		"create a user":   {method: "POST", path: "/api/v1/admin/users", body: map[string]any{"email": "x@example.com", "name": "x", "password": "correct horse battery staple"}},
		"change SSO":      {method: "PUT", path: "/api/v1/admin/sso", body: map[string]any{}},
		"release locks":   {method: "POST", path: runPath(runID, "/release-locks")},
		"create a freeze": {method: "POST", path: "/api/v1/admin/freezes", body: map[string]any{"environment": devEnvironment}},
		"sync inventory":  {method: "POST", path: "/api/v1/inventory/sync"},
	} {
		if req.path == runPath(runID, "/release-locks") {
			req.path = fmt.Sprintf("/api/v1/admin/runs/%d/release-locks", runID)
		}
		req.bearer = limited
		rec := f.send(req)
		if rec.Code != http.StatusForbidden {
			t.Errorf("%s with a limited token with no grants = %d %s, want 403", name, rec.Code, rec.Body.String())
		}
		// The same request from the unlimited owner is not refused for permission, so the 403 above is the token's.
		req.bearer = f.adminToken
		if rec := f.send(req); rec.Code == http.StatusForbidden {
			t.Errorf("%s with the administrator's full token = 403 %s: the test request is wrong", name, rec.Body.String())
		}
	}
}

func TestLimitedTokenOfAnAdministratorIsNotAnAdministrator(t *testing.T) {
	h := newHarness(t)
	limited, tok := h.limitedToken(h.admin.ID, false, store.Grant{Action: "manage_access"})

	rec := h.send(sent{method: "GET", path: "/api/v1/me", bearer: limited})
	h.expect(rec, http.StatusOK, "")
	me := decodeObject(t, rec)
	if me["admin"] != false {
		t.Errorf("admin = %v, want false for a limited token", me["admin"])
	}
	token := me["token"].(map[string]any)
	if int64(token["id"].(float64)) != tok.ID || token["access"] != "limited" || token["read_only"] != false {
		t.Errorf("token = %v", token)
	}
	if grants := token["grants"].([]any); len(grants) != 1 || grants[0].(map[string]any)["action"] != "manage_access" {
		t.Errorf("token grants = %v", token["grants"])
	}
	// What it holds, it has: manage_access lets it make an ordinary group ...
	h.expect(h.send(sent{method: "POST", path: "/api/v1/admin/groups", bearer: limited, body: map[string]any{"name": "ordinary"}}), http.StatusCreated, "")
	// ... but not an administrator group, which needs the administrator itself.
	h.expect(h.send(sent{method: "POST", path: "/api/v1/admin/groups", bearer: limited, body: map[string]any{"name": "root", "admin": true}}), http.StatusForbidden, "forbidden")
	// The same grant on a full token of the same owner does.
	h.expect(h.send(sent{method: "POST", path: "/api/v1/admin/groups", bearer: h.adminToken, body: map[string]any{"name": "root", "admin": true}}), http.StatusCreated, "")
	// The owner's own view of themselves is unchanged for a full token and has a token entry.
	full := decodeObject(t, h.send(sent{method: "GET", path: "/api/v1/me", bearer: h.adminToken}))
	if full["admin"] != true || full["token"].(map[string]any)["access"] != "full" || len(full["token"].(map[string]any)["grants"].([]any)) != 0 {
		t.Errorf("full token /me = %v", full)
	}
	// A session has no token entry.
	session := decodeObject(t, h.sessionSend(h.newSession(h.admin.ID), "GET", "/api/v1/me", nil))
	if _, has := session["token"]; has || session["admin"] != true {
		t.Errorf("session /me = %v", session)
	}
}

func TestLimitedTokenActsOnlyInsideItsScopeAndNeverBeyondItsOwner(t *testing.T) {
	f := newRunFixture(t)
	jobRuns := fmt.Sprintf("/api/v1/jobs/%d/runs", f.jobID)
	dev := selectionBody(devEnvironment, false, "s1")
	prod := selectionBody(prodEnvironment, false, "s1")

	// An administrator's token limited to run on dev.
	devOnly, _ := f.limitedToken(f.admin.ID, false, runGrant("dev"))
	f.expect(f.send(sent{method: "POST", path: jobRuns, bearer: devOnly, body: dev}), http.StatusCreated, "")
	f.expect(f.send(sent{method: "POST", path: jobRuns, bearer: devOnly, body: prod}), http.StatusForbidden, "forbidden")
	// It holds run only: cancel is the owner's, not the token's.
	runID := f.newRun(f.jobID, devEnvironment, "s2")
	f.expect(f.send(sent{method: "POST", path: runPath(runID, "/cancel"), bearer: devOnly}), http.StatusForbidden, "forbidden")

	// A token cannot hold more than its owner does: the owner may run on dev only, the token asks for everything.
	owner, ownerID := f.userWithID("devrunner", runGrant("dev"))
	_ = owner
	everything, _ := f.limitedToken(ownerID, false, store.Grant{Action: "run"}, store.Grant{Action: "cancel"})
	f.expect(f.send(sent{method: "POST", path: jobRuns, bearer: everything, body: dev}), http.StatusCreated, "")
	f.expect(f.send(sent{method: "POST", path: jobRuns, bearer: everything, body: prod}), http.StatusForbidden, "forbidden")
	// Nor does it gain what the owner lacks later: cancel was never the owner's.
	f.expect(f.send(sent{method: "POST", path: runPath(runID, "/cancel"), bearer: everything}), http.StatusForbidden, "forbidden")
}

func TestLimitedTokenGrantOnAFolderCoversTheFoldersInsideIt(t *testing.T) {
	f := newRunFixture(t)
	ctx := context.Background()
	child, err := store.CreateFolderUnder(ctx, f.pool, "inner", f.folderID)
	if err != nil {
		t.Fatalf("CreateFolderUnder: %v", err)
	}
	job := spec.Job{ID: "inner", Title: "inner", Labels: []string{"dev"},
		Groups: []spec.Group{{ID: "g", Services: []string{"s1"}}},
		Steps:  []spec.Step{{Name: "deploy", Use: "ecs-deploy", Group: "g"}}}
	source, err := store.CreateJobSource(ctx, f.pool, store.JobSource{FolderID: child.ID, Repo: "acme/jobs", Branch: "main", Path: "inner.yaml"})
	if err != nil {
		t.Fatalf("CreateJobSource: %v", err)
	}
	if err := store.SaveJobGood(ctx, f.pool, source.ID, mustMarshal(t, job), "", job.ID, job.Title, "jc1", time.Now()); err != nil {
		t.Fatalf("SaveJobGood: %v", err)
	}
	if err := store.SaveJobProblems(ctx, f.pool, source.ID, nil, "jc1", true, time.Now()); err != nil {
		t.Fatalf("SaveJobProblems: %v", err)
	}
	inner := fmt.Sprintf("/api/v1/jobs/%d/runs", source.ID)
	outer := fmt.Sprintf("/api/v1/jobs/%d/runs", f.jobID)
	body := selectionBody(devEnvironment, false, "s1")

	onParent, _ := f.limitedToken(f.admin.ID, false, store.Grant{Action: "run", FolderID: f.folderID})
	f.expect(f.send(sent{method: "POST", path: outer, bearer: onParent, body: body}), http.StatusCreated, "")
	f.expect(f.send(sent{method: "POST", path: inner, bearer: onParent, body: body}), http.StatusCreated, "")
	onChild, _ := f.limitedToken(f.admin.ID, false, store.Grant{Action: "run", FolderID: child.ID})
	f.expect(f.send(sent{method: "POST", path: inner, bearer: onChild, body: body}), http.StatusCreated, "")
	f.expect(f.send(sent{method: "POST", path: outer, bearer: onChild, body: body}), http.StatusForbidden, "forbidden")
}

// A trigger's owner may normally pause it. A limited token is held to its own
// grants even for the owner's trigger.
func TestLimitedTokenIsNotLetInAsTheOwnerOfATrigger(t *testing.T) {
	f := newWebhookFixture(t)
	pause := triggerPath(f, "new-backend", "/pause")

	// The owner's full token may.
	full, _ := f.newToken(f.ownerID)
	f.expect(f.as(full, "POST", pause, nil), http.StatusOK, "")
	f.expect(f.as(full, "POST", triggerPath(f, "new-backend", "/resume"), nil), http.StatusOK, "")

	none, _ := f.limitedToken(f.ownerID, false)
	f.expect(f.as(none, "POST", pause, nil), http.StatusForbidden, "forbidden")
	f.expect(f.as(none, "POST", triggerPath(f, "new-backend", "/disable"), nil), http.StatusForbidden, "forbidden")
	onlyRun, _ := f.limitedToken(f.ownerID, false, store.Grant{Action: "run"})
	f.expect(f.as(onlyRun, "POST", pause, nil), http.StatusForbidden, "forbidden")
	managing, _ := f.limitedToken(f.ownerID, false, store.Grant{Action: "manage_schedules"})
	// The owner holds run, not manage_schedules, but owns the trigger; the token's grant alone does not give the owner's right.
	f.expect(f.as(managing, "POST", pause, nil), http.StatusForbidden, "forbidden")
}

func TestReadOnlyTokenRefusesEveryRouteThatIsNotARead(t *testing.T) {
	f := newRunFixture(t)
	runID := f.newRun(f.jobID, devEnvironment, "s1")
	readers := map[string]string{}
	readers["full"], _ = f.readOnlyFullToken(f.admin.ID)
	readers["limited"], _ = f.limitedToken(f.admin.ID, true,
		store.Grant{Action: "run"}, store.Grant{Action: "cancel"}, store.Grant{Action: "manage_jobs"}, store.Grant{Action: "manage_access"})

	exempt := map[string]bool{"POST /api/v1/auth/logout": true, "DELETE /api/v1/tokens/{id}": true}
	replacer := strings.NewReplacer("{id}", fmt.Sprint(runID), "{leg}", "1", "{name}", "x", "{idpGroup}", "x")
	var checked int
	for _, route := range (&server{}).routes() {
		method, pattern, _ := strings.Cut(route.pattern, " ")
		if method == "GET" || method == "HEAD" || exempt[route.pattern] {
			continue
		}
		checked++
		for kind, token := range readers {
			rec := f.send(sent{method: method, path: replacer.Replace(pattern), bearer: token, body: map[string]any{}})
			if rec.Code != http.StatusForbidden || errorMessage(decodeObject(t, rec)) != "This token is read-only" {
				t.Errorf("%s with a read-only %s token = %d %s, want 403 \"This token is read-only\"", route.pattern, kind, rec.Code, rec.Body.String())
			}
		}
	}
	if checked < 40 {
		t.Fatalf("only %d routes that change something were checked; the route table could not be read", checked)
	}
	// Routes outside the table and other methods are refused too, and nothing changed.
	for _, method := range []string{"POST", "PUT", "PATCH", "DELETE", "OPTIONS"} {
		rec := f.send(sent{method: method, path: "/api/v1/nowhere", bearer: readers["full"]})
		if rec.Code != http.StatusForbidden {
			t.Errorf("%s /api/v1/nowhere = %d, want 403", method, rec.Code)
		}
	}
	if runs, err := store.ListRuns(context.Background(), f.pool, store.RunFilter{}); err != nil || len(runs) != 1 {
		t.Fatalf("runs after the refused requests = %d, %v; want the one that existed", len(runs), err)
	}
	// Reads are served, with the same data.
	for kind, token := range readers {
		for _, path := range []string{"/api/v1/me", "/api/v1/jobs", runPath(runID, ""), "/api/v1/runs"} {
			if rec := f.send(sent{method: "GET", path: path, bearer: token}); rec.Code != http.StatusOK {
				t.Errorf("GET %s with a read-only %s token = %d", path, kind, rec.Code)
			}
		}
		if rec := f.send(sent{method: "HEAD", path: "/api/v1/me", bearer: token}); rec.Code != http.StatusOK {
			t.Errorf("HEAD /api/v1/me with a read-only %s token = %d", kind, rec.Code)
		}
	}
	me := decodeObject(t, f.send(sent{method: "GET", path: "/api/v1/me", bearer: readers["limited"]}))["token"].(map[string]any)
	if me["read_only"] != true {
		t.Errorf("/me token = %v, want read_only true", me)
	}
}

func TestReadOnlyTokenCanStillRevokeItself(t *testing.T) {
	h := newHarness(t)
	user := h.newUser("reader")
	bearer, tok := h.readOnlyFullToken(user.ID)
	other, otherTok := h.readOnlyFullToken(user.ID)

	// Another token, even of the same owner, is not its to revoke.
	h.expect(h.send(sent{method: "DELETE", path: "/api/v1/tokens/" + itoa(otherTok.ID), bearer: bearer}), http.StatusForbidden, "forbidden")
	// What `yumdrake logout` sends:
	h.expect(h.send(sent{method: "POST", path: "/api/v1/auth/logout", bearer: other}), http.StatusNoContent, "")
	h.expect(h.send(sent{method: "GET", path: "/api/v1/me", bearer: other}), http.StatusUnauthorized, "unauthorized")
	// And by its id:
	h.expect(h.send(sent{method: "DELETE", path: "/api/v1/tokens/" + itoa(tok.ID), bearer: bearer}), http.StatusNoContent, "")
	h.expect(h.send(sent{method: "GET", path: "/api/v1/me", bearer: bearer}), http.StatusUnauthorized, "unauthorized")
	// A token that is not read-only still cannot revoke a sibling: that rule is unchanged.
	plain, _ := h.newToken(user.ID)
	_, sibling := h.newToken(user.ID)
	h.expect(h.send(sent{method: "DELETE", path: "/api/v1/tokens/" + itoa(sibling.ID), bearer: plain}), http.StatusForbidden, "forbidden")
}

func TestCreatingATokenWithPermissions(t *testing.T) {
	h := newHarness(t)
	user := h.newUser("maker")
	sessionID := h.newSession(user.ID)
	folder := h.createFolder("scope")
	create := func(body map[string]any) *httptest.ResponseRecorder {
		body["name"] = "t"
		return h.sessionSend(sessionID, "POST", "/api/v1/tokens", body)
	}

	// With nothing said a token is limited, read-write and has no grants.
	rec := create(map[string]any{})
	h.expect(rec, http.StatusCreated, "")
	got := decodeObject(t, rec)
	if got["access"] != "limited" || got["read_only"] != false || len(got["grants"].([]any)) != 0 {
		t.Errorf("default token = %v", got)
	}
	// Full access is asked for.
	rec = create(map[string]any{"access": "full", "read_only": true})
	h.expect(rec, http.StatusCreated, "")
	if got := decodeObject(t, rec); got["access"] != "full" || got["read_only"] != true || len(got["grants"].([]any)) != 0 {
		t.Errorf("full read-only token = %v", got)
	}
	// Grants are stored, duplicates collapsed, in the shape of a group's grants.
	rec = create(map[string]any{"grants": grantsBody(runGrant("dev"), runGrant("dev"), store.Grant{Action: "cancel", Environment: "staging"}, store.Grant{Action: "run", FolderID: folder})})
	h.expect(rec, http.StatusCreated, "")
	got = decodeObject(t, rec)
	grants := got["grants"].([]any)
	if len(grants) != 3 || grants[0].(map[string]any)["label"] != "dev" || grants[1].(map[string]any)["environment"] != "staging" ||
		int64(grants[2].(map[string]any)["folder_id"].(float64)) != folder {
		t.Errorf("grants = %v", grants)
	}
	// The list shows them.
	listed := decodeObject(t, h.sessionSend(sessionID, "GET", "/api/v1/tokens", nil))["tokens"].([]any)
	var found bool
	for _, entry := range listed {
		if entry.(map[string]any)["id"] == got["id"] {
			found = len(entry.(map[string]any)["grants"].([]any)) == 3 && entry.(map[string]any)["access"] == "limited"
		}
	}
	if !found {
		t.Errorf("the token list does not show the grants: %v", listed)
	}

	tooMany := make([]store.Grant, 0, 101)
	for i := range 101 {
		tooMany = append(tooMany, store.Grant{Action: "run", Environment: fmt.Sprintf("env-%d", i)})
	}
	for name, body := range map[string]map[string]any{
		"grants with full access": {"access": "full", "grants": grantsBody(runGrant(""))},
		"unknown access":          {"access": "root"},
		"unknown action":          {"grants": grantsBody(store.Grant{Action: "delete_everything"})},
		"view is not a grant":     {"grants": grantsBody(store.Grant{Action: "view"})},
		"label and environment":   {"grants": grantsBody(store.Grant{Action: "run", Label: "dev", Environment: "staging"})},
		"a global action scoped":  {"grants": grantsBody(store.Grant{Action: "manage_jobs", Label: "dev"})},
		"freeze in a folder":      {"grants": grantsBody(store.Grant{Action: "freeze", FolderID: folder})},
		"a bad environment name":  {"grants": grantsBody(store.Grant{Action: "run", Environment: "Not Valid"})},
		"a folder that is not":    {"grants": grantsBody(store.Grant{Action: "run", FolderID: 987654})},
		"more than 100":           {"grants": grantsBody(tooMany...)},
		"an unknown field":        {"scope": "x"},
	} {
		h.expect(create(body), http.StatusBadRequest, "invalid")
		_ = name
	}
	// A grant the owner does not hold is accepted: it does nothing until the owner holds it.
	h.expect(create(map[string]any{"grants": grantsBody(store.Grant{Action: "manage_access"})}), http.StatusCreated, "")
	if actions := h.auditActions(); !strings.Contains(strings.Join(actions, ","), "token.create") {
		t.Errorf("audit actions = %v", actions)
	}
}

func TestUpdatingATokenChangesWhatItsNextRequestMayDo(t *testing.T) {
	f := newRunFixture(t)
	user := f.newUser("editor")
	f.grant(user.ID, "run")
	sessionID := f.newSession(user.ID)
	rec := f.sessionSend(sessionID, "POST", "/api/v1/tokens", map[string]any{"name": "ci", "grants": grantsBody(runGrant("dev"))})
	f.expect(rec, http.StatusCreated, "")
	created := decodeObject(t, rec)
	bearer, id := created["plaintext"].(string), int64(created["id"].(float64))
	path := "/api/v1/tokens/" + itoa(id)
	jobRuns := fmt.Sprintf("/api/v1/jobs/%d/runs", f.jobID)
	dev, prod := selectionBody(devEnvironment, false, "s1"), selectionBody(prodEnvironment, false, "s1")

	f.expect(f.send(sent{method: "POST", path: jobRuns, bearer: bearer, body: dev}), http.StatusCreated, "")
	f.expect(f.send(sent{method: "POST", path: jobRuns, bearer: bearer, body: prod}), http.StatusForbidden, "forbidden")

	// Widen it to prod: the very next request is allowed.
	rec = f.sessionSend(sessionID, "PATCH", path, map[string]any{"access": "limited", "read_only": false, "grants": grantsBody(runGrant("prod"))})
	f.expect(rec, http.StatusOK, "")
	if got := decodeObject(t, rec); int64(got["id"].(float64)) != id || got["grants"].([]any)[0].(map[string]any)["label"] != "prod" || got["plaintext"] != nil {
		t.Errorf("updated token = %v", got)
	}
	f.expect(f.send(sent{method: "POST", path: jobRuns, bearer: bearer, body: prod}), http.StatusCreated, "")
	f.expect(f.send(sent{method: "POST", path: jobRuns, bearer: bearer, body: dev}), http.StatusForbidden, "forbidden")

	// Read-only takes hold at once.
	rec = f.sessionSend(sessionID, "PATCH", path, map[string]any{"access": "limited", "read_only": true, "grants": grantsBody(runGrant(""))})
	f.expect(rec, http.StatusOK, "")
	f.expect(f.send(sent{method: "POST", path: jobRuns, bearer: bearer, body: dev}), http.StatusForbidden, "forbidden")
	f.expect(f.send(sent{method: "GET", path: "/api/v1/me", bearer: bearer}), http.StatusOK, "")

	// Full access with the owner's own power.
	rec = f.sessionSend(sessionID, "PATCH", path, map[string]any{"access": "full", "read_only": false, "grants": []any{}})
	f.expect(rec, http.StatusOK, "")
	if got := decodeObject(t, rec); got["access"] != "full" || len(got["grants"].([]any)) != 0 {
		t.Errorf("full token = %v", got)
	}
	f.expect(f.send(sent{method: "POST", path: jobRuns, bearer: bearer, body: dev}), http.StatusCreated, "")

	// The audit entry carries the permissions before and after, and no secret.
	var update store.AuditEntry
	for _, e := range f.auditEntries() {
		if e.Action == "token.update" {
			update = e // newest first, so this ends as the oldest: the change from dev to prod
		}
	}
	if update.Action == "" || update.TargetID != itoa(id) {
		t.Fatalf("no token.update audit entry for the token: %v", f.auditActions())
	}
	var detail map[string]any
	if err := json.Unmarshal(update.Detail, &detail); err != nil {
		t.Fatalf("detail: %v", err)
	}
	before, after := detail["before"].(map[string]any), detail["after"].(map[string]any)
	if before["access"] != "limited" || after["access"] != "limited" || before["grants"].([]any)[0].(map[string]any)["label"] != "dev" ||
		after["grants"].([]any)[0].(map[string]any)["label"] != "prod" {
		t.Errorf("audit detail = %v", detail)
	}
	for _, e := range f.auditEntries() {
		if strings.Contains(string(e.Detail), bearer) || strings.Contains(string(e.Detail), bearer[4:]) {
			t.Fatalf("audit entry %s holds the token secret", e.Action)
		}
	}
}

func TestUpdatingATokenIsForItsOwnerInTheBrowserOnly(t *testing.T) {
	h := newHarness(t)
	owner := h.newUser("owner")
	sessionID := h.newSession(owner.ID)
	bearer, tok := h.limitedToken(owner.ID, false)
	path := "/api/v1/tokens/" + itoa(tok.ID)
	body := map[string]any{"access": "full", "read_only": false, "grants": []any{}}

	// The token cannot widen itself, nor can another token of the owner.
	h.expect(h.send(sent{method: "PATCH", path: path, bearer: bearer, body: body}), http.StatusForbidden, "forbidden")
	other, _ := h.newToken(owner.ID)
	h.expect(h.send(sent{method: "PATCH", path: path, bearer: other, body: body}), http.StatusForbidden, "forbidden")
	if tok, err := store.TokenByID(context.Background(), h.pool, tok.ID); err != nil || tok.FullAccess {
		t.Fatalf("the token changed itself: %+v, %v", tok, err)
	}
	// Someone else's token, an unknown one and a malformed id are alike not found, even for an administrator.
	stranger := h.newSession(h.newUser("stranger").ID)
	h.expect(h.sessionSend(stranger, "PATCH", path, body), http.StatusNotFound, "not_found")
	h.expect(h.sessionSend(h.newSession(h.admin.ID), "PATCH", path, body), http.StatusNotFound, "not_found")
	h.expect(h.sessionSend(sessionID, "PATCH", "/api/v1/tokens/987654", body), http.StatusNotFound, "not_found")
	h.expect(h.sessionSend(sessionID, "PATCH", "/api/v1/tokens/abc", body), http.StatusNotFound, "not_found")
	// A cookie request from another origin is refused like any other.
	h.expect(h.send(sent{method: "PATCH", path: path, sessionID: sessionID, origin: "https://evil.example", body: body}), http.StatusForbidden, "forbidden")
	// Bodies that do not say everything, or say something wrong.
	for name, bad := range map[string]map[string]any{
		"no access":        {"read_only": false, "grants": []any{}},
		"no read_only":     {"access": "full", "grants": []any{}},
		"no grants":        {"access": "limited", "read_only": false},
		"null grants":      {"access": "limited", "read_only": false, "grants": nil},
		"full with grants": {"access": "full", "read_only": false, "grants": grantsBody(runGrant(""))},
		"unknown action":   {"access": "limited", "read_only": false, "grants": grantsBody(store.Grant{Action: "bogus"})},
	} {
		if rec := h.sessionSend(sessionID, "PATCH", path, bad); rec.Code != http.StatusBadRequest {
			t.Errorf("%s = %d %s, want 400", name, rec.Code, rec.Body.String())
		}
	}
	// A revoked token is gone.
	h.expect(h.sessionSend(sessionID, "DELETE", path, nil), http.StatusNoContent, "")
	h.expect(h.sessionSend(sessionID, "PATCH", path, body), http.StatusNotFound, "not_found")
	for _, e := range h.auditEntries() {
		if e.Action == "token.update" {
			t.Fatalf("a refused update was audited: %s", e.Detail)
		}
	}
}

func TestAdministratorEditsAndMintsServiceTokensWithPermissions(t *testing.T) {
	h := newHarness(t)
	service := h.newServiceUser("ci")
	person := h.newUser("person")
	adminSession := h.newSession(h.admin.ID)

	// Minting: limited unless said otherwise.
	rec := h.sessionSend(adminSession, "POST", "/api/v1/admin/users/"+itoa(service.ID)+"/tokens", map[string]any{"name": "pipeline"})
	h.expect(rec, http.StatusCreated, "")
	minted := decodeObject(t, rec)
	if minted["access"] != "limited" || len(minted["grants"].([]any)) != 0 {
		t.Errorf("minted service token = %v", minted)
	}
	rec = h.sessionSend(adminSession, "POST", "/api/v1/admin/users/"+itoa(service.ID)+"/tokens",
		map[string]any{"name": "reader", "read_only": true, "grants": grantsBody(runGrant("dev"))})
	h.expect(rec, http.StatusCreated, "")
	if got := decodeObject(t, rec); got["read_only"] != true || len(got["grants"].([]any)) != 1 {
		t.Errorf("minted token with permissions = %v", got)
	}
	h.expect(h.sessionSend(adminSession, "POST", "/api/v1/admin/users/"+itoa(service.ID)+"/tokens",
		map[string]any{"name": "bad", "access": "full", "grants": grantsBody(runGrant("dev"))}), http.StatusBadRequest, "invalid")

	// Editing.
	id := int64(minted["id"].(float64))
	path := "/api/v1/admin/tokens/" + itoa(id)
	body := map[string]any{"access": "limited", "read_only": false, "grants": grantsBody(runGrant("prod"))}
	rec = h.sessionSend(adminSession, "PATCH", path, body)
	h.expect(rec, http.StatusOK, "")
	if got := decodeObject(t, rec); got["grants"].([]any)[0].(map[string]any)["label"] != "prod" || got["access"] != "limited" {
		t.Errorf("edited service token = %v", got)
	}
	if actions := h.auditActions(); actions[len(actions)-1] != "token.update" {
		t.Errorf("audit actions = %v, want token.update last", actions)
	}
	listed := h.adminTokens(adminSession)
	if entry := tokenListed(listed, id); entry == nil || entry["access"] != "limited" || len(entry["grants"].([]any)) != 1 {
		t.Errorf("the admin list does not show the edit: %v", entry)
	}
	// A person's token is not edited here, whoever asks; nothing changes.
	_, personTok := h.limitedToken(person.ID, false)
	h.expect(h.sessionSend(adminSession, "PATCH", "/api/v1/admin/tokens/"+itoa(personTok.ID), body), http.StatusUnprocessableEntity, "invalid")
	if got, err := store.TokenByID(context.Background(), h.pool, personTok.ID); err != nil || len(got.Grants) != 0 {
		t.Errorf("a person's token was changed: %+v, %v", got, err)
	}
	h.expect(h.sessionSend(adminSession, "PATCH", "/api/v1/admin/tokens/987654", body), http.StatusNotFound, "not_found")
	// Only a global administrator, and only from a browser.
	manager := h.newUser("manager")
	h.grant(manager.ID, "manage_access")
	h.expect(h.sessionSend(h.newSession(manager.ID), "PATCH", path, body), http.StatusForbidden, "forbidden")
	h.expect(h.send(sent{method: "PATCH", path: path, bearer: h.adminToken, body: body}), http.StatusForbidden, "forbidden")
	limitedAdmin, _ := h.limitedToken(h.admin.ID, false, store.Grant{Action: "manage_access"})
	h.expect(h.send(sent{method: "PATCH", path: path, bearer: limitedAdmin, body: body}), http.StatusForbidden, "forbidden")
}

func TestDeviceSignInAppliesThePermissionsChosenAtConfirmation(t *testing.T) {
	h := newDeviceHarness(t)
	user := h.newUser("deviceperms")
	h.grant(user.ID, "run")
	sessionID := h.newSession(user.ID)
	signIn := func(extra map[string]any) string {
		start := h.startDeviceLogin()
		body := map[string]any{"user_code": start["user_code"]}
		for k, v := range extra {
			body[k] = v
		}
		h.expect(h.send(sent{method: "POST", path: "/api/v1/cli/login/confirm", sessionID: sessionID, origin: publicURL, body: body}), http.StatusNoContent, "")
		time.Sleep(350 * time.Millisecond)
		done := h.pollDevice(start["device_code"].(string))
		h.expect(done, http.StatusOK, "")
		return decodeObject(t, done)["token"].(string)
	}
	tokenOf := func(bearer string) map[string]any {
		return decodeObject(t, h.send(sent{method: "GET", path: "/api/v1/me", bearer: bearer}))["token"].(map[string]any)
	}

	// Nothing chosen: limited, no grants, read-write.
	if got := tokenOf(signIn(nil)); got["access"] != "limited" || got["read_only"] != false || len(got["grants"].([]any)) != 0 {
		t.Errorf("default device token = %v", got)
	}
	got := tokenOf(signIn(map[string]any{"read_only": true, "grants": grantsBody(runGrant("dev"))}))
	if got["access"] != "limited" || got["read_only"] != true || len(got["grants"].([]any)) != 1 {
		t.Errorf("chosen device token = %v", got)
	}
	if got := tokenOf(signIn(map[string]any{"access": "full"})); got["access"] != "full" {
		t.Errorf("full device token = %v", got)
	}
	// A bad choice is refused at confirmation, and the code stays usable for a corrected one.
	start := h.startDeviceLogin()
	h.expect(h.send(sent{method: "POST", path: "/api/v1/cli/login/confirm", sessionID: sessionID, origin: publicURL,
		body: map[string]any{"user_code": start["user_code"], "access": "full", "grants": grantsBody(runGrant(""))}}), http.StatusBadRequest, "invalid")
	h.expect(h.confirmDevice(sessionID, start["user_code"].(string)), http.StatusNoContent, "")
	// The confirmation is audited with the permissions.
	var audited bool
	for _, e := range h.auditEntries() {
		if e.Action == "cli_login.confirm" && strings.Contains(string(e.Detail), `"permissions"`) {
			audited = true
		}
	}
	if !audited {
		t.Errorf("cli_login.confirm does not record the permissions")
	}
}
