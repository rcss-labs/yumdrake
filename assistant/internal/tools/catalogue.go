package tools

// Names is every tool's name in the catalogue's order; the "ask" task offers them in this order.
var Names = []string{
	"whoami", "list_jobs", "get_job", "get_job_versions", "get_job_triggers",
	"list_runs", "get_run", "get_run_log", "get_plan", "diff_runs", "get_run_changes",
	"list_approvals", "get_queue", "list_freezes", "get_run_blockers", "list_schedules", "get_schedule",
	"get_inventory", "get_service", "get_running_versions", "get_overview", "get_audit",
	"search_docs", "read_doc", "propose_action",
	"get_service_health", "get_stopped_tasks", "tail_service_logs",
}

// All returns every tool, built from d.
func All(d Deps) []Tool {
	var all []Tool
	for _, group := range [][]Tool{
		jobTools(d), runTools(d), changesTools(d), diffTools(d), approvalTools(d), blockerTools(d),
		scheduleTools(d), inventoryTools(d), docTools(d), proposeTools(d), liveTools(d),
	} {
		all = append(all, group...)
	}
	return all
}

// Subset keeps the tools of all whose names are listed, in the order of all.
func Subset(all []Tool, names []string) []Tool {
	wanted := make(map[string]bool, len(names))
	for _, name := range names {
		wanted[name] = true
	}
	var subset []Tool
	for _, tool := range all {
		if wanted[tool.Def().Name] {
			subset = append(subset, tool)
		}
	}
	return subset
}
