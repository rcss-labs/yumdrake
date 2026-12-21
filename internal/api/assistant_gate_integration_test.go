//go:build integration

package api

import (
	"context"
	"crypto/rand"
	"encoding/json"
	"fmt"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/rcss-labs/yumdrake/internal/auth"
	"github.com/rcss-labs/yumdrake/internal/store"
)

const gateMessage = "the assistant may not read this"

func newRequestID(t *testing.T) string {
	t.Helper()
	b := make([]byte, 16)
	if _, err := rand.Read(b); err != nil {
		t.Fatalf("random: %v", err)
	}
	b[6] = b[6]&0x0f | 0x40
	b[8] = b[8]&0x3f | 0x80
	return fmt.Sprintf("%x-%x-%x-%x-%x", b[0:4], b[4:6], b[6:8], b[8:10], b[10:])
}

// assistantTokenFor opens an assistant request of the user with the given
// provider and mints its token.
func (f *runFixture) assistantTokenFor(userID int64, provider string) (token, requestID string) {
	f.t.Helper()
	ctx := context.Background()
	requestID = newRequestID(f.t)
	err := store.InsertAssistantRequest(ctx, f.pool, store.AssistantRequest{
		ID: requestID, UserID: userID, StartedAt: time.Now().UTC(), Task: "ask", Provider: provider,
		Model: "fast", Outcome: store.OutcomeOpen,
	})
	if err != nil {
		f.t.Fatalf("InsertAssistantRequest: %v", err)
	}
	token, _, err = auth.NewAssistantToken(ctx, f.pool, userID, requestID, time.Now())
	if err != nil {
		f.t.Fatalf("NewAssistantToken: %v", err)
	}
	return token, requestID
}

// person makes a user holding the grants and returns the grants as stored.
func (f *runFixture) person(name string, grants ...store.Grant) (int64, []store.Grant) {
	f.t.Helper()
	ctx := context.Background()
	u := f.newUser(name)
	group, err := store.CreateGroup(ctx, f.pool, "g-"+uniqueEmail(f.t, name), false)
	if err != nil {
		f.t.Fatalf("CreateGroup: %v", err)
	}
	if err := store.SetManualMembership(ctx, f.pool, u.ID, group.ID, true); err != nil {
		f.t.Fatalf("SetManualMembership: %v", err)
	}
	var stored []store.Grant
	for _, g := range grants {
		g.GroupID = group.ID
		made, err := store.CreateGrant(ctx, f.pool, g)
		if err != nil {
			f.t.Fatalf("CreateGrant: %v", err)
		}
		stored = append(stored, made)
	}
	return u.ID, stored
}

func (f *runFixture) setPolicy(prod, dev string) {
	f.t.Helper()
	s := store.DefaultAssistantSettings()
	s.Policy.Labels = map[string]store.LabelPolicy{"prod": {Send: prod}, "dev": {Send: dev}}
	if err := store.SaveAssistantSettings(context.Background(), f.pool, s); err != nil {
		f.t.Fatalf("SaveAssistantSettings: %v", err)
	}
}

func (f *runFixture) status(token, method, path string) (int, map[string]any) {
	f.t.Helper()
	code, raw := f.doRaw(method, path, token, nil)
	var body map[string]any
	_ = json.Unmarshal(raw, &body)
	return code, body
}

func (f *runFixture) assistantReads() []store.AuditEntry {
	f.t.Helper()
	entries, err := store.ListAudit(context.Background(), f.pool, store.AuditFilter{Limit: 200, Action: "assistant.read"})
	if err != nil {
		f.t.Fatalf("ListAudit: %v", err)
	}
	return entries
}

func fillPattern(pattern string) (method, path string) {
	method, path, _ = strings.Cut(pattern, " ")
	for {
		start := strings.Index(path, "{")
		if start < 0 {
			return method, path
		}
		end := strings.Index(path, "}")
		value := "1"
		if path[start:end+1] == "{name}" {
			value = "x"
		}
		path = path[:start] + value + path[end+1:]
	}
}

