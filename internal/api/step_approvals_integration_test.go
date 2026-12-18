//go:build integration

package api

import (
	"context"
	"net/http"
	"strings"
	"testing"

	"github.com/rcss-labs/yumdrake/internal/store"
)

// openStepApproval puts a run in prod that waits for a mid-run approval started
// by starterID, naming approverEmail as the one who may approve. It writes the
// rows directly, as waitingRun does; the engine's own tests cover how they arise.
func (f *runFixture) openStepApproval(starterID int64, approverEmail string) (runID, approvalID int64) {
	f.t.Helper()
	runID = f.newRun(f.jobID, prodEnvironment, "s1")
	f.exec(`UPDATE runs SET requested_by = $2 WHERE id = $1`, runID, starterID)
	var legID int64
	if err := f.pool.QueryRow(context.Background(),
		`INSERT INTO legs (run_id, kind, state) VALUES ($1, 'resolve', 'running') RETURNING id`, runID).Scan(&legID); err != nil {
		f.t.Fatalf("insert leg: %v", err)
	}
	if err := f.pool.QueryRow(context.Background(), `INSERT INTO step_approvals
		(run_id, leg_id, key, step_name, title, approver_users, requested_by, expires_at)
		VALUES ($1, $2, 'k', 'gate', 'Ship it?', ARRAY[$3]::text[], $4, now() + interval '1 hour') RETURNING id`,
		runID, legID, approverEmail, starterID).Scan(&approvalID); err != nil {
		f.t.Fatalf("insert step approval: %v", err)
	}
	return runID, approvalID
}

func stepApprovalPath(id int64, action string) string {
	return "/api/v1/step-approvals/" + itoa(id) + "/" + action
}

func TestStepApprovalsRoutesListShape(t *testing.T) {
	f := newRunFixture(t)
	// Empty lists are [], not null.
	_, raw := f.doRaw("GET", "/api/v1/step-approvals", f.adminToken, nil)
	if strings.TrimSpace(string(raw)) != `{"step_approvals":[]}` {
		t.Fatalf("empty list = %s, want {\"step_approvals\":[]}", raw)
	}
	starter := f.newUser("starter")
	runID, approvalID := f.openStepApproval(starter.ID, "someone@example.com")

	for _, path := range []string{"/api/v1/step-approvals", runPath(runID, "/step-approvals")} {
		code, body := f.get(f.adminToken, path)
		items, _ := body["step_approvals"].([]any)
		if code != http.StatusOK || len(items) != 1 {
			t.Fatalf("GET %s = %d %v, want one approval", path, code, body)
		}
		item := items[0].(map[string]any)
		if int64(item["id"].(float64)) != approvalID || item["state"] != "open" || item["title"] != "Ship it?" {
			t.Errorf("GET %s item = %v", path, item)
		}
	}
}

func TestStepApprovalsRoutesRunListIs404ForAnUnknownRun(t *testing.T) {
	f := newRunFixture(t)
	code, body := f.get(f.adminToken, runPath(999999, "/step-approvals"))
	if code != http.StatusNotFound || errorCode(t, body) != "not_found" {
		t.Errorf("unknown run = %d %v, want 404 not_found", code, body)
	}
}

func TestStepApprovalsRoutesApproveIsForbiddenWithoutTheGrant(t *testing.T) {
	f := newRunFixture(t)
	starter := f.newUser("starter")
	_, approvalID := f.openStepApproval(starter.ID, "viewer@example.com")
	viewer := f.userWith("viewer") // may view, holds no approve grant
	code, body := f.post(viewer, stepApprovalPath(approvalID, "approve"), map[string]any{})
	if code != http.StatusForbidden || errorCode(t, body) != "forbidden" || errorMessage(body) == "" {
		t.Errorf("approve without the grant = %d %v, want 403 forbidden with the engine's reason", code, body)
	}
}

func TestStepApprovalsRoutesDecisionOnAClosedApprovalIs409(t *testing.T) {
	f := newRunFixture(t)
	starter := f.newUser("starter")
	_, approvalID := f.openStepApproval(starter.ID, "approver@example.com")
	f.exec(`UPDATE step_approvals SET state = 'expired' WHERE id = $1`, approvalID)
	approver := f.namedApprover(approvalID)
	code, body := f.post(approver, stepApprovalPath(approvalID, "approve"), map[string]any{})
	if code != http.StatusConflict || errorCode(t, body) != "conflict" {
		t.Errorf("approve a closed approval = %d %v, want 409 conflict", code, body)
	}
}

