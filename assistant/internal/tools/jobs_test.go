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

// jobsFakeAPI answers Get from testdata/<fixture> (or from body when set) and records every request.
type jobsFakeAPI struct {
	fixture  string
	body     []byte
	err      error
	requests []jobsRequest
}

type jobsRequest struct {
	path  string
	query url.Values
}

func (f *jobsFakeAPI) Get(_ context.Context, path string, query url.Values, into any) error {
	f.requests = append(f.requests, jobsRequest{path: path, query: query})
	if f.err != nil {
		return f.err
	}
	body := f.body
	if body == nil {
		read, err := os.ReadFile(filepath.Join("testdata", f.fixture))
		if err != nil {
			return err
		}
		body = read
	}
	return json.Unmarshal(body, into)
}

// jobsFakeLabels maps environment names to their labels.
type jobsFakeLabels map[string]string

func (l jobsFakeLabels) LabelOf(_ context.Context, environment string) (string, error) {
	if label, ok := l[environment]; ok {
		return label, nil
	}
	return UnknownLabel, nil
}

func (jobsFakeLabels) LabelOfRun(context.Context, int64) (string, error) {
	return UnknownLabel, nil
}

func jobsTool(t *testing.T, api APIClient, name string) Tool {
	t.Helper()
	deps := Deps{API: api, Labels: jobsFakeLabels{"stg-eu": "staging", "prod-eu": "production"}}
	for _, tool := range jobTools(deps) {
		if tool.Def().Name == name {
			return tool
		}
	}
	t.Fatalf("no tool %q in the jobs group", name)
	return nil
}

func jobsCall(t *testing.T, api *jobsFakeAPI, name, args string) (Result, Status) {
	t.Helper()
	result, status, err := jobsTool(t, api, name).Run(context.Background(), json.RawMessage(args))
	if err != nil {
		t.Fatalf("%s returned a Go error: %v", name, err)
	}
	return result, status
}

func jobsExpectRequest(t *testing.T, api *jobsFakeAPI, path string, query url.Values) {
	t.Helper()
	if len(api.requests) != 1 {
		t.Fatalf("made %d requests, want 1", len(api.requests))
	}
	got := api.requests[0]
	if got.path != path || !reflect.DeepEqual(got.query, query) {
		t.Errorf("request = %s %v, want %s %v", got.path, got.query, path, query)
	}
}

func jobsExpectNoRequest(t *testing.T, api *jobsFakeAPI) {
	t.Helper()
	if len(api.requests) != 0 {
		t.Errorf("made %d requests for bad arguments, want none", len(api.requests))
	}
}

func jobsExpectOutcome(t *testing.T, result Result, got, want Status, notes ...string) {
	t.Helper()
	if got != want {
		t.Errorf("status = %q, want %q", got, want)
	}
	if len(result.Rows) != 0 {
		t.Errorf("returned %d rows, want none", len(result.Rows))
	}
	if !reflect.DeepEqual(result.Notes, notes) {
		t.Errorf("notes = %q, want %q", result.Notes, notes)
	}
}

// jobsGolden is the shape of testdata/<tool>.golden.json.
type jobsGolden struct {
	Rows  []jobsGoldenRow `json:"rows"`
	Notes []string        `json:"notes"`
}

type jobsGoldenRow struct {
	Label   string         `json:"label"`
	Handles []string       `json:"handles"`
	Fields  map[string]any `json:"fields"`
}

func jobsExpectGolden(t *testing.T, result Result, name string) {
	t.Helper()
	got := jobsGolden{Rows: []jobsGoldenRow{}, Notes: []string{}}
	for _, row := range result.Rows {
		handles := row.Handles
		if handles == nil {
			handles = []string{}
		}
		got.Rows = append(got.Rows, jobsGoldenRow{Label: row.Label, Handles: handles, Fields: row.Fields})
	}
	if result.Notes != nil {
		got.Notes = result.Notes
	}
	gotJSON := jobsNormalise(t, got)
	wantJSON := jobsNormalise(t, nil)
	golden, err := os.ReadFile(filepath.Join("testdata", name+".golden.json")) //nolint:gosec // a fixture of this test
	if err != nil {
		t.Fatal(err)
	}
	if err := json.Unmarshal(golden, &wantJSON); err != nil {
		t.Fatalf("golden %s: %v", name, err)
	}
	if !reflect.DeepEqual(gotJSON, wantJSON) {
		gotText, _ := json.MarshalIndent(gotJSON, "", "  ")
		t.Errorf("result differs from testdata/%s.golden.json:\n%s", name, gotText)
	}
}

