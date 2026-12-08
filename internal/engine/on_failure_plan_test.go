package engine

import (
	"slices"
	"testing"

	"github.com/rcss-labs/yumdrake/internal/spec"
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
