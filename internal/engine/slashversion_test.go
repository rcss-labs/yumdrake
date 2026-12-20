package engine

import (
	"strings"
	"testing"

	"github.com/rcss-labs/yumdrake/internal/spec"
)

const branchVersion = "danny/node-26-nit"

// slashFixture is a service whose versions are the branches of a GitHub
// repository, with a group made of the given steps.
func slashFixture(steps ...spec.Step) (spec.Job, spec.Inventory) {
	inv := spec.Inventory{
		Environments: []spec.Environment{{Name: "dev", Label: "nonprod", AWSAccount: testAccount}},
		Services: map[string]spec.Service{"orders": {
			Name:     "orders",
			Versions: spec.VersionRule{Pattern: ".+", From: "github://TechSeeDev/techsee-lambdas"},
			Environments: map[string]spec.ServiceEnv{"dev": {
				ECSService:    ecsARN("orders"),
				ECRRepository: "123456789012.dkr.ecr.eu-west-1.amazonaws.com/apps/orders",
				Lambda:        &spec.LambdaBlock{Function: "orders-fn", Region: "eu-west-1"},
			}},
		}},
	}
	for i := range steps {
		steps[i].Group = "stack"
	}
	job := spec.Job{
		ID: "branch", Labels: []string{"nonprod"},
		Groups: []spec.Group{{ID: "stack", Services: []string{"orders"}}},
		Steps:  steps,
	}
	return job, inv
}

func selectOrders(version string) Selection {
	return Selection{"stack": {Version: version, Services: map[string]string{"orders": ""}}}
}

func TestBuildAcceptsABranchVersionForAGitHubService(t *testing.T) {
	job, inv := slashFixture(
		spec.Step{Name: "checkout", Use: "git-checkout", Ref: "{version}"},
		spec.Step{Name: "build", Use: "run-code", Image: "node:22-slim", Code: "true", Keep: []string{"dist"}, Needs: []spec.Need{{Step: "checkout", Scope: "service"}}},
		spec.Step{Name: "deploy", Use: "lambda-deploy", From: "dist", Needs: []spec.Need{{Step: "build", Scope: "service"}}},
	)
	if _, problems := Build(job, inv, "dev", selectOrders(branchVersion)); len(problems) > 0 {
		t.Fatalf("a branch version was refused: %v", problems)
	}
}

func TestBuildRefusesSlashVersionAtSinks(t *testing.T) {
	cases := []struct {
		name string
		step spec.Step
		want string
	}{
		{"ecs image deploy", spec.Step{Name: "ship", Use: "ecs-deploy"}, `image tags cannot hold "/"`},
		{"ecr promote", spec.Step{Name: "ship", Use: "ecr-promote", From: "apps/orders", Tag: "stable"}, `image tags cannot hold "/"`},
		{"lambda image", spec.Step{Name: "ship", Use: "lambda-deploy"}, `image tags cannot hold "/"`},
		{"s3 publish", spec.Step{Name: "ship", Use: "s3-publish", From: "dist", To: "s3://site/releases/{version}/"}, "{version}"},
		{"lambda zip in s3", spec.Step{Name: "ship", Use: "lambda-deploy", From: "s3://builds/{version}.zip"}, "{version}"},
		{"cf invalidation", spec.Step{Name: "ship", Use: "cf-invalidation", Distribution: "E123", Paths: []string{"/{version}/*"}}, "{version}"},
		{"http request", spec.Step{Name: "ship", Use: "http-request", Method: "POST", URL: "https://example.com/{version}"}, "{version}"},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			job, inv := slashFixture(c.step)
			_, problems := Build(job, inv, "dev", selectOrders(branchVersion))
			got := problemMessages(problems)
			if !strings.Contains(got, `step "ship"`) || !strings.Contains(got, c.want) {
				t.Errorf("problems = %q, want one naming step \"ship\" and %q", got, c.want)
			}
			// control: the same job plans with an ordinary version
			job, inv = slashFixture(c.step)
			if _, problems := Build(job, inv, "dev", selectOrders("1.0.0")); len(problems) > 0 {
				t.Errorf("control with 1.0.0: %v", problems)
			}
		})
	}
}
