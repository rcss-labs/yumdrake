package tools

import (
	"context"
	"encoding/json"
	"fmt"
	"io/fs"
	"net/url"
	"os"
	"reflect"
	"sort"
	"strings"
	"testing"
)

// runsTestdata reads the fixtures and goldens from a fixed directory.
var runsTestdata = os.DirFS("testdata")

type runsCall struct {
	path  string
	query string
}

// fakeRunsAPI records every read and answers from a testdata file, from body when set, or with err.
type fakeRunsAPI struct {
	calls   []runsCall
	fixture string
	body    string
	err     error
}

func (f *fakeRunsAPI) Get(_ context.Context, path string, query url.Values, into any) error {
	f.calls = append(f.calls, runsCall{path: path, query: query.Encode()})
	if f.err != nil {
		return f.err
	}
	raw := []byte(f.body)
	if f.body == "" {
		data, err := fs.ReadFile(runsTestdata, f.fixture)
		if err != nil {
			return err
		}
		raw = data
	}
	return json.Unmarshal(raw, into)
}

// fakeRunsLabels answers the label "production" for every run and for the prod environment.
type fakeRunsLabels struct{}

func (fakeRunsLabels) LabelOf(context.Context, string) (string, error) { return "production", nil }

func (fakeRunsLabels) LabelOfRun(context.Context, int64) (string, error) { return "production", nil }

func runsToolUnderTest(t *testing.T, name string, api APIClient) Tool {
	t.Helper()
	for _, tool := range runTools(Deps{API: api, Labels: fakeRunsLabels{}}) {
		if tool.Def().Name == name {
			return tool
		}
	}
	t.Fatalf("tool %s is not built", name)
	return nil
}

func runsRunTool(t *testing.T, name string, api *fakeRunsAPI, args string) (Result, Status) {
	t.Helper()
	res, status, err := runsToolUnderTest(t, name, api).Run(context.Background(), json.RawMessage(args))
	if err != nil {
		t.Fatalf("%s returned a Go error: %v", name, err)
	}
	return res, status
}

// runsOutputRow and runsOutput mirror the JSON that the golden files hold.
type runsOutputRow struct {
	Label   string         `json:"label"`
	Handles []string       `json:"handles"`
	Fields  map[string]any `json:"fields"`
}

type runsOutput struct {
	Rows   []runsOutputRow `json:"rows"`
	Hidden []Hidden        `json:"hidden"`
	Notes  []string        `json:"notes"`
}

func runsAsOutput(res Result) runsOutput {
	out := runsOutput{Rows: []runsOutputRow{}, Hidden: []Hidden{}, Notes: []string{}}
	for _, row := range res.Rows {
		handles := row.Handles
		if handles == nil {
			handles = []string{}
		}
		out.Rows = append(out.Rows, runsOutputRow{Label: row.Label, Handles: handles, Fields: row.Fields})
	}
	if res.Hidden != nil {
		out.Hidden = res.Hidden
	}
	if res.Notes != nil {
		out.Notes = res.Notes
	}
	return out
}

func runsAssertGolden(t *testing.T, res Result, golden string) {
	t.Helper()
	data, err := fs.ReadFile(runsTestdata, golden)
	if err != nil {
		t.Fatal(err)
	}
	var want any
	if err := json.Unmarshal(data, &want); err != nil {
		t.Fatalf("golden %s does not parse: %v", golden, err)
	}
	encoded, err := json.Marshal(runsAsOutput(res))
	if err != nil {
		t.Fatal(err)
	}
	var got any
	if err := json.Unmarshal(encoded, &got); err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(got, want) {
		gotPretty, _ := json.MarshalIndent(got, "", "  ")
		t.Errorf("result differs from %s:\n%s", golden, gotPretty)
	}
}

