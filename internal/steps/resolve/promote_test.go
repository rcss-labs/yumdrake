package resolve_test

import (
	"context"
	"fmt"
	"strings"
	"testing"

	"github.com/aws/aws-sdk-go-v2/aws"
	lambdatypes "github.com/aws/aws-sdk-go-v2/service/lambda/types"
	"github.com/aws/aws-sdk-go-v2/service/sts"
	"github.com/aws/smithy-go"

	"github.com/rcss-labs/yumdrake/internal/ecrimage/ecrfake"
	"github.com/rcss-labs/yumdrake/internal/engine"
	"github.com/rcss-labs/yumdrake/internal/manifest"
	"github.com/rcss-labs/yumdrake/internal/queue"
	"github.com/rcss-labs/yumdrake/internal/spec"
	"github.com/rcss-labs/yumdrake/internal/steps/resolve"
)

const (
	promoteSourceRegion = "eu-central-1"
	apiRepoName         = "api"
	apiSourceRepo       = "apps/api"
)

// accountSTS answers GetCallerIdentity with the account the credential is for.
type accountSTS struct{ account string }

func (s accountSTS) GetCallerIdentity(context.Context, *sts.GetCallerIdentityInput, ...func(*sts.Options)) (*sts.GetCallerIdentityOutput, error) {
	return &sts.GetCallerIdentityOutput{Account: aws.String(s.account)}, nil
}

type promoteHarness struct {
	*harness
	world *ecrfake.World
	// image is what the source repository holds under the version tag.
	digest string
	size   int64
}

// promoteSteps is the usual job: promote the image, then deploy it.
func promoteSteps() []spec.Step {
	return []spec.Step{
		{Name: "promote", Use: "ecr-promote", Group: "all", From: "apps/{service}", FromAccount: buildAccount, FromRegion: promoteSourceRegion},
		{Name: "deploy", Use: "ecs-deploy", Group: "all", Needs: []spec.Need{{Step: "promote", Scope: "step"}}},
	}
}

// newPromoteHarness plans the service "api" at version 1.4.3. The source
// repository (the build account, eu-central-1) holds the image under that tag;
// the destination repository (the environment's account) holds nothing.
func newPromoteHarness(t *testing.T, steps []spec.Step) (*promoteHarness, queue.Claimed) {
	t.Helper()
	h := newHarness()
	world := ecrfake.NewWorld()
	t.Cleanup(world.Close)
	world.AddRepository(account, region, apiRepoName, false)
	world.AddRepository(buildAccount, promoteSourceRegion, apiSourceRepo, false)
	config, layers := []byte("config"), [][]byte{[]byte("layer one"), []byte("layer two")}
	digest, manifest := world.PushImage(buildAccount, promoteSourceRegion, apiSourceRepo, config, layers, "1.4.3")
	h.deps.AWS = func(_ context.Context, accountID, region, session string) (aws.Config, error) {
		if accountID == unknownAccount {
			return aws.Config{}, fmt.Errorf("account %s is not connected", accountID)
		}
		h.sessions = append(h.sessions, session)
		return aws.Config{Region: region, AppID: accountID}, nil
	}
	h.deps.Clients = func(cfg aws.Config) resolve.Clients {
		return resolve.Clients{ECS: h.aws, ECR: world.Client(cfg.AppID, cfg.Region), S3: h.aws, STS: accountSTS{cfg.AppID}, Scaling: h.aws}
	}
	task := claimed(t, "prod", engine.Selection{"all": {Version: "1.4.3", Services: map[string]string{"api": ""}}})
	task.Run.JobSnapshot = mustJSON(t, spec.Job{ID: testJobID, Groups: []spec.Group{{ID: "all", Services: []string{"api"}}}, Steps: steps})
	size := int64(len(config)+len(layers[0])+len(layers[1])) + int64(len(manifest))
	return &promoteHarness{harness: h, world: world, digest: digest, size: size}, task
}

func (h *promoteHarness) planStep(t *testing.T, m manifest.Manifest) manifest.StepPlan {
	t.Helper()
	for _, step := range serviceOf(t, m, "api").Steps {
		if step.Use == "ecr-promote" {
			return step
		}
	}
	t.Fatal("the plan has no ecr-promote step")
	return manifest.StepPlan{}
}

