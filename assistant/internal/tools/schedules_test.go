package tools

import (
	"context"
	"encoding/json"
	"fmt"
	"net/url"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
)

type scheduleCall struct {
	path  string
	query url.Values
}

type scheduleFakeAPI struct {
	body  []byte
	err   error
	calls []scheduleCall
}

func (f *scheduleFakeAPI) Get(_ context.Context, path string, query url.Values, into any) error {
	f.calls = append(f.calls, scheduleCall{path: path, query: query})
	if f.err != nil {
		return f.err
	}
	return json.Unmarshal(f.body, into)
}

type scheduleFakeLabels map[string]string

func (labels scheduleFakeLabels) LabelOf(_ context.Context, environment string) (string, error) {
	if label, ok := labels[environment]; ok {
		return label, nil
	}
	return UnknownLabel, nil
}

func (scheduleFakeLabels) LabelOfRun(context.Context, int64) (string, error) {
	return UnknownLabel, nil
}

var scheduleTestLabels = scheduleFakeLabels{"prod": "production", "staging": "test"}

func scheduleTestTool(t *testing.T, name string, api *scheduleFakeAPI) Tool {
	t.Helper()
	for _, tool := range scheduleTools(Deps{API: api, Labels: scheduleTestLabels}) {
		if tool.Def().Name == name {
			return tool
		}
	}
	t.Fatalf("no tool named %s", name)
	return nil
}

func scheduleFixture(t *testing.T, name string) []byte {
	t.Helper()
	body, err := os.ReadFile(filepath.Clean(filepath.Join("testdata", name+".json")))
	if err != nil {
		t.Fatal(err)
	}
	return body
}

func runScheduleTool(t *testing.T, name, args string, api *scheduleFakeAPI) (Result, Status) {
	t.Helper()
	res, status, err := scheduleTestTool(t, name, api).Run(context.Background(), json.RawMessage(args))
	if err != nil {
		t.Fatalf("Run returned a Go error: %v", err)
	}
	return res, status
}

func assertSingleScheduleCall(t *testing.T, api *scheduleFakeAPI, wantPath string) {
	t.Helper()
	if len(api.calls) != 1 {
		t.Fatalf("made %d requests, want 1", len(api.calls))
	}
	if api.calls[0].path != wantPath {
		t.Errorf("path = %q, want %q", api.calls[0].path, wantPath)
	}
	if len(api.calls[0].query) != 0 {
		t.Errorf("query = %v, want none", api.calls[0].query)
	}
}

type scheduleGoldenRow struct {
	Label   string         `json:"label"`
	Handles []string       `json:"handles,omitempty"`
	Fields  map[string]any `json:"fields"`
}

type scheduleGolden struct {
	Rows  []scheduleGoldenRow `json:"rows"`
	Notes []string            `json:"notes,omitempty"`
}

func assertScheduleGolden(t *testing.T, res Result, golden string) {
	t.Helper()
	var got scheduleGolden
	for _, row := range res.Rows {
		got.Rows = append(got.Rows, scheduleGoldenRow(row))
	}
	got.Notes = res.Notes
	gotJSON, err := json.Marshal(got)
	if err != nil {
		t.Fatal(err)
	}
	var gotShape, wantShape scheduleGolden
	if err := json.Unmarshal(gotJSON, &gotShape); err != nil {
		t.Fatal(err)
	}
	if err := json.Unmarshal(scheduleFixture(t, golden+".golden"), &wantShape); err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(gotShape, wantShape) {
		t.Errorf("result differs from testdata/%s.golden.json:\n got %s", golden, gotJSON)
	}
}

func assertScheduleFailure(t *testing.T, name, args string, apiErr error, wantStatus Status, wantNotes ...string) {
	t.Helper()
	api := &scheduleFakeAPI{body: []byte(`{}`), err: apiErr}
	res, status := runScheduleTool(t, name, args, api)
	if status != wantStatus {
		t.Errorf("status = %q, want %q", status, wantStatus)
	}
	if !reflect.DeepEqual(res.Notes, wantNotes) {
		t.Errorf("notes = %q, want %q", res.Notes, wantNotes)
	}
	if len(res.Rows) != 0 {
		t.Errorf("a failed call returned %d rows", len(res.Rows))
	}
}

func assertScheduleBadArguments(t *testing.T, name, args string) {
	t.Helper()
	api := &scheduleFakeAPI{body: []byte(`{}`)}
	res, status := runScheduleTool(t, name, args, api)
	if status != StatusError {
		t.Errorf("args %s: status = %q, want %q", args, status, StatusError)
	}
	if len(res.Notes) != 1 || !strings.Contains(res.Notes[0], "argument") {
		t.Errorf("args %s: notes = %q, want one note saying which argument is wrong", args, res.Notes)
	}
	if len(api.calls) != 0 {
		t.Errorf("args %s: made %d requests, want none", args, len(api.calls))
	}
}

