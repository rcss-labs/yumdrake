package router

import (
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
		"explain_sync":    {"deep", []string{"whoami", "get_inventory", "get_service", "list_jobs", "get_job", "search_docs", "read_doc"}},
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
	for _, task := range []string{"explain_failure", "plan_summary", "ask", "explain_job", "explain_sync"} {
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