func TestAssistantTokenIsRefusedOnEveryRouteOffTheAllowList(t *testing.T) {
	f := newRunFixture(t)
	token, _ := f.assistantTokenFor(f.admin.ID, store.ProviderBedrock)
	for _, route := range f.routes() {
		method, path := fillPattern(route.pattern)
		if method != http.MethodGet {
			continue
		}
		code, body := f.status(token, method, path)
		if !assistantAllowed[route.pattern] {
			if code != http.StatusForbidden {
				t.Errorf("%s = %d, want 403", route.pattern, code)
			}
			continue
		}
		if code == http.StatusForbidden && errorMessage(body) == gateMessage {
			t.Errorf("%s is on the allow-list but the gate refused it", route.pattern)
		}
	}
}

func (f *runFixture) routes() []routeDef {
	return (&server{Deps: f.deps}).routes()
}

func TestAssistantTokenIsRefusedOnEveryNonGet(t *testing.T) {
	f := newRunFixture(t)
	token, _ := f.assistantTokenFor(f.admin.ID, store.ProviderBedrock)
	var tokenID int64
	if err := f.pool.QueryRow(context.Background(), `SELECT id FROM api_tokens WHERE assistant_request_id IS NOT NULL LIMIT 1`).Scan(&tokenID); err != nil {
		t.Fatalf("find the token: %v", err)
	}
	paths := map[string]string{
		"POST /api/v1/auth/logout":  "/api/v1/auth/logout",
		"DELETE /api/v1/tokens/own": fmt.Sprintf("/api/v1/tokens/%d", tokenID),
	}
	for pattern, path := range paths {
		method, _, _ := strings.Cut(pattern, " ")
		if code, _ := f.status(token, method, path); code != http.StatusForbidden {
			t.Errorf("%s = %d, want 403", pattern, code)
		}
	}
	for _, route := range f.routes() {
		method, path := fillPattern(route.pattern)
		if method == http.MethodGet {
			continue
		}
		if code, _ := f.status(token, method, path); code != http.StatusForbidden {
			t.Errorf("%s = %d, want 403", route.pattern, code)
		}
	}
	if got := len(f.assistantReads()); got != 0 {
		t.Errorf("refused calls wrote %d assistant.read entries", got)
	}
}

func TestAssistantReachEqualsThePersons(t *testing.T) {
	f := newRunFixture(t)
	devRun := f.newRun(f.jobID, devEnvironment, "s1")
	prodRun := f.newRun(f.jobID, prodEnvironment, "s1")
	logPath := func(id int64) string { return fmt.Sprintf("/api/v1/runs/%d/log", id) }

	adminToken, _ := f.assistantTokenFor(f.admin.ID, store.ProviderBedrock)
	if code, _ := f.status(adminToken, "GET", logPath(prodRun)); code != http.StatusOK {
		t.Fatalf("admin's assistant on a prod log = %d, want 200", code)
	}

	userID, grants := f.person("dev-logs",
		store.Grant{Action: "use_assistant"}, store.Grant{Action: "view_logs", Label: "dev"})
	token, _ := f.assistantTokenFor(userID, store.ProviderBedrock)
	if code, _ := f.status(token, "GET", logPath(prodRun)); code != http.StatusForbidden {
		t.Errorf("no view_logs on prod = %d, want 403", code)
	}
	if code, _ := f.status(token, "GET", logPath(devRun)); code != http.StatusOK {
		t.Errorf("view_logs on dev = %d, want 200", code)
	}
	if err := store.DeleteGrant(context.Background(), f.pool, grants[1].ID); err != nil {
		t.Fatalf("DeleteGrant: %v", err)
	}
	if code, _ := f.status(token, "GET", logPath(devRun)); code != http.StatusForbidden {
		t.Errorf("after the view_logs grant was deleted = %d, want 403", code)
	}

	devOnly, _ := f.person("assist-dev",
		store.Grant{Action: "use_assistant", Label: "dev"}, store.Grant{Action: "view_logs"})
	devToken, _ := f.assistantTokenFor(devOnly, store.ProviderBedrock)
	if code, _ := f.status(devToken, "GET", fmt.Sprintf("/api/v1/runs/%d", prodRun)); code != http.StatusForbidden {
		t.Errorf("use_assistant on dev only, prod run = %d, want 403", code)
	}
	if code, _ := f.status(devToken, "GET", fmt.Sprintf("/api/v1/runs/%d/blockers", prodRun)); code != http.StatusForbidden {
		t.Errorf("use_assistant on dev only, prod run blockers = %d, want 403", code)
	}
	if code, _ := f.status(devToken, "GET", fmt.Sprintf("/api/v1/runs/%d/blockers", devRun)); code != http.StatusOK {
		t.Errorf("use_assistant on dev only, dev run blockers = %d, want 200", code)
	}
	if code, _ := f.status(devToken, "GET", "/api/v1/runs"); code != http.StatusOK {
		t.Errorf("use_assistant on dev only, run list = %d, want 200", code)
	}
}