func runsAssertRefusal(t *testing.T, name, args string, apiErr *APIError, wantStatus Status, wantNote string) {
	t.Helper()
	api := &fakeRunsAPI{err: apiErr}
	res, status := runsRunTool(t, name, api, args)
	if status != wantStatus {
		t.Fatalf("status = %s, want %s", status, wantStatus)
	}
	if len(res.Rows) != 0 {
		t.Errorf("a refused call returned %d rows", len(res.Rows))
	}
	if !reflect.DeepEqual(res.Notes, []string{wantNote}) {
		t.Errorf("notes = %q, want %q", res.Notes, wantNote)
	}
}

func TestListRunsRequest(t *testing.T) {
	api := &fakeRunsAPI{fixture: "list_runs.json"}
	runsRunTool(t, "list_runs", api, `{"job":"billing-api","environment":"prod","label":"production","service":"billing","since":"2026-12-01","state":["failed","cancelled"],"q":"timeout","before":4900,"limit":20}`)
	runsRunTool(t, "list_runs", api, `{}`)
	want := []runsCall{
		{path: "/api/v1/runs", query: "before=4900&environment=prod&job=billing-api&label=production&limit=20&q=timeout&service=billing&since=2026-12-01&state=failed&state=cancelled&state=partially_succeeded"},
		{path: "/api/v1/runs", query: ""},
	}
	if !reflect.DeepEqual(api.calls, want) {
		t.Errorf("calls = %+v, want %+v", api.calls, want)
	}
}

func TestListRunsCountsPartiallySucceededAsFailed(t *testing.T) {
	api := &fakeRunsAPI{fixture: "list_runs.json"}
	res, _ := runsRunTool(t, "list_runs", api, `{"state":["failed"]}`)
	if want := []runsCall{{path: "/api/v1/runs", query: "state=failed&state=partially_succeeded"}}; !reflect.DeepEqual(api.calls, want) {
		t.Errorf("calls = %+v, want %+v", api.calls, want)
	}
	found := false
	for _, note := range res.Notes {
		found = found || strings.Contains(note, "partially_succeeded runs are failed runs")
	}
	if !found {
		t.Errorf("notes = %q, want one saying partially_succeeded runs are failed runs", res.Notes)
	}

	api = &fakeRunsAPI{fixture: "list_runs.json"}
	res, _ = runsRunTool(t, "list_runs", api, `{"state":["failed","partially_succeeded"]}`)
	if want := []runsCall{{path: "/api/v1/runs", query: "state=failed&state=partially_succeeded"}}; !reflect.DeepEqual(api.calls, want) {
		t.Errorf("both given: calls = %+v, want %+v", api.calls, want)
	}

	api = &fakeRunsAPI{fixture: "list_runs.json"}
	res, _ = runsRunTool(t, "list_runs", api, `{"state":["succeeded"]}`)
	if want := []runsCall{{path: "/api/v1/runs", query: "state=succeeded"}}; !reflect.DeepEqual(api.calls, want) {
		t.Errorf("succeeded: calls = %+v, want %+v", api.calls, want)
	}
	for _, note := range res.Notes {
		if strings.Contains(note, "partially_succeeded") {
			t.Errorf("unexpected note for succeeded: %q", note)
		}
	}
}

func TestListRunsStateSchemaListsEveryState(t *testing.T) {
	var schema struct {
		Properties struct {
			State struct {
				Description string `json:"description"`
				Items       struct {
					Enum []string `json:"enum"`
				} `json:"items"`
			} `json:"state"`
		} `json:"properties"`
	}
	if err := json.Unmarshal([]byte(runsListSchema), &schema); err != nil {
		t.Fatal(err)
	}
	want := []string{"resolving", "planned", "waiting_approval", "queued", "running", "cancelling", "needs_reconciliation", "succeeded", "partially_succeeded", "failed", "cancelled", "rejected", "expired", "invalidated"}
	if !reflect.DeepEqual(schema.Properties.State.Items.Enum, want) {
		t.Errorf("enum = %q, want %q", schema.Properties.State.Items.Enum, want)
	}
	if !strings.Contains(schema.Properties.State.Description, "partially_succeeded") {
		t.Errorf("description %q does not explain partially_succeeded", schema.Properties.State.Description)
	}
}

