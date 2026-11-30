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

func TestAnAccountCannotDependOnTheRunId(t *testing.T) {
	const head = "apiVersion: yumdrake/v1\nkind: Job\njob: pages\ntitle: Pages\nfolder: Web\nenvironment:\n  labels: [dev]\ngroups:\n  g:\n    services: [site]\nsteps:\n"
	cases := map[string]string{
		"delete account":     "  - {name: s, use: s3-action, do: delete, group: g, target: \"s3://b-x/y/\", account: \"{run}\"}\n",
		"put to_account":     "  - {name: s, use: s3-action, do: put, group: g, from: dist, to: \"s3://b-x/k\", to_account: \"22223333{run}\"}\n",
		"get from_account":   "  - {name: s, use: s3-action, do: get, group: g, from: \"s3://b-x/k\", to: dist, from_account: \"{run}\"}\n",
		"publish to_account": "  - {name: s, use: s3-publish, group: g, from: dist, to: \"s3://b-x/site/\", to_account: \"{run}\"}\n",
		"distribution":       "  - {name: s, use: cf-invalidation, group: g, distribution: \"arn:aws:cloudfront::{run}:distribution/E1\", paths: [\"/*\"]}\n",
	}
	for name, step := range cases {
		t.Run(name, func(t *testing.T) {
			_, problems := ParseJob("jobs/pages.yaml", []byte(head+step))
			expectProblem(t, problems, "an account cannot depend on {run}")
		})
	}
	// {run} elsewhere in a distribution ARN is not an account.
	step := "  - {name: s, use: cf-invalidation, group: g, distribution: \"arn:aws:cloudfront::111111111111:distribution/E{run}\", paths: [\"/*\"]}\n"
	if _, problems := ParseJob("jobs/pages.yaml", []byte(head+step)); len(problems) > 0 {
		t.Errorf("{run} outside the account position is allowed, got %v", problems)
	}
}
