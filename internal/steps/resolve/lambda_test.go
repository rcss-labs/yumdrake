package resolve_test

import (
	"context"
	"reflect"
	"strings"
	"sync"
	"testing"

	"github.com/aws/aws-sdk-go-v2/aws"
	ecrtypes "github.com/aws/aws-sdk-go-v2/service/ecr/types"
	"github.com/aws/aws-sdk-go-v2/service/lambda"
	lambdatypes "github.com/aws/aws-sdk-go-v2/service/lambda/types"
	"github.com/aws/smithy-go"

	"github.com/rcss-labs/yumdrake/internal/engine"
	"github.com/rcss-labs/yumdrake/internal/manifest"
	"github.com/rcss-labs/yumdrake/internal/queue"
	"github.com/rcss-labs/yumdrake/internal/spec"
	"github.com/rcss-labs/yumdrake/internal/steps/resolve"
	"github.com/rcss-labs/yumdrake/internal/store"
)

const (
	fnName       = "orders-handler-prod"
	fnRepoURI    = "111122223333.dkr.ecr.eu-west-1.amazonaws.com/orders"
	fnDigest     = "sha256:cccccccccccccccccccccccccccccccccccccccccccccccccccccccccccccccc"
	fnBuildKey   = "builds/orders/1.2.3.zip"
	fnBuildS3URL = "s3://builds/orders/{version}.zip"
)

// fakeFunction is one Lambda function of the fake.
type fakeFunction struct {
	packageType lambdatypes.PackageType
	codeSHA     string
	state       lambdatypes.State
	lastUpdate  lambdatypes.LastUpdateStatus
	aliases     map[string]string             // alias -> version
	routing     map[string]map[string]float64 // alias -> additional version weights
	versions    []string
}

// fakeLambda answers the reads of the plans.
type fakeLambda struct {
	mu     sync.Mutex
	fns    map[string]*fakeFunction
	calls  []string
	denied map[string]bool // operation -> AccessDeniedException
}

func newFakeLambda() *fakeLambda {
	return &fakeLambda{fns: map[string]*fakeFunction{fnName: {
		packageType: lambdatypes.PackageTypeZip, codeSHA: "oldhash=", state: lambdatypes.StateActive, lastUpdate: lambdatypes.LastUpdateStatusSuccessful,
		aliases: map[string]string{"live": "7"}, versions: []string{"6", "7"},
	}}, denied: map[string]bool{}}
}

func (f *fakeLambda) record(op string) {
	f.mu.Lock()
	f.calls = append(f.calls, op)
	f.mu.Unlock()
}

func (f *fakeLambda) called(op string) int {
	f.mu.Lock()
	defer f.mu.Unlock()
	n := 0
	for _, c := range f.calls {
		if c == op {
			n++
		}
	}
	return n
}

func (f *fakeLambda) refuse(op string) error {
	if f.denied[op] {
		return &smithy.GenericAPIError{Code: "AccessDeniedException", Message: "arn:aws:iam::1:role/secret is not authorized"}
	}
	return nil
}

func (f *fakeLambda) GetFunction(_ context.Context, in *lambda.GetFunctionInput, _ ...func(*lambda.Options)) (*lambda.GetFunctionOutput, error) {
	f.record("lambda:GetFunction")
	if err := f.refuse("lambda:GetFunction"); err != nil {
		return nil, err
	}
	fn, ok := f.fns[aws.ToString(in.FunctionName)]
	if !ok {
		return nil, &lambdatypes.ResourceNotFoundException{Message: aws.String("secret detail")}
	}
	if q := aws.ToString(in.Qualifier); q != "" {
		_, isAlias := fn.aliases[q]
		isVersion := false
		for _, v := range fn.versions {
			isVersion = isVersion || v == q
		}
		if !isAlias && !isVersion && q != "$LATEST" {
			return nil, &lambdatypes.ResourceNotFoundException{Message: aws.String("secret detail")}
		}
	}
	return &lambda.GetFunctionOutput{Configuration: &lambdatypes.FunctionConfiguration{
		FunctionName: in.FunctionName, PackageType: fn.packageType, CodeSha256: aws.String(fn.codeSHA),
		State: fn.state, LastUpdateStatus: fn.lastUpdate,
	}}, nil
}

func (f *fakeLambda) GetAlias(_ context.Context, in *lambda.GetAliasInput, _ ...func(*lambda.Options)) (*lambda.GetAliasOutput, error) {
	f.record("lambda:GetAlias")
	if err := f.refuse("lambda:GetAlias"); err != nil {
		return nil, err
	}
	fn, ok := f.fns[aws.ToString(in.FunctionName)]
	if !ok {
		return nil, &lambdatypes.ResourceNotFoundException{Message: aws.String("secret detail")}
	}
	version, ok := fn.aliases[aws.ToString(in.Name)]
	if !ok {
		return nil, &lambdatypes.ResourceNotFoundException{Message: aws.String("secret detail")}
	}
	out := &lambda.GetAliasOutput{Name: in.Name, FunctionVersion: aws.String(version)}
	if weights := fn.routing[aws.ToString(in.Name)]; len(weights) > 0 {
		out.RoutingConfig = &lambdatypes.AliasRoutingConfiguration{AdditionalVersionWeights: weights}
	}
	return out, nil
}

