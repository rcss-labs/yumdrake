package tools

import (
	"encoding/json"
	"errors"
	"strings"
	"testing"
)

func blockersTool(t *testing.T, api *approvalFakeAPI, labels LabelLookup) Tool {
	t.Helper()
	for _, tool := range blockerTools(Deps{API: api, Labels: labels}) {
		if tool.Def().Name == "get_run_blockers" {
			return tool
		}
	}
	t.Fatal("blockerTools has no get_run_blockers")
	return nil
}

func TestGetRunBlockersRequestAndShape(t *testing.T) {
	api := &approvalFakeAPI{body: approvalFixture(t, "get_run_blockers")}
	result, status := runApprovalTool(t, blockersTool(t, api, &approvalRunLabels{label: "production"}), `{"run_id": 4820}`)
	if status != StatusOK {
		t.Fatalf("status %s, notes %v", status, result.Notes)
	}
	if len(api.paths) != 1 || api.paths[0] != "/api/v1/runs/4820/blockers" || len(api.queries[0]) != 0 {
		t.Errorf("requests %v %v, want one request to /api/v1/runs/4820/blockers", api.paths, api.queries)
	}
	approvalCheckGolden(t, "get_run_blockers", result)
}

func TestGetRunBlockersCitesTheRunsItNames(t *testing.T) {
	api := &approvalFakeAPI{body: approvalFixture(t, "get_run_blockers")}
	result, _ := runApprovalTool(t, blockersTool(t, api, approvalFakeLabels{}), `{"run_id": 4820}`)
	handles := strings.Join(result.Rows[0].Handles, " ")
	if !strings.Contains(handles, "run:4820") || !strings.Contains(handles, "run:4812") {
		t.Errorf("handles = %q, want the run and the run holding its lock", handles)
	}
}

func TestGetRunBlockersCapsAndClips(t *testing.T) {
	var blockers []string
	for i := 0; i < 30; i++ {
		blockers = append(blockers, `{"kind":"silent_step","summary":"`+strings.Repeat("x", 500)+`"}`)
	}
	api := &approvalFakeAPI{body: []byte(`{"run_id":1,"state":"running","blockers":[` + strings.Join(blockers, ",") + `],"runners":[]}`)}
	result, status := runApprovalTool(t, blockersTool(t, api, approvalFakeLabels{}), `{"run_id": 1}`)
	if status != StatusOK {
		t.Fatalf("status %s", status)
	}
	got := result.Rows[0].Fields["blockers"].([]map[string]any)
	if len(got) != 20 || !strings.Contains(strings.Join(result.Notes, " "), "showing 20 of 30") {
		t.Errorf("%d blockers, notes %v; want 20 and a note", len(got), result.Notes)
	}
	if summary := got[0]["summary"].(string); len([]rune(summary)) > MaxDetailChars+60 {
		t.Errorf("summary was not clipped: %d characters", len([]rune(summary)))
	}
}

func TestGetRunBlockersFailures(t *testing.T) {
	for _, c := range []struct {
		err  *APIError
		want Status
	}{
		{&APIError{Status: 403, Code: "forbidden", Message: "no"}, StatusDenied},
		{&APIError{Status: 403, Code: "data_policy", Message: "hidden by the data policy"}, StatusPolicy},
		{&APIError{Status: 404, Code: "not_found", Message: "run not found"}, StatusError},
	} {
		api := &approvalFakeAPI{err: c.err}
		if _, status := runApprovalTool(t, blockersTool(t, api, approvalFakeLabels{}), `{"run_id": 1}`); status != c.want {
			t.Errorf("%d %s: status %s, want %s", c.err.Status, c.err.Code, status, c.want)
		}
	}
}

func TestGetRunBlockersBadArguments(t *testing.T) {
	for _, args := range []string{`{}`, `{"run_id": 0}`, `{"run_id": 1, "x": 2}`} {
		api := &approvalFakeAPI{body: approvalFixture(t, "get_run_blockers")}
		result, status := runApprovalTool(t, blockersTool(t, api, approvalFakeLabels{}), args)
		if status != StatusError || len(api.paths) != 0 || len(result.Notes) == 0 {
			t.Errorf("%s: status %s, %d requests, notes %v; want an error and no request", args, status, len(api.paths), result.Notes)
		}
	}
}

func TestGetRunBlockersSchemaTakesOnlyARunID(t *testing.T) {
	def := blockersTool(t, &approvalFakeAPI{}, approvalFakeLabels{}).Def()
	var schema struct {
		Required             []string       `json:"required"`
		AdditionalProperties bool           `json:"additionalProperties"`
		Properties           map[string]any `json:"properties"`
	}
	if err := json.Unmarshal(def.Schema, &schema); err != nil {
		t.Fatal(err)
	}
	if len(schema.Required) != 1 || schema.Required[0] != "run_id" || schema.AdditionalProperties || len(schema.Properties) != 1 {
		t.Errorf("schema = %s", def.Schema)
	}
	if strings.Contains(string(def.Schema), "strict") {
		t.Error("tool schemas must not be marked strict")
	}
}

func TestGetRunBlockersLabelFallsBackToUnknown(t *testing.T) {
	api := &approvalFakeAPI{body: approvalFixture(t, "get_run_blockers")}
	labels := &approvalRunLabels{err: errors.New("lookup failed")}
	result, _ := runApprovalTool(t, blockersTool(t, api, labels), `{"run_id": 4820}`)
	if result.Rows[0].Label != UnknownLabel {
		t.Errorf("label = %q, want the unknown label when the lookup fails", result.Rows[0].Label)
	}
}
