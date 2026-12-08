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
	cases := []struct {
		name string
		args []string
		// want is what the create call must carry; nil means no inputs key at all.
		want map[string]any
		// anyExitButUsage accepts every exit code except 2 (a run goes on to its
		// own prompt and may exit otherwise); the plan must exit 0.
		anyExitButUsage bool
	}{
		{
			name: "plan sends each input as text",
			args: []string{"plan", "--input", "workers=8", "--input", "reason=peak load", "--input", "query=a=b"},
			want: map[string]any{"workers": "8", "reason": "peak load", "query": "a=b"},
		},
		{
			name:            "run sends inputs too",
			args:            []string{"run", "--input", "clear_cdn=true"},
			want:            map[string]any{"clear_cdn": "true"},
			anyExitButUsage: true,
		},
		{name: "a plan without inputs sends none", args: []string{"plan"}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			h, f := newFlow(t)
			code, _, stderr := h.run(planArgs(tc.args[0], tc.args[1:]...)...)
			if (tc.anyExitButUsage && code == 2) || (!tc.anyExitButUsage && code != 0) {
				t.Fatalf("exit %d: %s", code, stderr)
			}
			body := createBody(t, f)
			if tc.want == nil {
				if _, present := body["inputs"]; present {
					t.Error("a plan without --input must send no inputs")
				}
				return
			}
			inputs, _ := body["inputs"].(map[string]any)
			if len(inputs) != len(tc.want) {
				t.Fatalf("inputs = %v, want %v", inputs, tc.want)
			}
			for name, value := range tc.want {
				if inputs[name] != value {
					t.Errorf("input %s = %v, want %v (the first = splits the name)", name, inputs[name], value)
				}
			}
		})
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

func TestThePlanListsTheInputsItWasMadeWith(t *testing.T) {
	cases := []struct {
		name   string
		inputs []map[string]any
	}{
		{
			name: "with inputs",
			inputs: []map[string]any{
				{"name": "workers", "title": "Number of workers", "type": "integer", "value": "8"},
				{"name": "reason", "title": "Why", "type": "text", "value": "peak load"},
			},
		},
		{name: "without inputs"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			h, f := newFlow(t)
			if tc.inputs != nil {
				f.set("GET /api/v1/runs/{id}", func(w http.ResponseWriter, _ *http.Request) {
					detail := runDetailFixture(flowRunID, "planned")
					detail["inputs"] = tc.inputs
					writeTestJSON(w, 200, detail)
				})
			}
			code, stdout, stderr := h.run(planArgs("plan")...)
			if tc.inputs == nil {
				// the original check ignored the exit code: only the section matters
				if strings.Contains(stdout, "Inputs:") {
					t.Errorf("stdout has an Inputs section:\n%s", stdout)
				}
				return
			}
			if code != 0 {
				t.Fatalf("exit %d: %s", code, stderr)
			}
			contains(t, "plan", stdout, "Inputs:", "Number of workers: 8", "Why: peak load")
		})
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