func (f *fakeLambda) GetFunctionConfiguration(context.Context, *lambda.GetFunctionConfigurationInput, ...func(*lambda.Options)) (*lambda.GetFunctionConfigurationOutput, error) {
	f.record("lambda:GetFunctionConfiguration")
	return &lambda.GetFunctionConfigurationOutput{}, nil
}
func (f *fakeLambda) UpdateFunctionCode(context.Context, *lambda.UpdateFunctionCodeInput, ...func(*lambda.Options)) (*lambda.UpdateFunctionCodeOutput, error) {
	f.record("lambda:UpdateFunctionCode")
	return &lambda.UpdateFunctionCodeOutput{}, nil
}
func (f *fakeLambda) PublishVersion(context.Context, *lambda.PublishVersionInput, ...func(*lambda.Options)) (*lambda.PublishVersionOutput, error) {
	f.record("lambda:PublishVersion")
	return &lambda.PublishVersionOutput{}, nil
}
func (f *fakeLambda) ListVersionsByFunction(context.Context, *lambda.ListVersionsByFunctionInput, ...func(*lambda.Options)) (*lambda.ListVersionsByFunctionOutput, error) {
	f.record("lambda:ListVersionsByFunction")
	return &lambda.ListVersionsByFunctionOutput{}, nil
}
func (f *fakeLambda) UpdateAlias(context.Context, *lambda.UpdateAliasInput, ...func(*lambda.Options)) (*lambda.UpdateAliasOutput, error) {
	f.record("lambda:UpdateAlias")
	return &lambda.UpdateAliasOutput{}, nil
}
func (f *fakeLambda) Invoke(context.Context, *lambda.InvokeInput, ...func(*lambda.Options)) (*lambda.InvokeOutput, error) {
	f.record("lambda:Invoke")
	return &lambda.InvokeOutput{}, nil
}

// lambdaHarness plans a group "fns" of the service "orders", which has the
// lambda block, and "plain", which has none.
type lambdaHarness struct {
	*frontendHarness
	fn *fakeLambda
}

func newLambdaHarness(t *testing.T, steps []spec.Step) (*lambdaHarness, queue.Claimed) {
	t.Helper()
	fh, _ := newFrontendHarness(t, steps)
	fn := newFakeLambda()
	previous := fh.deps.Clients
	fh.deps.Clients = func(cfg aws.Config) resolve.Clients {
		clients := previous(cfg)
		clients.Lambda = fn
		return clients
	}
	useInventory(fh, spec.ServiceEnv{
		ECRRepository: fnRepoURI,
		Vars:          map[string]string{"quoted": `say "hi"`, "mode": "warm"},
		Lambda:        &spec.LambdaBlock{Function: fnName, Region: region},
	})
	fh.aws.images["orders:1.2.3"] = []ecrtypes.ImageDetail{{ImageDigest: aws.String(fnDigest), ImageTags: []string{"1.2.3"}}}
	fh.world.put(account, fnBuildKey, []byte("zip bytes"))
	task := claimed(t, "prod", engine.Selection{"fns": {Version: "1.2.3", Services: map[string]string{"orders": "", "plain": ""}}})
	task.Run.JobSnapshot = mustJSON(t, spec.Job{
		ID: testJobID, Groups: []spec.Group{{ID: "fns", Services: []string{"orders", "plain"}}}, Steps: steps,
	})
	return &lambdaHarness{frontendHarness: fh, fn: fn}, task
}

// useInventory gives the harness the service "orders" with the environment
// block given, and the service "plain", which has no lambda block.
func useInventory(h *frontendHarness, orders spec.ServiceEnv) {
	inv := inventory()
	inv.Services["orders"] = spec.Service{Name: "orders", Environments: map[string]spec.ServiceEnv{"prod-1": orders}}
	inv.Services["plain"] = spec.Service{Name: "plain", Environments: map[string]spec.ServiceEnv{"prod-1": {Vars: map[string]string{"mode": "warm"}}}}
	h.deps.Inventory = func(context.Context, int64) (spec.Inventory, error) { return inv, nil }
}

func deployStep(from, alias string) spec.Step {
	return spec.Step{Name: "deploy-fn", Use: "lambda-deploy", Group: "fns", From: from, Alias: alias}
}

