package engine

import (
	"slices"
	"testing"

	"github.com/rcss-labs/yumdrake/internal/spec"
)

// healthFixture: service "one" has a health block in staging, service "two"
// has none; both have an ECS service.
func healthFixture(steps ...spec.Step) (spec.Job, spec.Inventory) {
	job, inv := serviceWorkFixture(steps...)
	for _, env := range []string{"staging", "prod"} {
		one := inv.Services["one"].Environments[env]
		one.Health = &spec.HealthBlock{URL: "https://{bucket}.example.com/health"}
		inv.Services["one"].Environments[env] = one
	}
	return job, inv
}

func TestBuildMakesALegForAHealthStepOnlyForServicesWithTheBlock(t *testing.T) {
	job, inv := healthFixture(spec.Step{Name: "check", Use: "verify", Group: "g", Health: true})
	built, problems := Build(job, inv, "staging", bothServices())
	if len(problems) > 0 {
		t.Fatalf("problems: %v", problems)
	}
	if got := legServices(built)["check"]; !slices.Equal(got, []string{"one"}) {
		t.Errorf("legs of check = %v, want only the service with the block", got)
	}
	if len(built.Skipped) != 0 {
		t.Errorf("a service without the block is not a skipped step: %v", built.Skipped)
	}
}

func TestBuildHealthStepWithAWhenSkipsOnlyWhereTheBlockIsAndWhenIsFalse(t *testing.T) {
	job, inv := healthFixture(
		spec.Step{Name: "restart", Use: "ecs-restart", Group: "g"},
		spec.Step{Name: "check", Use: "verify", Group: "g", Health: true, When: `{label} == "prod"`, Needs: []spec.Need{{Step: "restart", Scope: "service"}}},
	)
	built, problems := Build(job, inv, "staging", bothServices())
	if len(problems) > 0 {
		t.Fatalf("problems: %v", problems)
	}
	if got := legServices(built)["check"]; len(got) != 0 {
		t.Errorf("legs = %v, when is false in staging", got)
	}
	if len(built.Skipped) != 1 || !slices.Equal(built.Skipped[0].Services, []string{"one"}) {
		t.Errorf("skipped = %+v, want one entry for the service that has the block, none for the one without", built.Skipped)
	}
}
