package main

import (
	"net/http"
	"testing"
)

const foreignReasonText = "needs approval because it changes account 222222222222 (prod-1)"

func TestPlanNamesTheAccountsTheRunChangesAndWhyItNeedsApproval(t *testing.T) {
	h, f := newFlow(t)
	f.set("GET /api/v1/runs/{id}", func(w http.ResponseWriter, _ *http.Request) {
		detail := runDetailFixture(flowRunID, "planned")
		detail["foreign_changes"] = []map[string]any{{
			"account": "222222222222", "steps": []string{"wipe"},
			"environments":    []map[string]any{{"name": "prod-1", "label": "prod"}},
			"approval_reason": foreignReasonText,
		}}
		writeTestJSON(w, 200, detail)
	})
	code, stdout, stderr := h.run(planArgs("plan")...)
	if code != 0 {
		t.Fatalf("exit %d: %s", code, stderr)
	}
	contains(t, "plan", stdout, "Changes AWS account 222222222222 (step wipe)", "prod-1 (prod)", foreignReasonText)
}

func TestApprovalsListSaysWhyARunChangingAnotherAccountNeedsApproval(t *testing.T) {
	h, api := apiHarness(t)
	api.reply("GET /api/v1/approvals", 200, map[string]any{"approvals": []map[string]any{
		{"run_id": 20, "job_id": "wipe", "environment": "dev-01", "requested_by_name": "Ada", "requested_at": "2026-11-27T09:00:00Z",
			"expires_at": "2026-11-28T09:00:00Z", "can_approve": true, "reason": "", "foreign_reasons": []string{foreignReasonText}},
	}})
	code, stdout, stderr := h.run("approvals", "list")
	if code != 0 {
		t.Fatalf("exit %d: %s", code, stderr)
	}
	contains(t, "approvals", stdout, "Run 20 "+foreignReasonText)
}
