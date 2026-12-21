package router

import (
	"bytes"
	"encoding/json"
	"os"
	"reflect"
	"slices"
	"testing"

	"github.com/rcss-labs/yumdrake/assistant/internal/tools"
)

func TestPlans(t *testing.T) {
	want := map[string]struct {
		slot  string
		tools []string
	}{
		"explain_failure": {"deep", []string{"whoami", "get_run", "get_run_log", "get_plan", "list_runs", "diff_runs", "get_job", "get_service", "list_freezes", "get_queue", "search_docs", "read_doc", "propose_action"}},
		"plan_summary":    {"fast", []string{"whoami", "get_run", "get_plan", "list_runs", "diff_runs", "get_job", "get_job_versions", "get_service", "list_freezes", "get_running_versions", "get_audit"}},
		"ask":             {"fast", tools.Names},
		"explain_job":     {"deep", []string{"whoami", "list_jobs", "get_job", "get_job_versions", "get_job_triggers", "list_schedules", "get_schedule", "get_inventory", "get_service", "search_docs", "read_doc", "propose_action"}},
		"check_deploy":    {"deep", []string{"whoami", "get_service_health", "get_stopped_tasks", "tail_service_logs", "get_service", "get_running_versions", "get_run", "get_run_log", "list_runs", "search_docs", "read_doc", "propose_action"}},
		"explain_sync":    {"deep", []string{"whoami", "get_inventory", "get_service", "list_jobs", "get_job", "search_docs", "read_doc"}},
		"what_changed":    {"deep", []string{"whoami", "get_run", "get_run_changes", "diff_runs", "get_plan", "get_run_log", "list_runs", "get_job", "get_service", "get_audit", "search_docs", "read_doc", "propose_action"}},
		"explain_stuck":   {"fast", []string{"whoami", "get_run_blockers", "get_run", "get_run_log", "get_queue", "list_approvals", "list_freezes", "list_runs", "get_job", "search_docs", "read_doc", "propose_action"}},
	}
	for task, exp := range want {
		plan, err := Plan(task)
		if err != nil {
			t.Fatalf("Plan(%q): %v", task, err)
		}
		if plan.Task != task || plan.Slot != exp.slot || !reflect.DeepEqual(plan.Tools, exp.tools) {
			t.Errorf("Plan(%q) = %+v, want slot %q and tools %v", task, plan, exp.slot, exp.tools)
		}
	}
}

func TestPlanSummaryHasNoLogToolAndNoCards(t *testing.T) {
	plan, err := Plan("plan_summary")
	if err != nil {
		t.Fatal(err)
	}
	for _, name := range []string{"get_run_log", "propose_action"} {
		if slices.Contains(plan.Tools, name) {
			t.Errorf("plan_summary offers %q", name)
		}
	}
}

func TestEveryPlannedToolIsInTheCatalogue(t *testing.T) {
	for _, task := range []string{"explain_failure", "plan_summary", "ask", "explain_job", "explain_sync", "what_changed", "explain_stuck", "check_deploy"} {
		plan, err := Plan(task)
		if err != nil {
			t.Fatalf("Plan(%q): %v", task, err)
		}
		for _, name := range plan.Tools {
			if !slices.Contains(tools.Names, name) {
				t.Errorf("task %q plans %q, which is not in the catalogue", task, name)
			}
		}
	}
}

func TestUnknownTask(t *testing.T) {
	if _, err := Plan("no_such_task"); err == nil {
		t.Fatal("Plan of an unknown task returned no error")
	}
}

// catalogueGolden is what the orchestrator needs to know about this module: the slot and tools of every task and
// every tool name. Both modules keep a copy (test/e2e checks they are one file) and the orchestrator's test
// checks its feature catalogue against it. Run with UPDATE_CATALOGUE_GOLDEN=1 to rewrite both copies.
func catalogueGolden(t *testing.T) []byte {
	t.Helper()
	type taskEntry struct {
		Slot  string   `json:"slot"`
		Tools []string `json:"tools"`
	}
	golden := struct {
		Tasks map[string]taskEntry `json:"tasks"`
		Tools []string             `json:"tools"`
	}{Tasks: map[string]taskEntry{}, Tools: tools.Names}
	for _, task := range []string{"explain_failure", "plan_summary", "ask", "explain_job", "explain_sync", "what_changed", "explain_stuck", "check_deploy"} {
		plan, err := Plan(task)
		if err != nil {
			t.Fatalf("Plan(%q): %v", task, err)
		}
		golden.Tasks[task] = taskEntry{Slot: plan.Slot, Tools: plan.Tools}
	}
	raw, err := json.MarshalIndent(golden, "", "  ")
	if err != nil {
		t.Fatal(err)
	}
	return append(raw, '\n')
}

func TestCatalogueGoldenMatchesThePlans(t *testing.T) {
	const own = "../wire/testdata/catalogue.golden.json"
	const shared = "../../../test/e2e/testdata/assistant/catalogue.golden.json"
	want := catalogueGolden(t)
	if os.Getenv("UPDATE_CATALOGUE_GOLDEN") == "1" {
		for _, path := range []string{own, shared} {
			if err := os.WriteFile(path, want, 0o644); err != nil { //nolint:gosec // a golden fixture of this test
				t.Fatal(err)
			}
		}
	}
	for _, path := range []string{own, shared} {
		got, err := os.ReadFile(path) //nolint:gosec // a golden fixture of this test
		if err != nil {
			t.Fatalf("read %s: %v (UPDATE_CATALOGUE_GOLDEN=1 writes it)", path, err)
		}
		if !bytes.Equal(got, want) {
			t.Errorf("%s is out of date with router.Plan and tools.Names (UPDATE_CATALOGUE_GOLDEN=1 rewrites it)", path)
		}
	}
}
