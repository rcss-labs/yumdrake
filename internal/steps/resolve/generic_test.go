package resolve_test

import (
	"bytes"
	"context"
	"crypto/md5" //nolint:gosec // S3 ETags are MD5; this is a fixture, not a security use
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"reflect"
	"sort"
	"strings"
	"sync"
	"testing"

	"github.com/aws/aws-sdk-go-v2/aws"
	"github.com/aws/aws-sdk-go-v2/service/cloudfront"
	cftypes "github.com/aws/aws-sdk-go-v2/service/cloudfront/types"
	"github.com/aws/aws-sdk-go-v2/service/s3"
	s3types "github.com/aws/aws-sdk-go-v2/service/s3/types"
	"github.com/aws/aws-sdk-go-v2/service/sts"
	"github.com/aws/smithy-go"

	"github.com/rcss-labs/yumdrake/internal/awsx"
	"github.com/rcss-labs/yumdrake/internal/engine"
	"github.com/rcss-labs/yumdrake/internal/manifest"
	"github.com/rcss-labs/yumdrake/internal/queue"
	"github.com/rcss-labs/yumdrake/internal/spec"
	"github.com/rcss-labs/yumdrake/internal/steps/resolve"
	"github.com/rcss-labs/yumdrake/internal/store"
)

// Accounts of the generic-step tests. account (the environment's) is in resolve_test.go.
const (
	buildAccount   = "555566667777"
	siteAccount    = "666677778888"
	configAccount  = "444455556666"
	unknownAccount = "999900001111"
)

// s3World is an in-memory S3 with one namespace of objects per account and a
// record of which account made which call.
type s3World struct {
	mu      sync.Mutex
	objects map[string]map[string]memObject // account -> "bucket/key"
	calls   []string                        // "<account> <op> <bucket>/<key>"
	// unreachable lists "<account> <bucket>" pairs HeadBucket refuses.
	unreachable map[string]bool
	// unreadable lists "<account> <bucket>/<key>" objects HeadObject refuses.
	unreadable map[string]bool
	// owners maps a bucket to the account that owns it. A request whose
	// expected owner (what the credential's configuration is bound to) is not
	// that account gets 403, as S3 answers; a bucket not listed has no owner check.
	owners map[string]string
	// distributions lists "<account> <id>" pairs GetDistribution finds.
	distributions map[string]bool
}

type memObject struct {
	data      []byte
	versionID string
}

func newS3World() *s3World {
	return &s3World{objects: map[string]map[string]memObject{}, unreachable: map[string]bool{}, unreadable: map[string]bool{}, owners: map[string]string{}, distributions: map[string]bool{}}
}

func (w *s3World) put(account, bucketKey string, data []byte) {
	if w.objects[account] == nil {
		w.objects[account] = map[string]memObject{}
	}
	w.objects[account][bucketKey] = memObject{data: data}
}

func (w *s3World) record(account, op, target string) {
	w.mu.Lock()
	w.calls = append(w.calls, account+" "+op+" "+target)
	w.mu.Unlock()
}

func (w *s3World) callsBy(account string) []string {
	w.mu.Lock()
	defer w.mu.Unlock()
	var out []string
	for _, call := range w.calls {
		if strings.HasPrefix(call, account+" ") {
			out = append(out, call)
		}
	}
	return out
}

func etagOf(data []byte) string {
	sum := md5.Sum(data) //nolint:gosec // see import
	return `"` + hex.EncodeToString(sum[:]) + `"`
}

// accountS3 is the S3 and STS client of one account.
type accountS3 struct {
	w       *s3World
	account string
	// bound is the expected bucket owner the client's configuration carries.
	bound string
}

// ownerRefusal is S3's answer when the bucket belongs to another account.
func (c accountS3) ownerRefusal(bucket string) error {
	if owner, ok := c.w.owners[bucket]; ok && owner != c.bound {
		return &smithy.GenericAPIError{Code: "Forbidden", Message: "403 Forbidden"}
	}
	return nil
}

func (c accountS3) GetCallerIdentity(context.Context, *sts.GetCallerIdentityInput, ...func(*sts.Options)) (*sts.GetCallerIdentityOutput, error) {
	return &sts.GetCallerIdentityOutput{Account: aws.String(c.account)}, nil
}

func (c accountS3) lookup(bucket, key string) (memObject, bool) {
	c.w.mu.Lock()
	defer c.w.mu.Unlock()
	obj, ok := c.w.objects[c.account][bucket+"/"+key]
	return obj, ok
}

func (c accountS3) GetObject(_ context.Context, in *s3.GetObjectInput, _ ...func(*s3.Options)) (*s3.GetObjectOutput, error) {
	c.w.record(c.account, "GetObject", aws.ToString(in.Bucket)+"/"+aws.ToString(in.Key))
	if err := c.ownerRefusal(aws.ToString(in.Bucket)); err != nil {
		return nil, err
	}
	obj, ok := c.lookup(aws.ToString(in.Bucket), aws.ToString(in.Key))
	if !ok {
		return nil, &s3types.NoSuchKey{Message: aws.String("no such key")}
	}
	return &s3.GetObjectOutput{Body: io.NopCloser(bytes.NewReader(obj.data)), ContentLength: aws.Int64(int64(len(obj.data)))}, nil
}

