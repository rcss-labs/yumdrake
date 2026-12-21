package assistantproxy

import (
	"slices"

	"github.com/rcss-labs/yumdrake/internal/store"
)

// Feature is one thing the assistant does that an administrator can switch off. Needs are the tools it cannot
// work without: when one is off, the feature is stopped.
type Feature struct {
	ID    string   `json:"id"`
	Needs []string `json:"needs"`
}

// ToolCategory groups tools that are switched together.
type ToolCategory struct {
	ID    string   `json:"id"`
	Tools []string `json:"tools"`
}

// Catalogue lists what can be switched. The admin view serves it, so the web draws the switches from it.
type Catalogue struct {
	Features   []Feature      `json:"features"`
	Categories []ToolCategory `json:"categories"`
}

// TaskClaudeHandoff is the feature switch of "Investigate in Claude Code". It is not a chat task and uses no tool:
// the run's facts are handed to the person's own Claude Code.
const TaskClaudeHandoff = "claude_handoff"

// whoamiTool is always on: every answer depends on it, and it reads nothing but the person's own rights.
const whoamiTool = "whoami"

// CategoryLiveAWS and its tools. The orchestrator's live routes are gated on these tools.
const (
	CategoryLiveAWS   = "live_aws"
	ToolServiceHealth = "get_service_health"
	ToolStoppedTasks  = "get_stopped_tasks"
	ToolServiceLogs   = "tail_service_logs"
)

// FeatureCatalogue is the switchable features and tool categories. The assistant module keeps its own list of
// tools; test/e2e/testdata/assistant/catalogue.golden.json keeps the two in step.
var FeatureCatalogue = Catalogue{
	Features: []Feature{
		{ID: TaskAsk, Needs: []string{}},
		{ID: TaskExplainFailure, Needs: []string{"get_run", "get_run_log"}},
		{ID: TaskPlanSummary, Needs: []string{"get_run", "get_plan"}},
		{ID: TaskExplainJob, Needs: []string{"get_job"}},
		{ID: TaskExplainSync, Needs: []string{"get_inventory"}},
		{ID: TaskWhatChanged, Needs: []string{"get_run", "get_run_changes"}},
		{ID: TaskExplainStuck, Needs: []string{"get_run_blockers"}},
		{ID: TaskCheckDeploy, Needs: []string{ToolServiceHealth}},
		{ID: TaskWeeklyDigest, Needs: []string{}},
		{ID: TaskPaletteAsk, Needs: []string{}},
		{ID: TaskClaudeHandoff, Needs: []string{}},
	},
	Categories: []ToolCategory{
		{ID: "jobs", Tools: []string{"list_jobs", "get_job", "get_job_versions", "get_job_triggers"}},
		{ID: "runs", Tools: []string{"list_runs", "get_run", "get_run_log", "get_plan"}},
		{ID: "run_comparison", Tools: []string{"diff_runs", "get_run_changes"}},
		{ID: "approvals_queue", Tools: []string{"list_approvals", "get_queue", "list_freezes", "get_run_blockers"}},
		{ID: "schedules_overview", Tools: []string{"list_schedules", "get_schedule", "get_overview", "get_running_versions"}},
		{ID: "inventory_audit", Tools: []string{"get_inventory", "get_service", "get_audit"}},
		{ID: "docs", Tools: []string{"search_docs", "read_doc"}},
		{ID: "actions", Tools: []string{"propose_action"}},
		// Reads the customer's AWS account live (logs, ECS and Lambda state). Off by default: store.DefaultAssistantSettings lists it (the store cannot import this package).
		{ID: CategoryLiveAWS, Tools: []string{ToolServiceHealth, ToolStoppedTasks, ToolServiceLogs}},
	},
}

// derivedTools are tools built on others: they are off when any of their base tools is.
var derivedTools = map[string][]string{
	"diff_runs":       {"get_run", "get_plan"},
	"get_run_changes": {"get_run"},
}

// DisabledTools returns, sorted, every tool the settings turn off: the tools listed, the tools of the categories
// listed, and the tools built on a tool that is off. whoami is never in it.
func DisabledTools(f store.AssistantFeatures) []string {
	off := map[string]bool{}
	for _, name := range f.ToolsOff {
		off[name] = true
	}
	for _, category := range FeatureCatalogue.Categories {
		if slices.Contains(f.CategoriesOff, category.ID) {
			for _, name := range category.Tools {
				off[name] = true
			}
		}
	}
	for derived, bases := range derivedTools {
		for _, base := range bases {
			if off[base] {
				off[derived] = true
			}
		}
	}
	delete(off, whoamiTool)
	tools := make([]string, 0, len(off))
	for name := range off {
		tools = append(tools, name)
	}
	slices.Sort(tools)
	return tools
}

// FeatureState says whether feature id may be used. It is off when an administrator switched it off (missing
// is empty) and stopped when a tool it needs is off (missing names those tools). An id that is not in the
// catalogue reads as on.
func FeatureState(f store.AssistantFeatures, id string) (on bool, missing []string) {
	index := slices.IndexFunc(FeatureCatalogue.Features, func(c Feature) bool { return c.ID == id })
	if index < 0 {
		return true, nil
	}
	if slices.Contains(f.Off, id) {
		return false, nil
	}
	disabled := DisabledTools(f)
	for _, need := range FeatureCatalogue.Features[index].Needs {
		if slices.Contains(disabled, need) {
			missing = append(missing, need)
		}
	}
	slices.Sort(missing)
	return len(missing) == 0, missing
}

// KnownFeature, KnownCategory and KnownTool say whether id is in the catalogue (whoami counts as a tool).
func KnownFeature(id string) bool {
	return slices.ContainsFunc(FeatureCatalogue.Features, func(f Feature) bool { return f.ID == id })
}

func KnownCategory(id string) bool {
	return slices.ContainsFunc(FeatureCatalogue.Categories, func(c ToolCategory) bool { return c.ID == id })
}

func KnownTool(name string) bool {
	return name == whoamiTool || slices.ContainsFunc(FeatureCatalogue.Categories, func(c ToolCategory) bool {
		return slices.Contains(c.Tools, name)
	})
}

// IsWhoami reports whether name is the tool that cannot be turned off.
func IsWhoami(name string) bool { return name == whoamiTool }