func TestPromotePlanPinsTheSourceDigestAndTouchesNothing(t *testing.T) {
	h, task := newPromoteHarness(t, promoteSteps())
	h.deps.PromoteMaxBytes = 1 << 20
	out, m := h.run(t, task)
	if out.State != "succeeded" {
		t.Fatalf("State = %q (%s: %s)", out.State, out.FailureShort, out.FailureDetail)
	}
	step := h.planStep(t, m)
	if step.From != "apps/api" || step.FromAccount != buildAccount || step.FromRegion != promoteSourceRegion || step.To != apiRepoURI ||
		step.Digest != h.digest || step.Bytes != h.size || step.Outcome != "copy" {
		t.Errorf("step = %+v, want digest %s and %d bytes", step, h.digest, h.size)
	}
	source, ok := check(m, "api", "source image readable promote")
	if !ok || source.Status != "passed" || !strings.Contains(source.Detail, h.digest) {
		t.Errorf("source check = %+v (%v)", source, ok)
	}
	dest, ok := check(m, "api", "destination ready promote")
	if !ok || dest.Status != "passed" || !strings.Contains(dest.Detail, "copy") {
		t.Errorf("destination check = %+v (%v)", dest, ok)
	}
	for _, call := range h.world.Calls() {
		for _, write := range []string{"PutImage", "InitiateLayerUpload", "UploadLayerPart", "CompleteLayerUpload"} {
			if strings.HasPrefix(call, write+" ") {
				t.Errorf("the plan made a change: %s", call)
			}
		}
	}
	if used := h.world.Count("GetDownloadUrlForLayer"); used != 0 {
		t.Errorf("the plan read %d layers; it only needs the manifests", used)
	}
}

// Review Focus 3: a consumer that needs the promote deploys the image the promote
// will bring, though the destination has none yet. The consumers are an ecs
// deploy, an ecs run-task (it runs the group's image) and a lambda deployed from
// an image (it gets the group's version from the service's repository).
func TestDeployThatNeedsAPromoteUsesThePinnedDigest(t *testing.T) {
	cases := []struct {
		name  string
		steps []spec.Step
		setup func(h *promoteHarness)
		check func(t *testing.T, h *promoteHarness, m manifest.Manifest)
	}{
		{
			name:  "an ecs deploy",
			steps: promoteSteps(),
			check: func(t *testing.T, h *promoteHarness, m manifest.Manifest) {
				if got := serviceOf(t, m, "api").ImageDigest; got != h.digest {
					t.Errorf("the deploy's image digest = %q, want the promoted %q", got, h.digest)
				}
				image, ok := check(m, "api", "image exists")
				if !ok || image.Status != "passed" || !strings.Contains(image.Detail, "promote") || !strings.Contains(image.Detail, h.digest) {
					t.Errorf("image check = %+v (%v)", image, ok)
				}
				if h.aws.callCount("ecr:DescribeImages") != 0 {
					t.Error("the stub of the old image check was asked: the destination must not be what is checked")
				}
				// The destination was asked about the version tag by the promote's own check, not by the deploy's.
				if h.world.Tag(account, region, apiRepoName, "1.4.3") != "" {
					t.Error("the plan put a tag in the destination")
				}
			},
		},
		{
			name: "an ecs run-task",
			steps: []spec.Step{
				promoteSteps()[0],
				{Name: "migrate", Use: "ecs-run-task", Group: "all", Command: []string{"./manage", "migrate"}, Needs: []spec.Need{{Step: "promote", Scope: "step"}}},
			},
			check: func(t *testing.T, h *promoteHarness, m manifest.Manifest) {
				api := serviceOf(t, m, "api")
				var run manifest.StepPlan
				for _, step := range api.Steps {
					if step.Use == "ecs-run-task" {
						run = step
					}
				}
				if api.ImageDigest != h.digest || run.Image != apiRepoURI+"@"+h.digest || !run.NewRevision {
					t.Errorf("image digest %q, run-task plan %+v, want the promoted %q", api.ImageDigest, run, h.digest)
				}
			},
		},
		{
			name: "a lambda deployed from an image",
			steps: []spec.Step{
				promoteSteps()[0],
				{Name: "deploy-fn", Use: "lambda-deploy", Group: "all", Alias: "live", Needs: []spec.Need{{Step: "promote", Scope: "step"}}},
			},
			setup: useLambdaInventory,
			check: func(t *testing.T, h *promoteHarness, m manifest.Manifest) {
				var deploy manifest.StepPlan
				for _, step := range serviceOf(t, m, "api").Steps {
					if step.Use == "lambda-deploy" {
						deploy = step
					}
				}
				if deploy.Lambda == nil || deploy.Lambda.Image != apiRepoURI+"@"+h.digest {
					t.Errorf("lambda plan = %+v, want the image %s@%s", deploy.Lambda, apiRepoURI, h.digest)
				}
			},
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			h, task := newPromoteHarness(t, tc.steps)
			if tc.setup != nil {
				tc.setup(h)
			}
			out, m := h.run(t, task)
			if out.State != "succeeded" {
				t.Fatalf("State = %q (%s: %s)", out.State, out.FailureShort, out.FailureDetail)
			}
			tc.check(t, h, m)
		})
	}
}