func lambdaPlanOf(t *testing.T, m manifest.Manifest) manifest.StepPlan {
	t.Helper()
	steps := serviceOf(t, m, "orders").Steps
	if len(steps) != 1 {
		t.Fatalf("steps = %+v", steps)
	}
	return steps[0]
}

func TestLambdaDeployPlanPinsTheFunctionTheAliasAndTheS3Object(t *testing.T) {
	h, task := newLambdaHarness(t, []spec.Step{deployStep(fnBuildS3URL, "live")})
	h.world.objects[account]["builds/"+"orders/1.2.3.zip"] = memObject{data: []byte("zip bytes"), versionID: "ver-1"}
	out, m := h.run(t, task)
	if out.State != "succeeded" {
		t.Fatalf("State = %q (%s: %s)", out.State, out.FailureShort, out.FailureDetail)
	}
	plan := lambdaPlanOf(t, m)
	wantLambda := manifest.PlannedLambda{Function: fnName, Region: region, PackageType: "Zip", CodeSHA256: "oldhash=", Alias: "live", AliasVersion: "7", Restorable: true}
	if plan.Use != "lambda-deploy" || plan.From != "s3://builds/orders/1.2.3.zip" || plan.Lambda == nil || !reflect.DeepEqual(*plan.Lambda, wantLambda) {
		t.Errorf("plan = %+v lambda %+v", plan, plan.Lambda)
	}
	if plan.Source == nil || len(plan.Source.Objects) != 1 || plan.Source.Objects[0].Key != "orders/1.2.3.zip" || plan.Source.Objects[0].VersionID != "ver-1" || plan.Source.Objects[0].ETag == "" {
		t.Errorf("source = %+v", plan.Source)
	}
	for _, name := range []string{"function exists deploy-fn", "alias exists deploy-fn", "package type matches deploy-fn", "source readable deploy-fn", "restore possible deploy-fn"} {
		if c, ok := check(m, "orders", name); !ok || c.Status != "passed" {
			t.Errorf("check %q = %+v (%v)", name, c, ok)
		}
	}
	if c, _ := check(m, "orders", "alias exists deploy-fn"); !strings.Contains(c.Detail, "version 7") {
		t.Errorf("alias detail = %q", c.Detail)
	}
	if got := serviceOf(t, m, "plain").Steps; len(got) != 0 {
		t.Errorf("a service without the block got a plan: %+v", got)
	}
	if _, ok := check(m, "plain", "function exists deploy-fn"); ok {
		t.Error("a service without the block got a check")
	}
}

func TestLambdaDeployIdentityFollowsTheSourceAndTheAliasButNotTheCodeNow(t *testing.T) {
	h, task := newLambdaHarness(t, []spec.Step{deployStep(fnBuildS3URL, "live")})
	identity := func() string {
		out, m := h.run(t, task)
		if out.State != "succeeded" {
			t.Fatalf("State = %q (%s)", out.State, out.FailureDetail)
		}
		return m.ID
	}
	first := identity()
	if again := identity(); again != first {
		t.Error("the same inputs must give the same identity")
	}
	h.fn.fns[fnName].codeSHA = "someone-deployed="
	if got := identity(); got != first {
		t.Error("the code the function holds now is only shown: it must not void an approval")
	}
	h.fn.fns[fnName].aliases["live"] = "8"
	if got := identity(); got == first {
		t.Error("the alias moved to another version: the restore target changed, so the approval must not hold")
	}
	h.fn.fns[fnName].aliases["live"] = "7"
	h.world.objects[account][fnBuildKey] = memObject{data: []byte("other zip bytes")}
	if got := identity(); got == first {
		t.Error("another object at the source must change the identity")
	}
}

func TestLambdaDeployWithoutAnAliasSaysItCannotBeRestored(t *testing.T) {
	h, task := newLambdaHarness(t, []spec.Step{deployStep(fnBuildS3URL, "")})
	_, m := h.run(t, task)
	plan := lambdaPlanOf(t, m)
	if plan.Lambda == nil || plan.Lambda.Restorable || plan.Lambda.Alias != "" || plan.Lambda.AliasVersion != "" {
		t.Errorf("lambda = %+v", plan.Lambda)
	}
	c, ok := check(m, "orders", "restore possible deploy-fn")
	if !ok || c.Status != "not_verified" || !strings.Contains(c.Detail, "cannot be restored") {
		t.Errorf("check = %+v (%v)", c, ok)
	}
	if _, found := check(m, "orders", "alias exists deploy-fn"); found {
		t.Error("no alias, no alias check")
	}
	if h.fn.called("lambda:GetAlias") != 0 {
		t.Error("GetAlias was called without an alias")
	}
}

