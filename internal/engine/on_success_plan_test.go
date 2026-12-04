package engine

import (
	"slices"
	"testing"

	"github.com/rcss-labs/yumdrake/internal/spec"
	"github.com/rcss-labs/yumdrake/internal/store"
)

// afterFixture is failureFixture with on_success and always blocks: the cron
// service's group has an always step, the api group an on_success one.
func afterFixture() (spec.Job, spec.Inventory) {
	job, inv := failureFixture()
	job.OnSuccess = &spec.StepBlock{Steps: []spec.Step{
		{Name: "tell-team", Use: "slack-message", Group: "api", Channel: "#deploys", Text: "{service} is live", OnSuccess: true},
	}}
	job.Always = &spec.StepBlock{Steps: []spec.Step{
		{Name: "start-cron-always", Use: "events-rule", Do: "enable", Group: "schedulers", Always: true},
	}}
	return job, inv
}

func TestBuildPlansEveryPhaseHeldBackInOrderAndMarksTheManifest(t *testing.T) {
	job, inv := afterFixture()
	built, problems := Build(job, inv, "dev", failureSelection())
	if len(problems) != 0 {
		t.Fatalf("problems: %v", problems)
	}
	var names []string
	phases := map[string]string{}
	for _, step := range built.Steps {
		names = append(names, step.Name)
		phases[step.Name] = step.Phase
	}
	want := []string{"stop-cron", "deploy-api", "start-cron-again", "tell-oncall", "tell-team", "start-cron-always"}
	if !slices.Equal(names, want) {
		t.Fatalf("steps = %v, want the ordinary steps, then on_failure, on_success and always", names)
	}
	for name, phase := range map[string]string{
		"stop-cron": store.PhaseRun, "deploy-api": store.PhaseRun, "start-cron-again": store.PhaseOnFailure,
		"tell-oncall": store.PhaseOnFailure, "tell-team": store.PhaseOnSuccess, "start-cron-always": store.PhaseAlways,
	} {
		if phases[name] != phase {
			t.Errorf("step %s is in phase %q, want %q", name, phases[name], phase)
		}
	}
	for _, leg := range built.Legs[1:] {
		if leg.State != "pending" {
			t.Errorf("leg %+v must start pending: legs after the run are released by the engine", leg)
		}
	}
}

func TestBuildLeavesOutAnAlwaysStepWhoseGroupHasNoSelectedService(t *testing.T) {
	job, inv := afterFixture()
	built, problems := Build(job, inv, "dev", Selection{"api": {Services: map[string]string{"api": ""}}})
	if len(problems) != 0 {
		t.Fatalf("problems: %v", problems)
	}
	for _, step := range built.Steps {
		if step.Name == "start-cron-always" {
			t.Errorf("the always step of a group nobody selected is in the plan: %+v", built.Steps)
		}
	}
}

func TestBuildAfterStepsTakeTheirLocksAndAccounts(t *testing.T) {
	job, inv := afterFixture()
	job.Steps = []spec.Step{{Name: "deploy-api", Use: "ecs-restart", Group: "api"}}
	job.OnFailure = nil
	job.OnSuccess.Steps = []spec.Step{{Name: "clean", Use: "s3-action", Do: "delete", Group: "api", Target: "s3://bucket/old/", Account: "999988887777", OnSuccess: true}}
	built, problems := Build(job, inv, "dev", failureSelection())
	if len(problems) != 0 {
		t.Fatalf("problems: %v", problems)
	}
	if built.Accounts["999988887777"] == "" || !slices.Contains(built.Resources, "s3://bucket/old/") {
		t.Errorf("accounts %v, resources %v: an on_success step's lock and account are part of the run's", built.Accounts, built.Resources)
	}
	want := "events:" + testAccount + ":eu-central-1:default:Role=nightly"
	if !slices.Contains(built.Resources, want) {
		t.Errorf("resources %v lack %q: the always step's lock", built.Resources, want)
	}
}
