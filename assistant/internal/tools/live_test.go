package tools

import (
	"context"
	"encoding/json"
	"strings"
	"testing"

	"github.com/rcss-labs/yumdrake/assistant/internal/redact"
	"github.com/rcss-labs/yumdrake/assistant/internal/wire"
)

func liveRun(t *testing.T, name string, api *fakeRunsAPI, args string) (Result, Status) {
	t.Helper()
	for _, tool := range liveTools(Deps{API: api, Labels: fakeRunsLabels{}}) {
		if tool.Def().Name == name {
			res, status, err := tool.Run(context.Background(), json.RawMessage(args))
			if err != nil {
				t.Fatalf("%s returned a Go error: %v", name, err)
			}
			return res, status
		}
	}
	t.Fatalf("tool %s is not built", name)
	return Result{}, ""
}

const liveHealthBody = `{"service":"billing","environment":"prod-eu","label":"production","read_at":"2026-12-21T08:00:00Z",
 "ecs":{"error":"","status":"ACTIVE","desired":2,"running":1,"pending":0,"rolled_back":true,
  "circuit_breaker":{"enabled":true,"rollback":true},
  "deployments":[{"id":"ecs-svc/1","status":"PRIMARY","rollout_state":"FAILED","rollout_state_reason":"tasks failed to start","task_definition":"billing:41","desired":2,"running":0,"pending":0,"failed":6,"created_at":"2026-12-21T07:50:00Z"}],
  "events":[{"at":"2026-12-21T07:55:00Z","message":"service billing was unable to place a task"}]},
 "lambda":[]}`

func TestGetServiceHealthRequestAndShape(t *testing.T) {
	api := &fakeRunsAPI{body: liveHealthBody}
	res, status := liveRun(t, "get_service_health", api, `{"service":"billing","environment":"prod-eu"}`)
	if status != StatusOK {
		t.Fatalf("status = %s", status)
	}
	if len(api.calls) != 1 || api.calls[0].path != "/api/v1/services/billing/live/health" || api.calls[0].query != "environment=prod-eu" {
		t.Fatalf("calls = %+v", api.calls)
	}
	if len(res.Rows) != 1 || res.Rows[0].Label != "production" {
		t.Fatalf("rows = %+v, want one row labelled production", res.Rows)
	}
	for _, key := range []string{"service", "environment", "read_at", "ecs", "lambda"} {
		if _, ok := res.Rows[0].Fields[key]; !ok {
			t.Errorf("fields lack %q: %v", key, res.Rows[0].Fields)
		}
	}
}

func TestGetServiceHealthEscapesTheServiceName(t *testing.T) {
	api := &fakeRunsAPI{body: liveHealthBody}
	liveRun(t, "get_service_health", api, `{"service":"a/b c","environment":"e"}`)
	if api.calls[0].path != "/api/v1/services/a%2Fb%20c/live/health" {
		t.Errorf("path = %q", api.calls[0].path)
	}
}

func TestLiveToolsSayWhichActionAWSRefused(t *testing.T) {
	cases := []struct{ tool, body, action string }{
		{"get_service_health", `{"label":"production","ecs":{"error":"AccessDeniedException"},"lambda":[]}`, "ecs:DescribeServices"},
		{"get_service_health", `{"label":"production","ecs":null,"lambda":[{"function":"f","error":"AccessDeniedException"}]}`, "lambda:GetFunctionConfiguration"},
		{"get_service_health", `{"label":"production","ecs":null,"lambda":[{"function":"f","state":"Active","metrics_error":"AccessDeniedException"}]}`, "cloudwatch:GetMetricData"},
		{"get_stopped_tasks", `{"label":"production","error":"AccessDeniedException","tasks":[]}`, "ecs:ListTasks"},
		{"tail_service_logs", `{"label":"production","error":"AccessDeniedException","groups":[],"lines":[]}`, "logs:FilterLogEvents"},
	}
	for _, c := range cases {
		res, status := liveRun(t, c.tool, &fakeRunsAPI{body: c.body}, `{"service":"billing","environment":"prod-eu"}`)
		if status != StatusOK {
			t.Fatalf("%s: status = %s", c.tool, status)
		}
		notes := strings.Join(res.Notes, "\n")
		if !strings.Contains(notes, "AWS refused") || !strings.Contains(notes, c.action) {
			t.Errorf("%s: notes %q lack the refusal and %s", c.tool, notes, c.action)
		}
	}
}

