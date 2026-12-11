package tools

import (
	"context"
	"encoding/json"
	"io/fs"
	"net/url"
	"os"
	"reflect"
	"strings"
	"testing"
)

type inventoryCall struct{ Path, Query string }

// inventoryFake answers from a fixture file: answers by path, or errs for a path that fails.
type inventoryFake struct {
	answers map[string]json.RawMessage
	errs    map[string]error
	calls   []inventoryCall
}

func (f *inventoryFake) Get(_ context.Context, path string, query url.Values, into any) error {
	f.calls = append(f.calls, inventoryCall{Path: path, Query: query.Encode()})
	if err := f.errs[path]; err != nil {
		return err
	}
	answer, ok := f.answers[path]
	if !ok {
		return &APIError{Status: 404, Code: "not_found", Message: "no answer for " + path}
	}
	return json.Unmarshal(answer, into)
}

func loadInventoryAnswers(t *testing.T, file string) map[string]json.RawMessage {
	t.Helper()
	raw, err := fs.ReadFile(os.DirFS("testdata"), file)
	if err != nil {
		t.Fatal(err)
	}
	answers := map[string]json.RawMessage{}
	if err := json.Unmarshal(raw, &answers); err != nil {
		t.Fatal(err)
	}
	return answers
}

func inventoryToolNamed(t *testing.T, api APIClient, name string) Tool {
	t.Helper()
	for _, tool := range inventoryTools(Deps{API: api}) {
		if tool.Def().Name == name {
			return tool
		}
	}
	t.Fatalf("no tool named %s: the constructor built none", name)
	return nil
}

func runInventoryTool(t *testing.T, api APIClient, name, args string) (Result, Status) {
	t.Helper()
	result, status, err := inventoryToolNamed(t, api, name).Run(context.Background(), json.RawMessage(args))
	if err != nil {
		t.Fatalf("Run returned a Go error: %v", err)
	}
	return result, status
}

type inventoryGoldenRow struct {
	Label   string         `json:"label"`
	Handles []string       `json:"handles"`
	Fields  map[string]any `json:"fields"`
}

type inventoryGolden struct {
	Status string               `json:"status"`
	Rows   []inventoryGoldenRow `json:"rows"`
	Notes  []string             `json:"notes"`
}

// inventoryGoldenOf normalises a result the way the golden files are written, through a JSON round trip.
func inventoryGoldenOf(t *testing.T, result Result, status Status) inventoryGolden {
	t.Helper()
	out := inventoryGolden{Status: string(status), Rows: []inventoryGoldenRow{}, Notes: []string{}}
	out.Notes = append(out.Notes, result.Notes...)
	for _, row := range result.Rows {
		handles := row.Handles
		if handles == nil {
			handles = []string{}
		}
		fields := row.Fields
		if fields == nil {
			fields = map[string]any{}
		}
		out.Rows = append(out.Rows, inventoryGoldenRow{Label: row.Label, Handles: handles, Fields: fields})
	}
	raw, err := json.Marshal(out)
	if err != nil {
		t.Fatal(err)
	}
	var normalized inventoryGolden
	if err := json.Unmarshal(raw, &normalized); err != nil {
		t.Fatal(err)
	}
	return normalized
}

func assertInventoryGolden(t *testing.T, result Result, status Status, file string) {
	t.Helper()
	raw, err := fs.ReadFile(os.DirFS("testdata"), file)
	if err != nil {
		t.Fatal(err)
	}
	var want inventoryGolden
	if err := json.Unmarshal(raw, &want); err != nil {
		t.Fatal(err)
	}
	got := inventoryGoldenOf(t, result, status)
	if !reflect.DeepEqual(got, want) {
		gotRaw, _ := json.MarshalIndent(got, "", "  ")
		t.Errorf("result differs from %s:\n%s", file, gotRaw)
	}
}

func assertNotes(t *testing.T, got []string, want ...string) {
	t.Helper()
	if (len(got) > 0 || len(want) > 0) && !reflect.DeepEqual(got, want) {
		t.Errorf("notes = %q, want %q", got, want)
	}
}

func assertCalls(t *testing.T, got []inventoryCall, want ...inventoryCall) {
	t.Helper()
	if (len(got) > 0 || len(want) > 0) && !reflect.DeepEqual(got, want) {
		t.Errorf("calls = %+v, want %+v", got, want)
	}
}

