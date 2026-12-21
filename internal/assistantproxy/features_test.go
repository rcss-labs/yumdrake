package assistantproxy

import (
	"encoding/json"
	"os"
	"reflect"
	"slices"
	"strings"
	"testing"

	"github.com/rcss-labs/yumdrake/internal/store"
)

func TestDisabledToolsIsEmptyWhenNothingIsOff(t *testing.T) {
	if got := DisabledTools(store.AssistantFeatures{}); len(got) != 0 {
		t.Fatalf("DisabledTools = %v, want none", got)
	}
}

func TestDisabledToolsCategoryOffKeepsToolsOff(t *testing.T) {
	got := DisabledTools(store.AssistantFeatures{CategoriesOff: []string{"approvals_queue"}, ToolsOff: []string{"get_job"}})
	want := []string{"get_job", "get_queue", "get_run_blockers", "list_approvals", "list_freezes"}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("DisabledTools = %v, want %v", got, want)
	}
}

func TestDisabledToolsNeverIncludesWhoami(t *testing.T) {
	got := DisabledTools(store.AssistantFeatures{ToolsOff: []string{"whoami", "get_job"}})
	if slices.Contains(got, "whoami") {
		t.Fatalf("whoami was disabled: %v", got)
	}
}

func TestDisabledToolsDiffRunsFallsWithItsBaseTools(t *testing.T) {
	for _, base := range []string{"get_run", "get_plan"} {
		got := DisabledTools(store.AssistantFeatures{ToolsOff: []string{base}})
		if !slices.Contains(got, "diff_runs") {
			t.Errorf("with %s off, diff_runs is still on: %v", base, got)
		}
	}
	if got := DisabledTools(store.AssistantFeatures{CategoriesOff: []string{"runs"}}); !slices.Contains(got, "diff_runs") {
		t.Errorf("with the runs category off, diff_runs is still on: %v", got)
	}
}

func TestFeatureStateOnOffAndStopped(t *testing.T) {
	on, missing := FeatureState(store.AssistantFeatures{}, TaskPlanSummary)
	if !on || len(missing) != 0 {
		t.Fatalf("default: on=%v missing=%v", on, missing)
	}
	on, missing = FeatureState(store.AssistantFeatures{Off: []string{TaskPlanSummary}}, TaskPlanSummary)
	if on || len(missing) != 0 {
		t.Fatalf("switched off: on=%v missing=%v", on, missing)
	}
	on, missing = FeatureState(store.AssistantFeatures{ToolsOff: []string{"get_plan"}}, TaskPlanSummary)
	if on || !reflect.DeepEqual(missing, []string{"get_plan"}) {
		t.Fatalf("stopped: on=%v missing=%v", on, missing)
	}
	on, missing = FeatureState(store.AssistantFeatures{CategoriesOff: []string{"runs"}}, TaskExplainFailure)
	if on || !reflect.DeepEqual(missing, []string{"get_run", "get_run_log"}) {
		t.Fatalf("stopped by category: on=%v missing=%v", on, missing)
	}
}

func TestFeatureStateUnknownFeatureIsOn(t *testing.T) {
	if on, _ := FeatureState(store.AssistantFeatures{Off: []string{"x"}}, "no_such_feature"); !on {
		t.Fatal("an unknown feature id must not be reported off")
	}
}

func TestEveryTaskIsAFeature(t *testing.T) {
	for task := range slotOfTask {
		if !slices.ContainsFunc(FeatureCatalogue.Features, func(f Feature) bool { return f.ID == task }) {
			t.Errorf("task %s has no feature", task)
		}
	}
}

// toolsNotYetInTheAssistant are catalogue tools whose assistant side lands in a later change (the live AWS
// tools); the orchestrator already gates their routes. Remove an entry when the assistant gets the tool.
var toolsNotYetInTheAssistant = map[string]bool{"get_service_health": true, "get_stopped_tasks": true, "tail_service_logs": true}

// Live AWS reads cost a call to the customer's account and put application logs in front of a model, so the
// category is off until an administrator turns it on.
func TestLiveAWSCategoryIsOffByDefault(t *testing.T) {
	if !KnownCategory("live_aws") {
		t.Fatal("live_aws is not in the catalogue")
	}
	settings := store.DefaultAssistantSettings()
	if !slices.Contains(settings.Features.CategoriesOff, "live_aws") {
		t.Errorf("default categories_off = %v, want it to hold live_aws", settings.Features.CategoriesOff)
	}
	disabled := DisabledTools(settings.Features)
	for _, tool := range []string{"get_service_health", "get_stopped_tasks", "tail_service_logs"} {
		if !slices.Contains(disabled, tool) {
			t.Errorf("%s is on by default, want off", tool)
		}
	}
	if got := DisabledTools(store.AssistantFeatures{}); slices.Contains(got, "tail_service_logs") {
		t.Errorf("with the category switched on, tail_service_logs is still disabled: %v", got)
	}
}