// A second decision by the same person (two tabs) is a conflict, not a server error.
func TestStepApprovalsRoutesSecondDecisionBySamePersonIs409(t *testing.T) {
	f := newRunFixture(t)
	starter := f.newUser("starter")
	_, approvalID := f.openStepApproval(starter.ID, "approver@example.com")
	f.exec(`UPDATE step_approvals SET required = 2 WHERE id = $1`, approvalID)
	approver := f.namedApprover(approvalID)
	if code, raw := f.doRaw("POST", stepApprovalPath(approvalID, "approve"), approver, map[string]any{}); code != http.StatusNoContent {
		t.Fatalf("first approve = %d %s, want 204", code, raw)
	}
	code, body := f.post(approver, stepApprovalPath(approvalID, "approve"), map[string]any{})
	if code != http.StatusConflict || errorCode(t, body) != "conflict" {
		t.Errorf("second approve = %d %v, want 409 conflict", code, body)
	}
}

// namedApprover makes a user with the approve grant on prod whom the request names by email.
func (f *runFixture) namedApprover(approvalID int64) string {
	f.t.Helper()
	token, id := f.userWithID("approver", store.Grant{Action: "approve", Label: "prod"})
	user, err := store.UserByID(context.Background(), f.pool, id)
	if err != nil {
		f.t.Fatalf("UserByID: %v", err)
	}
	f.exec(`UPDATE step_approvals SET approver_users = ARRAY[$2]::text[] WHERE id = $1`, approvalID, strings.ToLower(user.Email))
	return token
}

func TestStepApprovalsRoutesBadAndUnknownIDs(t *testing.T) {
	f := newRunFixture(t)
	for _, id := range []string{"abc", "0", "-3"} {
		code, body := f.post(f.adminToken, "/api/v1/step-approvals/"+id+"/approve", map[string]any{})
		if code != http.StatusBadRequest || errorCode(t, body) != "invalid" {
			t.Errorf("approve id %q = %d %v, want 400 invalid", id, code, body)
		}
	}
	code, body := f.post(f.adminToken, stepApprovalPath(999999, "reject"), map[string]any{})
	if code != http.StatusNotFound || errorCode(t, body) != "not_found" {
		t.Errorf("reject unknown id = %d %v, want 404 not_found", code, body)
	}
	if code, _ := f.post(f.adminToken, stepApprovalPath(1, "approve"), map[string]any{"nope": 1}); code != http.StatusBadRequest {
		t.Errorf("unknown body field = %d, want 400", code)
	}
}

func TestStepApprovalsRoutesRejectWithComment(t *testing.T) {
	f := newRunFixture(t)
	starter := f.newUser("starter")
	runID, approvalID := f.openStepApproval(starter.ID, "approver@example.com")
	approver, approverID := f.userWithID("approver", store.Grant{Action: "approve", Label: "prod"})
	user, err := store.UserByID(context.Background(), f.pool, approverID)
	if err != nil {
		t.Fatalf("UserByID: %v", err)
	}
	// The request names this approver by email.
	email := strings.ToLower(user.Email)
	f.exec(`UPDATE step_approvals SET approver_users = ARRAY[$2]::text[] WHERE id = $1`, approvalID, email)

	code, raw := f.doRaw("POST", stepApprovalPath(approvalID, "reject"), approver, map[string]any{"comment": "not before the freeze ends"})
	if code != http.StatusNoContent {
		t.Fatalf("reject = %d %s, want 204", code, raw)
	}
	_, body := f.get(f.adminToken, runPath(runID, "/step-approvals"))
	items, _ := body["step_approvals"].([]any)
	if len(items) != 1 {
		t.Fatalf("run approvals = %v", body)
	}
	item := items[0].(map[string]any)
	if item["state"] != "rejected" || item["comment"] != "not before the freeze ends" {
		t.Errorf("after reject = %v, want rejected with the comment", item)
	}
}
