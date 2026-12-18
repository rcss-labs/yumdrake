package main

import (
	"strings"
	"testing"
)

func stepApprovalsFixture() map[string]any {
	return map[string]any{"step_approvals": []map[string]any{
		{"id": 7, "run_id": 31, "job": "ship-billing", "environment": "prod-01", "step": "gate", "title": "Apply the plan",
			"required": 2, "expires_at": "2026-11-28T09:00:00Z", "may_decide": true, "reason": ""},
		{"id": 8, "run_id": 32, "job": "ship-ledger", "environment": "prod-01", "step": "gate", "title": "Apply the ledger plan",
			"required": 1, "expires_at": "2026-11-28T09:00:00Z", "may_decide": false, "reason": "You started this run."},
	}}
}

func TestApprovalsListPrintsOpenMidRunApprovalsInASecondTable(t *testing.T) {
	h, api := apiHarness(t)
	api.reply("GET /api/v1/approvals", 200, map[string]any{"approvals": []map[string]any{
		{"run_id": 20, "job_id": "wipe", "environment": "dev-01", "requested_by_name": "Ada", "can_approve": true},
	}})
	api.reply("GET /api/v1/step-approvals", 200, stepApprovalsFixture())
	code, stdout, stderr := h.run("approvals", "list")
	if code != 0 {
		t.Fatalf("exit %d: %s", code, stderr)
	}
	contains(t, "approvals", stdout, "RUN", "wipe", "STEP APPROVAL", "ship-billing", "prod-01", "gate", "Apply the plan", "needs 2",
		"YOU CAN APPROVE", "yes", "no: You started this run.")
}

func TestApprovalsListShowsOnlyMidRunApprovalsWhenNoRunWaits(t *testing.T) {
	h, api := apiHarness(t)
	api.reply("GET /api/v1/approvals", 200, map[string]any{"approvals": []map[string]any{}})
	api.reply("GET /api/v1/step-approvals", 200, stepApprovalsFixture())
	code, stdout, stderr := h.run("approvals", "list")
	if code != 0 {
		t.Fatalf("exit %d: %s", code, stderr)
	}
	contains(t, "approvals", stdout, "ship-billing")
	if strings.Contains(stdout, "No runs are waiting") {
		t.Errorf("stdout = %q, want no empty message", stdout)
	}
}

func TestApprovalsListWithNothingWaitingSaysSo(t *testing.T) {
	h, api := apiHarness(t)
	api.reply("GET /api/v1/approvals", 200, map[string]any{"approvals": []map[string]any{}})
	api.reply("GET /api/v1/step-approvals", 200, map[string]any{"step_approvals": []map[string]any{}})
	code, stdout, stderr := h.run("approvals", "list")
	if code != 0 {
		t.Fatalf("exit %d: %s", code, stderr)
	}
	contains(t, "approvals", stdout, "No runs are waiting for approval.")
}

func TestApprovalsListJSONHoldsBothLists(t *testing.T) {
	h, api := apiHarness(t)
	api.reply("GET /api/v1/approvals", 200, map[string]any{"approvals": []map[string]any{}})
	api.reply("GET /api/v1/step-approvals", 200, stepApprovalsFixture())
	code, stdout, stderr := h.run("approvals", "list", "-o", "json")
	if code != 0 {
		t.Fatalf("exit %d: %s", code, stderr)
	}
	contains(t, "json", stdout, `"approvals"`, `"step_approvals"`, "ship-billing")
}

func TestApproveStepSendsTheCommentAndRejectStepToo(t *testing.T) {
	h, api := apiHarness(t)
	api.reply("POST /api/v1/step-approvals/{id}/approve", 204, nil)
	api.reply("POST /api/v1/step-approvals/{id}/reject", 204, nil)
	code, stdout, stderr := h.run("approvals", "approve-step", "7", "--comment", "plan checked")
	if code != 0 {
		t.Fatalf("approve-step exit %d: %s", code, stderr)
	}
	contains(t, "approve", stdout, "Approved approval 7")
	calls := api.requests("POST /api/v1/step-approvals/7/approve")
	if len(calls) != 1 || !strings.Contains(calls[0].Body, `"comment":"plan checked"`) {
		t.Fatalf("approve calls = %+v", calls)
	}
	code, stdout, stderr = h.run("approvals", "reject-step", "7")
	if code != 0 {
		t.Fatalf("reject-step exit %d: %s", code, stderr)
	}
	contains(t, "reject", stdout, "Rejected approval 7")
	if calls := api.requests("POST /api/v1/step-approvals/7/reject"); len(calls) != 1 || strings.Contains(calls[0].Body, "comment") {
		t.Fatalf("reject calls = %+v", calls)
	}
}

func TestApproveStepRefusesABadIDAndReportsRefusals(t *testing.T) {
	h, api := apiHarness(t)
	if code, _, stderr := h.run("approvals", "approve-step", "abc"); code != 2 || !strings.Contains(stderr, "not an approval number") {
		t.Errorf("bad id: exit %d, stderr %q", code, stderr)
	}
	api.reply("POST /api/v1/step-approvals/{id}/approve", 403, errBody("forbidden", "You started this run."))
	code, _, stderr := h.run("approvals", "approve-step", "7")
	if code == 0 {
		t.Errorf("a refusal exits 0")
	}
	contains(t, "stderr", stderr, "You started this run.")
}
