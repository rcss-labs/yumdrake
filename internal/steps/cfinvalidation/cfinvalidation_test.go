package cfinvalidation

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/aws/aws-sdk-go-v2/aws"
	awshttp "github.com/aws/aws-sdk-go-v2/aws/transport/http"
	"github.com/aws/aws-sdk-go-v2/service/cloudfront"
	cftypes "github.com/aws/aws-sdk-go-v2/service/cloudfront/types"
	"github.com/aws/smithy-go"
	smithyhttp "github.com/aws/smithy-go/transport/http"

	"github.com/rcss-labs/yumdrake/internal/manifest"
	"github.com/rcss-labs/yumdrake/internal/queue"
	"github.com/rcss-labs/yumdrake/internal/runner/runnertest"
	"github.com/rcss-labs/yumdrake/internal/store"
)

const (
	envAccount   = "111122223333"
	cfAccount    = "666677778888"
	distribution = "arn:aws:cloudfront::" + cfAccount + ":distribution/E2ABCDEF"
	runNumber    = 77
)

type invalidation struct {
	id, status string
	paths      []string
	polls      int
}

// fakeCloudFront keeps invalidations by (distribution, caller reference), as
// CloudFront does.
type fakeCloudFront struct {
	mu    sync.Mutex
	byRef map[string]*invalidation
	byID  map[string]*invalidation
	calls []string
	// pollsToComplete is how many GetInvalidation answers say InProgress first.
	pollsToComplete int
	// createErrs are returned, one per CreateInvalidation call, before it works.
	createErrs []error
	// dropReply makes the next create store the invalidation and then fail with errDropped.
	dropReply bool
	getErr    error
}

func newFake() *fakeCloudFront {
	return &fakeCloudFront{byRef: map[string]*invalidation{}, byID: map[string]*invalidation{}}
}

type apiError struct {
	code   string
	status int
}

func (e *apiError) Error() string                 { return e.code + ": secret detail" }
func (e *apiError) ErrorCode() string             { return e.code }
func (e *apiError) ErrorMessage() string          { return "secret detail" }
func (e *apiError) ErrorFault() smithy.ErrorFault { return smithy.FaultUnknown }
func (e *apiError) HTTPStatusCode() int           { return e.status }

func refusal(status int) error {
	return &awshttp.ResponseError{ResponseError: &smithyhttp.ResponseError{
		Response: &smithyhttp.Response{Response: &http.Response{StatusCode: status}}, Err: errors.New("secret detail of the refusal"),
	}}
}

var errDropped = errors.New("connection reset by peer: secret detail of the drop")

func (c *fakeCloudFront) CreateInvalidation(_ context.Context, in *cloudfront.CreateInvalidationInput, _ ...func(*cloudfront.Options)) (*cloudfront.CreateInvalidationOutput, error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	batch := in.InvalidationBatch
	c.calls = append(c.calls, "Create "+aws.ToString(in.DistributionId)+" "+aws.ToString(batch.CallerReference))
	if len(c.createErrs) > 0 {
		err := c.createErrs[0]
		c.createErrs = c.createErrs[1:]
		return nil, err
	}
	ref := aws.ToString(in.DistributionId) + "/" + aws.ToString(batch.CallerReference)
	existing, ok := c.byRef[ref]
	if ok {
		if strings.Join(existing.paths, ",") != strings.Join(batch.Paths.Items, ",") {
			return nil, &apiError{code: "InvalidationBatchAlreadyExists", status: 409}
		}
	} else {
		existing = &invalidation{id: fmt.Sprintf("I%03d", len(c.byID)+1), status: "InProgress", paths: batch.Paths.Items}
		c.byRef[ref], c.byID[existing.id] = existing, existing
	}
	if c.dropReply {
		c.dropReply = false
		return nil, errDropped
	}
	return &cloudfront.CreateInvalidationOutput{Invalidation: &cftypes.Invalidation{Id: aws.String(existing.id), Status: aws.String(existing.status)}}, nil
}

func (c *fakeCloudFront) GetInvalidation(_ context.Context, in *cloudfront.GetInvalidationInput, _ ...func(*cloudfront.Options)) (*cloudfront.GetInvalidationOutput, error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.calls = append(c.calls, "Get "+aws.ToString(in.DistributionId)+" "+aws.ToString(in.Id))
	if c.getErr != nil {
		return nil, c.getErr
	}
	inv, ok := c.byID[aws.ToString(in.Id)]
	if !ok {
		return nil, &apiError{code: "NoSuchInvalidation", status: 404}
	}
	inv.polls++
	if inv.polls > c.pollsToComplete {
		inv.status = "Completed"
	}
	return &cloudfront.GetInvalidationOutput{Invalidation: &cftypes.Invalidation{Id: aws.String(inv.id), Status: aws.String(inv.status)}}, nil
}