// The assistant module writes the same file from its router; the two must agree on the tools of every task.
func TestCatalogueMatchesTheAssistantsGolden(t *testing.T) {
	raw, err := os.ReadFile("../../test/e2e/testdata/assistant/catalogue.golden.json")
	if err != nil {
		t.Fatal(err)
	}
	var golden struct {
		Tasks map[string]struct {
			Slot  string   `json:"slot"`
			Tools []string `json:"tools"`
		} `json:"tasks"`
		Tools []string `json:"tools"`
	}
	if err := json.Unmarshal(raw, &golden); err != nil {
		t.Fatal(err)
	}
	for task, plan := range golden.Tasks {
		slot, ok := SlotFor(task)
		if !ok || slot != plan.Slot {
			t.Errorf("task %s: orchestrator slot %q (known %v), assistant slot %q", task, slot, ok, plan.Slot)
		}
	}
	for task := range slotOfTask {
		if _, ok := golden.Tasks[task]; !ok {
			t.Errorf("task %s is missing from the assistant's golden", task)
		}
	}
	known := map[string]bool{}
	for _, name := range golden.Tools {
		known[name] = true
	}
	inCategory := map[string]bool{"whoami": true}
	for _, category := range FeatureCatalogue.Categories {
		for _, name := range category.Tools {
			if !known[name] && !toolsNotYetInTheAssistant[name] {
				t.Errorf("category %s lists %s, which the assistant does not have", category.ID, name)
			}
			inCategory[name] = true
		}
	}
	for _, name := range golden.Tools {
		if !inCategory[name] {
			t.Errorf("assistant tool %s is in no category", name)
		}
	}
	for _, feature := range FeatureCatalogue.Features {
		plan, isTask := golden.Tasks[feature.ID]
		for _, need := range feature.Needs {
			if !known[need] {
				t.Errorf("feature %s needs %s, which the assistant does not have", feature.ID, need)
			}
			if isTask && !slices.Contains(plan.Tools, need) {
				t.Errorf("feature %s needs %s, which its task does not offer", feature.ID, need)
			}
		}
	}
}

func TestEnvelopeCarriesDisabledToolsOnlyWhenSet(t *testing.T) {
	e := goldenEnvelope()
	raw, _ := json.Marshal(e)
	if strings.Contains(string(raw), "disabled_tools") {
		t.Fatalf("an empty envelope carries disabled_tools: %s", raw)
	}
	e.DisabledTools = []string{"get_plan"}
	raw, _ = json.Marshal(e)
	if !strings.Contains(string(raw), `"disabled_tools":["get_plan"]`) {
		t.Fatalf("envelope = %s", raw)
	}
}

func TestCheckDeployStopsWhenLiveAWSIsOff(t *testing.T) {
	if on, missing := FeatureState(store.AssistantFeatures{CategoriesOff: []string{CategoryLiveAWS}}, TaskCheckDeploy); on || !slices.Equal(missing, []string{ToolServiceHealth}) {
		t.Errorf("with live_aws off, check_deploy on=%v missing=%v", on, missing)
	}
	if on, _ := FeatureState(store.AssistantFeatures{}, TaskCheckDeploy); !on {
		t.Error("check_deploy is off with nothing switched")
	}
	if on, _ := FeatureState(store.AssistantFeatures{Off: []string{TaskCheckDeploy}}, TaskCheckDeploy); on {
		t.Error("check_deploy is on after being switched off")
	}
}

func TestWhatChangedStopsWhenTheRunToolsAreOff(t *testing.T) {
	if got := DisabledTools(store.AssistantFeatures{ToolsOff: []string{"get_run"}}); !slices.Contains(got, "get_run_changes") {
		t.Errorf("with get_run off, get_run_changes is still on: %v", got)
	}
	if on, missing := FeatureState(store.AssistantFeatures{CategoriesOff: []string{"run_comparison"}}, TaskWhatChanged); on || !slices.Equal(missing, []string{"get_run_changes"}) {
		t.Errorf("with run_comparison off, what_changed on=%v missing=%v", on, missing)
	}
	if on, _ := FeatureState(store.AssistantFeatures{Off: []string{TaskWhatChanged}}, TaskWhatChanged); on {
		t.Error("what_changed is on after being switched off")
	}
}