func (c accountS3) HeadObject(_ context.Context, in *s3.HeadObjectInput, _ ...func(*s3.Options)) (*s3.HeadObjectOutput, error) {
	c.w.record(c.account, "HeadObject", aws.ToString(in.Bucket)+"/"+aws.ToString(in.Key))
	if err := c.ownerRefusal(aws.ToString(in.Bucket)); err != nil {
		return nil, err
	}
	if c.w.unreadable[c.account+" "+aws.ToString(in.Bucket)+"/"+aws.ToString(in.Key)] {
		return nil, &smithy.GenericAPIError{Code: "AccessDenied", Message: "denied"}
	}
	obj, ok := c.lookup(aws.ToString(in.Bucket), aws.ToString(in.Key))
	if !ok {
		return nil, &s3types.NotFound{Message: aws.String("not found")}
	}
	out := &s3.HeadObjectOutput{ETag: aws.String(etagOf(obj.data)), ContentLength: aws.Int64(int64(len(obj.data)))}
	if obj.versionID != "" {
		out.VersionId = aws.String(obj.versionID)
	}
	return out, nil
}

func (c accountS3) ListObjectsV2(_ context.Context, in *s3.ListObjectsV2Input, _ ...func(*s3.Options)) (*s3.ListObjectsV2Output, error) {
	bucket, prefix := aws.ToString(in.Bucket), aws.ToString(in.Prefix)
	c.w.record(c.account, "ListObjectsV2", bucket+"/"+prefix)
	if err := c.ownerRefusal(bucket); err != nil {
		return nil, err
	}
	c.w.mu.Lock()
	defer c.w.mu.Unlock()
	var keys []string
	for bucketKey := range c.w.objects[c.account] {
		if key, ok := strings.CutPrefix(bucketKey, bucket+"/"); ok && strings.HasPrefix(key, prefix) {
			keys = append(keys, key)
		}
	}
	sort.Strings(keys)
	out := &s3.ListObjectsV2Output{}
	for _, key := range keys {
		obj := c.w.objects[c.account][bucket+"/"+key]
		out.Contents = append(out.Contents, s3types.Object{Key: aws.String(key), ETag: aws.String(etagOf(obj.data)), Size: aws.Int64(int64(len(obj.data)))})
	}
	out.KeyCount = aws.Int32(int32(len(keys))) //nolint:gosec // test fixture sizes
	return out, nil
}

func (c accountS3) HeadBucket(_ context.Context, in *s3.HeadBucketInput, _ ...func(*s3.Options)) (*s3.HeadBucketOutput, error) {
	c.w.record(c.account, "HeadBucket", aws.ToString(in.Bucket))
	if err := c.ownerRefusal(aws.ToString(in.Bucket)); err != nil {
		return nil, err
	}
	if c.w.unreachable[c.account+" "+aws.ToString(in.Bucket)] {
		return nil, &smithy.GenericAPIError{Code: "AccessDenied", Message: "denied"}
	}
	return &s3.HeadBucketOutput{}, nil
}

// GetDistribution answers for the distributions the world lists.
func (c accountS3) GetDistribution(_ context.Context, in *cloudfront.GetDistributionInput, _ ...func(*cloudfront.Options)) (*cloudfront.GetDistributionOutput, error) {
	c.w.record(c.account, "GetDistribution", aws.ToString(in.Id))
	if !c.w.distributions[c.account+" "+aws.ToString(in.Id)] {
		return nil, &cftypes.NoSuchDistribution{Message: aws.String("secret detail")}
	}
	return &cloudfront.GetDistributionOutput{Distribution: &cftypes.Distribution{
		Id: in.Id, Status: aws.String("Deployed"), DomainName: aws.String("d111.cloudfront.net"),
	}}, nil
}

// GetDistributionConfig is not used by the generic steps.
func (c accountS3) GetDistributionConfig(_ context.Context, in *cloudfront.GetDistributionConfigInput, _ ...func(*cloudfront.Options)) (*cloudfront.GetDistributionConfigOutput, error) {
	c.w.record(c.account, "GetDistributionConfig", aws.ToString(in.Id))
	return nil, &cftypes.NoSuchDistribution{Message: aws.String("secret detail")}
}

// frontendHarness is the harness with a multi-account S3, a non-ECS service
// "site" with vars, and the job steps given.
type frontendHarness struct {
	*harness
	world *s3World
}

