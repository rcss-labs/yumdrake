package engine

import (
	"encoding/json"
	"slices"
	"sort"
	"strings"
	"testing"

	"github.com/rcss-labs/yumdrake/internal/spec"
	"github.com/rcss-labs/yumdrake/internal/store"
)

// whenFixture: services "one" and "two" in staging (label nonprod) and prod
// (label prod); the var cdn is "yes" for one and "no" for two.
func whenFixture(steps ...spec.Step) (spec.Job, spec.Inventory) {
	inv := spec.Inventory{
		Environments: []spec.Environment{
			{Name: "staging", Label: "nonprod", AWSAccount: testAccount},
			{Name: "prod", Label: "prod", AWSAccount: testAccount},
		},
		Services: map[string]spec.Service{},
	}
	for name, cdn := range map[string]string{"one": "yes", "two": "no"} {
		block := spec.ServiceEnv{Vars: map[string]string{"cdn": cdn, "bucket": name + "-bucket"}}
		inv.Services[name] = spec.Service{Name: name, Environments: map[string]spec.ServiceEnv{"staging": block, "prod": block}}
	}
	job := spec.Job{
		ID: "site", Labels: []string{"nonprod", "prod"},
		Groups: []spec.Group{{ID: "g", Services: []string{"one", "two"}}},
		Steps:  steps,
	}
	return job, inv
}

func bothServices() Selection {
	return Selection{"g": {Services: map[string]string{"one": "", "two": ""}}}
}

func legServices(built Built) map[string][]string {
	legs := map[string][]string{}
	for _, leg := range built.Legs[1:] {
		name := built.Steps[*leg.StepID].Name
		legs[name] = append(legs[name], leg.Service)
	}
	return legs
}

func TestBuildLeavesOutAStepWhoseWhenIsFalse(t *testing.T) {
	job, inv := whenFixture(
		spec.Step{Name: "restart", Use: "ecs-restart", Group: "g"},
		spec.Step{Name: "invalidate", Use: "ecs-restart", Group: "g", When: `{label} == "prod"`, Needs: []spec.Need{{Step: "restart", Scope: "step"}}},
		spec.Step{Name: "after", Use: "ecs-restart", Group: "g", Needs: []spec.Need{{Step: "invalidate", Scope: "step"}}},
	)
	built, problems := Build(job, inv, "staging", bothServices())
	if len(problems) > 0 {
		t.Fatalf("problems: %v", problems)
	}
	var names []string
	for _, step := range built.Steps {
		names = append(names, step.Name)
	}
	if !slices.Equal(names, []string{"restart", "after"}) {
		t.Fatalf("steps = %v", names)
	}
	// "after" needed the skipped step, which needed "restart": the ordering is kept.
	if needs := needsOf(t, built.Steps[1]); len(needs) != 1 || needs[0].Step != "restart" || needs[0].Scope != "step" {
		t.Errorf("needs of after = %+v, want restart (step)", needs)
	}
	want := []SkippedStep{{Step: "invalidate", Services: []string{"one", "two"}, Reason: `{label} == "prod", and {label} is "nonprod"`}}
	if len(built.Skipped) != 1 || built.Skipped[0].Step != want[0].Step || !slices.Equal(built.Skipped[0].Services, want[0].Services) || built.Skipped[0].Reason != want[0].Reason {
		t.Errorf("skipped = %+v, want %+v", built.Skipped, want)
	}

	built, problems = Build(job, inv, "prod", bothServices())
	if len(problems) > 0 || len(built.Steps) != 3 || len(built.Skipped) != 0 {
		t.Errorf("in prod: steps = %d, skipped = %+v, problems = %v", len(built.Steps), built.Skipped, problems)
	}
}

func TestBuildGivesALegOnlyToServicesWhereWhenHolds(t *testing.T) {
	job, inv := whenFixture(
		spec.Step{Name: "invalidate", Use: "ecs-restart", Group: "g", When: `{cdn} == "yes"`},
	)
	built, problems := Build(job, inv, "staging", bothServices())
	if len(problems) > 0 {
		t.Fatalf("problems: %v", problems)
	}
	if got := legServices(built)["invalidate"]; !slices.Equal(got, []string{"one"}) {
		t.Errorf("legs = %v", got)
	}
	if len(built.Skipped) != 1 || !slices.Equal(built.Skipped[0].Services, []string{"two"}) || built.Skipped[0].Reason != `{cdn} == "yes", and {cdn} is "no"` {
		t.Errorf("skipped = %+v", built.Skipped)
	}
}