func TestLiveToolsReportOtherAWSErrorsByCode(t *testing.T) {
	res, _ := liveRun(t, "get_stopped_tasks", &fakeRunsAPI{body: `{"label":"production","error":"ClusterNotFoundException","tasks":[]}`}, `{"service":"billing","environment":"prod-eu"}`)
	notes := strings.Join(res.Notes, "\n")
	if !strings.Contains(notes, "ClusterNotFoundException") || strings.Contains(notes, "AWS refused") {
		t.Errorf("notes = %q", notes)
	}
}

func TestGetStoppedTasksRequestAndShape(t *testing.T) {
	body := `{"label":"production","service":"billing","environment":"prod-eu","error":"","read_at":"2026-12-21T08:00:00Z",
	 "tasks":[{"id":"abc","task_definition":"billing:41","stop_code":"EssentialContainerExited","stopped_reason":"Essential container in task exited",
	 "created_at":"2026-12-21T07:50:00Z","started_at":null,"stopped_at":"2026-12-21T07:51:00Z","containers":[{"name":"app","exit_code":137,"reason":"OutOfMemoryError"}]}]}`
	api := &fakeRunsAPI{body: body}
	res, status := liveRun(t, "get_stopped_tasks", api, `{"service":"billing","environment":"prod-eu"}`)
	if status != StatusOK {
		t.Fatalf("status = %s", status)
	}
	if api.calls[0].path != "/api/v1/services/billing/live/stopped-tasks" || api.calls[0].query != "environment=prod-eu" {
		t.Errorf("calls = %+v", api.calls)
	}
	if len(res.Rows) != 1 || res.Rows[0].Label != "production" {
		t.Fatalf("rows = %+v", res.Rows)
	}
}

func TestTailServiceLogsRequest(t *testing.T) {
	api := &fakeRunsAPI{body: `{"label":"production","groups":["/ecs/billing"],"lines":[]}`}
	liveRun(t, "tail_service_logs", api, `{"service":"billing","environment":"prod-eu","minutes":30,"errors_only":true,"q":"timeout","limit":20}`)
	if api.calls[0].path != "/api/v1/services/billing/live/logs" {
		t.Errorf("path = %q", api.calls[0].path)
	}
	for _, want := range []string{"environment=prod-eu", "minutes=30", "errors_only=true", "q=timeout", "limit=20"} {
		if !strings.Contains(api.calls[0].query, want) {
			t.Errorf("query %q lacks %s", api.calls[0].query, want)
		}
	}
	api = &fakeRunsAPI{body: `{"label":"production","groups":[],"lines":[]}`}
	liveRun(t, "tail_service_logs", api, `{"service":"billing","environment":"prod-eu"}`)
	if api.calls[0].query != "environment=prod-eu" {
		t.Errorf("defaults must not be sent: %q", api.calls[0].query)
	}
}

func TestTailServiceLogsShapeAndNotes(t *testing.T) {
	body := `{"label":"production","groups":["/ecs/billing"],"truncated":true,"window_not_reached":true,
	 "lines":[{"at":"2026-12-21T07:55:00Z","group":"/ecs/billing","stream":"app/abc","message":"panic: connection refused"}]}`
	res, status := liveRun(t, "tail_service_logs", &fakeRunsAPI{body: body}, `{"service":"billing","environment":"prod-eu"}`)
	if status != StatusOK {
		t.Fatalf("status = %s", status)
	}
	if len(res.Rows) != 1 || res.Rows[0].Label != "production" || res.Rows[0].Fields["text"] != "panic: connection refused" {
		t.Fatalf("rows = %+v", res.Rows)
	}
	notes := strings.Join(res.Notes, "\n")
	if !strings.Contains(notes, "truncated") || !strings.Contains(notes, "start of the window") {
		t.Errorf("notes = %q, want the truncation and window_not_reached", notes)
	}
}

