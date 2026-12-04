package engine

import (
	"slices"
	"testing"

	"github.com/rcss-labs/yumdrake/internal/spec"
	"github.com/rcss-labs/yumdrake/internal/store"
)

// failureFixture is a job with a deploy group "api" and a group "cron" that
// only the failure steps use. The failure steps are an events-rule enable on
// the cron service and a slack message on the api group.
func failureFixture() (spec.Job, spec.Inventory) {
	inv := spec.Inventory{
		Environments: []spec.Environment{{Name: "dev", Label: "nonprod", AWSAccount: testAccount}},
		Services:     map[string]spec.Service{},
	}
	inv.Services["api"] = spec.Service{Name: "api", Environments: map[string]spec.ServiceEnv{"dev": {ECSService: ecsARN("api-dev")}}}
	inv.Services["cron"] = spec.Service{Name: "cron", Environments: map[string]spec.ServiceEnv{"dev": {
		Events: &spec.TagSelector{Region: "eu-central-1", Tags: map[string]string{"Role": "nightly"}},
	}}}
	job := spec.Job{
		ID: "release", Labels: []string{"nonprod"},
		Groups: []spec.Group{{ID: "api", Services: []string{"api"}}, {ID: "schedulers", Services: []string{"cron"}}},
		Steps: []spec.Step{
			{Name: "stop-cron", Use: "events-rule", Do: "disable", Group: "schedulers"},
			{Name: "deploy-api", Use: "ecs-restart", Group: "api"},
		},
		OnFailure: &spec.OnFailure{Steps: []spec.Step{
			{Name: "start-cron-again", Use: "events-rule", Do: "enable", Group: "schedulers", OnFailure: true},
			{Name: "tell-oncall", Use: "slack-message", Group: "api", Channel: "#oncall", Text: "failed {service}", OnFailure: true,
				Needs: []spec.Need{{Step: "start-cron-again", Scope: "step"}}},
		}},
	}
	return job, inv
}

func failureSelection() Selection {
	return Selection{"api": {Services: map[string]string{"api": ""}}, "schedulers": {Services: map[string]string{"cron": ""}}}
}

func TestBuildPlansFailureStepsHeldBackAfterTheOrdinaryOnes(t *testing.T) {
	job, inv := failureFixture()
	built, problems := Build(job, inv, "dev", failureSelection())
	if len(problems) != 0 {
		t.Fatalf("problems: %v", problems)
	}
	var names, held []string
	for _, step := range built.Steps {
		names = append(names, step.Name)
		if step.Phase == store.PhaseOnFailure {
			held = append(held, step.Name)
		}
	}
	if !slices.Equal(names, []string{"stop-cron", "deploy-api", "start-cron-again", "tell-oncall"}) {
		t.Errorf("steps = %v, want the ordinary steps then the failure steps", names)
	}
	if !slices.Equal(held, []string{"start-cron-again", "tell-oncall"}) {
		t.Errorf("held back = %v", held)
	}
	for _, leg := range built.Legs[1:] {
		if leg.State != "pending" {
			t.Errorf("leg %+v must start pending: failure legs are released by the engine", leg)
		}
	}
	if built.Steps[3].Needs == nil || string(built.Steps[3].Needs) == "[]" {
		t.Errorf("tell-oncall must keep its need on start-cron-again, got %s", built.Steps[3].Needs)
	}
}

func TestBuildLeavesOutAFailureStepWhoseGroupHasNoSelectedService(t *testing.T) {
	job, inv := failureFixture()
	built, problems := Build(job, inv, "dev", Selection{"api": {Services: map[string]string{"api": ""}}})
	if len(problems) != 0 {
		t.Fatalf("problems: %v", problems)
	}
	var names []string
	for _, step := range built.Steps {
		names = append(names, step.Name)
	}
	// start-cron-again is for the schedulers group, which is not selected; the need
	// of tell-oncall on it goes with it.
	if !slices.Equal(names, []string{"deploy-api", "tell-oncall"}) {
		t.Errorf("steps = %v", names)
	}
	if string(built.Steps[1].Needs) != "[]" {
		t.Errorf("needs of tell-oncall = %s, want none", built.Steps[1].Needs)
	}
}

