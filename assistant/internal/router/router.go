// Package router decides, for each task, the model slot and the tools a turn may use.
package router

import (
	"fmt"

	"github.com/rcss-labs/yumdrake/assistant/internal/agent"
	"github.com/rcss-labs/yumdrake/assistant/internal/tools"
)

// Plan returns the slot and the tools of task, in the order they are offered to the model.
func Plan(task string) (agent.TaskPlan, error) {
	switch task {
	case "explain_failure":
		return agent.TaskPlan{Task: task, Slot: "deep", Tools: []string{
			"whoami", "get_run", "get_run_log", "get_plan", "list_runs", "diff_runs", "get_job",
			"get_service", "list_freezes", "get_queue", "search_docs", "read_doc", "propose_action",
		}}, nil
	case "plan_summary":
		return agent.TaskPlan{Task: task, Slot: "fast", Tools: []string{
			"whoami", "get_run", "get_plan", "list_runs", "diff_runs", "get_job", "get_job_versions",
			"get_service", "list_freezes", "get_running_versions", "get_audit",
		}}, nil
	case "ask":
		return agent.TaskPlan{Task: task, Slot: "fast", Tools: append([]string(nil), tools.Names...)}, nil
	case "explain_job":
		return agent.TaskPlan{Task: task, Slot: "deep", Tools: []string{
			"whoami", "list_jobs", "get_job", "get_job_versions", "get_job_triggers", "list_schedules",
			"get_schedule", "get_inventory", "get_service", "search_docs", "read_doc", "propose_action",
		}}, nil
	case "check_deploy":
		return agent.TaskPlan{Task: task, Slot: "deep", Tools: []string{
			"whoami", "get_service_health", "get_stopped_tasks", "tail_service_logs", "get_service",
			"get_running_versions", "get_run", "get_run_log", "list_runs", "search_docs", "read_doc", "propose_action",
		}}, nil
	case "explain_sync":
		return agent.TaskPlan{Task: task, Slot: "deep", Tools: []string{
			"whoami", "get_inventory", "get_service", "list_jobs", "get_job", "search_docs", "read_doc",
		}}, nil
	case "what_changed":
		return agent.TaskPlan{Task: task, Slot: "deep", Tools: []string{
			"whoami", "get_run", "get_run_changes", "diff_runs", "get_plan", "get_run_log", "list_runs", "get_job",
			"get_service", "get_audit", "search_docs", "read_doc", "propose_action",
		}}, nil
	case "explain_stuck":
		return agent.TaskPlan{Task: task, Slot: "fast", Tools: []string{
			"whoami", "get_run_blockers", "get_run", "get_run_log", "get_queue", "list_approvals", "list_freezes",
			"list_runs", "get_job", "search_docs", "read_doc", "propose_action",
		}}, nil
	}
	return agent.TaskPlan{}, fmt.Errorf("unknown task %q", task)
}