// Review focus 4: a package of the wrong kind fails the plan before anything changes.
func TestLambdaDeployPackageTypeMismatchFailsThePlan(t *testing.T) {
	cases := []struct {
		name  string
		step  spec.Step
		image bool // the function is a container image function
		want  string
	}{
		{"a zip for an image function from S3", deployStep(fnBuildS3URL, ""), true, `function "orders-handler-prod" is deployed from a container image, but the step gives a zip`},
		{"a zip for an image function from the workspace", deployStep("src/dist", ""), true, `function "orders-handler-prod" is deployed from a container image, but the step gives a zip`},
		{"an image for a zip function", deployStep("", ""), false, `function "orders-handler-prod" is deployed from a zip, but the step gives a container image`},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			h, task := newLambdaHarness(t, []spec.Step{tc.step})
			if tc.image {
				h.fn.fns[fnName].packageType = lambdatypes.PackageTypeImage
			}
			out, m := h.run(t, task)
			c, ok := check(m, "orders", "package type matches deploy-fn")
			if out.State != "failed" || !ok || c.Status != "failed" || c.Detail != tc.want {
				t.Fatalf("state %q, check %+v (%v), want %q", out.State, c, ok, tc.want)
			}
			if plan := lambdaPlanOf(t, m); !plan.Unreadable {
				t.Errorf("a failed plan must be marked unreadable: %+v", plan)
			}
			if h.fn.called("lambda:UpdateFunctionCode") != 0 {
				t.Error("the plan changed something")
			}
		})
	}
}

func TestLambdaDeployPlanChecksFailWithAClearText(t *testing.T) {
	cases := []struct {
		name      string
		step      spec.Step
		setup     func(h *lambdaHarness)
		checkName string
		want      string
	}{
		{"function missing", deployStep(fnBuildS3URL, ""), func(h *lambdaHarness) { delete(h.fn.fns, fnName) },
			"function exists deploy-fn", `function "orders-handler-prod" does not exist in eu-west-1`},
		{"function not allowed to be read", deployStep(fnBuildS3URL, ""), func(h *lambdaHarness) { h.fn.denied["lambda:GetFunction"] = true },
			"function exists deploy-fn", "lambda:GetFunction failed: AccessDeniedException"},
		{"function being updated", deployStep(fnBuildS3URL, ""), func(h *lambdaHarness) { h.fn.fns[fnName].lastUpdate = lambdatypes.LastUpdateStatusInProgress },
			"function exists deploy-fn", `function "orders-handler-prod" is being updated now`},
		{"function still being created", deployStep(fnBuildS3URL, ""), func(h *lambdaHarness) { h.fn.fns[fnName].state = lambdatypes.StatePending },
			"function exists deploy-fn", `function "orders-handler-prod" is still being created`},
		{"alias missing", deployStep(fnBuildS3URL, "stable"), func(h *lambdaHarness) {},
			"alias exists deploy-fn", `alias "stable" does not exist on function "orders-handler-prod": create it first, Yumdrake does not create aliases`},
		{"alias not allowed to be read", deployStep(fnBuildS3URL, "live"), func(h *lambdaHarness) { h.fn.denied["lambda:GetAlias"] = true },
			"alias exists deploy-fn", "lambda:GetAlias failed: AccessDeniedException"},
		{"object missing", deployStep("s3://builds/nope/{version}.zip", ""), func(h *lambdaHarness) {},
			"source readable deploy-fn", "s3://builds/nope/1.2.3.zip does not exist"},
		{"bucket in another region", deployStep(fnBuildS3URL, ""), func(h *lambdaHarness) {
			h.deps.BucketRegion = func(context.Context, string) string { return "eu-central-1" }
		}, "source readable deploy-fn", `bucket builds is in eu-central-1, but function "orders-handler-prod" is in eu-west-1: Lambda reads its code from a bucket in its own region`},
		{"image tag missing", deployStep("", ""), func(h *lambdaHarness) {
			h.fn.fns[fnName].packageType = lambdatypes.PackageTypeImage
			delete(h.aws.images, "orders:1.2.3")
		}, "source readable deploy-fn", "no image with tag 1.2.3 in repository orders"},
		{"repository in another region", deployStep("", ""), func(h *lambdaHarness) {
			h.fn.fns[fnName].packageType = lambdatypes.PackageTypeImage
			useInventory(h.frontendHarness, spec.ServiceEnv{
				ECRRepository: "111122223333.dkr.ecr.eu-central-1.amazonaws.com/orders",
				Lambda:        &spec.LambdaBlock{Function: fnName, Region: region},
			})
		}, "source readable deploy-fn", "the image repository is in eu-central-1, but function \"orders-handler-prod\" is in eu-west-1: Lambda needs the image in its own region"},
		{"no ecr repository", deployStep("", ""), func(h *lambdaHarness) {
			h.fn.fns[fnName].packageType = lambdatypes.PackageTypeImage
			useInventory(h.frontendHarness, spec.ServiceEnv{Lambda: &spec.LambdaBlock{Function: fnName, Region: region}})
		}, "source readable deploy-fn", "the service has no ecr_repository: a function deployed from an image needs one"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			h, task := newLambdaHarness(t, []spec.Step{tc.step})
			tc.setup(h)
			out, m := h.run(t, task)
			c, ok := check(m, "orders", tc.checkName)
			if out.State != "failed" || !ok || c.Status != "failed" || !strings.Contains(c.Detail, tc.want) {
				t.Fatalf("state %q, check %+v (%v), want a failure containing %q", out.State, c, ok, tc.want)
			}
			if plan := lambdaPlanOf(t, m); !plan.Unreadable {
				t.Errorf("a failed plan must be marked unreadable: %+v", plan)
			}
			if strings.Contains(c.Detail, "secret") || strings.Contains(h.env.text(), "role/secret") || strings.Contains(h.env.text(), "secret detail") {
				t.Errorf("the AWS message leaked: %q / %s", c.Detail, h.env.text())
			}
		})
	}
}