func TestAssistantOnJobs(t *testing.T) {
	f := newRunFixture(t)
	jobPath := fmt.Sprintf("/api/v1/jobs/%d", f.jobID)

	devUser, _ := f.person("jobs-dev", store.Grant{Action: "use_assistant", Label: "dev"})
	token, _ := f.assistantTokenFor(devUser, store.ProviderBedrock)
	if code, _ := f.status(token, "GET", jobPath); code != http.StatusOK {
		t.Errorf("GET %s with use_assistant on dev = %d, want 200", jobPath, code)
	}
	// The versions handler asks for query parameters; what matters here is that the gate let it through.
	if code, body := f.status(token, "GET", jobPath+"/versions"); code == http.StatusForbidden {
		t.Errorf("GET versions with use_assistant on dev = 403: %v", body)
	}

	other, err := store.CreateFolder(context.Background(), f.pool, "elsewhere")
	if err != nil {
		t.Fatalf("CreateFolder: %v", err)
	}
	elsewhere, _ := f.person("jobs-elsewhere", store.Grant{Action: "use_assistant", FolderID: other.ID})
	elsewhereToken, _ := f.assistantTokenFor(elsewhere, store.ProviderBedrock)
	if code, _ := f.status(elsewhereToken, "GET", jobPath); code != http.StatusForbidden {
		t.Errorf("use_assistant on another folder = %d, want 403", code)
	}
	inFolder, _ := f.person("jobs-folder", store.Grant{Action: "use_assistant", FolderID: f.folderID})
	folderToken, _ := f.assistantTokenFor(inFolder, store.ProviderBedrock)
	if code, _ := f.status(folderToken, "GET", jobPath); code != http.StatusOK {
		t.Errorf("use_assistant on the job's folder = %d, want 200", code)
	}
	if code, _ := f.status(token, "GET", "/api/v1/jobs/9999"); code != http.StatusNotFound {
		t.Errorf("a missing job = %d, want 404", code)
	}
}