func rewriteAnswer(t *testing.T, answers map[string]json.RawMessage, path string, edit func(map[string]any)) {
	t.Helper()
	var body map[string]any
	if err := json.Unmarshal(answers[path], &body); err != nil {
		t.Fatal(err)
	}
	edit(body)
	raw, err := json.Marshal(body)
	if err != nil {
		t.Fatal(err)
	}
	answers[path] = raw
}

// ---- get_inventory ----

func TestGetInventoryRequest(t *testing.T) {
	api := &inventoryFake{answers: loadInventoryAnswers(t, "get_inventory.json")}
	runInventoryTool(t, api, "get_inventory", `{}`)
	assertCalls(t, api.calls, inventoryCall{Path: "/api/v1/inventory", Query: ""})
}

func TestGetInventoryShape(t *testing.T) {
	api := &inventoryFake{answers: loadInventoryAnswers(t, "get_inventory.json")}
	result, status := runInventoryTool(t, api, "get_inventory", `{}`)
	if status != StatusOK {
		t.Fatalf("status = %s, want ok", status)
	}
	assertInventoryGolden(t, result, status, "get_inventory.golden.json")
}

func TestGetInventoryReducedNote(t *testing.T) {
	api := &inventoryFake{answers: loadInventoryAnswers(t, "get_inventory_reduced.json")}
	result, status := runInventoryTool(t, api, "get_inventory", `{}`)
	if status != StatusOK {
		t.Fatalf("status = %s, want ok", status)
	}
	assertNotes(t, result.Notes, "reduced inventory: needs view_inventory")
}

func TestGetInventoryDenied(t *testing.T) {
	api := &inventoryFake{errs: map[string]error{
		"/api/v1/inventory": &APIError{Status: 403, Code: "forbidden", Message: "no access"},
	}}
	result, status := runInventoryTool(t, api, "get_inventory", `{}`)
	if status != StatusDenied {
		t.Fatalf("status = %s, want denied", status)
	}
	assertNotes(t, result.Notes, "403 from the API: no access")
}

func TestGetInventoryPolicy(t *testing.T) {
	api := &inventoryFake{errs: map[string]error{
		"/api/v1/inventory": &APIError{Status: 403, Code: "data_policy", Message: "environment prod is hidden by the data policy"},
	}}
	result, status := runInventoryTool(t, api, "get_inventory", `{}`)
	if status != StatusPolicy {
		t.Fatalf("status = %s, want policy", status)
	}
	assertNotes(t, result.Notes, "environment prod is hidden by the data policy")
}

func TestGetInventoryTruncates(t *testing.T) {
	answers := loadInventoryAnswers(t, "get_inventory.json")
	rewriteAnswer(t, answers, "/api/v1/inventory", func(body map[string]any) {
		services := []any{}
		for i := 0; i < 51; i++ {
			services = append(services, map[string]any{"name": "svc" + strings.Repeat("x", i%3), "environments": []any{}, "file": "f.yaml", "blocks": map[string]any{}})
		}
		body["services"] = services
		problems := []any{}
		for i := 0; i < 6; i++ {
			problems = append(problems, map[string]any{"file": "a.yaml", "line": i + 1, "message": "problem"})
		}
		body["rejected"] = map[string]any{"commit": "b71e4d0", "problems": problems}
	})
	api := &inventoryFake{answers: answers}
	result, _ := runInventoryTool(t, api, "get_inventory", `{}`)
	if got := len(result.Rows); got != 1+2+50 {
		t.Errorf("rows = %d, want 53 (sync, two environments, 50 services)", got)
	}
	assertNotes(t, result.Notes, "showing 5 of 6", "showing 50 of 51")
}

func TestGetInventoryBadArguments(t *testing.T) {
	api := &inventoryFake{answers: loadInventoryAnswers(t, "get_inventory.json")}
	_, status := runInventoryTool(t, api, "get_inventory", `{"verbose":true}`)
	if status != StatusError {
		t.Fatalf("status = %s, want error", status)
	}
	assertCalls(t, api.calls)
}

// ---- get_service ----

const billingInventoryPath = "/api/v1/inventory/services/billing"
const billingPagePath = "/api/v1/services/billing"

