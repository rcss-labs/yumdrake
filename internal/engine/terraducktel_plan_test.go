package engine

import (
	"slices"
	"strings"
	"testing"

	"github.com/rcss-labs/yumdrake/internal/spec"
)

func terraDuckTelPlanFixture(workspace spec.TerraDuckTelWorkspace, use string) (spec.Job, spec.Inventory, Selection) {
	inv := spec.Inventory{
		Environments: []spec.Environment{{Name: "dev", Label: "nonprod", AWSAccount: testAccount}},
		Services: map[string]spec.Service{
			"site": {Name: "site", Environments: map[string]spec.ServiceEnv{"dev": {}}},
			"docs": {Name: "docs", Environments: map[string]spec.ServiceEnv{"dev": {}}},
		},
	}
	job := spec.Job{
		ID: "infra", Labels: []string{"nonprod"},
		Groups: []spec.Group{{ID: "fe", Services: []string{"site", "docs"}}},
		Steps: []spec.Step{{Name: "apply-net", Use: use, Group: "fe", TerraDuckTel: &spec.TerraDuckTelStep{
			Connection: "main", Workspace: workspace,
		}, Approvers: &spec.Approvers{Groups: []string{"platform"}}}},
	}
	return job, inv, Selection{"fe": {Services: map[string]string{"site": "", "docs": ""}}}
}

// A terraducktel-apply takes the lock of its workspace.
func TestBuildLocksTheWorkspaceOfATerraDuckTelApply(t *testing.T) {
	job, inv, sel := terraDuckTelPlanFixture(spec.TerraDuckTelWorkspace{Name: "net-{service}"}, spec.UseTerraDuckTelApply)
	built, problems := Build(job, inv, "dev", sel)
	if len(problems) > 0 {
		t.Fatalf("problems = %v", problems)
	}
	for _, want := range []string{"terraducktel:main:name=net-site", "terraducktel:main:name=net-docs"} {
		if !slices.Contains(built.Resources, want) {
			t.Errorf("resources = %v, want %q", built.Resources, want)
		}
		if !slices.Contains(built.StepResources["apply-net"], want) {
			t.Errorf("step resources = %v, want %q", built.StepResources, want)
		}
	}
}

// A plan or a drift check changes nothing, so it takes no lock.
func TestBuildLocksNothingForATerraDuckTelPlanOrDrift(t *testing.T) {
	for _, use := range []string{spec.UseTerraDuckTelPlan, spec.UseTerraDuckTelDrift} {
		job, inv, sel := terraDuckTelPlanFixture(spec.TerraDuckTelWorkspace{Name: "net"}, use)
		built, problems := Build(job, inv, "dev", sel)
		if len(problems) > 0 {
			t.Fatalf("%s: problems = %v", use, problems)
		}
		for _, resource := range built.Resources {
			if strings.HasPrefix(resource, "terraducktel:") {
				t.Errorf("%s took lock %q", use, resource)
			}
		}
	}
}

// Two services of one apply step that name the same workspace would apply it
// twice at once; refused whatever max_parallel says.
func TestBuildRefusesTwoServicesApplyingOneWorkspace(t *testing.T) {
	for _, workspace := range []spec.TerraDuckTelWorkspace{
		{Name: "net"},
		{Tags: map[string]string{"team": "payments"}},
	} {
		for _, maxParallel := range []int{0, 1, 2} {
			job, inv, sel := terraDuckTelPlanFixture(workspace, spec.UseTerraDuckTelApply)
			job.Steps[0].MaxParallel = maxParallel
			_, problems := Build(job, inv, "dev", sel)
			want := `services "docs" and "site" apply the same workspace in step "apply-net"`
			if !strings.Contains(problems.Error(), want) {
				t.Errorf("workspace %+v, max_parallel %d: problems = %v, want %q", workspace, maxParallel, problems, want)
			}
		}
	}
}

func twoApplySteps(needs func(first, second *spec.Step, middle *spec.Step)) (spec.Job, spec.Inventory, Selection) {
	job, inv, sel := terraDuckTelPlanFixture(spec.TerraDuckTelWorkspace{Name: "net-{service}"}, spec.UseTerraDuckTelApply)
	first := job.Steps[0]
	second := first
	second.Name = "apply-net-again"
	middle := spec.Step{Name: "check", Use: spec.UseTerraDuckTelPlan, Group: "fe", TerraDuckTel: &spec.TerraDuckTelStep{
		Connection: "main", Workspace: spec.TerraDuckTelWorkspace{Name: "other"}}}
	needs(&first, &second, &middle)
	job.Steps = []spec.Step{first, second, middle}
	return job, inv, sel
}

// Two apply steps of one workspace without an order between them would apply
// it twice at once, even though each step takes one service per workspace.
func TestBuildRefusesTwoApplyStepsOfOneWorkspaceWithoutNeeds(t *testing.T) {
	job, inv, sel := twoApplySteps(func(_, _, _ *spec.Step) {})
	_, problems := Build(job, inv, "dev", sel)
	want := `steps "apply-net" and "apply-net-again" apply the same workspace`
	if !strings.Contains(problems.Error(), want) {
		t.Fatalf("problems = %v, want %q", problems, want)
	}
}

func TestBuildAllowsTwoApplyStepsOfOneWorkspaceWhenOneNeedsTheOther(t *testing.T) {
	for name, wire := range map[string]func(first, second, middle *spec.Step){
		"directly": func(_, second, _ *spec.Step) {
			second.Needs = []spec.Need{{Step: "apply-net", Scope: "step"}}
		},
		"through another step": func(_, second, middle *spec.Step) {
			middle.Needs = []spec.Need{{Step: "apply-net", Scope: "step"}}
			second.Needs = []spec.Need{{Step: "check", Scope: "step"}}
		},
	} {
		job, inv, sel := twoApplySteps(wire)
		if _, problems := Build(job, inv, "dev", sel); len(problems) > 0 {
			t.Errorf("%s: problems = %v", name, problems)
		}
	}
}