func newFrontendHarness(t *testing.T, steps []spec.Step) (*frontendHarness, queue.Claimed) {
	t.Helper()
	h := newHarness()
	world := newS3World()
	h.deps.AWS = func(_ context.Context, accountID, region, session string) (aws.Config, error) {
		if accountID == unknownAccount {
			return aws.Config{}, fmt.Errorf("account %s is not connected", accountID)
		}
		h.sessions = append(h.sessions, session)
		// The provider binds every connected account's configuration to the account.
		return awsx.BindBucketOwner(aws.Config{Region: region, AppID: accountID}, accountID), nil
	}
	h.deps.WorkspaceBucket = "yd-workspace"
	h.deps.BucketRegion = func(context.Context, string) string { return region }
	h.deps.Clients = func(cfg aws.Config) resolve.Clients {
		client := accountS3{w: world, account: cfg.AppID, bound: awsx.BucketOwnerOf(cfg)}
		return resolve.Clients{ECS: h.aws, ECR: h.aws, S3: client, STS: client, Scaling: h.aws, CloudFront: client}
	}
	inv := inventory()
	inv.Services["site"] = spec.Service{Name: "site", Environments: map[string]spec.ServiceEnv{"prod-1": {
		Vars: map[string]string{"bucket": "site-bucket", "dist": "E1"},
	}}}
	h.deps.Inventory = func(context.Context, int64) (spec.Inventory, error) { return inv, nil }
	sel := engine.Selection{"site": {Version: "1.2.3", Services: map[string]string{"site": ""}}}
	task := claimed(t, "prod", sel)
	task.Run.JobSnapshot = mustJSON(t, spec.Job{
		ID: testJobID, Groups: []spec.Group{{ID: "site", Services: []string{"site"}}}, Steps: steps,
	})
	return &frontendHarness{harness: h, world: world}, task
}

func getStep(from, fromAccount string) spec.Step {
	return spec.Step{Name: "pull", Use: "s3-action", Do: "get", Group: "site", From: from, FromAccount: fromAccount, To: "in"}
}

func TestNonECSServiceResolvesWithoutAnyECSOrECRCall(t *testing.T) {
	h, task := newFrontendHarness(t, []spec.Step{{Name: "check", Use: "verify", Group: "site", URL: "https://{service}.example.com"}})
	out, m := h.run(t, task)
	if out.State != "succeeded" {
		t.Fatalf("State = %q (%s: %s)", out.State, out.FailureShort, out.FailureDetail)
	}
	for _, call := range []string{"ecs:DescribeServices", "ecs:DescribeTaskDefinition", "ecr:DescribeImages"} {
		if h.aws.callCount(call) != 0 {
			t.Errorf("%s was called for a service without ECS fields", call)
		}
	}
	site := serviceOf(t, m, "site")
	if site.ECSService != "" || site.PreviousTaskDefinition != "" || site.ImageDigest != "" {
		t.Errorf("site = %+v", site)
	}
	if _, found := check(m, "site", "service exists"); found {
		t.Error("a service without ECS fields has no service-exists check")
	}
	if len(site.Steps) != 1 || site.Steps[0].URL != "https://site.example.com" {
		t.Errorf("resolved steps = %+v", site.Steps)
	}
}

func TestGetPinsTheObjectAndReadsItWithTheSourceAccountsCredential(t *testing.T) {
	h, task := newFrontendHarness(t, []spec.Step{getStep("s3://builds/{version}/site.zip", buildAccount)})
	h.world.put(buildAccount, "builds/1.2.3/site.zip", []byte("zip-bytes"))
	// The environment's own account has the same key with other bytes: reading
	// it by mistake would pin the wrong object.
	h.world.put(account, "builds/1.2.3/site.zip", []byte("another"))
	out, m := h.run(t, task)
	if out.State != "succeeded" {
		t.Fatalf("State = %q (%s: %s)", out.State, out.FailureShort, out.FailureDetail)
	}
	step := serviceOf(t, m, "site").Steps[0]
	if step.From != "s3://builds/1.2.3/site.zip" || step.FromAccount != buildAccount || step.To != "in" {
		t.Errorf("step = %+v", step)
	}
	if step.Source == nil || step.Source.Count != 1 || step.Source.TotalSize != 9 || step.Source.Objects[0].ETag != etagOf([]byte("zip-bytes")) {
		t.Errorf("source = %+v", step.Source)
	}
	if c, ok := check(m, "site", "source readable pull"); !ok || c.Status != "passed" {
		t.Errorf("check = %+v, %v", c, ok)
	}
	if calls := h.world.callsBy(buildAccount); len(calls) == 0 || !strings.Contains(strings.Join(calls, "\n"), "HeadObject builds/1.2.3/site.zip") {
		t.Errorf("the source account's credential was not used: %v", calls)
	}
	for _, call := range h.world.callsBy(account) {
		if strings.Contains(call, "builds/") {
			t.Errorf("the environment's credential touched the source: %s", call)
		}
	}
}

func TestGetOfAMissingObjectFailsTheSourceCheck(t *testing.T) {
	h, task := newFrontendHarness(t, []spec.Step{getStep("s3://builds/{version}/site.zip", "")})
	out, m := h.run(t, task)
	if out.State != "failed" {
		t.Fatalf("State = %q, want failed", out.State)
	}
	if c, _ := check(m, "site", "source readable pull"); c.Status != "failed" || !strings.Contains(c.Detail, "does not exist") {
		t.Errorf("check = %+v", c)
	}
}

