package tools

import (
	"context"
	"encoding/json"
	"fmt"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

type approvalFakeAPI struct {
	paths   []string
	queries []url.Values
	body    []byte
	err     error
}

func (f *approvalFakeAPI) Get(_ context.Context, path string, query url.Values, into any) error {
	f.paths = append(f.paths, path)
	f.queries = append(f.queries, query)
	if f.err != nil {
		return f.err
	}
	return json.Unmarshal(f.body, into)
}

type approvalFakeLabels map[string]string

func (l approvalFakeLabels) LabelOf(_ context.Context, environment string) (string, error) {
	if label, ok := l[environment]; ok {
		return label, nil
	}
	return UnknownLabel, nil
}

func (l approvalFakeLabels) LabelOfRun(_ context.Context, runID int64) (string, error) {
	if runID == 4812 {
		return "production", nil
	}
	return UnknownLabel, nil
}

// approvalRunLabels records each LabelOfRun call and answers with a fixed label or error.
type approvalRunLabels struct {
	label string
	err   error
	calls []int64
}

func (l *approvalRunLabels) LabelOf(context.Context, string) (string, error) {
	return UnknownLabel, nil
}

func (l *approvalRunLabels) LabelOfRun(_ context.Context, runID int64) (string, error) {
	l.calls = append(l.calls, runID)
	return l.label, l.err
}

var approvalLabels = approvalFakeLabels{"prod": "production", "staging": "non-production"}

func approvalFixture(t *testing.T, name string) []byte {
	t.Helper()
	body, err := os.ReadFile(filepath.Clean("testdata/" + name + ".json"))
	if err != nil {
		t.Fatal(err)
	}
	return body
}

func approvalTool(t *testing.T, name string, api *approvalFakeAPI) Tool {
	t.Helper()
	return approvalToolWith(t, name, api, approvalLabels)
}

func approvalToolWith(t *testing.T, name string, api *approvalFakeAPI, labels LabelLookup) Tool {
	t.Helper()
	for _, tool := range approvalTools(Deps{API: api, Labels: labels}) {
		if tool.Def().Name == name {
			return tool
		}
	}
	t.Fatalf("approvalTools has no %s: the constructor is still a stub", name)
	return nil
}

// approvalGoldenRow and approvalGoldenResult are the shape a golden file stores: the label, handles, fields and notes of each row.
type approvalGoldenRow struct {
	Label   string         `json:"label"`
	Handles []string       `json:"handles"`
	Fields  map[string]any `json:"fields"`
}

type approvalGoldenResult struct {
	Rows  []approvalGoldenRow `json:"rows"`
	Notes []string            `json:"notes"`
}

func approvalCanonical(t *testing.T, result Result) []byte {
	t.Helper()
	shaped := approvalGoldenResult{Rows: []approvalGoldenRow{}, Notes: []string{}}
	for _, row := range result.Rows {
		handles := row.Handles
		if handles == nil {
			handles = []string{}
		}
		shaped.Rows = append(shaped.Rows, approvalGoldenRow{Label: row.Label, Handles: handles, Fields: row.Fields})
	}
	shaped.Notes = append(shaped.Notes, result.Notes...)
	return approvalMarshalGolden(t, shaped)
}

func approvalMarshalGolden(t *testing.T, value approvalGoldenResult) []byte {
	t.Helper()
	encoded, err := json.Marshal(value)
	if err != nil {
		t.Fatal(err)
	}
	var normalised approvalGoldenResult
	if err := json.Unmarshal(encoded, &normalised); err != nil {
		t.Fatal(err)
	}
	out, err := json.Marshal(normalised)
	if err != nil {
		t.Fatal(err)
	}
	return out
}

func approvalCheckGolden(t *testing.T, name string, result Result) {
	t.Helper()
	raw, err := os.ReadFile(filepath.Clean("testdata/" + name + ".golden.json"))
	if err != nil {
		t.Fatal(err)
	}
	var want approvalGoldenResult
	if err := json.Unmarshal(raw, &want); err != nil {
		t.Fatal(err)
	}
	wantCanonical := approvalMarshalGolden(t, want)
	if got := approvalCanonical(t, result); string(got) != string(wantCanonical) {
		t.Errorf("result differs from %s.golden.json\n got: %s\nwant: %s", name, got, wantCanonical)
	}
}

func runApprovalTool(t *testing.T, tool Tool, args string) (Result, Status) {
	t.Helper()
	result, status, err := tool.Run(context.Background(), json.RawMessage(args))
	if err != nil {
		t.Fatalf("Run returned a Go error for a non-cancelled context: %v", err)
	}
	return result, status
}

func TestListApprovalsRequest(t *testing.T) {
	api := &approvalFakeAPI{body: approvalFixture(t, "list_approvals")}
	runApprovalTool(t, approvalTool(t, "list_approvals", api), `{}`)
	if len(api.paths) != 1 || api.paths[0] != "/api/v1/approvals" || len(api.queries[0]) != 0 {
		t.Errorf("requests %v with queries %v, want one request to /api/v1/approvals with no query", api.paths, api.queries)
	}
}

func TestListApprovalsShape(t *testing.T) {
	api := &approvalFakeAPI{body: approvalFixture(t, "list_approvals")}
	result, status := runApprovalTool(t, approvalTool(t, "list_approvals", api), `{}`)
	if status != StatusOK {
		t.Fatalf("status %s, want ok", status)
	}
	approvalCheckGolden(t, "list_approvals", result)
}

func TestListApprovalsDenied(t *testing.T) {
	api := &approvalFakeAPI{err: &APIError{Status: 403, Code: "forbidden", Message: "no approve permission"}}
	result, status := runApprovalTool(t, approvalTool(t, "list_approvals", api), `{}`)
	if status != StatusDenied || len(result.Notes) != 1 || result.Notes[0] != "403 from the API: no approve permission" {
		t.Errorf("status %s, notes %v; want denied with the 403 note", status, result.Notes)
	}
}

func TestListApprovalsPolicy(t *testing.T) {
	api := &approvalFakeAPI{err: &APIError{Status: 403, Code: "data_policy", Message: "hidden by the data policy"}}
	result, status := runApprovalTool(t, approvalTool(t, "list_approvals", api), `{}`)
	if status != StatusPolicy || len(result.Notes) != 1 || result.Notes[0] != "hidden by the data policy" {
		t.Errorf("status %s, notes %v; want policy with the message as the note", status, result.Notes)
	}
}

func TestListApprovalsBadArguments(t *testing.T) {
	api := &approvalFakeAPI{body: approvalFixture(t, "list_approvals")}
	result, status := runApprovalTool(t, approvalTool(t, "list_approvals", api), `{"run_id": 1}`)
	if status != StatusError || len(api.paths) != 0 || !strings.Contains(strings.Join(result.Notes, " "), "run_id") {
		t.Errorf("status %s, %d requests, notes %v; want an error naming run_id with no request", status, len(api.paths), result.Notes)
	}
}

func TestGetQueueRequest(t *testing.T) {
	api := &approvalFakeAPI{body: approvalFixture(t, "get_queue")}
	runApprovalTool(t, approvalTool(t, "get_queue", api), `{}`)
	if len(api.paths) != 1 || api.paths[0] != "/api/v1/queue" || len(api.queries[0]) != 0 {
		t.Errorf("requests %v with queries %v, want one request to /api/v1/queue with no query", api.paths, api.queries)
	}
}

func TestGetQueueDenied(t *testing.T) {
	api := &approvalFakeAPI{err: &APIError{Status: 403, Code: "forbidden", Message: "no view permission"}}
	result, status := runApprovalTool(t, approvalTool(t, "get_queue", api), `{}`)
	if status != StatusDenied || len(result.Notes) != 1 || result.Notes[0] != "403 from the API: no view permission" {
		t.Errorf("status %s, notes %v; want denied with the 403 note", status, result.Notes)
	}
}

func TestGetQueuePolicy(t *testing.T) {
	api := &approvalFakeAPI{err: &APIError{Status: 403, Code: "data_policy", Message: "hidden by the data policy"}}
	result, status := runApprovalTool(t, approvalTool(t, "get_queue", api), `{}`)
	if status != StatusPolicy || len(result.Notes) != 1 || result.Notes[0] != "hidden by the data policy" {
		t.Errorf("status %s, notes %v; want policy with the message as the note", status, result.Notes)
	}
}

func TestGetQueueBadArguments(t *testing.T) {
	api := &approvalFakeAPI{body: approvalFixture(t, "get_queue")}
	result, status := runApprovalTool(t, approvalTool(t, "get_queue", api), `{"environment": "prod"}`)
	if status != StatusError || len(api.paths) != 0 || !strings.Contains(strings.Join(result.Notes, " "), "environment") {
		t.Errorf("status %s, %d requests, notes %v; want an error naming environment with no request", status, len(api.paths), result.Notes)
	}
}

func TestListFreezesRequest(t *testing.T) {
	api := &approvalFakeAPI{body: approvalFixture(t, "list_freezes")}
	runApprovalTool(t, approvalTool(t, "list_freezes", api), `{}`)
	if len(api.paths) != 1 || api.paths[0] != "/api/v1/freezes" || len(api.queries[0]) != 0 {
		t.Errorf("requests %v with queries %v, want one request to /api/v1/freezes with no query", api.paths, api.queries)
	}
}

func TestListFreezesShape(t *testing.T) {
	api := &approvalFakeAPI{body: approvalFixture(t, "list_freezes")}
	result, status := runApprovalTool(t, approvalTool(t, "list_freezes", api), `{}`)
	if status != StatusOK {
		t.Fatalf("status %s, want ok", status)
	}
	approvalCheckGolden(t, "list_freezes", result)
}

func TestListFreezesDenied(t *testing.T) {
	api := &approvalFakeAPI{err: &APIError{Status: 403, Code: "forbidden", Message: "no view permission"}}
	result, status := runApprovalTool(t, approvalTool(t, "list_freezes", api), `{}`)
	if status != StatusDenied || len(result.Notes) != 1 || result.Notes[0] != "403 from the API: no view permission" {
		t.Errorf("status %s, notes %v; want denied with the 403 note", status, result.Notes)
	}
}

func TestListFreezesPolicy(t *testing.T) {
	api := &approvalFakeAPI{err: &APIError{Status: 403, Code: "data_policy", Message: "hidden by the data policy"}}
	result, status := runApprovalTool(t, approvalTool(t, "list_freezes", api), `{}`)
	if status != StatusPolicy || len(result.Notes) != 1 || result.Notes[0] != "hidden by the data policy" {
		t.Errorf("status %s, notes %v; want policy with the message as the note", status, result.Notes)
	}
}

func TestListFreezesBadArguments(t *testing.T) {
	api := &approvalFakeAPI{body: approvalFixture(t, "list_freezes")}
	result, status := runApprovalTool(t, approvalTool(t, "list_freezes", api), `{"environment": "prod"}`)
	if status != StatusError || len(api.paths) != 0 || !strings.Contains(strings.Join(result.Notes, " "), "environment") {
		t.Errorf("status %s, %d requests, notes %v; want an error naming environment with no request", status, len(api.paths), result.Notes)
	}
}

func TestListFreezesTruncates(t *testing.T) {
	ended := make([]string, 0, 12)
	for i := 0; i < 12; i++ {
		ended = append(ended, fmt.Sprintf(`{"id": %d, "environment": "prod", "jobs": [], "reason": "window", "created_by": 7, "created_by_name": "Dana Levi", "created_at": "2026-12-05T08:00:00Z", "expires_at": "2026-12-06T08:00:00Z", "ended_at": "2026-12-06T08:00:00Z", "ended_by_name": "", "active": false}`, 100+i))
	}
	body := `{"active": [], "ended": [` + strings.Join(ended, ",") + `]}`
	api := &approvalFakeAPI{body: []byte(body)}
	result, status := runApprovalTool(t, approvalTool(t, "list_freezes", api), `{}`)
	if status != StatusOK || len(result.Rows) != 10 || !strings.Contains(strings.Join(result.Notes, " "), "showing 10 of 12") {
		t.Errorf("status %s, %d rows, notes %v; want 10 ended rows and a note showing 10 of 12", status, len(result.Rows), result.Notes)
	}
}

func TestApprovalReadErrors(t *testing.T) {
	cases := []struct {
		err      *APIError
		wantNote string
	}{
		{&APIError{Status: 404, Code: "not_found", Message: "gone"}, "not found"},
		{&APIError{Status: 500, Code: "internal", Message: "boom"}, "the API answered 500"},
	}
	for _, name := range []string{"list_approvals", "get_queue", "list_freezes"} {
		for _, c := range cases {
			api := &approvalFakeAPI{err: c.err}
			result, status := runApprovalTool(t, approvalTool(t, name, api), `{}`)
			if status != StatusError || len(result.Notes) != 1 || !strings.Contains(result.Notes[0], c.wantNote) {
				t.Errorf("%s with %d: status %s, notes %v; want error containing %q", name, c.err.Status, status, result.Notes, c.wantNote)
			}
		}
	}
}

func TestApprovalDefsAreValidSchemas(t *testing.T) {
	tools := approvalTools(Deps{API: &approvalFakeAPI{}, Labels: approvalLabels})
	if len(tools) != 3 {
		t.Fatalf("approval group has %d tools, want 3", len(tools))
	}
	for _, tool := range tools {
		def := tool.Def()
		var schema map[string]any
		if err := json.Unmarshal(def.Schema, &schema); err != nil {
			t.Errorf("%s: schema is not JSON: %v", def.Name, err)
			continue
		}
		if schema["additionalProperties"] != false {
			t.Errorf("%s: schema does not set additionalProperties to false", def.Name)
		}
		if _, ok := schema["required"]; !ok {
			t.Errorf("%s: schema has no required list", def.Name)
		}
	}
}

func TestGetQueueShape(t *testing.T) {
	api := &approvalFakeAPI{body: approvalFixture(t, "get_queue")}
	result, status := runApprovalTool(t, approvalTool(t, "get_queue", api), `{}`)
	if status != StatusOK {
		t.Fatalf("status %s, want ok", status)
	}
	approvalCheckGolden(t, "get_queue", result)
}

func TestGetQueueTruncates(t *testing.T) {
	locks := make([]string, 0, 25)
	for i := 0; i < 25; i++ {
		locks = append(locks, fmt.Sprintf(`{"resource": "lock-%d", "run_id": %d, "acquired_at": "2026-12-11T08:00:00Z"}`, i, 5000+i))
	}
	api := &approvalFakeAPI{body: []byte(`{"runs": [], "locks": [` + strings.Join(locks, ",") + `]}`)}
	result, status := runApprovalTool(t, approvalTool(t, "get_queue", api), `{}`)
	if status != StatusOK || len(result.Rows) != 20 || !strings.Contains(strings.Join(result.Notes, " "), "showing 20 of 25") {
		t.Errorf("status %s, %d rows, notes %v; want 20 lock rows and a note showing 20 of 25", status, len(result.Rows), result.Notes)
	}
}

func TestGetQueueLockLabelFallsBackToUnknown(t *testing.T) {
	api := &approvalFakeAPI{body: []byte(`{"runs": [], "locks": [{"resource": "r", "run_id": 4812, "acquired_at": "2026-12-11T08:00:00Z"}]}`)}
	labels := &approvalRunLabels{err: fmt.Errorf("lookup failed")}
	result, status := runApprovalTool(t, approvalToolWith(t, "get_queue", api, labels), `{}`)
	if status != StatusOK || len(result.Rows) != 1 || result.Rows[0].Label != UnknownLabel {
		t.Errorf("status %s, rows %+v; want one lock row with the unknown label", status, result.Rows)
	}
}

func TestGetQueueLockLookupsOncePerRun(t *testing.T) {
	api := &approvalFakeAPI{body: []byte(`{"runs": [], "locks": [
		{"resource": "a", "run_id": 4812, "acquired_at": "2026-12-11T08:00:00Z"},
		{"resource": "b", "run_id": 4812, "acquired_at": "2026-12-11T08:00:00Z"},
		{"resource": "c", "run_id": 4813, "acquired_at": "2026-12-11T08:00:00Z"}]}`)}
	labels := &approvalRunLabels{label: "production"}
	runApprovalTool(t, approvalToolWith(t, "get_queue", api, labels), `{}`)
	if len(labels.calls) != 2 {
		t.Errorf("LabelOfRun called for %v, want one call per distinct run (2)", labels.calls)
	}
}