func TestGetRunRequest(t *testing.T) {
	api := &fakeRunsAPI{fixture: "get_run.json"}
	runsRunTool(t, "get_run", api, `{"run_id":4812}`)
	want := []runsCall{{path: "/api/v1/runs/4812", query: ""}}
	if !reflect.DeepEqual(api.calls, want) {
		t.Errorf("calls = %+v, want %+v", api.calls, want)
	}
}

func TestGetRunLogRequest(t *testing.T) {
	api := &fakeRunsAPI{fixture: "get_run_log.json"}
	runsRunTool(t, "get_run_log", api, `{"run_id":4812,"service":"billing","step":"deploy","level":"error","q":"DB_POOL","after":"cur-abc","limit":50}`)
	runsRunTool(t, "get_run_log", api, `{"run_id":4812}`)
	want := []runsCall{
		{path: "/api/v1/runs/4812/log", query: "after=cur-abc&level=error&limit=50&q=DB_POOL&service=billing&step=deploy"},
		{path: "/api/v1/runs/4812/log", query: ""},
	}
	if !reflect.DeepEqual(api.calls, want) {
		t.Errorf("calls = %+v, want %+v", api.calls, want)
	}
}

func TestGetPlanRequest(t *testing.T) {
	api := &fakeRunsAPI{fixture: "get_plan.json"}
	runsRunTool(t, "get_plan", api, `{"run_id":4812}`)
	want := []runsCall{{path: "/api/v1/runs/4812/plan", query: ""}}
	if !reflect.DeepEqual(api.calls, want) {
		t.Errorf("calls = %+v, want %+v", api.calls, want)
	}
}

func TestListRunsShape(t *testing.T) {
	res, status := runsRunTool(t, "list_runs", &fakeRunsAPI{fixture: "list_runs.json"}, `{}`)
	if status != StatusOK {
		t.Fatalf("status = %s", status)
	}
	runsAssertGolden(t, res, "list_runs.golden.json")
}

func TestGetRunShape(t *testing.T) {
	res, status := runsRunTool(t, "get_run", &fakeRunsAPI{fixture: "get_run.json"}, `{"run_id":4812}`)
	if status != StatusOK {
		t.Fatalf("status = %s", status)
	}
	runsAssertGolden(t, res, "get_run.golden.json")
}

func TestGetRunLogShape(t *testing.T) {
	res, status := runsRunTool(t, "get_run_log", &fakeRunsAPI{fixture: "get_run_log.json"}, `{"run_id":4812}`)
	if status != StatusOK {
		t.Fatalf("status = %s", status)
	}
	runsAssertGolden(t, res, "get_run_log.golden.json")
}

func TestGetPlanShape(t *testing.T) {
	res, status := runsRunTool(t, "get_plan", &fakeRunsAPI{fixture: "get_plan.json"}, `{"run_id":4812}`)
	if status != StatusOK {
		t.Fatalf("status = %s", status)
	}
	runsAssertGolden(t, res, "get_plan.golden.json")
}

func TestListRunsDenied(t *testing.T) {
	runsAssertRefusal(t, "list_runs", `{}`, &APIError{Status: 403, Code: "forbidden", Message: "needs view_runs"}, StatusDenied, "403 from the API: needs view_runs")
}

func TestGetRunDenied(t *testing.T) {
	runsAssertRefusal(t, "get_run", `{"run_id":4812}`, &APIError{Status: 403, Code: "forbidden", Message: "needs view_runs"}, StatusDenied, "403 from the API: needs view_runs")
}

func TestGetRunLogDenied(t *testing.T) {
	runsAssertRefusal(t, "get_run_log", `{"run_id":4812}`, &APIError{Status: 403, Code: "forbidden", Message: "needs view_logs"}, StatusDenied, "403 from the API: needs view_logs")
}

func TestGetPlanDenied(t *testing.T) {
	runsAssertRefusal(t, "get_plan", `{"run_id":4812}`, &APIError{Status: 403, Code: "forbidden", Message: "needs view_runs"}, StatusDenied, "403 from the API: needs view_runs")
}