func TestGetServiceRequest(t *testing.T) {
	api := &inventoryFake{answers: loadInventoryAnswers(t, "get_service.json")}
	runInventoryTool(t, api, "get_service", `{"name":"billing"}`)
	assertCalls(t, api.calls,
		inventoryCall{Path: billingInventoryPath, Query: ""},
		inventoryCall{Path: billingPagePath, Query: ""})
}

func TestGetServiceShape(t *testing.T) {
	api := &inventoryFake{answers: loadInventoryAnswers(t, "get_service.json")}
	result, status := runInventoryTool(t, api, "get_service", `{"name":"billing"}`)
	if status != StatusOK {
		t.Fatalf("status = %s, want ok", status)
	}
	assertInventoryGolden(t, result, status, "get_service.golden.json")
}

func TestGetServiceWithoutViewInventory(t *testing.T) {
	api := &inventoryFake{
		answers: loadInventoryAnswers(t, "get_service.json"),
		errs: map[string]error{
			billingInventoryPath: &APIError{Status: 403, Code: "forbidden", Message: "needs view_inventory"},
		},
	}
	result, status := runInventoryTool(t, api, "get_service", `{"name":"billing"}`)
	if status != StatusOK {
		t.Fatalf("status = %s, want ok", status)
	}
	assertNotes(t, result.Notes, "inventory block not available: needs view_inventory")
	if len(result.Rows) != 2 || result.Rows[0].Label != "dev" || result.Rows[1].Label != "prod" {
		t.Errorf("rows = %+v, want the two environment rows only", result.Rows)
	}
	assertCalls(t, api.calls,
		inventoryCall{Path: billingInventoryPath, Query: ""},
		inventoryCall{Path: billingPagePath, Query: ""})
}

func TestGetServiceDenied(t *testing.T) {
	api := &inventoryFake{
		answers: loadInventoryAnswers(t, "get_service.json"),
		errs: map[string]error{
			billingPagePath: &APIError{Status: 403, Code: "forbidden", Message: "no access"},
		},
	}
	result, status := runInventoryTool(t, api, "get_service", `{"name":"billing"}`)
	if status != StatusDenied {
		t.Fatalf("status = %s, want denied", status)
	}
	assertNotes(t, result.Notes, "403 from the API: no access")
}

func TestGetServicePolicy(t *testing.T) {
	api := &inventoryFake{
		answers: loadInventoryAnswers(t, "get_service.json"),
		errs: map[string]error{
			billingPagePath: &APIError{Status: 403, Code: "data_policy", Message: "prod-eu is hidden by the data policy"},
		},
	}
	result, status := runInventoryTool(t, api, "get_service", `{"name":"billing"}`)
	if status != StatusPolicy {
		t.Fatalf("status = %s, want policy", status)
	}
	assertNotes(t, result.Notes, "prod-eu is hidden by the data policy")
}

func TestGetServiceTruncates(t *testing.T) {
	answers := loadInventoryAnswers(t, "get_service.json")
	rewriteAnswer(t, answers, billingInventoryPath, func(body map[string]any) {
		body["source"] = strings.Repeat("a", 6500)
	})
	api := &inventoryFake{answers: answers}
	result, status := runInventoryTool(t, api, "get_service", `{"name":"billing"}`)
	if status != StatusOK {
		t.Fatalf("status = %s, want ok", status)
	}
	source, _ := result.Rows[0].Fields["source"].(string)
	if !strings.HasPrefix(source, strings.Repeat("a", 6000)) || !strings.Contains(source, "(clipped, 500 more characters)") {
		t.Errorf("source was not clipped to 6000 characters with a note of the 500 cut")
	}
}

func TestGetServiceBadArguments(t *testing.T) {
	for _, args := range []string{`{}`, `{"name":"billing","extra":1}`} {
		api := &inventoryFake{answers: loadInventoryAnswers(t, "get_service.json")}
		_, status := runInventoryTool(t, api, "get_service", args)
		if status != StatusError {
			t.Errorf("args %s: status = %s, want error", args, status)
		}
		assertCalls(t, api.calls)
	}
}

// ---- get_audit ----