func TestDeployThatNeedsAPromoteThroughAnotherStepUsesIt(t *testing.T) {
	steps := []spec.Step{
		promoteSteps()[0],
		{Name: "gate", Use: "verify", Group: "all", URL: "https://{service}.example.com", Needs: []spec.Need{{Step: "promote", Scope: "step"}}},
		{Name: "deploy", Use: "ecs-deploy", Group: "all", Needs: []spec.Need{{Step: "gate", Scope: "step"}}},
	}
	h, task := newPromoteHarness(t, steps)
	out, m := h.run(t, task)
	if out.State != "succeeded" || serviceOf(t, m, "api").ImageDigest != h.digest {
		t.Fatalf("State = %q (%s), digest %q", out.State, out.FailureDetail, serviceOf(t, m, "api").ImageDigest)
	}
}

// A promote the deploy does not wait for changes nothing about the deploy: it
// still needs the image in the destination, as before.
func TestDeployThatDoesNotNeedThePromoteKeepsTodaysCheck(t *testing.T) {
	steps := []spec.Step{promoteSteps()[0], {Name: "deploy", Use: "ecs-deploy", Group: "all"}}
	h, task := newPromoteHarness(t, steps)
	out, m := h.run(t, task)
	image, ok := check(m, "api", "image exists")
	if out.State != "failed" || !ok || image.Status != "failed" || !strings.Contains(image.Detail, "tag 1.4.3 in api: ecr:DescribeImages failed: ImageNotFoundException") {
		t.Fatalf("State = %q, image check = %+v (%v)", out.State, image, ok)
	}
	if serviceOf(t, m, "api").ImageDigest != "" {
		t.Error("nothing is pinned for the deploy when its own check failed")
	}
	// With the image in the destination the deploy gets that digest, not the promote's.
	destDigest, _ := h.world.PushImage(account, region, apiRepoName, []byte("dest config"), [][]byte{[]byte("dest layer")}, "1.4.3")
	_, m = h.run(t, task)
	if got := serviceOf(t, m, "api").ImageDigest; got != destDigest {
		t.Errorf("digest = %q, want the destination's %q", got, destDigest)
	}
}

func TestPromoteDefaultsToTheEnvironmentsAccountAndTheDestinationsRegion(t *testing.T) {
	h, task := newPromoteHarness(t, []spec.Step{{Name: "promote", Use: "ecr-promote", Group: "all", From: "apps/api"}})
	h.world.AddRepository(account, region, apiSourceRepo, false)
	digest, _ := h.world.PushImage(account, region, apiSourceRepo, []byte("c"), [][]byte{[]byte("l")}, "1.4.3")
	out, m := h.run(t, task)
	if out.State != "succeeded" {
		t.Fatalf("State = %q (%s)", out.State, out.FailureDetail)
	}
	step := h.planStep(t, m)
	if step.FromAccount != account || step.FromRegion != region || step.Digest != digest {
		t.Errorf("step = %+v, want the environment's account %s and region %s", step, account, region)
	}
}