func TestBuildSkippedStepsOfDifferentReasonsAreListedApart(t *testing.T) {
	job, inv := whenFixture(
		spec.Step{Name: "always", Use: "ecs-restart", Group: "g"},
		spec.Step{Name: "x", Use: "ecs-restart", Group: "g", When: `{cdn} == "maybe"`},
	)
	built, problems := Build(job, inv, "staging", bothServices())
	if len(problems) > 0 {
		t.Fatalf("problems: %v", problems)
	}
	if len(built.Skipped) != 2 || built.Skipped[0].Services[0] != "one" || built.Skipped[1].Services[0] != "two" {
		t.Errorf("skipped = %+v, want one entry per reason in group order", built.Skipped)
	}
}

// Review focus 4: a skipped step does nothing for the service.
func TestBuildSkippedStepLocksNothingAndNeedsNoAccount(t *testing.T) {
	job, inv := whenFixture(
		spec.Step{Name: "restart", Use: "ecs-restart", Group: "g"},
		spec.Step{Name: "put", Use: "s3-action", Do: "put", Group: "g", From: "in", To: "s3://{bucket}/live/", ToAccount: "444444444444", When: `{label} == "prod"`},
		spec.Step{Name: "ec2", Use: "ec2-action", Do: "stop", Group: "g", When: `{label} == "prod"`},
	)
	built, problems := Build(job, inv, "staging", bothServices())
	if len(problems) > 0 {
		t.Fatalf("problems: %v", problems)
	}
	if len(built.Resources) != 0 {
		t.Errorf("resources = %v, want none", built.Resources)
	}
	if len(built.Accounts) != 0 {
		t.Errorf("accounts = %v, want none: a skipped step names no foreign account", built.Accounts)
	}
	built, problems = Build(job, inv, "prod", bothServices())
	if len(problems) > 0 {
		t.Fatalf("problems: %v", problems)
	}
	if !slices.Contains(built.Resources, "s3://one-bucket/live/") || built.Accounts["444444444444"] == "" {
		t.Errorf("in prod the put step must lock and name its account: %v %v", built.Resources, built.Accounts)
	}
}

func TestBuildSkippedWriterOfTheSameLocationIsNotACollision(t *testing.T) {
	job, inv := whenFixture(
		spec.Step{Name: "put-a", Use: "s3-action", Do: "put", Group: "g", From: "in", To: "s3://shared/live/", When: `{cdn} == "yes"`},
		spec.Step{Name: "put-b", Use: "s3-action", Do: "put", Group: "g", From: "in", To: "s3://shared/live/", When: `{label} == "prod"`},
	)
	if _, problems := Build(job, inv, "staging", bothServices()); len(problems) > 0 {
		t.Errorf("the two writers never run for the same service, but: %v", problems)
	}
}

func TestBuildRefusesARunWhereEveryStepIsSkipped(t *testing.T) {
	job, inv := whenFixture(
		spec.Step{Name: "a", Use: "ecs-restart", Group: "g", When: `{label} == "prod"`},
		spec.Step{Name: "b", Use: "ecs-restart", Group: "g", When: `{env} == "other"`},
	)
	_, problems := Build(job, inv, "staging", bothServices())
	if want := `nothing would run: every step is skipped by its when for the selected services in environment "staging"`; !strings.Contains(problemMessages(problems), want) {
		t.Errorf("problems = %q, want %q", problemMessages(problems), want)
	}
}

func TestBuildReportsAWhenItCannotEvaluate(t *testing.T) {
	job, inv := whenFixture(spec.Step{Name: "a", Use: "ecs-restart", Group: "g", When: `{nope} == "x"`})
	_, problems := Build(job, inv, "staging", bothServices())
	if !strings.Contains(problemMessages(problems), `step "a" for service "one": when: unknown placeholder {nope}`) {
		t.Errorf("problems = %q", problemMessages(problems))
	}
}

