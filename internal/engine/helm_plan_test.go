package engine

import (
	"slices"
	"strings"
	"testing"

	"github.com/rcss-labs/yumdrake/internal/spec"
)

func helmPlanFixture(use, release string) (spec.Job, spec.Inventory, Selection) {
	inv := spec.Inventory{
		Environments: []spec.Environment{{Name: "dev", Label: "nonprod", AWSAccount: testAccount}},
		Services: map[string]spec.Service{
			"site": {Name: "site", Environments: map[string]spec.ServiceEnv{"dev": {}}},
			"docs": {Name: "docs", Environments: map[string]spec.ServiceEnv{"dev": {}}},
		},
	}
	job := spec.Job{
		ID: "charts", Labels: []string{"nonprod"},
		Groups: []spec.Group{{ID: "fe", Services: []string{"site", "docs"}}},
		Steps: []spec.Step{{Name: "roll", Use: use, Group: "fe", RunIn: "ai-use1", Helm: &spec.HelmStep{
			Cluster: "prod-eks", Namespace: "web", Release: release,
			Chart: "oci://example.com/charts/web", Version: "1.4.2",
		}}},
	}
	return job, inv, Selection{"fe": {Services: map[string]string{"site": "", "docs": ""}}}
}

// A helm step that changes its release takes the lock of that release.
func TestBuildLocksTheReleaseOfAHelmUpgrade(t *testing.T) {
	for _, use := range []string{spec.ActionHelmUpgrade, spec.ActionHelmRollback, spec.ActionHelmUninstall} {
		job, inv, sel := helmPlanFixture(use, "web-{service}")
		built, problems := Build(job, inv, "dev", sel)
		if len(problems) > 0 {
			t.Fatalf("%s: problems = %v", use, problems)
		}
		for _, service := range []string{"site", "docs"} {
			want := "helm:" + testAccount + ":ai-use1:prod-eks:web/web-" + service
			if !slices.Contains(built.Resources, want) || !slices.Contains(built.StepResources["roll"], want) {
				t.Errorf("%s: resources = %v, step resources = %v, want %q", use, built.Resources, built.StepResources, want)
			}
		}
	}
}

// A diff changes nothing, so it takes no lock.
func TestBuildLocksNothingForAHelmDiff(t *testing.T) {
	job, inv, sel := helmPlanFixture(spec.ActionHelmDiff, "web")
	built, problems := Build(job, inv, "dev", sel)
	if len(problems) > 0 {
		t.Fatalf("problems = %v", problems)
	}
	for _, resource := range built.Resources {
		if strings.HasPrefix(resource, "helm:") {
			t.Errorf("a helm-diff took lock %q", resource)
		}
	}
}

// Two services of one step that name the same release would change it twice
// at once; refused whatever max_parallel says.
func TestBuildRefusesTwoServicesChangingOneRelease(t *testing.T) {
	for _, maxParallel := range []int{0, 1, 2} {
		job, inv, sel := helmPlanFixture(spec.ActionHelmUpgrade, "web")
		job.Steps[0].MaxParallel = maxParallel
		_, problems := Build(job, inv, "dev", sel)
		want := `services "docs" and "site" change the same release in step "roll"`
		if !strings.Contains(problems.Error(), want) {
			t.Errorf("max_parallel %d: problems = %v, want %q", maxParallel, problems, want)
		}
	}
}
