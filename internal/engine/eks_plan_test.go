package engine

import (
	"slices"
	"strings"
	"testing"

	"github.com/rcss-labs/yumdrake/internal/spec"
)

// eksPlanFixture is a group of two services whose one eks step names the node
// group (or add-on) through nameTemplate, so a placeholder decides whether the
// services share it.
func eksPlanFixture(use, nameTemplate string) (spec.Job, spec.Inventory, Selection) {
	inv := spec.Inventory{
		Environments: []spec.Environment{{Name: "dev", Label: "nonprod", AWSAccount: testAccount}},
		Services: map[string]spec.Service{
			"site": {Name: "site", Environments: map[string]spec.ServiceEnv{"dev": {}}},
			"docs": {Name: "docs", Environments: map[string]spec.ServiceEnv{"dev": {}}},
		},
	}
	step := spec.Step{Name: "roll", Use: use, Group: "fe", RunIn: "ai-use1", EKS: &spec.EKSStep{Cluster: "prod-1"}}
	switch use {
	case spec.ActionEKSNodegroup:
		step.Do = spec.EKSScale
		step.Desired = "3"
		step.EKS.Nodegroup = nameTemplate
	case spec.ActionEKSAddon:
		step.EKS.Addon = nameTemplate
		step.EKS.Version = "v1.18.3-eksbuild.1"
	}
	job := spec.Job{
		ID: "clusters", Labels: []string{"nonprod"},
		Groups: []spec.Group{{ID: "fe", Services: []string{"site", "docs"}}},
		Steps:  []spec.Step{step},
	}
	return job, inv, Selection{"fe": {Services: map[string]string{"site": "", "docs": ""}}}
}

func TestBuildLocksTheNodeGroupOrAddOfAnEKSStep(t *testing.T) {
	cases := []struct{ use, kind string }{{spec.ActionEKSNodegroup, "nodegroup"}, {spec.ActionEKSAddon, "addon"}}
	for _, tc := range cases {
		job, inv, sel := eksPlanFixture(tc.use, "{service}-x")
		built, problems := Build(job, inv, "dev", sel)
		if len(problems) > 0 {
			t.Fatalf("%s: problems = %v", tc.use, problems)
		}
		for _, service := range []string{"site", "docs"} {
			want := "eks:" + testAccount + ":prod-1:" + tc.kind + "/" + service + "-x"
			if !slices.Contains(built.Resources, want) || !slices.Contains(built.StepResources["roll"], want) {
				t.Errorf("%s: resources = %v, step resources = %v, want %q", tc.use, built.Resources, built.StepResources, want)
			}
		}
	}
}

// Two services of one step that name the same node group or add-on would
// change it twice at once; refused whatever max_parallel says.
func TestBuildRefusesTwoServicesChangingOneNodeGroupOrAddon(t *testing.T) {
	cases := []struct{ use, want string }{
		{spec.ActionEKSNodegroup, `services "docs" and "site" change the same node group in step "roll": one node group takes one change at a time`},
		{spec.ActionEKSAddon, `services "docs" and "site" change the same add-on in step "roll": one add-on takes one change at a time`},
	}
	for _, tc := range cases {
		for _, maxParallel := range []int{0, 1, 2} {
			job, inv, sel := eksPlanFixture(tc.use, "shared")
			job.Steps[0].MaxParallel = maxParallel
			_, problems := Build(job, inv, "dev", sel)
			if !strings.Contains(problems.Error(), tc.want) {
				t.Errorf("%s max_parallel %d: problems = %v, want %q", tc.use, maxParallel, problems, tc.want)
			}
		}
	}
}
