//go:build integration

package api

import (
	"encoding/json"
	"fmt"
	"net/http"
	"testing"
	"time"
)

func TestStepHealthValidatesDaysLabelAndEnvironment(t *testing.T) {
	f := newRunFixture(t)
	const path = "/api/v1/analytics/step-health"
	for _, tc := range []struct{ query, message string }{
		{"?days=0", "days must be 7, 14 or 30"},
		{"?days=10", "days must be 7, 14 or 30"},
		{"?days=abc", "days must be 7, 14 or 30"},
		{"?label=nowhere", "unknown label"},
		{"?environment=nowhere", "unknown environment"},
		{fmt.Sprintf("?label=dev&environment=%s", prodEnvironment), "environment is not in that label"},
	} {
		code, body := f.get(f.adminToken, path+tc.query)
		if code != http.StatusBadRequest || errorCode(t, body) != "invalid" || errorMessage(body) != tc.message {
			t.Errorf("%s = %d %v, want 400 invalid %q", tc.query, code, body, tc.message)
		}
	}
	for _, query := range []string{
		"",
		"?days=7",
		"?label=prod",
		fmt.Sprintf("?environment=%s", devEnvironment),
		fmt.Sprintf("?label=dev&environment=%s&days=30", devEnvironment),
	} {
		if code, body := f.get(f.adminToken, path+query); code != http.StatusOK {
			t.Errorf("%s = %d %v, want 200", query, code, body)
		}
	}
}

func TestStepHealthWithNoRunsAnswersEmptySteps(t *testing.T) {
	f := newRunFixture(t)
	code, raw := f.doRaw("GET", "/api/v1/analytics/step-health", f.adminToken, nil)
	if code != http.StatusOK {
		t.Fatalf("step-health = %d %s", code, raw)
	}
	var body map[string]json.RawMessage
	if err := json.Unmarshal(raw, &body); err != nil {
		t.Fatalf("decode: %v", err)
	}
	if string(body["steps"]) != "[]" {
		t.Errorf("steps = %s, want []", body["steps"])
	}
	if body["from"] == nil || body["to"] == nil {
		t.Errorf("from and to must be present, got %s", raw)
	}
}

func TestStepFailingRunsValidatesUseAndLimit(t *testing.T) {
	f := newRunFixture(t)
	const path = "/api/v1/analytics/step-health/failures"
	for _, tc := range []struct{ query, message string }{
		{"", "use is required"},
		{"?use=", "use is required"},
		{"?use=verify&limit=0", "limit must be between 1 and 50"},
		{"?use=verify&limit=51", "limit must be between 1 and 50"},
		{"?use=verify&limit=x", "limit must be between 1 and 50"},
		{"?use=verify&days=10", "days must be 7, 14 or 30"},
	} {
		code, body := f.get(f.adminToken, path+tc.query)
		if code != http.StatusBadRequest || errorCode(t, body) != "invalid" || errorMessage(body) != tc.message {
			t.Errorf("%q = %d %v, want 400 invalid %q", tc.query, code, body, tc.message)
		}
	}
	code, raw := f.doRaw("GET", path+"?use=verify&service=", f.adminToken, nil)
	if code != http.StatusOK {
		t.Fatalf("failing runs = %d %s", code, raw)
	}
	var body map[string]json.RawMessage
	if err := json.Unmarshal(raw, &body); err != nil {
		t.Fatalf("decode: %v", err)
	}
	if string(body["runs"]) != "[]" {
		t.Errorf("runs = %s, want []", body["runs"])
	}
}

func TestStepHealthDrillDownValidatesItsParameters(t *testing.T) {
	f := newRunFixture(t)
	const base = "/api/v1/analytics/step-health/"
	for _, tc := range []struct{ path, message string }{
		{"types?days=10", "days must be 7, 14 or 30"},
		{"types?label=nowhere", "unknown label"},
		{"breakdown?by=service", "use is required"},
		{"breakdown?use=verify", "by must be service or job"},
		{"breakdown?use=verify&by=env", "by must be service or job"},
		{"breakdown?use=verify&by=job&days=3", "days must be 7, 14 or 30"},
		{"runs?service=api", "use is required"},
		{"runs?use=verify", "service or job is required"},
		{"runs?use=verify&service=api&job=release", "give service or job, not both"},
		{"runs?use=verify&job=", "service or job is required"},
		{"runs?use=verify&service=api&limit=0", "limit must be between 1 and 500"},
		{"runs?use=verify&service=api&limit=501", "limit must be between 1 and 500"},
		{"runs?use=verify&service=api&limit=x", "limit must be between 1 and 500"},
	} {
		code, body := f.get(f.adminToken, base+tc.path)
		if code != http.StatusBadRequest || errorCode(t, body) != "invalid" || errorMessage(body) != tc.message {
			t.Errorf("%s = %d %v, want 400 invalid %q", tc.path, code, body, tc.message)
		}
	}
	for _, path := range []string{
		"types", "types?days=30&label=prod", "breakdown?use=verify&by=service", "breakdown?use=verify&by=job",
		"runs?use=verify&service=", "runs?use=verify&service=api&limit=500", "runs?use=verify&job=release",
	} {
		if code, body := f.get(f.adminToken, base+path); code != http.StatusOK {
			t.Errorf("%s = %d %v, want 200", path, code, body)
		}
	}
}