func TestGetOfAPrefixPinsCountSizeAndListHash(t *testing.T) {
	h, task := newFrontendHarness(t, []spec.Step{getStep("s3://builds/{version}/", "")})
	h.world.put(account, "builds/1.2.3/a.js", []byte("aaa"))
	h.world.put(account, "builds/1.2.3/b/c.css", []byte("cc"))
	h.world.put(account, "builds/1.2.4/other", []byte("zz"))
	_, m := h.run(t, task)
	first := serviceOf(t, m, "site").Steps[0].Source
	if first == nil || !first.Prefix || first.Count != 2 || first.TotalSize != 5 || first.ListHash == "" {
		t.Fatalf("source = %+v", first)
	}
	// An object that changed under the prefix changes the hash and the identity.
	h.world.put(account, "builds/1.2.3/a.js", []byte("AAA"))
	h2, task2 := h, task
	_, m2 := h2.run(t, task2)
	second := serviceOf(t, m2, "site").Steps[0].Source
	if second.ListHash == first.ListHash || m2.ID == m.ID {
		t.Error("a changed object must change the pinned hash and the identity")
	}
}

func TestPutChecksTheDestinationWithTheDestinationAccount(t *testing.T) {
	step := spec.Step{Name: "save", Use: "s3-action", Do: "put", Group: "site", From: "in", To: "s3://{bucket}/backup/", ToAccount: siteAccount}
	h, task := newFrontendHarness(t, []spec.Step{step})
	out, m := h.run(t, task)
	if out.State != "succeeded" {
		t.Fatalf("State = %q (%s)", out.State, out.FailureDetail)
	}
	if got := h.world.callsBy(siteAccount); len(got) != 1 || got[0] != siteAccount+" HeadBucket site-bucket" {
		t.Errorf("calls by the destination account = %v", got)
	}
	if c, _ := check(m, "site", "destination reachable save"); c.Status != "passed" {
		t.Errorf("check = %+v", c)
	}

	h.world.unreachable[siteAccount+" site-bucket"] = true
	out, m = h.run(t, task)
	if c, _ := check(m, "site", "destination reachable save"); out.State != "failed" || c.Status != "failed" || !strings.Contains(c.Detail, "AccessDenied") {
		t.Errorf("state %q, check %+v", out.State, c)
	}
}

// A bucket belongs to one account. A step whose destination account is not the
// bucket's owner is not a change in the owner's account, so the plan must refuse
// it with a clear message instead of passing it as a change in another account.
func TestPutToABucketOfAnotherAccountFailsTheDestinationCheck(t *testing.T) {
	for _, step := range []spec.Step{
		{Name: "save", Use: "s3-action", Do: "put", Group: "site", From: "in", To: "s3://{bucket}/backup/", ToAccount: siteAccount},
		{Name: "save", Use: "s3-action", Do: "put", Group: "site", From: "in", To: "s3://{bucket}/backup/"}, // the environment's account
		{Name: "save", Use: "s3-publish", Group: "site", From: "dist", To: "s3://{bucket}/live/", ToAccount: siteAccount},
	} {
		h, task := newFrontendHarness(t, []spec.Step{step})
		h.world.owners["site-bucket"] = configAccount // not siteAccount, not the environment's account
		out, m := h.run(t, task)
		c, _ := check(m, "site", "destination reachable save")
		if out.State != "failed" || c.Status != "failed" || !strings.Contains(c.Detail, "is not owned by account") {
			t.Errorf("%s: state %q, check %+v", step.Use, out.State, c)
		}
		if strings.Contains(c.Detail, "answers to account") {
			t.Errorf("%s: the check claims the bucket answers to the account: %q", step.Use, c.Detail)
		}

		h.world.owners["site-bucket"] = step.ToAccount
		if step.ToAccount == "" {
			h.world.owners["site-bucket"] = account
		}
		if out, m = h.run(t, task); out.State != "succeeded" {
			c, _ = check(m, "site", "destination reachable save")
			t.Errorf("%s: a bucket owned by the step's account: state %q, check %+v", step.Use, out.State, c)
		}
	}
}

func TestDeleteShowsTheCountAndRefusesMoreThanMaxObjects(t *testing.T) {
	step := spec.Step{Name: "clean", Use: "s3-action", Do: "delete", Group: "site", Target: "s3://{bucket}/old/", Account: siteAccount, MaxObjects: 2}
	h, task := newFrontendHarness(t, []spec.Step{step})
	h.world.put(siteAccount, "site-bucket/old/a", []byte("1"))
	h.world.put(siteAccount, "site-bucket/old/b", []byte("22"))
	h.world.put(siteAccount, "site-bucket/older/c", []byte("333")) // not under old/
	out, m := h.run(t, task)
	if out.State != "succeeded" {
		t.Fatalf("State = %q (%s)", out.State, out.FailureDetail)
	}
	if matched := serviceOf(t, m, "site").Steps[0].Matched; matched == nil || matched.Count != 2 || matched.TotalSize != 3 {
		t.Errorf("matched = %+v", matched)
	}
	h.world.put(siteAccount, "site-bucket/old/c", []byte("3"))
	out, m = h.run(t, task)
	c, _ := check(m, "site", "target listed clean")
	if out.State != "failed" || c.Status != "failed" || !strings.Contains(c.Detail, "max_objects") {
		t.Errorf("state %q, check %+v", out.State, c)
	}
}