func TestPromoteOfTheDestinationItselfIsATagOperation(t *testing.T) {
	h, task := newPromoteHarness(t, []spec.Step{{Name: "promote", Use: "ecr-promote", Group: "all", From: "api", Tag: "stable"}})
	digest, _ := h.world.PushImage(account, region, apiRepoName, []byte("c"), [][]byte{[]byte("l")}, "1.4.3")
	out, m := h.run(t, task)
	step := h.planStep(t, m)
	if out.State != "succeeded" || step.Digest != digest || step.Outcome != "copy" {
		t.Fatalf("State = %q (%s), step = %+v", out.State, out.FailureDetail, step)
	}
	dest, _ := check(m, "api", "destination ready promote")
	if !strings.Contains(dest.Detail, "stable") {
		t.Errorf("the detail should say the tag will be put: %q", dest.Detail)
	}
}

func TestPromoteIsAlreadyThereWhenTheDestinationHoldsTheImageUnderTheVersion(t *testing.T) {
	h, task := newPromoteHarness(t, promoteSteps())
	h.world.PushImage(buildAccount, promoteSourceRegion, apiSourceRepo, []byte("c9"), [][]byte{[]byte("l9")}) // another image, untagged
	// Put the very image in the destination under the version tag.
	for _, layer := range [][]byte{[]byte("config"), []byte("layer one"), []byte("layer two")} {
		h.world.PutLayer(account, region, apiRepoName, layer)
	}
	manifestBytes := ecrfake.ImageManifest("application/vnd.docker.distribution.manifest.v2+json", []byte("config"), []byte("layer one"), []byte("layer two"))
	h.world.PutManifest(account, region, apiRepoName, "application/vnd.docker.distribution.manifest.v2+json", manifestBytes, "1.4.3")
	out, m := h.run(t, task)
	step := h.planStep(t, m)
	if out.State != "succeeded" || step.Outcome != "already there" || step.Digest != h.digest {
		t.Fatalf("State = %q (%s), step = %+v", out.State, out.FailureDetail, step)
	}
}

// Review Focus 1 (plan half).
func TestPromotePlanFailsWhenTheVersionTagPointsAtAnotherImage(t *testing.T) {
	h, task := newPromoteHarness(t, promoteSteps())
	h.world.PushImage(account, region, apiRepoName, []byte("other config"), [][]byte{[]byte("other layer")}, "1.4.3")
	out, m := h.run(t, task)
	dest, ok := check(m, "api", "destination ready promote")
	want := "tag 1.4.3 in api already points at a different image; a version is never overwritten"
	if out.State != "failed" || !ok || dest.Status != "failed" || dest.Detail != want {
		t.Fatalf("State = %q, check = %+v (%v), want detail %q", out.State, dest, ok, want)
	}
	if step := h.planStep(t, m); !step.Unreadable || step.Digest != "" {
		t.Errorf("a failed plan pins nothing: %+v", step)
	}
}

func TestPromotePlanFailures(t *testing.T) {
	denied := func(op string) ecrfake.Fault {
		return ecrfake.Fault{Op: op, Times: 1, Err: &smithy.GenericAPIError{Code: "AccessDeniedException"}}
	}
	cases := []struct {
		name, check string
		setup       func(h *promoteHarness, task *queue.Claimed)
		fragment    func(h *promoteHarness) string
	}{
		{"source tag does not exist", "source image readable promote", func(h *promoteHarness, task *queue.Claimed) {
			h.world.AddRepository(buildAccount, promoteSourceRegion, "apps/other", false)
			steps := promoteSteps()
			steps[0].From = "apps/other"
			task.Run.JobSnapshot = mustJSON(t, spec.Job{ID: testJobID, Groups: []spec.Group{{ID: "all", Services: []string{"api"}}}, Steps: steps})
		}, func(*promoteHarness) string {
			return "no image with tag 1.4.3 in repository apps/other (account " + buildAccount + ", region " + promoteSourceRegion + ")"
		}},
		{"image larger than the limit", "source image readable promote", func(h *promoteHarness, _ *queue.Claimed) { h.deps.PromoteMaxBytes = 10 },
			func(h *promoteHarness) string {
				return fmt.Sprintf("the image is %d bytes, more than the 10 bytes YUMDRAKE_PROMOTE_MAX_BYTES allows", h.size)
			}},
		{"source describe denied", "source image readable promote", func(h *promoteHarness, _ *queue.Claimed) { h.world.Inject(denied("DescribeImages")) },
			func(*promoteHarness) string { return "ecr:DescribeImages failed: AccessDeniedException" }},
		{"source manifest read denied", "source image readable promote", func(h *promoteHarness, _ *queue.Claimed) { h.world.Inject(denied("BatchGetImage")) },
			func(*promoteHarness) string { return "ecr:BatchGetImage failed: AccessDeniedException" }},
		{"destination repository missing", "destination ready promote", func(h *promoteHarness, _ *queue.Claimed) {
			h.world.RemoveRepository(account, region, apiRepoName)
		}, func(*promoteHarness) string { return "repository api does not exist" }},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			h, task := newPromoteHarness(t, promoteSteps())
			tc.setup(h, &task)
			out, m := h.run(t, task)
			want := tc.fragment(h)
			c, ok := check(m, "api", tc.check)
			if out.State != "failed" || !ok || c.Status != "failed" || !strings.Contains(c.Detail, want) {
				t.Fatalf("State = %q, check = %+v (%v), want detail containing %q", out.State, c, ok, want)
			}
			if step := h.planStep(t, m); !step.Unreadable {
				t.Errorf("a failed plan must say the step is unreadable: %+v", step)
			}
		})
	}
}