func TestLambdaDeployDeniedNamesThePermission(t *testing.T) {
	h, task := newLambdaHarness(t, []spec.Step{deployStep(fnBuildS3URL, "live")})
	h.fn.denied["lambda:GetFunction"] = true
	_, m := h.run(t, task)
	c, _ := check(m, "orders", "function exists deploy-fn")
	if !strings.Contains(c.Detail, "the deployment role needs lambda:GetFunction") {
		t.Errorf("detail = %q", c.Detail)
	}
}

func TestLambdaDeployFromTheImagePinsTheDigestOfTheGroupVersion(t *testing.T) {
	h, task := newLambdaHarness(t, []spec.Step{deployStep("", "live")})
	h.fn.fns[fnName].packageType = lambdatypes.PackageTypeImage
	out, m := h.run(t, task)
	if out.State != "succeeded" {
		t.Fatalf("State = %q (%s: %s)", out.State, out.FailureShort, out.FailureDetail)
	}
	plan := lambdaPlanOf(t, m)
	if plan.Lambda == nil || plan.Lambda.PackageType != "Image" || plan.Lambda.Image != fnRepoURI+"@"+fnDigest || plan.From != "" || plan.Source != nil {
		t.Errorf("plan = %+v lambda %+v", plan, plan.Lambda)
	}
	if c, _ := check(m, "orders", "source readable deploy-fn"); c.Status != "passed" || !strings.Contains(c.Detail, fnDigest) {
		t.Errorf("check = %+v", c)
	}
	if h.aws.callCount("ecs:DescribeServices") != 0 {
		t.Error("the function's service has no ECS service to look at")
	}
}

func TestLambdaDeployFromTheWorkspaceIsReadWhenTheStepRuns(t *testing.T) {
	h, task := newLambdaHarness(t, []spec.Step{deployStep("src/dist", "live")})
	out, m := h.run(t, task)
	if out.State != "succeeded" {
		t.Fatalf("State = %q (%s: %s)", out.State, out.FailureShort, out.FailureDetail)
	}
	plan := lambdaPlanOf(t, m)
	if plan.From != "src/dist" || plan.Source != nil || plan.Unreadable {
		t.Errorf("plan = %+v", plan)
	}
	c, ok := check(m, "orders", "source readable deploy-fn")
	if !ok || c.Status != "not_verified" || !strings.Contains(c.Detail, "workspace") {
		t.Errorf("check = %+v (%v)", c, ok)
	}
	if calls := h.world.callsBy(account); len(calls) != 0 {
		t.Errorf("a workspace source reads no bucket at plan time: %v", calls)
	}
	// The workspace needs its bucket, as for every step that uses it.
	h2, task2 := newLambdaHarness(t, []spec.Step{deployStep("src/dist", "")})
	h2.deps.WorkspaceBucket = ""
	_, m2 := h2.run(t, task2)
	if c, ok := check(m2, "orders", "workspace configured"); !ok || c.Status != "failed" {
		t.Errorf("workspace check = %+v (%v)", c, ok)
	}
}

func invokeStep(payload, qualifier string) spec.Step {
	return spec.Step{Name: "warm", Use: "lambda-invoke", Group: "fns", Payload: payload, Qualifier: qualifier, ExpectText: `"ok":true`}
}

func TestLambdaInvokePlanPinsThePayloadAndTheQualifier(t *testing.T) {
	h, task := newLambdaHarness(t, []spec.Step{invokeStep(`{"env": "{env}", "mode": "{mode}"}`, "live")})
	out, m := h.run(t, task)
	if out.State != "succeeded" {
		t.Fatalf("State = %q (%s: %s)", out.State, out.FailureShort, out.FailureDetail)
	}
	plan := lambdaPlanOf(t, m)
	if plan.Use != "lambda-invoke" || plan.Payload != `{"env": "prod-1", "mode": "warm"}` || plan.Qualifier != "live" || plan.ExpectText != `"ok":true` ||
		plan.Lambda == nil || plan.Lambda.Function != fnName || plan.Lambda.Region != region || plan.Lambda.Restorable {
		t.Errorf("plan = %+v lambda %+v", plan, plan.Lambda)
	}
	if c, ok := check(m, "orders", "function exists warm"); !ok || c.Status != "passed" {
		t.Errorf("check = %+v (%v)", c, ok)
	}
	if h.fn.called("lambda:Invoke") != 0 {
		t.Error("planning must not call the function")
	}
}