func TestDeleteOfOneKeyDoesNotMatchLongerKeys(t *testing.T) {
	step := spec.Step{Name: "clean", Use: "s3-action", Do: "delete", Group: "site", Target: "s3://{bucket}/index.html"}
	h, task := newFrontendHarness(t, []spec.Step{step})
	h.world.put(account, "site-bucket/index.html", []byte("x"))
	h.world.put(account, "site-bucket/index.html.map", []byte("y"))
	_, m := h.run(t, task)
	if matched := serviceOf(t, m, "site").Steps[0].Matched; matched == nil || matched.Count != 1 {
		t.Errorf("matched = %+v, want exactly the one key", matched)
	}
}

func TestAnAccountThatIsNotConnectedFailsTheStepsCheck(t *testing.T) {
	h, task := newFrontendHarness(t, []spec.Step{getStep("s3://builds/x.zip", unknownAccount)})
	out, m := h.run(t, task)
	c, _ := check(m, "site", "source readable pull")
	if out.State != "failed" || c.Status != "failed" {
		t.Errorf("state %q, check %+v", out.State, c)
	}
	if strings.Contains(c.Detail, "is not connected") {
		t.Errorf("the provider's own error text must not be shown: %s", c.Detail)
	}
}

func TestTomlSourceIsReadWithItsSourceAccount(t *testing.T) {
	h, task := newFrontendHarness(t, nil)
	inv := inventory()
	inv.Services["site"] = spec.Service{Name: "site", Environments: map[string]spec.ServiceEnv{"prod-1": {
		Tomls: []spec.Toml{{
			Name: "app.toml", Source: "s3://cfg-source/app.toml", Destination: "s3://cfg-dest/site/app.toml", SourceAccount: configAccount,
		}},
	}}}
	h.deps.Inventory = func(context.Context, int64) (spec.Inventory, error) { return inv, nil }
	h.world.put(configAccount, "cfg-source/app.toml", []byte("a = 1\n"))
	h.world.put(account, "cfg-source/app.toml", []byte("wrong = 1\n"))
	task = withVersionedConfig(task)
	out, m := h.run(t, task)
	if out.State != "succeeded" {
		t.Fatalf("State = %q (%s)", out.State, out.FailureDetail)
	}
	item := serviceOf(t, m, "site").Config[0]
	if item.SHA256 != sha([]byte("a = 1\n")) {
		t.Errorf("the source was read with the wrong account: sha %s", item.SHA256)
	}
	if got := strings.Join(h.world.callsBy(configAccount), ";"); !strings.Contains(got, "GetObject cfg-source/app.toml") {
		t.Errorf("source account calls: %s", got)
	}
	for _, call := range h.world.callsBy(account) {
		if strings.Contains(call, "cfg-source") {
			t.Errorf("the environment's account read the source: %s", call)
		}
	}
	if !strings.Contains(strings.Join(h.world.callsBy(account), ";"), "GetObject cfg-dest/site/app.toml") {
		t.Errorf("the destination is read with the environment's account: %v", h.world.callsBy(account))
	}
}

// withVersionedConfig makes the job a copy-config one, so the TOML is read.
func withVersionedConfig(task queue.Claimed) queue.Claimed {
	task.Run.JobSnapshot = mustJSONNoT(spec.Job{
		ID: testJobID, Groups: []spec.Group{{ID: "site", Services: []string{"site"}}},
		Steps: []spec.Step{{Name: "config", Use: "copy-config", Group: "site"}},
	})
	return task
}

func mustJSONNoT(v any) []byte {
	b, err := jsonMarshal(v)
	if err != nil {
		panic(err)
	}
	return b
}

func TestExistingServicesGetNoStepPlans(t *testing.T) {
	h := newHarness()
	_, m := h.run(t, withJob(t, claimed(t, "prod", defaultSelection())))
	for _, s := range m.Services {
		if len(s.Steps) != 0 {
			t.Errorf("%s has step plans: %+v", s.Name, s.Steps)
		}
	}
	_ = manifest.Manifest{}
}

func jsonMarshal(v any) ([]byte, error) { return json.Marshal(v) }

func TestAWorkspaceStepFailsThePlanWhenNoWorkspaceBucketIsConfigured(t *testing.T) {
	h, task := newFrontendHarness(t, []spec.Step{getStep("s3://builds/x.zip", "")})
	h.world.put(account, "builds/x.zip", []byte("z"))
	h.deps.WorkspaceBucket = ""
	out, m := h.run(t, task)
	c, ok := check(m, "site", "workspace configured")
	if out.State != "failed" || !ok || c.Status != "failed" || !strings.Contains(c.Detail, "YUMDRAKE_WORKSPACE_BUCKET") {
		t.Errorf("state %q, check %+v (%v)", out.State, c, ok)
	}

	// A delete uses no workspace and plans without one.
	del := spec.Step{Name: "clean", Use: "s3-action", Do: "delete", Group: "site", Target: "s3://{bucket}/old/"}
	h2, task2 := newFrontendHarness(t, []spec.Step{del})
	h2.deps.WorkspaceBucket = ""
	if out, _ := h2.run(t, task2); out.State != "succeeded" {
		t.Errorf("a delete needs no workspace: %q %s", out.State, out.FailureDetail)
	}
}