// Review focus 5: a job without when plans as before.
func TestBuildWithoutWhenSkipsNothing(t *testing.T) {
	job, inv := taggedFixture()
	built, problems := Build(job, inv, "dev", Selection{"stack": {Services: map[string]string{"api": ""}}})
	if len(problems) > 0 || len(built.Skipped) != 0 {
		t.Errorf("skipped = %+v, problems = %v: a step without the matching block is not a skipped step", built.Skipped, problems)
	}
}

func needsOf(t *testing.T, step store.RunStep) []spec.Need {
	t.Helper()
	var needs []spec.Need
	if err := json.Unmarshal(step.Needs, &needs); err != nil {
		t.Fatal(err)
	}
	return needs
}

func stepNeeds(t *testing.T, built Built, name string) []string {
	t.Helper()
	for _, step := range built.Steps {
		if step.Name == name {
			var out []string
			for _, n := range needsOf(t, step) {
				out = append(out, n.Step+":"+n.Scope)
			}
			sort.Strings(out)
			return out
		}
	}
	t.Fatalf("no step %q in %v", name, built.Steps)
	return nil
}

// deploy, smoke (when prod, needs deploy), promote (needs smoke): in dev promote
// still waits for deploy.
func TestBuildKeptStepInheritsTheNeedsOfADroppedStepTransitively(t *testing.T) {
	cases := []struct {
		name         string
		smokeScope   string
		promoteScope string
		want         string
	}{
		{"step and step", "step", "step", "deploy:step"},
		{"service and service", "service", "service", "deploy:service"},
		{"service then step", "service", "step", "deploy:step"},
		{"step then service", "step", "service", "deploy:step"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			job, inv := whenFixture(
				spec.Step{Name: "deploy", Use: "ecs-restart", Group: "g"},
				spec.Step{Name: "smoke", Use: "ecs-restart", Group: "g", When: `{label} == "prod"`, Needs: []spec.Need{{Step: "deploy", Scope: tc.smokeScope}}},
				spec.Step{Name: "promote", Use: "ecs-restart", Group: "g", Needs: []spec.Need{{Step: "smoke", Scope: tc.promoteScope}}},
			)
			built, problems := Build(job, inv, "staging", bothServices())
			if len(problems) > 0 {
				t.Fatalf("problems: %v", problems)
			}
			if got := stepNeeds(t, built, "promote"); !slices.Equal(got, []string{tc.want}) {
				t.Errorf("needs of promote = %v, want [%s]", got, tc.want)
			}
		})
	}
}

func TestBuildInheritedNeedsAreDeduplicatedAndNeverSelf(t *testing.T) {
	job, inv := whenFixture(
		spec.Step{Name: "deploy", Use: "ecs-restart", Group: "g"},
		spec.Step{Name: "mid-a", Use: "ecs-restart", Group: "g", When: `{label} == "prod"`, Needs: []spec.Need{{Step: "deploy", Scope: "service"}}},
		spec.Step{Name: "mid-b", Use: "ecs-restart", Group: "g", When: `{label} == "prod"`, Needs: []spec.Need{{Step: "deploy", Scope: "step"}}},
		spec.Step{Name: "last", Use: "ecs-restart", Group: "g", Needs: []spec.Need{{Step: "mid-a", Scope: "service"}, {Step: "mid-b", Scope: "service"}, {Step: "deploy", Scope: "service"}}},
	)
	built, problems := Build(job, inv, "staging", bothServices())
	if len(problems) > 0 {
		t.Fatalf("problems: %v", problems)
	}
	// deploy is reached three ways; the strongest scope (step) wins and it is listed once.
	if got := stepNeeds(t, built, "last"); !slices.Equal(got, []string{"deploy:step"}) {
		t.Errorf("needs of last = %v", got)
	}
}

// serviceWorkFixture: one service with an ECS service, an env file and a toml
// whose source is in another account, so service-level locks and account needs
// show.
func serviceWorkFixture(steps ...spec.Step) (spec.Job, spec.Inventory) {
	job, inv := whenFixture(steps...)
	for _, name := range []string{"one", "two"} {
		for _, env := range []string{"staging", "prod"} {
			block := inv.Services[name].Environments[env]
			block.ECSService = ecsARN(name + "-" + env)
			block.EnvFiles = []spec.EnvFile{{Name: "env", Destination: "s3://cfg/" + env + "/" + name + ".env"}}
			block.Tomls = []spec.Toml{{Name: "app", Destination: "s3://cfg/" + env + "/" + name + ".toml", SourceAccount: "222222222222"}}
			inv.Services[name].Environments[env] = block
		}
	}
	return job, inv
}