func TestStepHealthDrillDownOnAnEmptyDatabaseHasEmptyLists(t *testing.T) {
	f := newRunFixture(t)
	check := func(path string, want map[string]string) {
		t.Helper()
		code, raw := f.doRaw("GET", "/api/v1/analytics/step-health/"+path, f.adminToken, nil)
		if code != http.StatusOK {
			t.Fatalf("%s = %d %s", path, code, raw)
		}
		var body map[string]json.RawMessage
		if err := json.Unmarshal(raw, &body); err != nil {
			t.Fatalf("decode: %v", err)
		}
		for field, value := range want {
			if string(body[field]) != value {
				t.Errorf("%s: %s = %s, want %s", path, field, body[field], value)
			}
		}
	}
	check("types", map[string]string{"types": "[]"})
	check("breakdown?use=verify&by=service", map[string]string{"groups": "[]", "use": `"verify"`, "by": `"service"`})
	check("runs?use=verify&service=api", map[string]string{"runs": "[]"})
}

// seedStepRun creates a run of the release job and gives its deploy leg for
// service the state and duration, starting hoursAgo hours ago.
func (f *runFixture) seedStepRun(service, state string, try int, duration time.Duration, hoursAgo int) int64 {
	f.t.Helper()
	id := f.newRun(f.jobID, prodEnvironment, service)
	start := time.Now().UTC().Add(-time.Duration(hoursAgo) * time.Hour)
	f.exec(`UPDATE runs SET state = 'succeeded', started_at = $2, finished_at = $3 WHERE id = $1`, id, start, start.Add(duration))
	f.exec(`UPDATE legs SET state = $2, try = $3, started_at = $4, finished_at = $5, failure_short = $6
		WHERE run_id = $1 AND step_id = (SELECT id FROM run_steps WHERE run_id = $1 AND use = 'ecs-deploy')`,
		id, state, try, start, start.Add(duration), map[bool]string{true: "task failed", false: ""}[state == "failed"])
	f.exec(`UPDATE legs SET state = 'succeeded', started_at = $2, finished_at = $2 WHERE run_id = $1 AND state <> $3 AND step_id IN (SELECT id FROM run_steps WHERE run_id = $1 AND use <> 'ecs-deploy')`, id, start, state)
	return id
}

func TestStepHealthDrillDownServesTheThreeLevels(t *testing.T) {
	f := newRunFixture(t)
	failed := f.seedStepRun("s1", "failed", 1, 60*time.Second, 3)
	passedRun := f.seedStepRun("s2", "succeeded", 1, 120*time.Second, 2)

	code, types := f.get(f.adminToken, "/api/v1/analytics/step-health/types")
	if code != http.StatusOK {
		t.Fatalf("types = %d %v", code, types)
	}
	var deploy map[string]any
	for _, row := range types["types"].([]any) {
		if row.(map[string]any)["use"] == "ecs-deploy" {
			deploy = row.(map[string]any)
		}
	}
	if deploy == nil {
		t.Fatalf("no ecs-deploy type in %v", types)
	}
	if deploy["attempts"] != float64(2) || deploy["failed_attempts"] != float64(1) || deploy["failure_rate"] != 0.5 ||
		deploy["services"] != float64(2) || deploy["jobs"] != float64(1) || deploy["median_seconds"] != float64(90) {
		t.Errorf("ecs-deploy = %v", deploy)
	}
	if daily := deploy["daily"].([]any); len(daily) != 14 {
		t.Errorf("daily has %d days, want 14", len(daily))
	}
	last := types["daily"].([]any)[13].(map[string]any)
	if _, err := time.Parse("2006-01-02", last["date"].(string)); err != nil {
		t.Errorf("daily date = %v, want YYYY-MM-DD", last["date"])
	}

	code, breakdown := f.get(f.adminToken, "/api/v1/analytics/step-health/breakdown?use=ecs-deploy&by=service")
	groups, _ := breakdown["groups"].([]any)
	if code != http.StatusOK || len(groups) != 2 || groups[0].(map[string]any)["name"] != "s1" || groups[0].(map[string]any)["last_failure_at"] == nil {
		t.Fatalf("breakdown = %d %v, want s1 (time lost) then s2 with a last failure", code, breakdown)
	}
	if groups[1].(map[string]any)["last_failure_at"] != nil {
		t.Errorf("s2 last_failure_at = %v, want null", groups[1].(map[string]any)["last_failure_at"])
	}
	if summary := breakdown["summary"].(map[string]any); summary["attempts"] != float64(2) || len(summary["daily"].([]any)) != 14 {
		t.Errorf("summary = %v", summary)
	}

	code, runs := f.get(f.adminToken, "/api/v1/analytics/step-health/runs?use=ecs-deploy&service=s1")
	list, _ := runs["runs"].([]any)
	if code != http.StatusOK || len(list) != 1 {
		t.Fatalf("runs = %d %v, want one run", code, runs)
	}
	run := list[0].(map[string]any)
	if run["run_id"] != float64(failed) || run["outcome"] != "failed" || run["failure"] != "task failed" ||
		run["duration_seconds"] != float64(60) || run["job"] != "release" || run["environment"] != prodEnvironment || run["service"] != "s1" {
		t.Errorf("run = %v", run)
	}
	if summary := runs["summary"].(map[string]any); summary["runs"] != float64(1) || summary["failed"] != float64(1) || summary["flaky"] != false {
		t.Errorf("summary = %v", summary)
	}
	_, byJob := f.get(f.adminToken, "/api/v1/analytics/step-health/runs?use=ecs-deploy&job=release")
	if got := byJob["runs"].([]any); len(got) != 2 || got[0].(map[string]any)["run_id"] != float64(passedRun) || got[0].(map[string]any)["outcome"] != "passed" {
		t.Errorf("runs of the job = %v, want the newest (passed) first of two", byJob["runs"])
	}
}
