package engine

import (
	"slices"
	"strings"
	"testing"

	"github.com/rcss-labs/yumdrake/internal/spec"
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
	if string(built.Steps[1].Needs) != "[]" {
		t.Errorf("a need on the skipped step was kept: %s", built.Steps[1].Needs)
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
