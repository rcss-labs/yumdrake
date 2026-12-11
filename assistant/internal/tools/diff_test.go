package tools

import (
	"context"
	"encoding/json"
	"io/fs"
	"net/url"
	"reflect"
	"strings"
	"testing"
)

// diffFakeAPI answers each path from its body, or with its error, and records every path read.
type diffFakeAPI struct {
	bodies   map[string][]byte
	errs     map[string]error
	requests []string
}

func (f *diffFakeAPI) Get(_ context.Context, path string, _ url.Values, into any) error {
	f.requests = append(f.requests, path)
	if err := f.errs[path]; err != nil {
		return err
	}
	body, ok := f.bodies[path]
	if !ok {
		return &APIError{Status: 404, Code: "not_found", Message: "no fixture for " + path}
	}
	return json.Unmarshal(body, into)
}

func diffFixture(t *testing.T, name string) []byte {
	t.Helper()
	data, err := fs.ReadFile(runsTestdata, name)
	if err != nil {
		t.Fatal(err)
	}
	return data
}

// diffRunsAPI serves the two runs of the fixtures: run 4801 (a) and run 4812 (b).
func diffRunsAPI(t *testing.T) *diffFakeAPI {
	t.Helper()
	return &diffFakeAPI{bodies: map[string][]byte{
		"/api/v1/runs/4801":      diffFixture(t, "diff_run_a.json"),
		"/api/v1/runs/4801/plan": diffFixture(t, "diff_plan_a.json"),
		"/api/v1/runs/4812":      diffFixture(t, "diff_run_b.json"),
		"/api/v1/runs/4812/plan": diffFixture(t, "diff_plan_b.json"),
	}}
}

func diffRun(t *testing.T, api *diffFakeAPI, args string) (Result, Status) {
	t.Helper()
	tools := diffTools(Deps{API: api})
	if len(tools) != 1 {
		t.Fatalf("diffTools built %d tools, want diff_runs", len(tools))
	}
	res, status, err := tools[0].Run(context.Background(), json.RawMessage(args))
	if err != nil {
		t.Fatalf("diff_runs returned a Go error: %v", err)
	}
	return res, status
}

func diffExpectRows(t *testing.T, res Result, wantJSON string) {
	t.Helper()
	out := runsAsOutput(res)
	encoded, err := json.Marshal(map[string]any{"rows": out.Rows, "notes": out.Notes})
	if err != nil {
		t.Fatal(err)
	}
	var got, want any
	if err := json.Unmarshal(encoded, &got); err != nil {
		t.Fatal(err)
	}
	if err := json.Unmarshal([]byte(wantJSON), &want); err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(got, want) {
		t.Errorf("rows or notes differ:\ngot  %s\nwant %s", encoded, wantJSON)
	}
}

func TestDiffRuns(t *testing.T) {
	api := diffRunsAPI(t)
	res, status := diffRun(t, api, `{"a": 4801, "b": 4812}`)
	if status != StatusOK {
		t.Fatalf("status = %s, want ok (notes %v)", status, res.Notes)
	}
	if len(api.requests) != 4 {
		t.Errorf("requests = %v, want the four reads of both runs", api.requests)
	}
	diffExpectRows(t, res, `{"rows": [
		{"label": "production", "handles": ["run:4801", "run:4812"], "fields": {
			"a": {"job": "billing-api", "environment": "prod", "label": "production", "state": "succeeded"},
			"b": {"job": "billing-api", "environment": "prod", "label": "production", "state": "failed"}}},
		{"label": "production", "handles": [], "fields": {"service": "api",
			"a": {"version": "2.30.0", "image_digest": "sha256:aa11"},
			"b": {"version": "2.31.0", "image_digest": "sha256:bb22"}}},
		{"label": "production", "handles": ["cfg:4812:api:api.env:DB_POOL_MAX"], "fields": {
			"service": "api", "file": "api.env", "key": "DB_POOL_MAX", "a": "", "b": "changed"}}
	], "notes": []}`)
}

func TestDiffRunsDeniedOnOne(t *testing.T) {
	api := diffRunsAPI(t)
	api.errs = map[string]error{"/api/v1/runs/4812": &APIError{Status: 403, Code: "forbidden", Message: "needs view_runs"}}
	res, status := diffRun(t, api, `{"a": 4801, "b": 4812}`)
	if status != StatusDenied {
		t.Fatalf("status = %s, want denied", status)
	}
	if len(res.Rows) != 0 {
		t.Errorf("a refused comparison returned %d rows", len(res.Rows))
	}
	if len(res.Notes) != 1 || !strings.Contains(res.Notes[0], "run 4812") {
		t.Errorf("notes = %v, want one note naming run 4812", res.Notes)
	}
}

func TestDiffAcrossLabelsNotes(t *testing.T) {
	api := diffRunsAPI(t)
	api.bodies["/api/v1/runs/4812"] = []byte(strings.Replace(string(diffFixture(t, "diff_run_b.json")), `"production"`, `"staging"`, 1))
	res, status := diffRun(t, api, `{"a": 4801, "b": 4812}`)
	if status != StatusOK {
		t.Fatalf("status = %s, want ok", status)
	}
	if len(res.Rows) == 0 || res.Rows[0].Label != "staging" {
		t.Errorf("header row label = %v, want run b's label staging", res.Rows)
	}
	if len(res.Notes) != 1 || !strings.Contains(res.Notes[0], "production") || !strings.Contains(res.Notes[0], "staging") {
		t.Errorf("notes = %v, want one note naming both labels", res.Notes)
	}
}