func runCodeStep() spec.Step {
	return spec.Step{Name: "build", Use: "run-code", Group: "site", Image: "node:20.11-alpine", Code: "npm run build\n", Keep: []string{"dist"}}
}

func TestARunCodeStepFailsThePlanWhenTheRunnerCannotStartTasks(t *testing.T) {
	missing := []string{"YUMDRAKE_RUN_CODE_CLUSTER", "YUMDRAKE_RUN_CODE_LOG_GROUP"}
	h, task := newFrontendHarness(t, []spec.Step{runCodeStep()})
	h.deps.RunCodeMissing = missing
	out, m := h.run(t, task)
	c, ok := check(m, "site", "run-code is configured")
	if out.State != "failed" || !ok || c.Status != "failed" {
		t.Fatalf("state %q, check %+v (%v)", out.State, c, ok)
	}
	for _, name := range missing {
		if !strings.Contains(c.Detail, name) {
			t.Errorf("the check does not name %s: %q", name, c.Detail)
		}
	}

	t.Run("a runner with every setting passes the check", func(t *testing.T) {
		h, task := newFrontendHarness(t, []spec.Step{runCodeStep()})
		_, m := h.run(t, task)
		if c, ok := check(m, "site", "run-code is configured"); !ok || c.Status != "passed" {
			t.Errorf("check %+v (%v)", c, ok)
		}
	})
	t.Run("a job without run-code is not asked", func(t *testing.T) {
		h, task := newFrontendHarness(t, []spec.Step{getStep("s3://builds/x.zip", "")})
		h.world.put(account, "builds/x.zip", []byte("z"))
		h.deps.RunCodeMissing = missing
		_, m := h.run(t, task)
		if _, ok := check(m, "site", "run-code is configured"); ok {
			t.Error("a check that does not apply was added")
		}
	})
}

func TestPublishChecksTheDestinationAndShowsTheLivePrefix(t *testing.T) {
	step := spec.Step{Name: "publish", Use: "s3-publish", Group: "site", From: "dist", To: "s3://{bucket}/live/", ToAccount: siteAccount}
	h, task := newFrontendHarness(t, []spec.Step{step})
	h.world.put(siteAccount, "site-bucket/live/index.html", []byte("<html>"))
	h.world.put(siteAccount, "site-bucket/live/app.js", []byte("js"))
	h.world.put(siteAccount, "site-bucket/other/x", []byte("not under the prefix"))
	out, m := h.run(t, task)
	if out.State != "succeeded" {
		t.Fatalf("State = %q (%s)", out.State, out.FailureDetail)
	}
	c, _ := check(m, "site", "destination reachable publish")
	if c.Status != "passed" || !strings.Contains(c.Detail, "2 objects (8 bytes)") || !strings.Contains(c.Detail, "known after the build") {
		t.Errorf("check = %+v", c)
	}
	// The live prefix is shown, not pinned: it is not part of the manifest's identity.
	if plan := serviceOf(t, m, "site").Steps[0]; plan.Source != nil {
		t.Errorf("the live prefix must not be pinned in the manifest: %+v", plan.Source)
	}
	for _, call := range h.world.callsBy(account) {
		if strings.Contains(call, "site-bucket") {
			t.Errorf("the environment's account touched the destination: %s", call)
		}
	}
}

func TestPublishToAnUnreachableBucketFailsTheCheck(t *testing.T) {
	step := spec.Step{Name: "publish", Use: "s3-publish", Group: "site", From: "dist", To: "s3://{bucket}/live/", ToAccount: siteAccount}
	h, task := newFrontendHarness(t, []spec.Step{step})
	h.world.unreachable[siteAccount+" site-bucket"] = true
	out, m := h.run(t, task)
	c, _ := check(m, "site", "destination reachable publish")
	if out.State != "failed" || c.Status != "failed" || !strings.Contains(c.Detail, "AccessDenied") {
		t.Errorf("state %q, check %+v", out.State, c)
	}
}

func TestInvalidationChecksTheDistributionWithTheAccountInItsARN(t *testing.T) {
	step := spec.Step{Name: "invalidate", Use: "cf-invalidation", Group: "site", Distribution: "arn:aws:cloudfront::" + siteAccount + ":distribution/{dist}"}
	h, task := newFrontendHarness(t, []spec.Step{step})
	h.world.distributions[siteAccount+" E1"] = true
	out, m := h.run(t, task)
	if out.State != "succeeded" {
		t.Fatalf("State = %q (%s)", out.State, out.FailureDetail)
	}
	c, _ := check(m, "site", "distribution exists invalidate")
	if c.Status != "passed" || !strings.Contains(c.Detail, "E1") || !strings.Contains(c.Detail, siteAccount) {
		t.Errorf("check = %+v", c)
	}
	for _, call := range h.world.callsBy(account) {
		if strings.Contains(call, "GetDistribution") {
			t.Errorf("the environment's account asked about the distribution: %s", call)
		}
	}

	delete(h.world.distributions, siteAccount+" E1")
	out, m = h.run(t, task)
	c, _ = check(m, "site", "distribution exists invalidate")
	if out.State != "failed" || c.Status != "failed" || !strings.Contains(c.Detail, "NoSuchDistribution") || strings.Contains(c.Detail, "secret detail") {
		t.Errorf("state %q, check %+v", out.State, c)
	}
}