func TestDataPolicyAtTheSource(t *testing.T) {
	f := newRunFixture(t)
	devRun := f.newRun(f.jobID, devEnvironment, "s1")
	prodRun := f.newRun(f.jobID, prodEnvironment, "s1")
	paths := func(id int64) []string {
		return []string{fmt.Sprintf("/api/v1/runs/%d", id), fmt.Sprintf("/api/v1/runs/%d/log", id), fmt.Sprintf("/api/v1/runs/%d/plan", id), fmt.Sprintf("/api/v1/runs/%d/blockers", id)}
	}

	f.setPolicy(store.SendBedrockOnly, store.SendAny)
	openai, _ := f.assistantTokenFor(f.admin.ID, store.ProviderOpenAI)
	for _, path := range paths(prodRun) {
		code, body := f.status(openai, "GET", path)
		if code != http.StatusForbidden || errorCode(t, body) != "data_policy" {
			t.Errorf("%s with openai and prod bedrock_only = %d %v, want 403 data_policy", path, code, body)
		}
		if !strings.Contains(errorMessage(body), "prod data may only go to Bedrock") {
			t.Errorf("%s message = %q", path, errorMessage(body))
		}
	}
	if code, _ := f.status(openai, "GET", fmt.Sprintf("/api/v1/runs/%d", devRun)); code != http.StatusOK {
		t.Errorf("dev run with send any = %d, want 200", code)
	}
	bedrock, _ := f.assistantTokenFor(f.admin.ID, store.ProviderBedrock)
	if code, _ := f.status(bedrock, "GET", fmt.Sprintf("/api/v1/runs/%d", prodRun)); code != http.StatusOK {
		t.Errorf("prod run through bedrock = %d, want 200", code)
	}
	f.setPolicy(store.SendNone, store.SendAny)
	if code, body := f.status(bedrock, "GET", fmt.Sprintf("/api/v1/runs/%d", prodRun)); code != http.StatusForbidden || errorCode(t, body) != "data_policy" {
		t.Errorf("prod none with bedrock = %d %v, want 403 data_policy", code, body)
	}
}

func TestAssistantReadIsAudited(t *testing.T) {
	f := newRunFixture(t)
	devRun := f.newRun(f.jobID, devEnvironment, "s1")
	prodRun := f.newRun(f.jobID, prodEnvironment, "s1")
	f.setPolicy(store.SendBedrockOnly, store.SendAny)
	token, requestID := f.assistantTokenFor(f.admin.ID, store.ProviderOpenAI)

	for _, path := range []string{fmt.Sprintf("/api/v1/runs/%d", devRun), fmt.Sprintf("/api/v1/runs/%d/log", devRun), fmt.Sprintf("/api/v1/jobs/%d", f.jobID)} {
		if code, _ := f.status(token, "GET", path); code != http.StatusOK {
			t.Fatalf("GET %s = %d, want 200", path, code)
		}
	}
	f.status(token, "GET", fmt.Sprintf("/api/v1/runs/%d", prodRun)) // refused by the policy
	f.status(token, "GET", "/api/v1/tokens")                        // refused by the allow-list

	entries := f.assistantReads()
	if len(entries) != 3 {
		t.Fatalf("assistant.read entries = %d, want 3 (refused reads write none)", len(entries))
	}
	for _, e := range entries {
		if e.Actor != f.admin.Email {
			t.Errorf("actor = %q, want %q", e.Actor, f.admin.Email)
		}
		var detail map[string]any
		if err := json.Unmarshal(e.Detail, &detail); err != nil {
			t.Fatalf("detail: %v", err)
		}
		if detail["request"] != requestID || detail["method"] != "GET" || detail["provider"] != store.ProviderOpenAI {
			t.Errorf("detail = %v", detail)
		}
	}
	// ListAudit lists the newest first.
	if entries[2].TargetType != "run" || entries[2].TargetID != fmt.Sprint(devRun) {
		t.Errorf("first read target = %s %s", entries[2].TargetType, entries[2].TargetID)
	}
	var detail map[string]any
	_ = json.Unmarshal(entries[1].Detail, &detail)
	if detail["route"] != "GET /api/v1/runs/{id}/log" || detail["run_id"] != float64(devRun) {
		t.Errorf("log read detail = %v", detail)
	}
	if entries[0].TargetType != "job" {
		t.Errorf("job read target type = %q", entries[0].TargetType)
	}
}

