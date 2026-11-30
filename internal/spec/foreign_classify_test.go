package spec

import (
	"strings"
	"testing"
)

// Adding a step action must force a decision about the cross-account rule: this
// fails until the action is classified.
func TestEveryActionIsClassifiedForTheCrossAccountRule(t *testing.T) {
	for _, action := range Actions {
		dos := []string{""}
		if action == "s3-action" {
			dos = []string{"get", "put", "delete"}
		}
		for _, do := range dos {
			class, err := Step{Use: action, Do: do}.ChangeClass()
			if err != nil || class == "" {
				t.Errorf("action %q (do %q) is not classified: class %q, err %v", action, do, class, err)
			}
		}
	}
}

func TestTheClassOfEachAction(t *testing.T) {
	want := map[string]ChangeClass{
		"copy-config": ChangesOwnAccountOnly, "ecs-deploy": ChangesOwnAccountOnly, "ecs-restart": ChangesOwnAccountOnly,
		"ecs-shutdown": ChangesOwnAccountOnly, "ecs-resume": ChangesOwnAccountOnly,
		"verify": ChangesNoAccount, "run-code": ChangesNoAccount,
		"s3-publish": MayChangeNamedAccount, "cf-invalidation": MayChangeNamedAccount,
	}
	for action, class := range want {
		if got, err := (Step{Use: action}).ChangeClass(); err != nil || got != class {
			t.Errorf("%s: class %q, err %v; want %q", action, got, err, class)
		}
	}
	for do, class := range map[string]ChangeClass{"get": ReadsOnly, "put": MayChangeNamedAccount, "delete": MayChangeNamedAccount} {
		if got, err := (Step{Use: "s3-action", Do: do}).ChangeClass(); err != nil || got != class {
			t.Errorf("s3-action %s: class %q, err %v; want %q", do, got, err, class)
		}
	}
}

func TestAnUnclassifiedActionFailsValidationAndTheEngineInput(t *testing.T) {
	inv := foreignInventory(t)
	job := Job{ID: "pages", Labels: []string{"dev"},
		Groups: []Group{{ID: "g", Services: []string{"site"}}},
		Steps:  []Step{{Name: "future", Use: "future-action", Group: "g", Line: 7}}}
	problems := ValidateJob(job, inv)
	expectProblem(t, problems, `action "future-action" is not classified for the cross-account rule`)

	dev1, _ := inv.Environment("dev-1")
	if _, err := ForeignChanges(job, inv, dev1, []ChosenService{{Group: "g", Service: "site"}}); err == nil ||
		!strings.Contains(err.Error(), `action "future-action" is not classified for the cross-account rule`) {
		t.Errorf("ForeignChanges = %v, want the unclassified-action error", err)
	}
}