func TestInvalidationOfSeveralDistributionsChecksEachWithTheAccountInItsARN(t *testing.T) {
	const otherAccount = "444455556666"
	arnOf := func(account, id string) string { return "arn:aws:cloudfront::" + account + ":distribution/" + id }
	step := spec.Step{Name: "invalidate", Use: "cf-invalidation", Group: "site", Distributions: []string{arnOf(siteAccount, "E1"), arnOf(otherAccount, "E2"), arnOf(siteAccount, "E3")}}
	h, task := newFrontendHarness(t, []spec.Step{step})
	h.world.distributions[siteAccount+" E1"] = true
	h.world.distributions[otherAccount+" E2"] = true
	h.world.distributions[siteAccount+" E3"] = true
	out, m := h.run(t, task)
	if out.State != "succeeded" {
		t.Fatalf("State = %q (%s)", out.State, out.FailureDetail)
	}
	for id, account := range map[string]string{"E1": siteAccount, "E2": otherAccount, "E3": siteAccount} {
		c, found := check(m, "site", "distribution exists invalidate "+id)
		if !found || c.Status != "passed" || !strings.Contains(c.Detail, id) || !strings.Contains(c.Detail, account) {
			t.Errorf("check for %s = %+v (found %v)", id, c, found)
		}
	}
	plan := serviceOf(t, m, "site").Steps[0]
	if !reflect.DeepEqual(plan.Distributions, step.Distributions) || plan.Distribution != "" {
		t.Errorf("plan distributions = %v, distribution %q", plan.Distributions, plan.Distribution)
	}

	// One missing distribution fails its own check and the plan, and the others are still checked.
	delete(h.world.distributions, otherAccount+" E2")
	out, m = h.run(t, task)
	missing, _ := check(m, "site", "distribution exists invalidate E2")
	if out.State != "failed" || missing.Status != "failed" || !strings.Contains(missing.Detail, "NoSuchDistribution") {
		t.Errorf("state %q, check %+v", out.State, missing)
	}
	for _, id := range []string{"E1", "E3"} {
		if c, found := check(m, "site", "distribution exists invalidate "+id); !found || c.Status != "passed" {
			t.Errorf("check for %s = %+v (found %v)", id, c, found)
		}
	}
}

const (
	refsAccount = "123456789012"
	npmRefARN   = "arn:aws:secretsmanager:eu-west-1:123456789012:secret:yumdrake-jobs/npm_token-AbC123"
)

func runCodeStepWithSecrets() spec.Step {
	step := runCodeStep()
	step.Secrets = map[string]string{"NPM_TOKEN": "npm_token"}
	return step
}

// withSecrets makes the plan know the named secrets (name to ARN).
func withSecrets(h *frontendHarness, known map[string]string) {
	h.deps.SecretsAccount = refsAccount
	h.deps.SecretsPrefix = "yumdrake-jobs/"
	h.deps.SecretByName = func(_ context.Context, name string) (store.Secret, error) {
		arn, ok := known[name]
		if !ok {
			return store.Secret{}, store.ErrNotFound
		}
		return store.Secret{Name: name, ARN: arn}, nil
	}
}

func TestARunCodeStepPlanPinsTheSecretARNsAndShowsNoValue(t *testing.T) {
	h, task := newFrontendHarness(t, []spec.Step{runCodeStepWithSecrets()})
	withSecrets(h, map[string]string{"npm_token": npmRefARN})
	out, m := h.run(t, task)
	if out.State != "succeeded" {
		t.Fatalf("State = %q (%s %s)", out.State, out.FailureShort, out.FailureDetail)
	}
	plan := serviceOf(t, m, "site").Steps[0]
	want := []manifest.PlannedSecret{{Env: "NPM_TOKEN", Name: "npm_token", ARN: npmRefARN}}
	if !reflect.DeepEqual(plan.Secrets, want) {
		t.Errorf("plan secrets = %+v, want %+v", plan.Secrets, want)
	}
	c, ok := check(m, "site", "secrets defined build")
	if !ok || c.Status != "passed" || !strings.Contains(c.Detail, "NPM_TOKEN \u2190 secret npm_token") {
		t.Errorf("check = %+v (%v)", c, ok)
	}
	if !strings.Contains(h.env.text(), "NPM_TOKEN \u2190 secret npm_token") {
		t.Errorf("the log does not show the secret line:\n%s", h.env.text())
	}
}

func TestARunCodeStepPlanFailsForAnUnknownSecret(t *testing.T) {
	h, task := newFrontendHarness(t, []spec.Step{runCodeStepWithSecrets()})
	withSecrets(h, map[string]string{})
	out, m := h.run(t, task)
	c, ok := check(m, "site", "secrets defined build")
	if out.State != "failed" || !ok || c.Status != "failed" || !strings.Contains(c.Detail, `secret "npm_token" is not defined in Admin, Secrets`) {
		t.Fatalf("state %q, check %+v (%v)", out.State, c, ok)
	}
	if plan := serviceOf(t, m, "site").Steps[0]; !plan.Unreadable {
		t.Error("the step plan is not marked unreadable")
	}
}