func TestLambdaInvokeWithoutAPayloadSendsAnEmptyObject(t *testing.T) {
	h, task := newLambdaHarness(t, []spec.Step{invokeStep("", "")})
	_, m := h.run(t, task)
	if plan := lambdaPlanOf(t, m); plan.Payload != "{}" {
		t.Errorf("payload = %q", plan.Payload)
	}
}

// Review focus 5: a var holding a quote breaks the JSON; the plan refuses it.
func TestLambdaInvokePayloadThatIsNotJSONOnceFilledInFailsThePlan(t *testing.T) {
	h, task := newLambdaHarness(t, []spec.Step{invokeStep(`{"say": "{quoted}"}`, "")})
	out, m := h.run(t, task)
	c, ok := check(m, "orders", "placeholders warm")
	if out.State != "failed" || !ok || c.Status != "failed" || !strings.Contains(c.Detail, "payload is not valid JSON once the placeholders are filled in") {
		t.Fatalf("state %q, check %+v (%v)", out.State, c, ok)
	}
	if plan := lambdaPlanOf(t, m); !plan.Unreadable || plan.Payload != "" {
		t.Errorf("a refused payload must not be pinned: %+v", plan)
	}
}

func TestLambdaInvokePlanFailsForAMissingFunctionOrQualifier(t *testing.T) {
	cases := []struct {
		name      string
		setup     func(h *lambdaHarness)
		checkName string
		want      string
	}{
		{"function missing", func(h *lambdaHarness) { delete(h.fn.fns, fnName) }, "function exists warm", `function "orders-handler-prod" does not exist in eu-west-1`},
		{"qualifier missing", func(h *lambdaHarness) { delete(h.fn.fns[fnName].aliases, "live") }, "qualifier exists warm", `qualifier "live" does not exist on function "orders-handler-prod"`},
		{"denied", func(h *lambdaHarness) { h.fn.denied["lambda:GetFunction"] = true }, "function exists warm", "the deployment role needs lambda:GetFunction"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			h, task := newLambdaHarness(t, []spec.Step{invokeStep("", "live")})
			tc.setup(h)
			out, m := h.run(t, task)
			c, ok := check(m, "orders", tc.checkName)
			if out.State != "failed" || !ok || c.Status != "failed" || !strings.Contains(c.Detail, tc.want) {
				t.Fatalf("state %q, check %+v (%v), want %q", out.State, c, ok, tc.want)
			}
			if h.fn.called("lambda:Invoke") != 0 {
				t.Error("planning must not call the function")
			}
		})
	}
}

// A function can be called while an update is under way, and a function that is
// inactive still plans: only a deploy waits for an update, and only a function
// still being created is turned away.
func TestLambdaInvokePlansAFunctionThatIsBeingUpdated(t *testing.T) {
	h, task := newLambdaHarness(t, []spec.Step{invokeStep("", "")})
	h.fn.fns[fnName].lastUpdate = lambdatypes.LastUpdateStatusInProgress
	h.fn.fns[fnName].state = lambdatypes.StateInactive
	out, m := h.run(t, task)
	if c, _ := check(m, "orders", "function exists warm"); out.State != "succeeded" || c.Status != "passed" {
		t.Errorf("state %q, check %+v", out.State, c)
	}
}

func TestLambdaStepsNeedTheRunnerToHaveALambdaClient(t *testing.T) {
	h, task := newLambdaHarness(t, []spec.Step{invokeStep("", "")})
	previous := h.deps.Clients
	h.deps.Clients = func(cfg aws.Config) resolve.Clients {
		clients := previous(cfg)
		clients.Lambda = nil
		return clients
	}
	out, m := h.run(t, task)
	c, _ := check(m, "orders", "function exists warm")
	if out.State != "failed" || c.Status != "failed" || c.Detail != "this runner has no Lambda client" {
		t.Errorf("state %q, check %+v", out.State, c)
	}
}