func (c *fakeCloudFront) count(prefix string) int {
	c.mu.Lock()
	defer c.mu.Unlock()
	n := 0
	for _, call := range c.calls {
		if strings.HasPrefix(call, prefix) {
			n++
		}
	}
	return n
}

// clock is a virtual clock: Sleep moves time forward and records the wait.
type clock struct {
	now    time.Time
	sleeps []time.Duration
}

func (c *clock) Now() time.Time { return c.now }
func (c *clock) Sleep(ctx context.Context, d time.Duration) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	c.sleeps = append(c.sleeps, d)
	c.now = c.now.Add(d)
	return nil
}

type fixture struct {
	t     *testing.T
	cf    *fakeCloudFront
	env   *runnertest.Env
	clock *clock
	plan  manifest.StepPlan
	// asked are the (account, region) credentials were asked for.
	asked   []string
	timeout time.Duration
}

func newFixture(t *testing.T) *fixture {
	t.Helper()
	return &fixture{
		t: t, cf: newFake(), env: &runnertest.Env{Attempt: 1}, clock: &clock{now: time.Unix(1_700_000_000, 0)},
		plan: manifest.StepPlan{Name: "invalidate", Use: "cf-invalidation", Distribution: distribution, Paths: []string{"/index.html", "/*"}},
	}
}

func (f *fixture) run(legID int64) queue.Outcome {
	f.t.Helper()
	raw, err := json.Marshal(manifest.Manifest{ID: "m1", RunID: runNumber, AWSAccount: envAccount, Services: []manifest.Service{{Name: "web", Group: "g", Steps: []manifest.StepPlan{f.plan}}}})
	if err != nil {
		f.t.Fatal(err)
	}
	task := queue.Claimed{
		Leg:  store.Leg{ID: legID, RunID: runNumber, Kind: "step", Service: "web", Attempt: f.env.Attempt},
		Run:  store.Run{ID: runNumber, AWSAccount: envAccount, Manifest: raw},
		Step: &store.RunStep{Name: "invalidate", Use: "cf-invalidation", Timeout: f.timeout},
	}
	d := Deps{
		AWS: func(_ context.Context, account, region, session string) (aws.Config, error) {
			f.asked = append(f.asked, account+" "+region)
			if !strings.HasPrefix(session, "yumdrake-runner-run-") {
				f.t.Errorf("session %q", session)
			}
			return aws.Config{AppID: account, Region: region}, nil
		},
		API:            func(aws.Config) API { return f.cf },
		Clock:          f.clock,
		PollEvery:      5 * time.Second,
		DefaultTimeout: 10 * time.Minute,
	}
	return New(d).Execute(context.Background(), f.env, task)
}

func (f *fixture) want(out queue.Outcome, state string) {
	f.t.Helper()
	if out.State != state {
		f.t.Fatalf("outcome = %q %q (%s), want %q\n%s", out.State, out.FailureShort, out.FailureDetail, state, f.log())
	}
}

func (f *fixture) log() string {
	var b strings.Builder
	for _, l := range f.env.Lines() {
		b.WriteString(l.Level + ": " + l.Text + "\n")
	}
	return b.String()
}

func (f *fixture) noRawText(out queue.Outcome) {
	f.t.Helper()
	if all := out.FailureShort + out.FailureDetail + f.log(); strings.Contains(all, "secret detail") {
		f.t.Errorf("an AWS message leaked:\n%s %s\n%s", out.FailureShort, out.FailureDetail, f.log())
	}
}

func TestCreatesOneInvalidationAndWaitsUntilItIsCompleted(t *testing.T) {
	f := newFixture(t)
	f.cf.pollsToComplete = 2
	out := f.run(1)
	f.want(out, "succeeded")
	if f.cf.count("Create ") != 1 || f.cf.count("Get ") != 3 {
		t.Errorf("calls = %v", f.cf.calls)
	}
	var res Result
	if err := json.Unmarshal(out.Result, &res); err != nil || res.InvalidationID != "I001" || res.Distribution != "E2ABCDEF" {
		t.Errorf("result = %s (%v)", out.Result, err)
	}
	if len(f.clock.sleeps) != 2 || f.clock.sleeps[0] != 5*time.Second {
		t.Errorf("waits = %v", f.clock.sleeps)
	}
}

func TestTheAccountAndRegionAreTheDistributionsOwn(t *testing.T) {
	f := newFixture(t)
	f.want(f.run(1), "succeeded")
	if len(f.asked) != 1 || f.asked[0] != cfAccount+" us-east-1" {
		t.Errorf("credentials asked for %v, want the ARN's account in us-east-1", f.asked)
	}
}

func TestTwoLegsOfOneRunAskingForTheSameThingShareOneInvalidation(t *testing.T) {
	f := newFixture(t)
	f.want(f.run(1), "succeeded")
	f.plan.Paths = []string{"/*", "/index.html"} // the same set, written in another order
	f.env = &runnertest.Env{Attempt: 1}
	f.want(f.run(2), "succeeded")
	if len(f.cf.byID) != 1 {
		t.Errorf("%d invalidations were created, want 1", len(f.cf.byID))
	}
	if f.cf.count("Create ") != 2 || f.cf.calls[0] != f.cf.calls[2] {
		t.Errorf("both legs must use one caller reference: %v", f.cf.calls)
	}
}