func TestARunCodeStepPlanRefusesAnARNOutsideTheAccountOrPrefix(t *testing.T) {
	for name, arn := range map[string]string{
		"another account": "arn:aws:secretsmanager:eu-west-1:999999999999:secret:yumdrake-jobs/npm_token-AbC123",
		"another prefix":  "arn:aws:secretsmanager:eu-west-1:123456789012:secret:other/npm_token-AbC123",
	} {
		t.Run(name, func(t *testing.T) {
			h, task := newFrontendHarness(t, []spec.Step{runCodeStepWithSecrets()})
			withSecrets(h, map[string]string{"npm_token": arn})
			out, m := h.run(t, task)
			c, _ := check(m, "site", "secrets defined build")
			if out.State != "failed" || c.Status != "failed" || !strings.Contains(c.Detail, "npm_token") {
				t.Errorf("state %q, check %+v", out.State, c)
			}
			if plan := serviceOf(t, m, "site").Steps[0]; len(plan.Secrets) != 0 {
				t.Errorf("a refused ARN was pinned: %+v", plan.Secrets)
			}
		})
	}
}

func TestPlanSecretAccountMustMatchTask(t *testing.T) {
	envARN := strings.Replace(npmRefARN, refsAccount, account, 1)
	for _, tc := range []struct {
		name, runIn, arn, wantProblem string
	}{
		{"run_in step with a secret in the own account", "ecs", npmRefARN, `secret "npm_token" is in account ` + refsAccount + `, but step "dump" runs in account ` + account},
		{"step without run_in with a secret in the environment account", "", envARN, `secret "npm_token" is in account ` + account + `, but step "dump" runs in Yumdrake's own account`},
		{"run_in step with a secret in the environment account", "ecs", envARN, ""},
		{"step without run_in with a secret in the own account", "", npmRefARN, ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			step := runCodeStepWithSecrets()
			step.Name, step.RunIn = "dump", tc.runIn
			h, task := newFrontendHarness(t, []spec.Step{step})
			if tc.runIn != "" {
				withRunLocation(h, tc.runIn) // the plan looks the location up
			}
			withSecrets(h, map[string]string{"npm_token": tc.arn})
			out, m := h.run(t, task)
			c, _ := check(m, "site", "secrets defined dump")
			if tc.wantProblem == "" {
				if out.State != "succeeded" || c.Status != "passed" {
					t.Errorf("state %q, check %+v, want a pinned secret", out.State, c)
				}
				return
			}
			if out.State != "failed" || c.Status != "failed" || !strings.Contains(c.Detail, tc.wantProblem) {
				t.Errorf("state %q, check %+v, want %q", out.State, c, tc.wantProblem)
			}
			if plan := serviceOf(t, m, "site").Steps[0]; len(plan.Secrets) != 0 {
				t.Errorf("a refused secret was pinned: %+v", plan.Secrets)
			}
		})
	}
}

func TestARunCodeStepPlanWithAnyNamePrefixPinsAnyNameInTheAccount(t *testing.T) {
	const arn = "arn:aws:secretsmanager:eu-west-1:123456789012:secret:prod/npm_token-AbC123"
	h, task := newFrontendHarness(t, []spec.Step{runCodeStepWithSecrets()})
	withSecrets(h, map[string]string{"npm_token": arn})
	h.deps.SecretsPrefix = "*"
	out, m := h.run(t, task)
	if out.State != "succeeded" {
		t.Fatalf("State = %q (%s %s)", out.State, out.FailureShort, out.FailureDetail)
	}
	if plan := serviceOf(t, m, "site").Steps[0]; len(plan.Secrets) != 1 || plan.Secrets[0].ARN != arn {
		t.Errorf("plan secrets = %+v", plan.Secrets)
	}

	otherAccount := strings.Replace(arn, "123456789012", "999999999999", 1)
	h, task = newFrontendHarness(t, []spec.Step{runCodeStepWithSecrets()})
	withSecrets(h, map[string]string{"npm_token": otherAccount})
	h.deps.SecretsPrefix = "*"
	if out, _ := h.run(t, task); out.State != "failed" {
		t.Errorf("another account with * : State = %q, want failed", out.State)
	}
}

func TestARunCodeStepWithSecretsFailsWhenTheRunnerHasNoSecretsAccount(t *testing.T) {
	h, task := newFrontendHarness(t, []spec.Step{runCodeStepWithSecrets()})
	withSecrets(h, map[string]string{"npm_token": npmRefARN})
	h.deps.SecretsAccount = ""
	out, m := h.run(t, task)
	c, _ := check(m, "site", "secrets defined build")
	if out.State != "failed" || c.Status != "failed" || !strings.Contains(c.Detail, "YUMDRAKE_SECRETS_ACCOUNT") {
		t.Errorf("state %q, check %+v", out.State, c)
	}
}

func TestARunCodeStepWithoutSecretsAddsNoSecretsCheck(t *testing.T) {
	h, task := newFrontendHarness(t, []spec.Step{runCodeStep()})
	_, m := h.run(t, task)
	if _, ok := check(m, "site", "secrets defined build"); ok {
		t.Error("a check that does not apply was added")
	}
}
