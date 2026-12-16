package versions_test

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"
	"testing"

	"github.com/rcss-labs/yumdrake/internal/spec"
	"github.com/rcss-labs/yumdrake/internal/versions"
)

func configBranchInventory() (spec.Job, spec.Inventory) {
	env := func(sources ...string) spec.ServiceEnv {
		var files []spec.EnvFile
		for i, source := range sources {
			files = append(files, spec.EnvFile{Name: string(rune('a' + i)), Source: source, Destination: "s3://b/x"})
		}
		return spec.ServiceEnv{EnvFiles: files}
	}
	inv := spec.Inventory{Environments: []spec.Environment{{Name: "prod-01"}, {Name: "dev-01"}}, Services: map[string]spec.Service{
		"api":    {Name: "api", Environments: map[string]spec.ServiceEnv{"prod-01": env("acme/env-config/api.env"), "dev-01": env("acme/dev-config/api.env")}},
		"worker": {Name: "worker", Environments: map[string]spec.ServiceEnv{"prod-01": env("acme/env-config/worker.env", "acme/extra-config/w.env")}},
		"bare":   {Name: "bare", Environments: map[string]spec.ServiceEnv{"prod-01": env()}},
		"ops":    {Name: "ops", Environments: map[string]spec.ServiceEnv{"prod-01": env("acme/ops-config/o.env")}},
	}}
	job := spec.Job{ID: "release",
		Groups: []spec.Group{{ID: "backend", Services: []string{"api", "worker"}}, {ID: "plain", Services: []string{"bare"}}, {ID: "ops", Services: []string{"ops"}}},
		Steps: []spec.Step{
			{Name: "deploy-backend", Use: "ecs-deploy", Group: "backend"},
			{Name: "deploy-plain", Use: "ecs-deploy", Group: "plain"},
			{Name: "restart-ops", Use: "ecs-restart", Group: "ops"},
		}}
	return job, inv
}

func TestConfigBranchesListsTheBranchesOfEachEnvFileRepositoryPerGroup(t *testing.T) {
	branches := &fakeBranches{branches: map[string][]string{
		"acme/env-config":   {"main", "v1.9.0", "v1.10.0", "dev"},
		"acme/extra-config": {"main"},
	}}
	service := newBranchService(func(_ context.Context, owner string) (versions.Branches, error) {
		if owner != "acme" {
			t.Errorf("owner asked = %q", owner)
		}
		return branches, nil
	})
	job, inv := configBranchInventory()
	got, err := service.ConfigBranches(context.Background(), job, inv, "prod-01")
	if err != nil {
		t.Fatal(err)
	}
	if len(got.Groups) != 1 || got.Groups[0].Group != "backend" {
		t.Fatalf("groups = %+v, want only backend: plain has no env files and ops takes no version", got.Groups)
	}
	repos := got.Groups[0].Repos
	if len(repos) != 2 || repos[0].Repo != "acme/env-config" || repos[1].Repo != "acme/extra-config" {
		t.Fatalf("repos = %+v, want the two distinct repositories, sorted", repos)
	}
	if want := []string{"v1.10.0", "v1.9.0", "dev", "main"}; !slices.Equal(repos[0].Branches, want) || repos[0].Unavailable != "" {
		t.Errorf("env-config = %+v, want branches %v", repos[0], want)
	}
}

func TestConfigBranchesUsesTheEnvFilesOfTheChosenEnvironment(t *testing.T) {
	branches := &fakeBranches{branches: map[string][]string{"acme/dev-config": {"dev"}}}
	service := newBranchService(func(context.Context, string) (versions.Branches, error) { return branches, nil })
	job, inv := configBranchInventory()
	got, err := service.ConfigBranches(context.Background(), job, inv, "dev-01")
	if err != nil {
		t.Fatal(err)
	}
	if len(got.Groups) != 1 || len(got.Groups[0].Repos) != 1 || got.Groups[0].Repos[0].Repo != "acme/dev-config" {
		t.Errorf("groups = %+v, want only acme/dev-config", got.Groups)
	}
}

func TestConfigBranchesSaysWhyARepositoryCannotBeListedWithoutEchoingTheError(t *testing.T) {
	service := newBranchService(func(context.Context, string) (versions.Branches, error) {
		return &fakeBranches{errs: map[string]error{"acme/env-config": errors.New("secret-detail")}, branches: map[string][]string{"acme/extra-config": {"main"}}}, nil
	})
	job, inv := configBranchInventory()
	got, err := service.ConfigBranches(context.Background(), job, inv, "prod-01")
	if err != nil {
		t.Fatal(err)
	}
	repos := got.Groups[0].Repos
	if repos[0].Unavailable != "RequestFailed" || strings.Contains(repos[0].Unavailable, "secret-detail") || len(repos[0].Branches) != 0 || repos[0].Branches == nil {
		t.Errorf("env-config = %+v, want a fixed reason and an empty list", repos[0])
	}
	if repos[1].Unavailable != "" || !slices.Equal(repos[1].Branches, []string{"main"}) {
		t.Errorf("one failing repository must not fail the others: %+v", repos[1])
	}
}

func TestConfigBranchesWithoutGitHubSaysSo(t *testing.T) {
	job, inv := configBranchInventory()
	got, err := newBranchService(nil).ConfigBranches(context.Background(), job, inv, "prod-01")
	if err != nil {
		t.Fatal(err)
	}
	if got.Groups[0].Repos[0].Unavailable != "GitHub is not set up" {
		t.Errorf("repos = %+v", got.Groups[0].Repos)
	}
}

func TestConfigBranchesRefusesAnUnknownEnvironment(t *testing.T) {
	job, inv := configBranchInventory()
	_, err := newBranchService(nil).ConfigBranches(context.Background(), job, inv, "nope")
	if !errors.Is(err, versions.ErrUnknownEnvironment) {
		t.Errorf("err = %v", err)
	}
}

func TestConfigBranchesCapKeepsTheNamedBranchesAndDropsTheOldestVersions(t *testing.T) {
	names := []string{"hotfix-x", "dev", "main"}
	for minor := 0; minor < 600; minor++ {
		names = append(names, fmt.Sprintf("v1.%d.0", minor))
	}
	service := newBranchService(func(context.Context, string) (versions.Branches, error) {
		return &fakeBranches{branches: map[string][]string{"acme/env-config": names}}, nil
	})
	job, inv := configBranchInventory()
	got, err := service.ConfigBranches(context.Background(), job, inv, "prod-01")
	if err != nil {
		t.Fatal(err)
	}
	listed := got.Groups[0].Repos[0].Branches
	if len(listed) != 500 {
		t.Fatalf("listed %d branches, want the cap of 500", len(listed))
	}
	for _, named := range []string{"dev", "hotfix-x", "main"} {
		if !slices.Contains(listed, named) {
			t.Errorf("%q was cut by the cap", named)
		}
	}
	if listed[0] != "v1.599.0" || slices.Contains(listed, "v1.0.0") || !slices.Contains(listed, "v1.103.0") || slices.Contains(listed, "v1.102.0") {
		t.Errorf("want the newest 497 versions (v1.599.0 down to v1.103.0) and no older one, got first %q", listed[0])
	}
}