func TestBuildFailureStepsTakeTheirLocksAndPartOfThePlanChecks(t *testing.T) {
	job, inv := failureFixture()
	job.Steps = []spec.Step{{Name: "deploy-api", Use: "ecs-restart", Group: "api"}}
	job.OnFailure.Steps = job.OnFailure.Steps[:1] // only start-cron-again, which locks the rules
	built, problems := Build(job, inv, "dev", failureSelection())
	if len(problems) != 0 {
		t.Fatalf("problems: %v", problems)
	}
	want := "events:" + testAccount + ":eu-central-1:default:Role=nightly"
	if !slices.Contains(built.Resources, want) {
		t.Errorf("resources %v lack %q: the failure step's lock is part of the run's", built.Resources, want)
	}
}

func TestBuildFailureStepNamesAnotherAccountLikeAnOrdinaryStep(t *testing.T) {
	job, inv := failureFixture()
	job.OnFailure.Steps = []spec.Step{{Name: "clean", Use: "s3-action", Do: "delete", Group: "api", Target: "s3://bucket/old/", Account: "999988887777", OnFailure: true}}
	built, problems := Build(job, inv, "dev", failureSelection())
	if len(problems) != 0 {
		t.Fatalf("problems: %v", problems)
	}
	if built.Accounts["999988887777"] == "" {
		t.Errorf("accounts = %v, want the failure step's account", built.Accounts)
	}
	if !slices.Contains(built.Resources, "s3://bucket/old/") {
		t.Errorf("resources = %v", built.Resources)
	}
	changes, err := ForeignChangesOf(job, inv, "dev", failureSelection())
	if err != nil {
		t.Fatalf("ForeignChangesOf: %v", err)
	}
	if len(changes) != 1 || changes[0].Account != "999988887777" || !slices.Equal(changes[0].Steps, []string{"clean"}) {
		t.Errorf("foreign changes = %+v: a cross-account failure step must trigger the same rule as an ordinary one", changes)
	}
}

func TestBuildFailureStepWhoseWhenIsFalseHasNoLegAndDoesNotCountAsRunning(t *testing.T) {
	job, inv := failureFixture()
	job.Steps = []spec.Step{{Name: "deploy-api", Use: "ecs-restart", Group: "api"}}
	job.OnFailure.Steps = []spec.Step{{Name: "tell-oncall", Use: "slack-message", Group: "api", Channel: "#x", Text: "t", When: `{label} == "prod"`, OnFailure: true}}
	built, problems := Build(job, inv, "dev", Selection{"api": {Services: map[string]string{"api": ""}}})
	if len(problems) != 0 {
		t.Fatalf("problems: %v", problems)
	}
	if len(built.Steps) != 1 || built.Steps[0].Name != "deploy-api" {
		t.Errorf("steps = %+v", built.Steps)
	}
	// The ordinary step is skipped for the service: nothing would run, even
	// though a failure step could.
	job.Steps[0].When = `{label} == "prod"`
	job.OnFailure.Steps[0].When = ""
	_, problems = Build(job, inv, "dev", Selection{"api": {Services: map[string]string{"api": ""}}})
	if len(problems) == 0 {
		t.Error("a run whose ordinary steps are all skipped must be refused even when a failure step has a leg")
	}
}

func TestBuildJobWithoutOnFailureHasOnlyOrdinaryPhaseSteps(t *testing.T) {
	job, inv := fixture()
	built, problems := Build(job, inv, "staging", fullSelection())
	if len(problems) != 0 {
		t.Fatalf("problems: %v", problems)
	}
	for _, step := range built.Steps {
		if step.Phase != "" && step.Phase != store.PhaseRun {
			t.Errorf("step %s has phase %q", step.Name, step.Phase)
		}
	}
}