func TestListSchedulesRequest(t *testing.T) {
	api := &scheduleFakeAPI{body: scheduleFixture(t, "list_schedules")}
	runScheduleTool(t, "list_schedules", "", api)
	assertSingleScheduleCall(t, api, "/api/v1/schedules")
}

func TestListSchedulesShape(t *testing.T) {
	api := &scheduleFakeAPI{body: scheduleFixture(t, "list_schedules")}
	res, status := runScheduleTool(t, "list_schedules", "", api)
	if status != StatusOK {
		t.Fatalf("status = %q, want ok", status)
	}
	assertScheduleGolden(t, res, "list_schedules")
}

func TestListSchedulesDenied(t *testing.T) {
	assertScheduleFailure(t, "list_schedules", "", &APIError{Status: 403, Code: "forbidden", Message: "you cannot view schedules"},
		StatusDenied, "403 from the API: you cannot view schedules")
	assertScheduleFailure(t, "list_schedules", "", &APIError{Status: 500, Code: "internal", Message: "boom"},
		StatusError, "the API answered 500")
}

func TestListSchedulesPolicy(t *testing.T) {
	assertScheduleFailure(t, "list_schedules", "", &APIError{Status: 403, Code: "data_policy", Message: "hidden by the data policy"},
		StatusPolicy, "hidden by the data policy")
}

func TestListSchedulesBadArguments(t *testing.T) {
	assertScheduleBadArguments(t, "list_schedules", `{"limit":5}`)
}

func TestGetScheduleRequest(t *testing.T) {
	api := &scheduleFakeAPI{body: scheduleFixture(t, "get_schedule")}
	runScheduleTool(t, "get_schedule", `{"id":7}`, api)
	assertSingleScheduleCall(t, api, "/api/v1/schedules/7")
}

func TestGetScheduleShape(t *testing.T) {
	api := &scheduleFakeAPI{body: scheduleFixture(t, "get_schedule")}
	res, status := runScheduleTool(t, "get_schedule", `{"id":7}`, api)
	if status != StatusOK {
		t.Fatalf("status = %q, want ok", status)
	}
	assertScheduleGolden(t, res, "get_schedule")
}

func TestGetScheduleDenied(t *testing.T) {
	assertScheduleFailure(t, "get_schedule", `{"id":7}`, &APIError{Status: 403, Code: "forbidden", Message: "no access"},
		StatusDenied, "403 from the API: no access")
	assertScheduleFailure(t, "get_schedule", `{"id":7}`, &APIError{Status: 404, Code: "not_found", Message: "gone"},
		StatusError, "not found")
}

func TestGetSchedulePolicy(t *testing.T) {
	assertScheduleFailure(t, "get_schedule", `{"id":7}`, &APIError{Status: 403, Code: "data_policy", Message: "hidden by the data policy"},
		StatusPolicy, "hidden by the data policy")
}

func TestGetScheduleBadArguments(t *testing.T) {
	for _, args := range []string{`{}`, `{"id":"7"}`, `{"id":0}`, `{"id":7,"extra":true}`} {
		assertScheduleBadArguments(t, "get_schedule", args)
	}
}

func TestGetOverviewRequest(t *testing.T) {
	api := &scheduleFakeAPI{body: scheduleFixture(t, "get_overview")}
	runScheduleTool(t, "get_overview", "", api)
	assertSingleScheduleCall(t, api, "/api/v1/analytics/overview")
}

func TestGetOverviewShape(t *testing.T) {
	api := &scheduleFakeAPI{body: scheduleFixture(t, "get_overview")}
	res, status := runScheduleTool(t, "get_overview", "", api)
	if status != StatusOK {
		t.Fatalf("status = %q, want ok", status)
	}
	assertScheduleGolden(t, res, "get_overview")
}

func TestGetOverviewDenied(t *testing.T) {
	assertScheduleFailure(t, "get_overview", "", &APIError{Status: 403, Code: "forbidden", Message: "no access"},
		StatusDenied, "403 from the API: no access")
}

func TestGetOverviewPolicy(t *testing.T) {
	assertScheduleFailure(t, "get_overview", "", &APIError{Status: 403, Code: "data_policy", Message: "hidden by the data policy"},
		StatusPolicy, "hidden by the data policy")
}