// lambdaRestoreHarness is the lambda harness plus a finished source run #40
// that deployed the function and moved its alias from version 7 to version 8,
// and a restore task for it. The alias is at version 8 now.
func lambdaRestoreHarness(t *testing.T) (*lambdaHarness, queue.Claimed) {
	t.Helper()
	h, task := newLambdaHarness(t, []spec.Step{deployStep(fnBuildS3URL, "live")})
	h.fn.fns[fnName].aliases["live"] = "8"
	h.fn.fns[fnName].versions = []string{"6", "7", "8"}
	source := manifest.Manifest{RunID: sourceRunID, Environment: "prod-1", Label: "prod", AWSAccount: account,
		Services: []manifest.Service{{Name: "orders", Group: "fns", Steps: []manifest.StepPlan{{Name: "deploy-fn", Use: "lambda-deploy",
			Lambda: &manifest.PlannedLambda{Function: fnName, Region: region, Alias: "live", AliasVersion: "7", Restorable: true}}}}}}
	source.ID = manifest.Identity(source)
	h.deps.SourceRun = func(context.Context, int64) (store.Run, error) {
		return store.Run{ID: sourceRunID, Kind: "deploy", Manifest: mustJSON(t, source)}, nil
	}
	h.deps.RestoreScopes = func(context.Context, int64) (engine.RestoreScopes, error) {
		return engine.RestoreScopes{"orders": &engine.RestoreScope{Lambdas: []engine.LambdaSource{{
			Step: "deploy-fn", Use: "lambda-deploy", Function: fnName, Region: region, Alias: "live", From: "7", To: "8",
		}}}}, nil
	}
	restore := claimed(t, "prod", engine.Selection{"restore": {Services: map[string]string{"orders": ""}}})
	parent := int64(sourceRunID)
	restore.Run.Kind, restore.Run.ParentRunID = "restore", &parent
	restore.Run.JobSnapshot = task.Run.JobSnapshot
	return h, restore
}

func TestARestoreOfAFunctionPinsTheVersionToPointBackToAndTheOneItMustStillHold(t *testing.T) {
	h, task := lambdaRestoreHarness(t)
	out, m := h.run(t, task)
	if out.State != "succeeded" {
		t.Fatalf("State = %q (%s: %s)", out.State, out.FailureShort, out.FailureDetail)
	}
	orders := serviceOf(t, m, "orders")
	if len(orders.Steps) != 1 || orders.Steps[0].Name != "restore-lambda-deploy-fn" || orders.Steps[0].Use != "restore-lambda" || orders.Steps[0].Unreadable {
		t.Fatalf("steps = %+v", orders.Steps)
	}
	want := manifest.RestoreLambda{SourceRun: sourceRunID, SourceStep: "deploy-fn", Function: fnName, Region: region, Alias: "live", BackTo: "7", SetVersion: "8", AliasNow: "8"}
	if got := orders.Steps[0].RestoreLambda; got == nil || !reflect.DeepEqual(*got, want) {
		t.Errorf("restore pin = %+v, want %+v", got, want)
	}
	for _, name := range []string{"alias unchanged deploy-fn", "previous version exists deploy-fn"} {
		if c, ok := check(m, "orders", name); !ok || c.Status != "passed" {
			t.Errorf("check %q = %+v (%v)", name, c, ok)
		}
	}
	if orders.TargetTaskDefinition != "" || orders.ECSService != "" {
		t.Errorf("a function has no ECS side: %+v", orders)
	}
}

// Review focus 3, at plan time: an alias somebody moved since is left alone.
func TestARestoreFailsThePlanWhenTheAliasWasMovedSinceTheRun(t *testing.T) {
	h, task := lambdaRestoreHarness(t)
	h.fn.fns[fnName].aliases["live"] = "9"
	out, m := h.run(t, task)
	c, ok := check(m, "orders", "alias unchanged deploy-fn")
	if out.State != "failed" || !ok || c.Status != "failed" ||
		c.Detail != `alias "live" points at version 9 now, not at version 8 that run #40 set: it was changed since, so it is left as it is` {
		t.Fatalf("state %q, check %+v (%v)", out.State, c, ok)
	}
	if plan := serviceOf(t, m, "orders").Steps[0]; !plan.Unreadable {
		t.Errorf("a failed plan must be marked unreadable: %+v", plan)
	}
}

func TestARestoreFailsThePlanWhenThePreviousVersionIsGone(t *testing.T) {
	h, task := lambdaRestoreHarness(t)
	h.fn.fns[fnName].versions = []string{"6", "8"}
	out, m := h.run(t, task)
	c, ok := check(m, "orders", "previous version exists deploy-fn")
	if out.State != "failed" || !ok || c.Status != "failed" || c.Detail != `version 7 of function "orders-handler-prod" no longer exists` {
		t.Fatalf("state %q, check %+v (%v)", out.State, c, ok)
	}
}

const splitDetail = `alias "live" of function "orders-handler-prod" splits traffic between versions; lambda-deploy cannot move it`