// jobsNormalise turns a value into generic JSON, so key order and number types do not matter.
func jobsNormalise(t *testing.T, value any) any {
	t.Helper()
	var generic any
	if err := json.Unmarshal(jobsMarshal(t, value), &generic); err != nil {
		t.Fatal(err)
	}
	return generic
}

// jobsListLength counts the items of a JSON array value.
func jobsListLength(t *testing.T, value any) int {
	t.Helper()
	var items []any
	if err := json.Unmarshal(jobsMarshal(t, value), &items); err != nil {
		t.Fatalf("value is not a JSON array: %v", err)
	}
	return len(items)
}

func jobsMarshal(t *testing.T, value any) []byte {
	t.Helper()
	data, err := json.Marshal(value)
	if err != nil {
		t.Fatal(err)
	}
	return data
}

func jobsLongJob(t *testing.T) []byte {
	t.Helper()
	steps := make([]map[string]any, 45)
	for i := range steps {
		steps[i] = map[string]any{"name": fmt.Sprintf("step-%02d", i), "use": "ecs-deploy"}
	}
	problems := make([]map[string]any, 7)
	for i := range problems {
		problems[i] = map[string]any{"file": "jobs/big.yaml", "line": i + 1, "message": "a problem"}
	}
	body, err := json.Marshal(map[string]any{
		"id": 12, "job_id": "big", "title": "Big", "repo": "r/j", "path": "big.yaml",
		"labels": []string{"staging"}, "sync_error": "",
		"definition": map[string]any{"steps": steps},
		"source":     strings.Repeat("a", 6001),
		"problems":   problems,
	})
	if err != nil {
		t.Fatal(err)
	}
	return body
}