func TestPromoteFromAnAccountThatIsNotConnectedFailsThePlan(t *testing.T) {
	steps := promoteSteps()
	steps[0].FromAccount = unknownAccount
	h, task := newPromoteHarness(t, steps)
	out, m := h.run(t, task)
	c, ok := check(m, "api", "source image readable promote")
	if out.State != "failed" || !ok || c.Status != "failed" || !strings.Contains(c.Detail, "sign-in failed") {
		t.Fatalf("State = %q, check = %+v (%v)", out.State, c, ok)
	}
}

func TestPromoteSizesAMultiArchitectureImageByEveryImageOfItsList(t *testing.T) {
	h, task := newPromoteHarness(t, promoteSteps())
	arm, armManifest := h.world.PushImage(buildAccount, promoteSourceRegion, apiSourceRepo, []byte("arm config"), [][]byte{[]byte("shared"), []byte("arm layer")})
	amd, amdManifest := h.world.PushImage(buildAccount, promoteSourceRegion, apiSourceRepo, []byte("amd config"), [][]byte{[]byte("shared"), []byte("amd layer")})
	media := "application/vnd.docker.distribution.manifest.v2+json"
	list, listManifest := h.world.PushIndex(buildAccount, promoteSourceRegion, apiSourceRepo, []ecrfake.ChildImage{
		{MediaType: media, Digest: arm, Size: int64(len(armManifest))}, {MediaType: media, Digest: amd, Size: int64(len(amdManifest))},
	}, "1.4.3")
	out, m := h.run(t, task)
	step := h.planStep(t, m)
	blobs := len("arm config") + len("amd config") + len("shared") + len("arm layer") + len("amd layer")
	want := int64(blobs + len(armManifest) + len(amdManifest) + len(listManifest))
	if out.State != "succeeded" || step.Digest != list || step.Bytes != want {
		t.Fatalf("State = %q (%s), digest %s (want %s), bytes %d (want %d)", out.State, out.FailureDetail, step.Digest, list, step.Bytes, want)
	}
}

