package revalidate_test

import (
	"context"
	"encoding/json"
	"strings"
	"testing"

	"github.com/aws/aws-sdk-go-v2/aws"
	"github.com/aws/aws-sdk-go-v2/service/sts"

	"github.com/rcss-labs/yumdrake/internal/ecrimage/ecrfake"
	"github.com/rcss-labs/yumdrake/internal/manifest"
	"github.com/rcss-labs/yumdrake/internal/queue"
	"github.com/rcss-labs/yumdrake/internal/spec"
	"github.com/rcss-labs/yumdrake/internal/steps/resolve"
	"github.com/rcss-labs/yumdrake/internal/steps/revalidate"
	"github.com/rcss-labs/yumdrake/internal/store"
)

const (
	buildAccount = "555566667777"
	buildRegion  = "eu-central-1"
)

type accountSTS struct{ account string }

func (s accountSTS) GetCallerIdentity(context.Context, *sts.GetCallerIdentityInput, ...func(*sts.Options)) (*sts.GetCallerIdentityOutput, error) {
	return &sts.GetCallerIdentityOutput{Account: aws.String(s.account)}, nil
}

// A deploy that needs an ecr-promote step has an image digest the service's
// repository does not hold until the promote has run, so the re-check before
// the run must look for it where the promote will read it.
func promotedRun(t *testing.T, sourceHasImage bool) (queue.Outcome, *ecrfake.World, string) {
	t.Helper()
	return promotedRunWith(t, sourceHasImage, true)
}

// promotedRunWith says whether the deploy of the job waits for the promote.
func promotedRunWith(t *testing.T, sourceHasImage, deployNeedsPromote bool) (queue.Outcome, *ecrfake.World, string) {
	t.Helper()
	world := ecrfake.NewWorld()
	t.Cleanup(world.Close)
	world.AddRepository(account, "eu-west-1", "web", false)
	world.AddRepository(buildAccount, buildRegion, "apps/web", false)
	var digest string
	if sourceHasImage {
		digest, _ = world.PushImage(buildAccount, buildRegion, "apps/web", []byte("config"), [][]byte{[]byte("layer")}, "1.4.2")
	} else {
		digest = ecrfake.Digest([]byte("an image nobody pushed"))
	}
	h := newHarness()
	h.manifest.Services[0].Config = nil
	h.manifest.Services[0].ImageDigest = digest
	h.manifest.Services[0].Steps = []manifest.StepPlan{{
		Name: "promote", Use: "ecr-promote", From: "apps/web", FromAccount: buildAccount, FromRegion: buildRegion, To: webRepoURI, Digest: digest, Outcome: "copy",
	}}
	h.manifest.ID = manifest.Identity(h.manifest)
	raw, err := json.Marshal(h.manifest)
	if err != nil {
		t.Fatal(err)
	}
	deps := resolve.Deps{
		AWS: func(_ context.Context, accountID, region, _ string) (aws.Config, error) {
			return aws.Config{Region: region, AppID: accountID}, nil
		},
		Clients: func(cfg aws.Config) resolve.Clients {
			return resolve.Clients{ECS: h.aws, ECR: world.Client(cfg.AppID, cfg.Region), STS: accountSTS{cfg.AppID}}
		},
		Artifacts: h.artifacts,
	}
	steps := []spec.Step{
		{Name: "promote", Use: "ecr-promote", Group: "all", From: "apps/web"},
		{Name: "deploy", Use: "ecs-deploy", Group: "all"},
	}
	if deployNeedsPromote {
		steps[1].Needs = []spec.Need{{Step: "promote", Scope: "step"}}
	}
	snapshot, err := json.Marshal(spec.Job{ID: "promote-and-deploy", Groups: []spec.Group{{ID: "all", Services: []string{"web"}}}, Steps: steps})
	if err != nil {
		t.Fatal(err)
	}
	task := queue.Claimed{
		Leg: store.Leg{ID: 2, RunID: runID, Kind: "revalidate"},
		Run: store.Run{ID: runID, Environment: "prod-1", Label: "prod", AWSAccount: account, Manifest: raw, ManifestID: h.manifest.ID, JobSnapshot: snapshot},
	}
	return revalidate.New(deps).Execute(context.Background(), h.env, task), world, h.env.text()
}

func TestRevalidateLooksForAPromotedImageAtItsSource(t *testing.T) {
	out, world, log := promotedRun(t, true)
	if out.State != "succeeded" {
		t.Fatalf("outcome = %q %q: %s\nlog:\n%s", out.State, out.FailureShort, out.FailureDetail, log)
	}
	if world.Count("DescribeImages") == 0 {
		t.Error("the source was never asked")
	}
	for _, call := range world.Calls() {
		if strings.HasPrefix(call, "DescribeImages "+account+"/") {
			t.Errorf("the service's own repository was asked for an image it cannot hold yet: %s", call)
		}
	}
}

func TestRevalidateFailsWhenThePromotedImageIsGoneFromItsSource(t *testing.T) {
	out, _, _ := promotedRun(t, false)
	if out.State != "failed" || out.FailureShort != "changed since planning" || !strings.Contains(out.FailureDetail, "apps/web") {
		t.Fatalf("outcome = %q %q (%s)", out.State, out.FailureShort, out.FailureDetail)
	}
}

// A promote the deploy does not wait for brings nothing the deploy can use: the
// deploy takes what the service's repository holds, so that is what is checked.
func TestRevalidateChecksTheServiceRepositoryWhenTheDeployDoesNotNeedThePromote(t *testing.T) {
	out, world, log := promotedRunWith(t, true, false)
	asked := false
	for _, call := range world.Calls() {
		asked = asked || strings.HasPrefix(call, "DescribeImages "+account+"/")
	}
	if !asked {
		t.Errorf("the service's own repository was not asked\nlog:\n%s", log)
	}
	if out.State != "failed" || out.FailureShort != "changed since planning" {
		t.Errorf("outcome = %q %q: the image is not in the service's repository", out.State, out.FailureShort)
	}
}