func TestJobDefsAreValidSchemas(t *testing.T) {
	tools := jobTools(Deps{})
	if len(tools) != 5 {
		t.Fatalf("jobs group has %d tools, want 5", len(tools))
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

func TestWhoamiRequest(t *testing.T) {
	api := &jobsFakeAPI{fixture: "whoami.json"}
	_, status := jobsCall(t, api, "whoami", `{}`)
	if status != StatusOK {
		t.Fatalf("status = %q, want ok", status)
	}
	jobsExpectRequest(t, api, "/api/v1/me", nil)
}

func TestWhoamiShape(t *testing.T) {
	result, _ := jobsCall(t, &jobsFakeAPI{fixture: "whoami.json"}, "whoami", `{}`)
	jobsExpectGolden(t, result, "whoami")
}

func TestWhoamiDenied(t *testing.T) {
	api := &jobsFakeAPI{err: &APIError{Status: 403, Code: "forbidden", Message: "needs view_jobs"}}
	result, status := jobsCall(t, api, "whoami", `{}`)
	jobsExpectOutcome(t, result, status, StatusDenied, "403 from the API: needs view_jobs")
}

func TestWhoamiPolicy(t *testing.T) {
	api := &jobsFakeAPI{err: &APIError{Status: 403, Code: "data_policy", Message: "this label's policy keeps it out"}}
	result, status := jobsCall(t, api, "whoami", `{}`)
	jobsExpectOutcome(t, result, status, StatusPolicy, "this label's policy keeps it out")
}

func TestWhoamiBadArguments(t *testing.T) {
	api := &jobsFakeAPI{fixture: "whoami.json"}
	result, status := jobsCall(t, api, "whoami", `{"verbose": true}`)
	if status != StatusError || len(result.Notes) != 1 {
		t.Errorf("status = %q, notes %q; want error with one note", status, result.Notes)
	}
	jobsExpectNoRequest(t, api)
}

func TestListJobsRequest(t *testing.T) {
	api := &jobsFakeAPI{fixture: "list_jobs.json"}
	_, status := jobsCall(t, api, "list_jobs", `{}`)
	if status != StatusOK {
		t.Fatalf("status = %q, want ok", status)
	}
	jobsExpectRequest(t, api, "/api/v1/jobs", nil)
}

func TestListJobsShape(t *testing.T) {
	result, _ := jobsCall(t, &jobsFakeAPI{fixture: "list_jobs.json"}, "list_jobs", `{}`)
	jobsExpectGolden(t, result, "list_jobs")
}

func TestListJobsDenied(t *testing.T) {
	api := &jobsFakeAPI{err: &APIError{Status: 403, Code: "forbidden", Message: "needs view_jobs"}}
	result, status := jobsCall(t, api, "list_jobs", `{}`)
	jobsExpectOutcome(t, result, status, StatusDenied, "403 from the API: needs view_jobs")
}

func TestListJobsPolicy(t *testing.T) {
	api := &jobsFakeAPI{err: &APIError{Status: 403, Code: "data_policy", Message: "this label's policy keeps it out"}}
	result, status := jobsCall(t, api, "list_jobs", `{}`)
	jobsExpectOutcome(t, result, status, StatusPolicy, "this label's policy keeps it out")
}

func TestListJobsBadArguments(t *testing.T) {
	api := &jobsFakeAPI{fixture: "list_jobs.json"}
	result, status := jobsCall(t, api, "list_jobs", `{"folder": "Backend"}`)
	if status != StatusError || len(result.Notes) != 1 {
		t.Errorf("status = %q, notes %q; want error with one note", status, result.Notes)
	}
	jobsExpectNoRequest(t, api)
}

func TestGetJobRequest(t *testing.T) {
	api := &jobsFakeAPI{fixture: "get_job.json"}
	_, status := jobsCall(t, api, "get_job", `{"id": 12}`)
	if status != StatusOK {
		t.Fatalf("status = %q, want ok", status)
	}
	jobsExpectRequest(t, api, "/api/v1/jobs/12", nil)
}

func TestGetJobShape(t *testing.T) {
	result, _ := jobsCall(t, &jobsFakeAPI{fixture: "get_job.json"}, "get_job", `{"id": 12}`)
	jobsExpectGolden(t, result, "get_job")
}

func TestGetJobDenied(t *testing.T) {
	api := &jobsFakeAPI{err: &APIError{Status: 403, Code: "forbidden", Message: "needs view_jobs"}}
	result, status := jobsCall(t, api, "get_job", `{"id": 12}`)
	jobsExpectOutcome(t, result, status, StatusDenied, "403 from the API: needs view_jobs")
}

func TestGetJobPolicy(t *testing.T) {
	api := &jobsFakeAPI{err: &APIError{Status: 403, Code: "data_policy", Message: "this label's policy keeps it out"}}
	result, status := jobsCall(t, api, "get_job", `{"id": 12}`)
	jobsExpectOutcome(t, result, status, StatusPolicy, "this label's policy keeps it out")
}

func TestGetJobBadArguments(t *testing.T) {
	for _, args := range []string{`{}`, `{"id": "12"}`, `{"id": 12, "extra": 1}`} {
		api := &jobsFakeAPI{fixture: "get_job.json"}
		result, status := jobsCall(t, api, "get_job", args)
		if status != StatusError || len(result.Notes) != 1 {
			t.Errorf("%s: status = %q, notes %q; want error with one note", args, status, result.Notes)
		}
		jobsExpectNoRequest(t, api)
	}
}

func TestGetJobTruncates(t *testing.T) {
	api := &jobsFakeAPI{body: jobsLongJob(t)}
	result, status := jobsCall(t, api, "get_job", `{"id": 12}`)
	if status != StatusOK || len(result.Rows) != 1 {
		t.Fatalf("status = %q with %d rows, want ok with one row", status, len(result.Rows))
	}
	fields := result.Rows[0].Fields
	if got := jobsListLength(t, fields["problems"]); got != MaxProblems {
		t.Errorf("problems kept = %d, want %d", got, MaxProblems)
	}
	if got := jobsListLength(t, fields["steps"]); got != MaxSteps {
		t.Errorf("steps kept = %d, want %d", got, MaxSteps)
	}
	wantSource := strings.Repeat("a", 6000) + "… (clipped, 1 more characters)"
	if fields["source"] != wantSource {
		t.Errorf("source was not clipped to 6000 characters")
	}
	if want := []string{"showing 5 of 7", "showing 40 of 45"}; !reflect.DeepEqual(result.Notes, want) {
		t.Errorf("notes = %q, want %q", result.Notes, want)
	}
}

func TestGetJobVersionsRequest(t *testing.T) {
	api := &jobsFakeAPI{fixture: "get_job_versions.json"}
	_, status := jobsCall(t, api, "get_job_versions", `{"id": 12, "environment": "stg-eu"}`)
	if status != StatusOK {
		t.Fatalf("status = %q, want ok", status)
	}
	jobsExpectRequest(t, api, "/api/v1/jobs/12/versions", url.Values{"environment": {"stg-eu"}})
}

func TestGetJobVersionsShape(t *testing.T) {
	result, _ := jobsCall(t, &jobsFakeAPI{fixture: "get_job_versions.json"}, "get_job_versions", `{"id": 12, "environment": "stg-eu"}`)
	jobsExpectGolden(t, result, "get_job_versions")
}

func TestGetJobVersionsDenied(t *testing.T) {
	api := &jobsFakeAPI{err: &APIError{Status: 403, Code: "forbidden", Message: "needs view_jobs"}}
	result, status := jobsCall(t, api, "get_job_versions", `{"id": 12, "environment": "stg-eu"}`)
	jobsExpectOutcome(t, result, status, StatusDenied, "403 from the API: needs view_jobs")
}

func TestGetJobVersionsPolicy(t *testing.T) {
	api := &jobsFakeAPI{err: &APIError{Status: 403, Code: "data_policy", Message: "this label's policy keeps it out"}}
	result, status := jobsCall(t, api, "get_job_versions", `{"id": 12, "environment": "stg-eu"}`)
	jobsExpectOutcome(t, result, status, StatusPolicy, "this label's policy keeps it out")
}

func TestGetJobVersionsBadArguments(t *testing.T) {
	for _, args := range []string{`{"id": 12}`, `{"id": 12, "environment": "  "}`, `{"id": 12, "environment": "stg-eu", "extra": 1}`} {
		api := &jobsFakeAPI{fixture: "get_job_versions.json"}
		result, status := jobsCall(t, api, "get_job_versions", args)
		if status != StatusError || len(result.Notes) != 1 {
			t.Errorf("%s: status = %q, notes %q; want error with one note", args, status, result.Notes)
		}
		jobsExpectNoRequest(t, api)
	}
}

func TestGetJobVersionsTruncates(t *testing.T) {
	versions := make([]map[string]any, 7)
	for i := range versions {
		versions[i] = map[string]any{"tag": fmt.Sprintf("v1.4.%d", 7-i), "digest": "sha256:aa", "pushed_at": "2026-12-10T09:00:00Z"}
	}
	body, err := json.Marshal(map[string]any{
		"groups": map[string]any{"api": map[string]any{"services": map[string]any{"billing-api": versions}}},
	})
	if err != nil {
		t.Fatal(err)
	}
	result, status := jobsCall(t, &jobsFakeAPI{body: body}, "get_job_versions", `{"id": 12, "environment": "stg-eu"}`)
	if status != StatusOK || len(result.Rows) != 1 {
		t.Fatalf("status = %q with %d rows, want ok with one row", status, len(result.Rows))
	}
	if got := jobsListLength(t, result.Rows[0].Fields["versions"]); got != MaxVersionsPerGroup {
		t.Errorf("versions kept = %d, want %d", got, MaxVersionsPerGroup)
	}
	if want := []string{"showing 5 of 7"}; !reflect.DeepEqual(result.Notes, want) {
		t.Errorf("notes = %q, want %q", result.Notes, want)
	}
}

func TestGetJobTriggersRequest(t *testing.T) {
	api := &jobsFakeAPI{fixture: "get_job_triggers.json"}
	_, status := jobsCall(t, api, "get_job_triggers", `{"id": 12}`)
	if status != StatusOK {
		t.Fatalf("status = %q, want ok", status)
	}
	jobsExpectRequest(t, api, "/api/v1/jobs/12/triggers", nil)
}

func TestGetJobTriggersShape(t *testing.T) {
	result, _ := jobsCall(t, &jobsFakeAPI{fixture: "get_job_triggers.json"}, "get_job_triggers", `{"id": 12}`)
	jobsExpectGolden(t, result, "get_job_triggers")
}

func TestGetJobTriggersDenied(t *testing.T) {
	api := &jobsFakeAPI{err: &APIError{Status: 403, Code: "forbidden", Message: "needs view_jobs"}}
	result, status := jobsCall(t, api, "get_job_triggers", `{"id": 12}`)
	jobsExpectOutcome(t, result, status, StatusDenied, "403 from the API: needs view_jobs")
}

func TestGetJobTriggersPolicy(t *testing.T) {
	api := &jobsFakeAPI{err: &APIError{Status: 403, Code: "data_policy", Message: "this label's policy keeps it out"}}
	result, status := jobsCall(t, api, "get_job_triggers", `{"id": 12}`)
	jobsExpectOutcome(t, result, status, StatusPolicy, "this label's policy keeps it out")
}

func TestGetJobTriggersBadArguments(t *testing.T) {
	for _, args := range []string{`{}`, `{"id": 12, "extra": 1}`} {
		api := &jobsFakeAPI{fixture: "get_job_triggers.json"}
		result, status := jobsCall(t, api, "get_job_triggers", args)
		if status != StatusError || len(result.Notes) != 1 {
			t.Errorf("%s: status = %q, notes %q; want error with one note", args, status, result.Notes)
		}
		jobsExpectNoRequest(t, api)
	}
}
