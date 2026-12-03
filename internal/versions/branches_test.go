package versions_test

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"
	"sync"
	"testing"

	"github.com/rcss-labs/yumdrake/internal/github"
	"github.com/rcss-labs/yumdrake/internal/spec"
	"github.com/rcss-labs/yumdrake/internal/versions"
)

// fakeBranches answers ListBranches per repository.
type fakeBranches struct {
	mu       sync.Mutex
	branches map[string][]string
	errs     map[string]error
	asked    []string
}

func (f *fakeBranches) ListBranches(_ context.Context, repo string) ([]string, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.asked = append(f.asked, repo)
	if err := f.errs[repo]; err != nil {
		return nil, err
	}
	return f.branches[repo], nil
}

func TestListBranchesKeepsMatchingNamesNewestSemverFirstThenByName(t *testing.T) {
	branches := &fakeBranches{branches: map[string][]string{"o/r": {
		"main", "v1.2.0", "release/2.x", "v1.10.0", "dev", "release/1.x", "feature/x", "v1.9.0-rc.1",
	}}}
	rule := spec.VersionRule{Pattern: `^(dev|release/.+|v\d+\.\d+\.\d+(-.+)?)$`, Sort: "semver", Limit: 100}
	got, err := versions.ListBranches(context.Background(), branches, "o/r", rule)
	if err != nil {
		t.Fatal(err)
	}
	// Names that are not versions come after the versions, ordered by name.
	want := []string{"v1.10.0", "v1.9.0-rc.1", "v1.2.0", "dev", "release/1.x", "release/2.x"}
	if !slices.Equal(tagsOf(got), want) {
		t.Errorf("got %v, want %v", tagsOf(got), want)
	}
}

func TestListBranchesAppliesTheLimitAfterSorting(t *testing.T) {
	branches := &fakeBranches{branches: map[string][]string{"o/r": {"dev", "v1.0.0", "v3.0.0", "v2.0.0"}}}
	rule := spec.VersionRule{Pattern: `^(dev|v\d+\.\d+\.\d+)$`, Sort: "semver", Limit: 2}
	got, err := versions.ListBranches(context.Background(), branches, "o/r", rule)
	if err != nil || !slices.Equal(tagsOf(got), []string{"v3.0.0", "v2.0.0"}) {
		t.Fatalf("got %v, %v", tagsOf(got), err)
	}
}

func TestListBranchesFindingNoneIsAnEmptyList(t *testing.T) {
	branches := &fakeBranches{branches: map[string][]string{"o/r": {"main"}}}
	got, err := versions.ListBranches(context.Background(), branches, "o/r", spec.VersionRule{Pattern: `^v\d+$`, Sort: "semver", Limit: 10})
	if err != nil || got == nil || len(got) != 0 {
		t.Fatalf("got %#v, %v", got, err)
	}
}

func TestListBranchesRefusesSortPushed(t *testing.T) {
	_, err := versions.ListBranches(context.Background(), &fakeBranches{}, "o/r", spec.VersionRule{Pattern: `.*`, Sort: "pushed", Limit: 10})
	if err == nil || !strings.Contains(err.Error(), "pushed") {
		t.Fatalf("err = %v", err)
	}
}

func githubService(from string) spec.Service {
	return spec.Service{
		Name: "site", Versions: spec.VersionRule{From: from, Pattern: `^(dev|v\d+\.\d+\.\d+)$`, Sort: "semver", Limit: 100},
		Environments: map[string]spec.ServiceEnv{"prod-01": {Vars: map[string]string{"a": "b"}}},
	}
}

func githubJob() spec.Job {
	return spec.Job{ID: "web", Groups: []spec.Group{{ID: "web", Services: []string{"site"}}},
		Steps: []spec.Step{{Name: "checkout", Use: "git-checkout", Group: "web", Repo: "example-org/example-app", Ref: "{version}", To: "app"}}}
}

func newBranchService(owners func(ctx context.Context, owner string) (versions.Branches, error)) *versions.Service {
	return versions.New(versions.Config{Discovery: &fleetDiscovery{}, GitHub: owners})
}

func TestForJobListsTheBranchesOfAGitHubRepository(t *testing.T) {
	branches := &fakeBranches{branches: map[string][]string{"example-org/example-app": {"main", "v1.0.0", "dev", "v1.1.0"}}}
	var ownerAsked string
	service := newBranchService(func(_ context.Context, owner string) (versions.Branches, error) {
		ownerAsked = owner
		return branches, nil
	})
	inv := spec.Inventory{Environments: []spec.Environment{{Name: "prod-01"}},
		Services: map[string]spec.Service{"site": githubService("github://example-org/example-app")}}
	got, err := service.ForJob(context.Background(), githubJob(), inv, "prod-01")
	if err != nil {
		t.Fatal(err)
	}
	if ownerAsked != "example-org" {
		t.Errorf("connection asked for owner %q", ownerAsked)
	}
	web := got.Groups["web"]
	if !slices.Equal(tagsOf(web.Services["site"]), []string{"v1.1.0", "v1.0.0", "dev"}) || len(web.Unavailable) != 0 {
		t.Errorf("group = %+v", web)
	}
	if !slices.Equal(web.Common, []string{"v1.1.0", "v1.0.0", "dev"}) {
		t.Errorf("common = %v", web.Common)
	}
}

func TestForJobSaysWhyABranchListIsUnavailable(t *testing.T) {
	inv := spec.Inventory{Environments: []spec.Environment{{Name: "prod-01"}},
		Services: map[string]spec.Service{"site": githubService("github://example-org/example-app")}}
	limited := &github.RateLimitError{}
	cases := []struct {
		name   string
		owners func(ctx context.Context, owner string) (versions.Branches, error)
		want   string
	}{
		{"not configured", nil, "GitHub is not set up"},
		{"no connection", func(context.Context, string) (versions.Branches, error) {
			return nil, errors.New(`no GitHub connection is configured for owner "example-org"`)
		}, `no GitHub connection is configured for owner "example-org"`},
		{"repository not found", func(context.Context, string) (versions.Branches, error) {
			return &fakeBranches{errs: map[string]error{"example-org/example-app": fmt.Errorf("x: %w", github.ErrNotFound)}}, nil
		}, "repository not found, or the GitHub connection cannot read it"},
		{"rate limited", func(context.Context, string) (versions.Branches, error) {
			return &fakeBranches{errs: map[string]error{"example-org/example-app": limited}}, nil
		}, "GitHub rate limit reached"},
		{"other failure leaks nothing", func(context.Context, string) (versions.Branches, error) {
			return &fakeBranches{errs: map[string]error{"example-org/example-app": errors.New("secret-detail")}}, nil
		}, "RequestFailed"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got, err := newBranchService(tc.owners).ForJob(context.Background(), githubJob(), inv, "prod-01")
			if err != nil {
				t.Fatal(err)
			}
			reason := got.Groups["web"].Unavailable["site"]
			if reason != tc.want || strings.Contains(reason, "secret-detail") {
				t.Errorf("reason = %q, want %q", reason, tc.want)
			}
		})
	}
}
