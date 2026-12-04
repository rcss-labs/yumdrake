package engine

import (
	"slices"
	"testing"

	"github.com/rcss-labs/yumdrake/internal/spec"
)

func TestBuildEventsRuleLegsOnlyForServicesWithTheBlockAndLocksTheSelector(t *testing.T) {
	inv := spec.Inventory{
		Environments: []spec.Environment{{Name: "dev", Label: "nonprod", AWSAccount: testAccount}},
		Services:     map[string]spec.Service{},
	}
	inv.Services["cron"] = spec.Service{Name: "cron", Environments: map[string]spec.ServiceEnv{"dev": {
		Events: &spec.TagSelector{Region: "eu-central-1", Tags: map[string]string{"Role": "nightly"}, Bus: "custom-bus"},
	}}}
	inv.Services["api"] = spec.Service{Name: "api", Environments: map[string]spec.ServiceEnv{"dev": {ECSService: ecsARN("api-dev")}}}
	job := spec.Job{
		ID: "pause", Labels: []string{"nonprod"},
		Groups: []spec.Group{{ID: "stack", Services: []string{"cron", "api"}}},
		Steps:  []spec.Step{{Name: "stop-cron", Use: "events-rule", Do: "disable", Group: "stack"}},
	}
	built, problems := Build(job, inv, "dev", Selection{"stack": {Services: map[string]string{"cron": "", "api": ""}}})
	if len(problems) != 0 {
		t.Fatalf("problems: %v", problems)
	}
	var legs []string
	for _, leg := range built.Legs[1:] {
		legs = append(legs, leg.Service)
	}
	if !slices.Equal(legs, []string{"cron"}) {
		t.Errorf("legs = %v, want only the service with the events block", legs)
	}
	want := "events:" + testAccount + ":eu-central-1:custom-bus:Role=nightly"
	if !slices.Contains(built.Resources, want) {
		t.Errorf("resources %v lack %q", built.Resources, want)
	}
}
