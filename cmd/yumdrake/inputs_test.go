package main

import (
	"encoding/json"
	"net/http"
	"strings"
	"testing"
)

func createBody(t *testing.T, f *flow) map[string]any {
	t.Helper()
	posts := f.requests("POST /api/v1/jobs/roll-backends/runs")
	if len(posts) != 1 {
		t.Fatalf("create requests = %d, want 1", len(posts))
	}
	var body map[string]any
	if err := json.Unmarshal([]byte(posts[0].Body), &body); err != nil {
		t.Fatal(err)
	}
	return body
}

func TestPlanSendsEachInputAsText(t *testing.T) {
	h, f := newFlow(t)
	code, _, stderr := h.run(planArgs("plan", "--input", "workers=8", "--input", "reason=peak load", "--input", "query=a=b")...)
	if code != 0 {
		t.Fatalf("exit %d: %s", code, stderr)
	}
	inputs, _ := createBody(t, f)["inputs"].(map[string]any)
	want := map[string]any{"workers": "8", "reason": "peak load", "query": "a=b"}
	if len(inputs) != len(want) {
		t.Fatalf("inputs = %v, want %v", inputs, want)
	}
	for name, value := range want {
		if inputs[name] != value {
			t.Errorf("input %s = %v, want %v (the first = splits the name)", name, inputs[name], value)
		}
	}
}

func TestRunSendsInputsToo(t *testing.T) {
	h, f := newFlow(t)
	if code, _, stderr := h.run(planArgs("run", "--input", "clear_cdn=true")...); code == 2 {
		t.Fatalf("exit %d: %s", code, stderr)
	}
	if inputs, _ := createBody(t, f)["inputs"].(map[string]any); inputs["clear_cdn"] != "true" {
		t.Errorf("inputs = %v", inputs)
	}
}

func TestPlanWithoutInputsSendsNone(t *testing.T) {
	h, f := newFlow(t)
	if code, _, stderr := h.run(planArgs("plan")...); code != 0 {
		t.Fatalf("exit %d: %s", code, stderr)
	}
	if _, present := createBody(t, f)["inputs"]; present {
		t.Error("a plan without --input must send no inputs")
	}
}

func TestAMalformedInputIsRefusedBeforeAnythingIsCreated(t *testing.T) {
	cases := []struct {
		name string
		args []string
		want string
	}{
		{"no equals sign", []string{"--input", "workers"}, `--input "workers" must look like NAME=VALUE`},
		{"no name", []string{"--input", "=8"}, `--input "=8" must look like NAME=VALUE`},
		{"given twice", []string{"--input", "workers=8", "--input", "workers=9"}, `--input workers is given twice`},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			h, f := newFlow(t)
			code, _, stderr := h.run(planArgs("plan", tc.args...)...)
			if code != 2 {
				t.Errorf("exit = %d, want 2", code)
			}
			contains(t, "stderr", stderr, tc.want)
			if n := len(f.requests("POST /api/v1/jobs/roll-backends/runs")); n != 0 {
				t.Errorf("%d runs were created", n)
			}
		})
	}
}

func TestPlanShowsTheServersInputProblemsFor422(t *testing.T) {
	h, f := newFlow(t)
	f.set("POST /api/v1/jobs/{id}/runs", func(w http.ResponseWriter, _ *http.Request) {
		writeTestJSON(w, 422, map[string]any{"error": map[string]any{"code": "invalid", "message": "the inputs cannot be used",
			"problems": []map[string]any{{"file": "", "line": 0, "message": `input "reason" is required`}}}})
	})
	code, _, stderr := h.run(planArgs("plan")...)
	if code == 0 {
		t.Fatal("a refused run exits non-zero")
	}
	contains(t, "stderr", stderr, `input "reason" is required`)
}

func TestThePlanListsTheInputsItWasMadeWith(t *testing.T) {
	h, f := newFlow(t)
	f.set("GET /api/v1/runs/{id}", func(w http.ResponseWriter, _ *http.Request) {
		detail := runDetailFixture(flowRunID, "planned")
		detail["inputs"] = []map[string]any{
			{"name": "workers", "title": "Number of workers", "type": "integer", "value": "8"},
			{"name": "reason", "title": "Why", "type": "text", "value": "peak load"},
		}
		writeTestJSON(w, 200, detail)
	})
	code, stdout, stderr := h.run(planArgs("plan")...)
	if code != 0 {
		t.Fatalf("exit %d: %s", code, stderr)
	}
	contains(t, "plan", stdout, "Inputs:", "Number of workers: 8", "Why: peak load")
}

func TestAPlanWithoutInputsPrintsNoInputsSection(t *testing.T) {
	h, _ := newFlow(t)
	_, stdout, _ := h.run(planArgs("plan")...)
	if strings.Contains(stdout, "Inputs:") {
		t.Errorf("stdout has an Inputs section:\n%s", stdout)
	}
}

func TestJobsShowListsTheInputs(t *testing.T) {
	h, api := apiHarness(t)
	detail := jobDetailFixture()
	detail["definition"].(map[string]any)["inputs"] = []map[string]any{
		{"name": "workers", "type": "integer", "title": "Number of workers", "default": "4", "min": 0, "max": 20},
		{"name": "reason", "type": "text", "title": "Why", "required": true, "max_length": 200, "help": "Shown to the approver"},
		{"name": "tier", "type": "choice", "title": "tier", "options": []string{"small", "large"}, "default": "small"},
	}
	api.reply("GET /api/v1/jobs/{id}", 200, detail)
	code, stdout, stderr := h.run("jobs", "show", "roll-backends")
	if code != 0 {
		t.Fatalf("exit %d: %s", code, stderr)
	}
	contains(t, "jobs show", stdout, "Inputs:", "workers  integer  Number of workers", "default 4", "0 to 20",
		"reason  text  Why", "required", "up to 200 characters", "Shown to the approver", "tier  choice", "one of small, large")
}

func TestApprovalsListShowsTheInputs(t *testing.T) {
	h, api := apiHarness(t)
	api.reply("GET /api/v1/approvals", 200, map[string]any{"approvals": []map[string]any{{
		"run_id": 20, "job_id": "roll-backends", "environment": "prod-01", "requested_by_name": "noa", "can_approve": true,
		"versions": []any{}, "foreign_reasons": []string{},
		"inputs": []map[string]any{{"name": "reason", "title": "Why", "type": "text", "value": "peak load"}},
	}}})
	code, stdout, stderr := h.run("approvals", "list")
	if code != 0 {
		t.Fatalf("exit %d: %s", code, stderr)
	}
	contains(t, "approvals", stdout, "Run 20 input Why: peak load")
}