func TestTailServiceLogsAreRedactedBeforeTheModel(t *testing.T) {
	body := `{"label":"production","groups":["/ecs/billing"],"lines":[
	 {"at":"2026-12-21T07:55:00Z","message":"connect to ` + guardHost + ` failed with key ` + guardKey + `"}]}`
	res, _ := liveRun(t, "tail_service_logs", &fakeRunsAPI{body: body}, `{"service":"billing","environment":"prod-eu"}`)
	g := Guard{Provider: "bedrock", Redactor: redact.New(nil),
		Policy: wire.Policy{Labels: map[string]wire.LabelPolicy{"production": {Send: "any", Redact: true}}}}
	seen := g.Apply(res)
	text, _ := seen.Rows[0].Fields["text"].(string)
	if strings.Contains(text, guardHost) || strings.Contains(text, guardKey) {
		t.Errorf("the log line reached the model unredacted: %q", text)
	}
	// A label that forbids the provider drops the rows.
	g.Provider = "openai"
	g.Policy.Labels["production"] = wire.LabelPolicy{Send: "bedrock_only", Redact: true}
	if got := g.Apply(res); len(got.Rows) != 0 || len(got.Hidden) != 1 {
		t.Errorf("rows = %d hidden = %+v, want the row hidden by the policy", len(got.Rows), got.Hidden)
	}
}

func TestLiveToolsBadArguments(t *testing.T) {
	cases := map[string]string{
		"get_service_health": `{"service":"billing"}`,
		"get_stopped_tasks":  `{"environment":"prod-eu"}`,
		"tail_service_logs":  `{"service":"billing","environment":"prod-eu","minutes":61}`,
	}
	for name, args := range cases {
		api := &fakeRunsAPI{body: `{}`}
		res, status := liveRun(t, name, api, args)
		if status != StatusError || len(res.Notes) == 0 || len(api.calls) != 0 {
			t.Errorf("%s %s: status %s notes %v calls %d, want a bad-arguments error and no call", name, args, status, res.Notes, len(api.calls))
		}
	}
	for _, args := range []string{
		`{"service":"b","environment":"e","minutes":0}`, `{"service":"b","environment":"e","limit":101}`,
		`{"service":"b","environment":"e","limit":0}`, `{"service":"b","environment":"e","q":"` + strings.Repeat("x", 201) + `"}`,
		`{"service":"b","environment":"e","extra":1}`,
	} {
		api := &fakeRunsAPI{body: `{}`}
		if _, status := liveRun(t, "tail_service_logs", api, args); status != StatusError || len(api.calls) != 0 {
			t.Errorf("%.60s: status %s calls %d, want a bad-arguments error and no call", args, status, len(api.calls))
		}
	}
}

func TestLiveToolsMapAPIRefusals(t *testing.T) {
	for _, tool := range []string{"get_service_health", "get_stopped_tasks", "tail_service_logs"} {
		_, status := liveRun(t, tool, &fakeRunsAPI{err: &APIError{Status: 403, Code: "data_policy", Message: "hidden by the data policy"}}, `{"service":"b","environment":"e"}`)
		if status != StatusPolicy {
			t.Errorf("%s: status = %s, want policy", tool, status)
		}
		_, status = liveRun(t, tool, &fakeRunsAPI{err: &APIError{Status: 403, Message: "forbidden"}}, `{"service":"b","environment":"e"}`)
		if status != StatusDenied {
			t.Errorf("%s: status = %s, want denied", tool, status)
		}
	}
}

func TestLiveToolsAreInTheCatalogueWithoutStrict(t *testing.T) {
	names := map[string]bool{}
	for _, name := range Names {
		names[name] = true
	}
	for _, tool := range liveTools(Deps{}) {
		def := tool.Def()
		if !names[def.Name] {
			t.Errorf("%s is not in Names", def.Name)
		}
		if strings.Contains(string(def.Schema), "strict") {
			t.Errorf("%s schema is marked strict", def.Name)
		}
	}
	built := map[string]bool{}
	for _, tool := range All(Deps{}) {
		built[tool.Def().Name] = true
	}
	for _, name := range []string{"get_service_health", "get_stopped_tasks", "tail_service_logs"} {
		if !built[name] || !names[name] {
			t.Errorf("%s: built %v, in Names %v", name, built[name], names[name])
		}
	}
}
