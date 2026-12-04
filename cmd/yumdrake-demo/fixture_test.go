package main

import (
	"path/filepath"
	"slices"
	"testing"

	"github.com/rcss-labs/yumdrake/internal/spec"
	"github.com/rcss-labs/yumdrake/test/awstest"
)

// demoDir is the sample inventory and jobs the demo serves; the image copies them to /demo/platform.
const demoDir = "../../deploy/compose/demo/platform"

// TestDemoFixtureIsValid runs the check `yumdrake validate` runs, so a sample
// that the product would reject cannot be committed.
func TestDemoFixtureIsValid(t *testing.T) {
	jobs, err := filepath.Glob(filepath.Join(demoDir, "jobs", "*.yaml"))
	if err != nil || len(jobs) == 0 {
		t.Fatalf("job files = %v, %v; want at least one", jobs, err)
	}
	featureFiles, err := filepath.Glob(filepath.Join(demoDir, "jobs", "features", "*.yaml"))
	if err != nil || len(featureFiles) != len(featureJobs) {
		t.Fatalf("feature job files = %v, %v; want the %d of featureJobs", featureFiles, err, len(featureJobs))
	}
	jobs = append(jobs, featureFiles...)
	inventory, loaded, problems := spec.LoadDir(demoDir, jobs)
	for _, problem := range problems {
		t.Errorf("problem: %v", spec.Problems{problem}.Error())
	}
	if len(problems) > 0 {
		return
	}
	if got := len(inventory.Environments); got != len(demoEnvironments) {
		t.Errorf("environments = %d, want %d (demoEnvironments)", got, len(demoEnvironments))
	}
	for _, env := range inventory.Environments {
		if !slices.ContainsFunc(demoEnvironments, func(want awstest.EnvironmentSpec) bool {
			return want.Name == env.Name && want.Label == env.Label && want.Account == env.AWSAccount
		}) {
			t.Errorf("environment %+v is not one the demo seeds into its local AWS (demoEnvironments)", env)
		}
	}
	// The ECS services are the ones the local AWS is seeded with; the frontend has no ECS service.
	var ecsServices, frontends []string
	for name, service := range inventory.Services {
		if service.Environments["dev"].HasECS() {
			ecsServices = append(ecsServices, name)
		} else {
			frontends = append(frontends, name)
		}
	}
	slices.Sort(ecsServices)
	slices.Sort(frontends)
	wantECS := slices.Sorted(slices.Values(append([]string{"batch"}, awstest.Services...))) // batch: see features.go
	if !slices.Equal(ecsServices, wantECS) {
		t.Errorf("ECS services = %v, want the %v the local AWS is seeded with", ecsServices, wantECS)
	}
	if !slices.Equal(frontends, []string{"site", "toolbox"}) {
		t.Errorf("services without ECS = %v, want [site toolbox] (see frontend.go and features.go)", frontends)
	}
	if len(loaded) != len(jobs) {
		t.Errorf("loaded jobs = %d, want %d", len(loaded), len(jobs))
	}
}