func versionedBoth() Selection {
	return Selection{"g": {Version: "1.0.0", Services: map[string]string{"one": "", "two": ""}}}
}

// A job without when takes the service-level locks and accounts as before, also
// when no step of the group uses them.
func TestBuildWithoutWhenTakesTheServiceLevelWorkAsBefore(t *testing.T) {
	job, inv := serviceWorkFixture(spec.Step{Name: "check", Use: "verify", Group: "g", URL: "http://example.com"})
	built, problems := Build(job, inv, "staging", bothServices())
	if len(problems) > 0 {
		t.Fatalf("problems: %v", problems)
	}
	for _, lock := range []string{ecsARN("one-staging"), "s3://cfg/staging/one.env", "s3://cfg/staging/one.toml"} {
		if !slices.Contains(built.Resources, lock) {
			t.Errorf("resources %v lack %q", built.Resources, lock)
		}
	}
	if built.Accounts["222222222222"] == "" {
		t.Errorf("accounts = %v, want the toml source account", built.Accounts)
	}
}

// The service-level work follows the steps that use it: when every step that
// uses it is skipped for the service, the run takes none of it.
func TestBuildSkipsServiceLevelWorkWhenEveryStepThatUsesItIsSkipped(t *testing.T) {
	job, inv := serviceWorkFixture(
		spec.Step{Name: "check", Use: "verify", Group: "g", URL: "http://example.com"},
		spec.Step{Name: "config", Use: "copy-config", Group: "g", When: `{label} == "prod"`},
		spec.Step{Name: "roll", Use: "ecs-deploy", Group: "g", When: `{label} == "prod"`, Needs: []spec.Need{{Step: "config", Scope: "service"}}},
	)
	built, problems := Build(job, inv, "staging", versionedBoth())
	if len(problems) > 0 {
		t.Fatalf("problems: %v", problems)
	}
	if len(built.Resources) != 0 || len(built.Accounts) != 0 {
		t.Errorf("resources = %v, accounts = %v: nothing uses the ECS service or the config here", built.Resources, built.Accounts)
	}
	built, problems = Build(job, inv, "prod", versionedBoth())
	if len(problems) > 0 {
		t.Fatalf("problems: %v", problems)
	}
	for _, lock := range []string{ecsARN("one-prod"), "s3://cfg/prod/one.env", "s3://cfg/prod/one.toml"} {
		if !slices.Contains(built.Resources, lock) {
			t.Errorf("in prod resources %v lack %q", built.Resources, lock)
		}
	}
	if built.Accounts["222222222222"] == "" {
		t.Errorf("in prod accounts = %v", built.Accounts)
	}
}

// One step that uses the work and runs is enough to take it.
func TestBuildKeepsServiceLevelWorkWhenOneStepThatUsesItRuns(t *testing.T) {
	job, inv := serviceWorkFixture(
		spec.Step{Name: "config", Use: "copy-config", Group: "g", When: `{label} == "prod"`},
		spec.Step{Name: "restart", Use: "ecs-restart", Group: "g"},
	)
	built, problems := Build(job, inv, "staging", versionedBoth())
	if len(problems) > 0 {
		t.Fatalf("problems: %v", problems)
	}
	if !slices.Contains(built.Resources, ecsARN("one-staging")) {
		t.Errorf("resources %v lack the ECS service the restart uses", built.Resources)
	}
	if slices.Contains(built.Resources, "s3://cfg/staging/one.env") || built.Accounts["222222222222"] != "" {
		t.Errorf("resources %v accounts %v: the skipped copy-config must lock and name nothing", built.Resources, built.Accounts)
	}
}