func TestListRunsPolicy(t *testing.T) {
	runsAssertRefusal(t, "list_runs", `{}`, &APIError{Status: 403, Code: "data_policy", Message: "hidden by the data policy"}, StatusPolicy, "hidden by the data policy")
}

func TestGetRunPolicy(t *testing.T) {
	runsAssertRefusal(t, "get_run", `{"run_id":4812}`, &APIError{Status: 403, Code: "data_policy", Message: "hidden by the data policy"}, StatusPolicy, "hidden by the data policy")
}

func TestGetRunLogPolicy(t *testing.T) {
	runsAssertRefusal(t, "get_run_log", `{"run_id":4812}`, &APIError{Status: 403, Code: "data_policy", Message: "hidden by the data policy"}, StatusPolicy, "hidden by the data policy")
}

func TestGetPlanPolicy(t *testing.T) {
	runsAssertRefusal(t, "get_plan", `{"run_id":4812}`, &APIError{Status: 403, Code: "data_policy", Message: "hidden by the data policy"}, StatusPolicy, "hidden by the data policy")
}

func TestListRunsTruncates(t *testing.T) {
	var failures []string
	for i := 1; i <= 12; i++ {
		failures = append(failures, fmt.Sprintf(`{"leg_id":%d,"service":"billing","step":"deploy","detail":"boom"}`, i))
	}
	body := fmt.Sprintf(`{"runs":[{"id":4812,"environment":"prod","label":"production","state":"failed","summary":{"failures":[%s]}}]}`, strings.Join(failures, ","))
	res, status := runsRunTool(t, "list_runs", &fakeRunsAPI{body: body}, `{}`)
	if status != StatusOK {
		t.Fatalf("status = %s", status)
	}
	if got := len(res.Rows[0].Fields["failures"].([]map[string]any)); got != MaxFailures {
		t.Errorf("kept %d failures, want %d", got, MaxFailures)
	}
	if !reflect.DeepEqual(res.Notes, []string{"showing 10 of 12"}) {
		t.Errorf("notes = %q", res.Notes)
	}
}

func TestGetRunTruncates(t *testing.T) {
	var steps, failures []string
	for i := 1; i <= 45; i++ {
		steps = append(steps, fmt.Sprintf(`{"name":"step-%02d","use":"ecs.scale"}`, i))
	}
	for i := 1; i <= 12; i++ {
		failures = append(failures, fmt.Sprintf(`{"leg_id":%d,"service":"billing","step":"deploy","detail":"boom"}`, i))
	}
	body := fmt.Sprintf(`{"id":4812,"environment":"prod","label":"production","state":"failed","steps":[%s],"legs":[],"summary":{"failures":[%s]}}`,
		strings.Join(steps, ","), strings.Join(failures, ","))
	res, status := runsRunTool(t, "get_run", &fakeRunsAPI{body: body}, `{"run_id":4812}`)
	if status != StatusOK {
		t.Fatalf("status = %s", status)
	}
	if got := len(res.Rows[0].Fields["steps"].([]map[string]any)); got != MaxSteps {
		t.Errorf("kept %d steps, want %d", got, MaxSteps)
	}
	if got := len(res.Rows[0].Fields["failures"].([]map[string]any)); got != MaxFailures {
		t.Errorf("kept %d failures, want %d", got, MaxFailures)
	}
	notes := append([]string(nil), res.Notes...)
	sort.Strings(notes)
	if !reflect.DeepEqual(notes, []string{"showing 10 of 12", "showing 40 of 45"}) {
		t.Errorf("notes = %q", notes)
	}
}

