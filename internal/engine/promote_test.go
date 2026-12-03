package engine

import (
	"slices"
	"testing"

	"github.com/rcss-labs/yumdrake/internal/spec"
)

func promoteFixture() (spec.Job, spec.Inventory) {
	repo := "123456789012.dkr.ecr.eu-west-1.amazonaws.com/apps/api"
	inv := spec.Inventory{
		Environments: []spec.Environment{{Name: "prod", Label: "prod", AWSAccount: testAccount}},
		Services: map[string]spec.Service{"api": {Name: "api", Environments: map[string]spec.ServiceEnv{"prod": {
			ECSService: ecsARN("api"), ECRRepository: repo, Vars: map[string]string{"build_account": "555566667777"},
		}}}},
	}
	job := spec.Job{
		ID: "promote", Labels: []string{"prod"},
		Groups: []spec.Group{{ID: "backends", Services: []string{"api"}}},
		Steps: []spec.Step{
			{Name: "promote", Use: "ecr-promote", Group: "backends", From: "apps/{service}", FromAccount: "{build_account}", Tag: "stable"},
			{Name: "deploy", Use: "ecs-deploy", Group: "backends", Needs: []spec.Need{{Step: "promote", Scope: "step"}}},
		},
	}
	return job, inv
}

// Two runs promoting the same version into one repository would race for its
// tag; so would a run that moves "stable" while another does.
func TestBuildLocksTheTagsAPromoteWrites(t *testing.T) {
	job, inv := promoteFixture()
	built, problems := Build(job, inv, "prod", Selection{"backends": {Version: "1.4.2", Services: map[string]string{"api": ""}}})
	if len(problems) > 0 {
		t.Fatalf("problems: %v", problems)
	}
	for _, want := range []string{
		"ecr:123456789012:eu-west-1:apps/api:1.4.2",
		"ecr:123456789012:eu-west-1:apps/api:stable",
	} {
		if !slices.Contains(built.Resources, want) {
			t.Errorf("resources %v lack %q", built.Resources, want)
		}
	}
	if !slices.Contains(built.Resources, ecsARN("api")) {
		t.Errorf("the deploy's own lock is kept: %v", built.Resources)
	}
}

func TestBuildRefusesAPromoteFromAnAccountThatMustBeConnected(t *testing.T) {
	job, inv := promoteFixture()
	built, problems := Build(job, inv, "prod", Selection{"backends": {Version: "1.4.2", Services: map[string]string{"api": ""}}})
	if len(problems) > 0 {
		t.Fatalf("problems: %v", problems)
	}
	if why := built.Accounts["555566667777"]; why != "from_account of step promote" {
		t.Errorf("accounts = %v: the source account must be listed, so an account that is not connected refuses the run", built.Accounts)
	}
}

func TestBuildWithoutAnExtraTagLocksTheVersionTagOnly(t *testing.T) {
	job, inv := promoteFixture()
	job.Steps[0].Tag = ""
	built, _ := Build(job, inv, "prod", Selection{"backends": {Version: "1.4.2", Services: map[string]string{"api": ""}}})
	var tags []string
	for _, resource := range built.Resources {
		if len(resource) > 4 && resource[:4] == "ecr:" {
			tags = append(tags, resource)
		}
	}
	if !slices.Equal(tags, []string{"ecr:123456789012:eu-west-1:apps/api:1.4.2"}) {
		t.Errorf("ecr locks = %v", tags)
	}
}