// A step left out only by the block rule (no ec2 block) is not a skipped step,
// also when the step has a when; a when that is false is listed.
func TestBuildListsOnlyWhatTheWhenSkipped(t *testing.T) {
	job, inv := taggedFixture()
	job.Steps[0].When = `{service} == "jump"` // stop-box: ec2-action; api has no ec2 block
	job.Steps[1].When = `{service} == "api"`  // sleep: asg-action; jump has the block, but the when is false
	built, problems := Build(job, inv, "dev", Selection{"stack": {Services: map[string]string{"jump": "", "api": ""}}})
	if len(problems) > 0 {
		t.Fatalf("problems: %v", problems)
	}
	if len(built.Skipped) != 1 || built.Skipped[0].Step != "sleep" || !slices.Equal(built.Skipped[0].Services, []string{"jump"}) {
		t.Errorf("skipped = %+v, want only sleep for jump (stop-box for api is the block rule)", built.Skipped)
	}
}

// when meets retry and slack-message: a skipped step has no leg, so nothing of
// it is tried or counted, and a message after a skipped step still runs.
func TestBuildWhenWithRetryAndSlackMessage(t *testing.T) {
	job, inv := whenFixture(
		spec.Step{Name: "restart", Use: "ecs-restart", Group: "g"},
		spec.Step{Name: "check", Use: "verify", Group: "g", When: `{label} == "prod"`, Retry: &spec.Retry{Attempts: 3, Wait: spec.DefaultRetryWait}, Needs: []spec.Need{{Step: "restart", Scope: "step"}}},
		spec.Step{Name: "tell", Use: "slack-message", Group: "g", Channel: "#ops", Text: "{service} done", When: `{cdn} == "yes"`, Needs: []spec.Need{{Step: "check", Scope: "step"}}},
	)
	built, problems := Build(job, inv, "staging", bothServices())
	if len(problems) > 0 {
		t.Fatalf("problems: %v", problems)
	}
	var names []string
	for _, step := range built.Steps {
		names = append(names, step.Name)
	}
	if !slices.Equal(names, []string{"restart", "tell"}) {
		t.Fatalf("steps = %v, want the skipped retry step left out", names)
	}
	if got := legServices(built)["tell"]; !slices.Equal(got, []string{"one"}) {
		t.Errorf("tell legs = %v, want only the service where when holds", got)
	}
	if needs := stepNeeds(t, built, "tell"); !slices.Equal(needs, []string{"restart:step"}) {
		t.Errorf("tell needs = %v, want ordering through the skipped step", needs)
	}
	built, problems = Build(job, inv, "prod", bothServices())
	if len(problems) > 0 {
		t.Fatalf("problems: %v", problems)
	}
	for _, step := range built.Steps {
		if step.Name == "check" && step.RetryAttempts != 3 {
			t.Errorf("check retry attempts = %d, want 3", step.RetryAttempts)
		}
	}
}

func TestBuildGivesAnEventsRuleLegOnlyToServicesWithTheBlockWhereWhenHolds(t *testing.T) {
	job, inv := whenFixture(
		spec.Step{Name: "stop-cron", Use: "events-rule", Do: "disable", Group: "g", When: `{cdn} == "yes"`},
	)
	// "one" and "two" both have the block, but "two" fails the when; a third
	// service without the block never gets a leg, with or without the when.
	for name, service := range inv.Services {
		for env, block := range service.Environments {
			block.Events = &spec.TagSelector{Region: "eu-west-1", Tags: map[string]string{"Role": "nightly"}}
			service.Environments[env] = block
		}
		inv.Services[name] = service
	}
	inv.Services["three"] = spec.Service{Name: "three", Environments: map[string]spec.ServiceEnv{
		"staging": {Vars: map[string]string{"cdn": "yes"}}, "prod": {Vars: map[string]string{"cdn": "yes"}},
	}}
	job.Groups[0].Services = []string{"one", "two", "three"}
	selection := Selection{"g": {Services: map[string]string{"one": "", "two": "", "three": ""}}}
	built, problems := Build(job, inv, "staging", selection)
	if len(problems) > 0 {
		t.Fatalf("problems: %v", problems)
	}
	if got := legServices(built)["stop-cron"]; !slices.Equal(got, []string{"one"}) {
		t.Errorf("legs = %v, want only one", got)
	}
	if len(built.Skipped) != 1 || !slices.Equal(built.Skipped[0].Services, []string{"two"}) {
		t.Errorf("skipped = %+v, want two only: three has no block, so it is not a skipped step", built.Skipped)
	}
}