func TestAssistantReadFailsClosed(t *testing.T) {
	f := newRunFixture(t)
	devRun := f.newRun(f.jobID, devEnvironment, "s1")
	token, _ := f.assistantTokenFor(f.admin.ID, store.ProviderBedrock)
	ctx := context.Background()
	// The test role owns the table (REVOKE does not bind an owner), so an
	// INSERT that always fails stands in for a revoked privilege.
	f.exec(`CREATE FUNCTION refuse_audit() RETURNS trigger LANGUAGE plpgsql AS $$ BEGIN RAISE EXCEPTION 'audit insert refused'; END $$`)
	f.exec(`CREATE TRIGGER refuse_audit BEFORE INSERT ON audit_log FOR EACH ROW EXECUTE FUNCTION refuse_audit()`)
	t.Cleanup(func() {
		if _, err := f.pool.Exec(ctx, `DROP TRIGGER refuse_audit ON audit_log`); err != nil {
			t.Errorf("restore audit inserts: %v", err)
		}
	})
	code, raw := f.doRaw("GET", fmt.Sprintf("/api/v1/runs/%d/log", devRun), token, nil)
	if code != http.StatusInternalServerError {
		t.Fatalf("read with the audit write failing = %d, want 500: %s", code, raw)
	}
	if strings.Contains(string(raw), "lines") || strings.Contains(string(raw), "creat") {
		t.Errorf("the body holds run data: %s", raw)
	}
}

func TestEndedRequestRefusesReads(t *testing.T) {
	f := newRunFixture(t)
	devRun := f.newRun(f.jobID, devEnvironment, "s1")
	token, requestID := f.assistantTokenFor(f.admin.ID, store.ProviderBedrock)
	path := fmt.Sprintf("/api/v1/runs/%d", devRun)
	if code, _ := f.status(token, "GET", path); code != http.StatusOK {
		t.Fatalf("open request = %d, want 200", code)
	}
	if err := store.CloseAssistantRequest(context.Background(), f.pool, requestID, store.OutcomeDone, time.Now().UTC()); err != nil {
		t.Fatalf("CloseAssistantRequest: %v", err)
	}
	if code, _ := f.status(token, "GET", path); code != http.StatusForbidden {
		t.Errorf("ended request = %d, want 403", code)
	}
}

func TestOtherPrincipalsAreUntouched(t *testing.T) {
	f := newRunFixture(t)
	devRun := f.newRun(f.jobID, devEnvironment, "s1")
	for _, path := range []string{"/api/v1/tokens", "/api/v1/me", fmt.Sprintf("/api/v1/runs/%d/log", devRun)} {
		if code, _ := f.status(f.adminToken, "GET", path); code != http.StatusOK {
			t.Errorf("personal token GET %s = %d, want 200", path, code)
		}
	}
	readOnly, _, err := auth.NewToken(context.Background(), f.pool, f.admin.ID, "ro", time.Hour, time.Now(), store.TokenPermissions{FullAccess: true, ReadOnly: true})
	if err != nil {
		t.Fatalf("NewToken: %v", err)
	}
	if code, _ := f.status(readOnly, "GET", "/api/v1/tokens"); code != http.StatusOK {
		t.Errorf("read-only token GET /tokens = %d, want 200", code)
	}
	if code, _ := f.status(readOnly, "POST", "/api/v1/auth/logout"); code == http.StatusForbidden {
		t.Errorf("read-only token logout = 403, want it served")
	}
	if got := len(f.assistantReads()); got != 0 {
		t.Errorf("other principals wrote %d assistant.read entries", got)
	}
}

// A person with use_assistant but without view_logs must be refused before the
// read is audited, so a refused log read leaves no assistant.read row.
func TestAssistantLogReadWithoutViewLogsIsNotAudited(t *testing.T) {
	f := newRunFixture(t)
	devRun := f.newRun(f.jobID, devEnvironment, "s1")
	userID, _ := f.person("logs-no-view", store.Grant{Action: "use_assistant"})
	token, _ := f.assistantTokenFor(userID, store.ProviderBedrock)

	path := fmt.Sprintf("/api/v1/runs/%d/log", devRun)
	if code, _ := f.status(token, "GET", path); code != http.StatusForbidden {
		t.Fatalf("log read without view_logs = %d, want 403", code)
	}
	if got := len(f.assistantReads()); got != 0 {
		t.Errorf("refused log read wrote %d assistant.read entries, want 0", got)
	}
}