func TestGetOverviewTruncates(t *testing.T) {
	var attention []string
	for i := 1; i <= 12; i++ {
		attention = append(attention, fmt.Sprintf(`{"run_id":%d,"state":"waiting_approval","job":"billing-job","environment":"prod","label":"production","reason":"","by":"Dana","at":"2026-12-11T18:55:00Z"}`, 5000+i))
	}
	body := `{"runs":0,"attention":[` + strings.Join(attention, ",") + `],"environments":[]}`
	api := &scheduleFakeAPI{body: []byte(body)}
	res, status := runScheduleTool(t, "get_overview", "", api)
	if status != StatusOK {
		t.Fatalf("status = %q, want ok", status)
	}
	if len(res.Rows) != 11 {
		t.Fatalf("rows = %d, want 11 (the totals row and 10 recent runs)", len(res.Rows))
	}
	if last := res.Rows[len(res.Rows)-1]; len(last.Handles) != 1 || last.Handles[0] != "run:5010" {
		t.Errorf("last row handles = %v, want run:5010", last.Handles)
	}
	if !reflect.DeepEqual(res.Notes, []string{"showing 10 of 12"}) {
		t.Errorf("notes = %q, want the cap note", res.Notes)
	}
}

func TestGetOverviewBadArguments(t *testing.T) {
	assertScheduleBadArguments(t, "get_overview", `{"days":7}`)
}

func TestGetRunningVersionsRequest(t *testing.T) {
	api := &scheduleFakeAPI{body: scheduleFixture(t, "get_running_versions")}
	runScheduleTool(t, "get_running_versions", "", api)
	assertSingleScheduleCall(t, api, "/api/v1/versions/running")
}

func TestGetRunningVersionsShape(t *testing.T) {
	api := &scheduleFakeAPI{body: scheduleFixture(t, "get_running_versions")}
	res, status := runScheduleTool(t, "get_running_versions", "", api)
	if status != StatusOK {
		t.Fatalf("status = %q, want ok", status)
	}
	assertScheduleGolden(t, res, "get_running_versions")
}

func TestGetRunningVersionsDenied(t *testing.T) {
	assertScheduleFailure(t, "get_running_versions", "", &APIError{Status: 403, Code: "forbidden", Message: "no access"},
		StatusDenied, "403 from the API: no access")
}

func TestGetRunningVersionsPolicy(t *testing.T) {
	assertScheduleFailure(t, "get_running_versions", "", &APIError{Status: 403, Code: "data_policy", Message: "hidden by the data policy"},
		StatusPolicy, "hidden by the data policy")
}

func TestGetRunningVersionsTruncates(t *testing.T) {
	var rows []string
	for i := 1; i <= 30; i++ {
		cells := `{"state":"ok","version":"v1.0.0","behind":false},{"state":"ok","version":"v1.0.0","behind":false}`
		rows = append(rows, fmt.Sprintf(`{"service":"svc-%02d","cells":[%s]}`, i, cells))
	}
	body := `{"environments":[{"name":"prod","label":"production"},{"name":"staging","label":"test"}],"rows":[` + strings.Join(rows, ",") + `]}`
	api := &scheduleFakeAPI{body: []byte(body)}
	res, status := runScheduleTool(t, "get_running_versions", "", api)
	if status != StatusOK {
		t.Fatalf("status = %q, want ok", status)
	}
	if len(res.Rows) != 50 {
		t.Fatalf("rows = %d, want 50", len(res.Rows))
	}
	if !reflect.DeepEqual(res.Notes, []string{"showing 50 of 60"}) {
		t.Errorf("notes = %q, want the cap note", res.Notes)
	}
}

func TestGetRunningVersionsBadArguments(t *testing.T) {
	assertScheduleBadArguments(t, "get_running_versions", `{"refresh":"1"}`)
}

func TestScheduleDefsAreValidSchemas(t *testing.T) {
	tools := scheduleTools(Deps{API: &scheduleFakeAPI{}, Labels: scheduleTestLabels})
	if len(tools) != 4 {
		t.Fatalf("built %d tools, want 4", len(tools))
	}
	for _, tool := range tools {
		def := tool.Def()
		var schema map[string]any
		if err := json.Unmarshal(def.Schema, &schema); err != nil {
			t.Errorf("%s: schema is not valid JSON: %v", def.Name, err)
			continue
		}
		if schema["additionalProperties"] != false {
			t.Errorf("%s: schema must set additionalProperties to false", def.Name)
		}
		if _, ok := schema["required"]; !ok {
			t.Errorf("%s: schema has no required list", def.Name)
		}
		if def.Description == "" {
			t.Errorf("%s: no description", def.Name)
		}
	}
}