func TestPromoteIdentityFollowsTheImageNotTheObservedState(t *testing.T) {
	h, task := newPromoteHarness(t, promoteSteps())
	_, a := h.run(t, task)
	_, b := h.run(t, task)
	if a.ID != b.ID {
		t.Error("the same plan twice must have the same identity")
	}
	// The same image already in the destination: only what was observed changes.
	for _, layer := range [][]byte{[]byte("config"), []byte("layer one"), []byte("layer two")} {
		h.world.PutLayer(account, region, apiRepoName, layer)
	}
	raw := ecrfake.ImageManifest("application/vnd.docker.distribution.manifest.v2+json", []byte("config"), []byte("layer one"), []byte("layer two"))
	h.world.PutManifest(account, region, apiRepoName, "application/vnd.docker.distribution.manifest.v2+json", raw, "1.4.3")
	_, there := h.run(t, task)
	if h.planStep(t, there).Outcome != "already there" || there.ID != a.ID {
		t.Errorf("an image that arrived meanwhile must not void an approval: outcome %q, identity changed %v", h.planStep(t, there).Outcome, there.ID != a.ID)
	}
	// Another image under the version tag in the source is another plan.
	h.world.PushImage(buildAccount, promoteSourceRegion, apiSourceRepo, []byte("newer"), [][]byte{[]byte("build")}, "1.4.3")
	_, moved := h.run(t, task)
	if moved.ID == a.ID {
		t.Error("another digest must change the identity")
	}

	// A scan gate and the regions are pinned; what the scan found is not.
	gated, gatedTask := newPromoteHarness(t, gateSteps(spec.ScanGate{FailOn: "critical"}))
	gated.world.SetScan(buildAccount, promoteSourceRegion, apiSourceRepo, gated.digest, completeScan("LOW"))
	_, base := gated.run(t, gatedTask)
	gated.world.SetScan(buildAccount, promoteSourceRegion, apiSourceRepo, gated.digest, completeScan("LOW", "MEDIUM", "HIGH"))
	_, found := gated.run(t, gatedTask)
	if found.ID != base.ID {
		t.Error("findings that change between plans must not void an approval")
	}
	otherGate, otherTask := newPromoteHarness(t, gateSteps(spec.ScanGate{FailOn: "high"}))
	otherGate.world.SetScan(buildAccount, promoteSourceRegion, apiSourceRepo, otherGate.digest, completeScan("LOW"))
	_, stricter := otherGate.run(t, otherTask)
	if stricter.ID == base.ID {
		t.Error("a different gate must change the identity")
	}
}

// A mutable repository can have its version tag moved between the last read and
// the put, so the plan says so and recommends immutable tags. An immutable one
// gets no note, and a repository whose mutability cannot be read still plans.
func TestPromotePlanSaysWhenTheDestinationTagsAreMutable(t *testing.T) {
	cases := []struct {
		name  string
		setup func(h *promoteHarness)
		check func(t *testing.T, out queue.Outcome, m manifest.Manifest)
	}{
		{
			name: "mutable tags get a note recommending immutable tags",
			check: func(t *testing.T, out queue.Outcome, m manifest.Manifest) {
				note, ok := check(m, "api", "destination tags promote")
				if out.State != "succeeded" || !ok || note.Status != "passed" || !strings.Contains(note.Detail, "mutable") || !strings.Contains(note.Detail, "immutable tags") {
					t.Fatalf("State = %q, note = %+v (%v)", out.State, note, ok)
				}
			},
		},
		{
			name: "immutable tags get no note",
			setup: func(h *promoteHarness) {
				h.world.RemoveRepository(account, region, apiRepoName)
				h.world.AddRepository(account, region, apiRepoName, true)
			},
			check: func(t *testing.T, out queue.Outcome, m manifest.Manifest) {
				if _, ok := check(m, "api", "destination tags promote"); out.State != "succeeded" || ok {
					t.Fatalf("State = %q, a note was made: %v", out.State, ok)
				}
			},
		},
		{
			name: "a mutability that cannot be read still plans",
			setup: func(h *promoteHarness) {
				h.world.Inject(ecrfake.Fault{Op: "DescribeRepositories", Times: 1, Err: &smithy.GenericAPIError{Code: "AccessDeniedException"}})
			},
			check: func(t *testing.T, out queue.Outcome, m manifest.Manifest) {
				note, ok := check(m, "api", "destination tags promote")
				if out.State != "succeeded" || !ok || !strings.Contains(note.Detail, "ecr:DescribeRepositories failed: AccessDeniedException") {
					t.Fatalf("State = %q, note = %+v (%v)", out.State, note, ok)
				}
			},
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			h, task := newPromoteHarness(t, promoteSteps())
			if tc.setup != nil {
				tc.setup(h)
			}
			out, m := h.run(t, task)
			tc.check(t, out, m)
		})
	}
}