func TestADifferentSetOfPathsGetsItsOwnInvalidation(t *testing.T) {
	f := newFixture(t)
	f.want(f.run(1), "succeeded")
	f.plan.Paths = []string{"/other/*"}
	f.env = &runnertest.Env{Attempt: 1}
	f.want(f.run(2), "succeeded")
	if len(f.cf.byID) != 2 {
		t.Errorf("%d invalidations, want 2", len(f.cf.byID))
	}
}

func TestATakeoverFindsTheInvalidationTheDroppedReplyHid(t *testing.T) {
	f := newFixture(t)
	f.cf.dropReply = true
	out := f.run(1)
	f.want(out, "unknown")
	f.noRawText(out)
	f.env.Attempt = 2
	f.want(f.run(1), "succeeded")
	if len(f.cf.byID) != 1 {
		t.Errorf("%d invalidations exist after the takeover, want 1", len(f.cf.byID))
	}
}

func TestAReferenceUsedForOtherPathsIsRefusedWithAClearReason(t *testing.T) {
	f := newFixture(t)
	ref := callerReference(runNumber, "E2ABCDEF", f.plan.Paths)
	f.cf.byRef["E2ABCDEF/"+ref] = &invalidation{id: "I900", status: "InProgress", paths: []string{"/something-else"}}
	out := f.run(1)
	f.want(out, "failed")
	if !strings.Contains(out.FailureShort, "different paths") {
		t.Errorf("failure = %q", out.FailureShort)
	}
	f.noRawText(out)
}

func TestTooManyInvalidationsInProgressIsRetriedWithBackoff(t *testing.T) {
	f := newFixture(t)
	f.cf.createErrs = []error{&apiError{code: "TooManyInvalidationsInProgress", status: 429}, &apiError{code: "TooManyInvalidationsInProgress", status: 429}}
	f.want(f.run(1), "succeeded")
	if f.cf.count("Create ") != 3 {
		t.Errorf("calls = %v", f.cf.calls)
	}
	if len(f.clock.sleeps) < 2 || f.clock.sleeps[1] <= f.clock.sleeps[0] {
		t.Errorf("waits = %v, want them to grow", f.clock.sleeps)
	}
}

func TestTooManyInvalidationsForTheWholeTimeoutFailsWithNothingCreated(t *testing.T) {
	f := newFixture(t)
	f.timeout = time.Minute
	for i := 0; i < 100; i++ {
		f.cf.createErrs = append(f.cf.createErrs, &apiError{code: "TooManyInvalidationsInProgress", status: 429})
	}
	out := f.run(1)
	f.want(out, "failed")
	if !strings.Contains(out.FailureShort, "TooManyInvalidationsInProgress") {
		t.Errorf("failure = %q", out.FailureShort)
	}
	if len(f.cf.byID) != 0 {
		t.Error("an invalidation was created")
	}
}

func TestAnInvalidationThatDoesNotCompleteFailsAtTheTimeoutAndSaysItMayStillComplete(t *testing.T) {
	f := newFixture(t)
	f.timeout = time.Minute
	f.cf.pollsToComplete = 1000
	out := f.run(1)
	f.want(out, "failed")
	if out.FailureShort != "the invalidation did not complete within 1m0s" || !strings.Contains(out.FailureDetail, "may still complete") {
		t.Errorf("failure = %q / %q", out.FailureShort, out.FailureDetail)
	}
}

func TestARefusalToCreateFailsWithoutTheAwsMessage(t *testing.T) {
	f := newFixture(t)
	f.cf.createErrs = []error{refusal(403)}
	out := f.run(1)
	f.want(out, "failed")
	f.noRawText(out)
}

func TestACreateThatIsNotAnsweredIsUnknown(t *testing.T) {
	f := newFixture(t)
	f.cf.createErrs = []error{errDropped}
	out := f.run(1)
	f.want(out, "unknown")
	f.noRawText(out)
}

func TestCancelBeforeTheInvalidationStopsTheStep(t *testing.T) {
	f := newFixture(t)
	f.env.Cancel = true
	f.want(f.run(1), "cancelled")
	if f.cf.count("Create ") != 0 {
		t.Error("an invalidation was created after a cancel")
	}
}

func TestAnInvalidationThatCannotBeReadAfterCreationFailsAndNamesIt(t *testing.T) {
	f := newFixture(t)
	f.cf.getErr = refusal(403)
	out := f.run(1)
	f.want(out, "failed")
	if !strings.Contains(out.FailureShort, "I001") {
		t.Errorf("failure = %q, want the invalidation named", out.FailureShort)
	}
	f.noRawText(out)
}