func TestLambdaDeployPlanRefusesAnAliasThatSplitsTraffic(t *testing.T) {
	h, task := newLambdaHarness(t, []spec.Step{deployStep(fnBuildS3URL, "live")})
	h.world.objects[account]["builds/orders/1.2.3.zip"] = memObject{data: []byte("zip bytes"), versionID: "ver-1"}
	h.fn.fns[fnName].routing = map[string]map[string]float64{"live": {"6": 0.1}}
	out, m := h.run(t, task)
	c, ok := check(m, "orders", "alias exists deploy-fn")
	if out.State != "failed" || !ok || c.Status != "failed" || c.Detail != splitDetail {
		t.Fatalf("state %q, check %+v (%v)", out.State, c, ok)
	}
	if plan := lambdaPlanOf(t, m); !plan.Unreadable {
		t.Errorf("a failed plan must be marked unreadable: %+v", plan)
	}
}

func TestARestoreFailsThePlanWhenTheAliasSplitsTraffic(t *testing.T) {
	h, task := lambdaRestoreHarness(t)
	h.fn.fns[fnName].routing = map[string]map[string]float64{"live": {"7": 0.1}}
	out, m := h.run(t, task)
	c, ok := check(m, "orders", "alias unchanged deploy-fn")
	if out.State != "failed" || !ok || c.Status != "failed" || c.Detail != splitDetail {
		t.Fatalf("state %q, check %+v (%v)", out.State, c, ok)
	}
}

func TestLambdaDeployPlanSaysAnObjectWithoutAVersionIsNotPinnedByVersion(t *testing.T) {
	h, task := newLambdaHarness(t, []spec.Step{deployStep(fnBuildS3URL, "live")})
	h.world.objects[account]["builds/orders/1.2.3.zip"] = memObject{data: []byte("zip bytes")} // a bucket without versioning
	out, m := h.run(t, task)
	if out.State != "succeeded" {
		t.Fatalf("State = %q (%s)", out.State, out.FailureShort)
	}
	c, _ := check(m, "orders", "source readable deploy-fn")
	if !strings.Contains(c.Detail, "not pinned by version") || !strings.Contains(c.Detail, "ETag") {
		t.Errorf("detail = %q", c.Detail)
	}
	h2, task2 := newLambdaHarness(t, []spec.Step{deployStep(fnBuildS3URL, "live")})
	h2.world.objects[account]["builds/orders/1.2.3.zip"] = memObject{data: []byte("zip bytes"), versionID: "ver-1"}
	_, m2 := h2.run(t, task2)
	if c2, _ := check(m2, "orders", "source readable deploy-fn"); strings.Contains(c2.Detail, "not pinned") {
		t.Errorf("a versioned object was called unpinned: %q", c2.Detail)
	}
}

// A Lambda step whose when is false for the service is not planned: the
// function is not read, no check is made and no step is recorded.
func TestSkippedLambdaStepsReadNothingAndLeaveNoStep(t *testing.T) {
	deploy := deployStep(fnBuildS3URL, "live")
	deploy.When = `{label} == "dev"`
	invoke := invokeStep("", "")
	invoke.When = `{label} == "dev"`
	h, task := newLambdaHarness(t, []spec.Step{deploy, invoke})
	out, m := h.run(t, task)
	if out.State != "succeeded" {
		t.Fatalf("State = %q (%s: %s)", out.State, out.FailureShort, out.FailureDetail)
	}
	if steps := serviceOf(t, m, "orders").Steps; len(steps) != 0 {
		t.Errorf("steps = %+v, want none", steps)
	}
	if n := len(h.fn.calls); n != 0 {
		t.Errorf("the plan of skipped Lambda steps called Lambda: %v", h.fn.calls)
	}
}

// A restore cannot undo Terraform: the plan lists each terraducktel-apply step
// of the source run as not restored, with the link to its TerraDuckTel run.
func TestARestoreListsTheTerraDuckTelApplyStepsAsNotRestored(t *testing.T) {
	h, task := lambdaRestoreHarness(t)
	scopes := h.deps.RestoreScopes
	h.deps.RestoreScopes = func(ctx context.Context, run int64) (engine.RestoreScopes, error) {
		out, err := scopes(ctx, run)
		out["orders"].TerraDuckTel = []engine.TerraDuckTelSource{{Step: "net", RunURL: "https://tdt.example/runs/r1"}}
		return out, err
	}
	out, m := h.run(t, task)
	if out.State != "succeeded" {
		t.Fatalf("State = %q (%s: %s)", out.State, out.FailureShort, out.FailureDetail)
	}
	var listed []manifest.StepPlan
	for _, step := range serviceOf(t, m, "orders").Steps {
		if step.NotRestored != "" {
			listed = append(listed, step)
		}
	}
	if len(listed) != 1 || listed[0].Name != "net" || listed[0].Use != "terraducktel-apply" ||
		listed[0].NotRestored != "Terraform changes are not undone; see https://tdt.example/runs/r1" {
		t.Fatalf("not restored steps = %+v", listed)
	}
}