// The extra tag moves; it must never be the version of the run.
func TestPromotePlanRefusesAnExtraTagThatIsTheVersion(t *testing.T) {
	steps := promoteSteps()
	steps[0].Tag = "1.4.3"
	h, task := newPromoteHarness(t, steps)
	out, m := h.run(t, task)
	dest, ok := check(m, "api", "destination ready promote")
	if out.State != "failed" || !ok || dest.Status != "failed" || !strings.Contains(dest.Detail, "the extra tag cannot be the version") {
		t.Fatalf("State = %q, check = %+v (%v)", out.State, dest, ok)
	}
}

// The write goes out with the environment's credentials: a service repository
// in another account is refused by the plan, not written to.
func TestPromotePlanRefusesAServiceRepositoryInAnotherAccount(t *testing.T) {
	h, task := newPromoteHarness(t, promoteSteps())
	task.Run.AWSAccount = "999900001111"
	out, m := h.run(t, task)
	c, ok := check(m, "api", "source image readable promote")
	want := "ecr-promote writes to the service's repository, which is in account " + account + ", not the environment's account 999900001111"
	if out.State != "failed" || !ok || c.Status != "failed" || !strings.Contains(c.Detail, want) {
		t.Fatalf("State = %q, check = %+v (%v), want detail containing %q", out.State, c, ok, want)
	}
	for _, call := range h.world.Calls() {
		if strings.HasPrefix(call, "PutImage") || strings.HasPrefix(call, "InitiateLayerUpload") {
			t.Errorf("the plan wrote: %s", call)
		}
	}
}

// A promote that when skips for this service and environment brings nothing: no
// plan, no read of either repository for it, and the deploy that needs it is
// checked as a deploy that needs no promote is.
func TestASkippedPromoteIsNotPlannedAndTheDeployKeepsTodaysCheck(t *testing.T) {
	steps := promoteSteps()
	steps[0].When = `{label} == "dev"`
	h, task := newPromoteHarness(t, steps)
	out, m := h.run(t, task)
	for _, name := range []string{"source image readable promote", "destination ready promote"} {
		if c, ok := check(m, "api", name); ok {
			t.Errorf("a check of the skipped promote was made: %+v", c)
		}
	}
	for _, step := range serviceOf(t, m, "api").Steps {
		if step.Use == "ecr-promote" {
			t.Errorf("the skipped promote is in the plan: %+v", step)
		}
	}
	if reads := h.world.Count("BatchGetImage"); reads != 0 {
		t.Errorf("a repository was read for the skipped promote: %v", h.world.Calls())
	}
	image, ok := check(m, "api", "image exists")
	if out.State != "failed" || !ok || image.Status != "failed" || strings.Contains(image.Detail, "promote") {
		t.Fatalf("State = %q, image check = %+v (%v): the deploy needs the image in the destination", out.State, image, ok)
	}
}

// An ecs-run-task runs the group's image, so it counts as version work: with the
// only promote skipped for the service, the plan still looks for the image in
// the destination as it does when the job has no promote.
func TestRunTaskKeepsTheImageCheckWhenItsOnlyPromoteIsSkipped(t *testing.T) {
	steps := []spec.Step{
		{Name: "promote", Use: "ecr-promote", Group: "all", From: "apps/{service}", FromAccount: buildAccount, FromRegion: promoteSourceRegion, When: `{label} == "dev"`},
		{Name: "migrate", Use: "ecs-run-task", Group: "all", Command: []string{"./manage"}, Needs: []spec.Need{{Step: "promote", Scope: "step"}}},
	}
	h, task := newPromoteHarness(t, steps)
	out, m := h.run(t, task)
	image, ok := check(m, "api", "image exists")
	if out.State != "failed" || !ok || image.Status != "failed" || strings.Contains(image.Detail, "promote") {
		t.Fatalf("State = %q, image check = %+v (%v): the image is not in the destination", out.State, image, ok)
	}
	destDigest, _ := h.world.PushImage(account, region, apiRepoName, []byte("dest config"), [][]byte{[]byte("dest layer")}, "1.4.3")
	out, m = h.run(t, task)
	api := serviceOf(t, m, "api")
	if out.State != "succeeded" || api.ImageDigest != destDigest || api.ECRRepository != apiRepoURI {
		t.Errorf("State = %q, digest %q, repository %q, want the destination's %q", out.State, api.ImageDigest, api.ECRRepository, destDigest)
	}
}