func TestGetAuditRequest(t *testing.T) {
	api := &inventoryFake{answers: loadInventoryAnswers(t, "get_audit.json")}
	runInventoryTool(t, api, "get_audit", `{"actor":"pavel","action":"secret.update","target_type":"secret","target_id":"41","since":"7d","before":9130,"limit":20}`)
	wantQuery := url.Values{
		"actor": {"pavel"}, "action": {"secret.update"}, "target_type": {"secret"},
		"target_id": {"41"}, "since": {"7d"}, "before": {"9130"}, "limit": {"20"},
	}.Encode()
	assertCalls(t, api.calls, inventoryCall{Path: "/api/v1/admin/audit", Query: wantQuery})
}

func TestGetAuditRequestWithNoArguments(t *testing.T) {
	api := &inventoryFake{answers: loadInventoryAnswers(t, "get_audit.json")}
	runInventoryTool(t, api, "get_audit", `{}`)
	assertCalls(t, api.calls, inventoryCall{Path: "/api/v1/admin/audit", Query: ""})
}

func TestGetAuditShape(t *testing.T) {
	api := &inventoryFake{answers: loadInventoryAnswers(t, "get_audit.json")}
	result, status := runInventoryTool(t, api, "get_audit", `{}`)
	if status != StatusOK {
		t.Fatalf("status = %s, want ok", status)
	}
	assertInventoryGolden(t, result, status, "get_audit.golden.json")
}

func TestGetAuditDenied(t *testing.T) {
	api := &inventoryFake{errs: map[string]error{
		"/api/v1/admin/audit": &APIError{Status: 403, Code: "forbidden", Message: "needs view_audit"},
	}}
	result, status := runInventoryTool(t, api, "get_audit", `{}`)
	if status != StatusDenied {
		t.Fatalf("status = %s, want denied", status)
	}
	assertNotes(t, result.Notes, "403 from the API: needs view_audit")
}

func TestGetAuditPolicy(t *testing.T) {
	api := &inventoryFake{errs: map[string]error{
		"/api/v1/admin/audit": &APIError{Status: 403, Code: "data_policy", Message: "audit entries of prod are hidden"},
	}}
	result, status := runInventoryTool(t, api, "get_audit", `{}`)
	if status != StatusPolicy {
		t.Fatalf("status = %s, want policy", status)
	}
	assertNotes(t, result.Notes, "audit entries of prod are hidden")
}

func TestGetAuditTruncates(t *testing.T) {
	answers := loadInventoryAnswers(t, "get_audit.json")
	rewriteAnswer(t, answers, "/api/v1/admin/audit", func(body map[string]any) {
		entries := body["entries"].([]any)
		entries[0].(map[string]any)["detail"] = map[string]any{"text": strings.Repeat("a", 500)}
	})
	api := &inventoryFake{answers: answers}
	result, _ := runInventoryTool(t, api, "get_audit", `{}`)
	detail, _ := result.Rows[0].Fields["detail"].(string)
	if !strings.HasPrefix(detail, `{"text":"`) || !strings.Contains(detail, "(clipped,") {
		t.Errorf("detail = %q, want it clipped with a note", detail)
	}
}

func TestGetAuditBadArguments(t *testing.T) {
	for _, args := range []string{`{"limit":51}`, `{"limit":0}`, `{"verbose":1}`} {
		api := &inventoryFake{answers: loadInventoryAnswers(t, "get_audit.json")}
		_, status := runInventoryTool(t, api, "get_audit", args)
		if status != StatusError {
			t.Errorf("args %s: status = %s, want error", args, status)
		}
		assertCalls(t, api.calls)
	}
}

// ---- shared ----

func TestInventoryDefsAreValidSchemas(t *testing.T) {
	tools := inventoryTools(Deps{})
	if len(tools) != 3 {
		t.Fatalf("inventoryTools built %d tools, want 3", len(tools))
	}
	for _, tool := range tools {
		def := tool.Def()
		var schema map[string]any
		if err := json.Unmarshal(def.Schema, &schema); err != nil {
			t.Errorf("%s: schema is not valid JSON: %v", def.Name, err)
			continue
		}
		if schema["additionalProperties"] != false {
			t.Errorf("%s: additionalProperties must be false", def.Name)
		}
		if _, ok := schema["required"]; !ok {
			t.Errorf("%s: schema has no required list", def.Name)
		}
	}
}