func TestGetRunLogTruncates(t *testing.T) {
	var lines []string
	for i := 1; i <= 130; i++ {
		lines = append(lines, fmt.Sprintf(`{"leg_id":301,"seq":%d,"at":"2026-12-10T09:16:00Z","level":"info","text":"line %d"}`, i, i))
	}
	body := fmt.Sprintf(`{"lines":[%s],"next":"","gaps":[]}`, strings.Join(lines, ","))
	res, status := runsRunTool(t, "get_run_log", &fakeRunsAPI{body: body}, `{"run_id":4812}`)
	if status != StatusOK {
		t.Fatalf("status = %s", status)
	}
	if len(res.Rows) != MaxLogLines {
		t.Errorf("kept %d lines, want %d", len(res.Rows), MaxLogLines)
	}
	if !reflect.DeepEqual(res.Notes, []string{"showing 120 of 130"}) {
		t.Errorf("notes = %q", res.Notes)
	}
}

func TestListRunsBadArguments(t *testing.T) {
	cases := map[string]struct{ args, mentions string }{
		"unknown field":  {`{"job":"billing-api","extra":1}`, "extra"},
		"limit zero":     {`{"limit":0}`, "limit"},
		"limit too big":  {`{"limit":51}`, "limit"},
		"before zero":    {`{"before":0}`, "before"},
		"state not list": {`{"state":"failed"}`, "state"},
	}
	for name, tc := range cases {
		t.Run(name, func(t *testing.T) {
			runsAssertBadArguments(t, "list_runs", tc.args, tc.mentions)
		})
	}
}

func TestGetRunBadArguments(t *testing.T) {
	cases := map[string]struct{ args, mentions string }{
		"missing run id": {`{}`, "run_id"},
		"run id zero":    {`{"run_id":0}`, "run_id"},
		"unknown field":  {`{"run_id":4812,"extra":true}`, "extra"},
	}
	for name, tc := range cases {
		t.Run(name, func(t *testing.T) {
			runsAssertBadArguments(t, "get_run", tc.args, tc.mentions)
		})
	}
}

func TestGetRunLogBadArguments(t *testing.T) {
	cases := map[string]struct{ args, mentions string }{
		"missing run id": {`{"service":"billing"}`, "run_id"},
		"limit too big":  {`{"run_id":4812,"limit":121}`, "limit"},
		"unknown field":  {`{"run_id":4812,"extra":1}`, "extra"},
	}
	for name, tc := range cases {
		t.Run(name, func(t *testing.T) {
			runsAssertBadArguments(t, "get_run_log", tc.args, tc.mentions)
		})
	}
}

func TestGetPlanBadArguments(t *testing.T) {
	cases := map[string]struct{ args, mentions string }{
		"missing run id": {`{}`, "run_id"},
		"run id text":    {`{"run_id":"4812"}`, "run_id"},
	}
	for name, tc := range cases {
		t.Run(name, func(t *testing.T) {
			runsAssertBadArguments(t, "get_plan", tc.args, tc.mentions)
		})
	}
}

func runsAssertBadArguments(t *testing.T, name, args, mentions string) {
	t.Helper()
	api := &fakeRunsAPI{fixture: "get_run.json"}
	res, status := runsRunTool(t, name, api, args)
	if status != StatusError {
		t.Fatalf("status = %s, want %s", status, StatusError)
	}
	if len(api.calls) != 0 {
		t.Errorf("bad arguments reached the API: %+v", api.calls)
	}
	if len(res.Notes) != 1 || !strings.Contains(res.Notes[0], mentions) {
		t.Errorf("notes = %q, want one note naming %q", res.Notes, mentions)
	}
}

func TestRunDefsAreValidSchemas(t *testing.T) {
	tools := runTools(Deps{})
	if len(tools) != 4 {
		t.Fatalf("built %d tools, want 4", len(tools))
	}
	for _, tool := range tools {
		def := tool.Def()
		var schema map[string]any
		if err := json.Unmarshal(def.Schema, &schema); err != nil {
			t.Errorf("%s: schema is not JSON: %v", def.Name, err)
			continue
		}
		if schema["additionalProperties"] != false {
			t.Errorf("%s: additionalProperties must be false", def.Name)
		}
		if _, ok := schema["required"].([]any); !ok {
			t.Errorf("%s: required must be a list", def.Name)
		}
	}
}