// The same for the image form of lambda-deploy.
func TestLambdaImageDeployKeepsTheImageCheckWhenItsOnlyPromoteIsSkipped(t *testing.T) {
	steps := []spec.Step{
		{Name: "promote", Use: "ecr-promote", Group: "all", From: "apps/{service}", FromAccount: buildAccount, FromRegion: promoteSourceRegion, When: `{label} == "dev"`},
		{Name: "deploy-fn", Use: "lambda-deploy", Group: "all", Alias: "live", Needs: []spec.Need{{Step: "promote", Scope: "step"}}},
	}
	h, task := newPromoteHarness(t, steps)
	useLambdaInventory(h)
	out, m := h.run(t, task)
	c, ok := check(m, "api", "source readable deploy-fn")
	if out.State != "failed" || !ok || c.Status != "failed" || strings.Contains(c.Detail, "promote") {
		t.Fatalf("State = %q, check = %+v (%v): the image is not in the destination", out.State, c, ok)
	}
}

// With the deploy skipped for the service and a promote that runs, nothing
// deploys the image, so the plan does not expect the destination to hold it.
func TestAPromoteWhoseDeployIsSkippedIsPlannedAsPromoteOnly(t *testing.T) {
	steps := promoteSteps()
	steps[1].When = `{label} == "dev"`
	h, task := newPromoteHarness(t, steps)
	out, m := h.run(t, task)
	if out.State != "succeeded" {
		t.Fatalf("State = %q (%s: %s)", out.State, out.FailureShort, out.FailureDetail)
	}
	if c, ok := check(m, "api", "image exists"); ok {
		t.Errorf("an image check was made with no deploy to run: %+v", c)
	}
	if got := h.planStep(t, m); got.Digest != h.digest {
		t.Errorf("promote plan = %+v", got)
	}
}

// More than one promote brings the image: the deploy could not tell which to
// use, for an ecs-deploy and for an image lambda-deploy alike.
func TestMoreThanOnePromoteForTheImageFailsThePlan(t *testing.T) {
	second := promoteSteps()[0]
	second.Name = "promote-again"
	need := func(names ...string) []spec.Need {
		var needs []spec.Need
		for _, name := range names {
			needs = append(needs, spec.Need{Step: name, Scope: "step"})
		}
		return needs
	}
	cases := []struct {
		name   string
		deploy spec.Step
		lambda bool
		check  string
	}{
		{"ecs-deploy", spec.Step{Name: "deploy", Use: "ecs-deploy", Group: "all", Needs: need("promote", "promote-again")}, false, "image exists"},
		{"lambda-deploy", spec.Step{Name: "deploy", Use: "lambda-deploy", Group: "all", Alias: "live", Needs: need("promote", "promote-again")}, true, "source readable deploy"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			h, task := newPromoteHarness(t, []spec.Step{promoteSteps()[0], second, tc.deploy})
			if tc.lambda {
				useLambdaInventory(h)
			}
			out, m := h.run(t, task)
			c, ok := check(m, "api", tc.check)
			if out.State != "failed" || !ok || c.Status != "failed" || !strings.Contains(c.Detail, "more than one ecr-promote step brings the image of this service (promote, promote-again)") {
				t.Errorf("State = %q, check = %+v (%v)", out.State, c, ok)
			}
		})
	}
}

// useLambdaInventory gives the service "api" a Lambda function that is deployed
// from an image, beside its repository.
func useLambdaInventory(h *promoteHarness) {
	fn := newFakeLambda()
	fn.fns[fnName].packageType = lambdatypes.PackageTypeImage
	previous := h.deps.Clients
	h.deps.Clients = func(cfg aws.Config) resolve.Clients {
		clients := previous(cfg)
		clients.Lambda = fn
		return clients
	}
	inv := inventory()
	inv.Services["api"] = spec.Service{Name: "api", Environments: map[string]spec.ServiceEnv{"prod-1": {
		ECRRepository: apiRepoURI, Lambda: &spec.LambdaBlock{Function: fnName, Region: region},
	}}}
	h.deps.Inventory = func(context.Context, int64) (spec.Inventory, error) { return inv, nil }
}
