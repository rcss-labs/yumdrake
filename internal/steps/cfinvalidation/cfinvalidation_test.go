package cfinvalidation

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"sort"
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
	// distributionB is in another account, distributionC in the first one's.
	cfAccountB    = "999900001111"
	distributionB = "arn:aws:cloudfront::" + cfAccountB + ":distribution/E3GHIJKL"
	distributionC = "arn:aws:cloudfront::" + cfAccount + ":distribution/E4MNOPQR"
	runNumber     = 77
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
	// createErrsByDist are returned for creates on that distribution id only.
	createErrsByDist map[string][]error
	// dropReply makes the next create store the invalidation and then fail with errDropped.
	dropReply bool
	// dropReplies makes that many further creates store the invalidation and then fail with errDropped.
	dropReplies int
	getErr      error
	// onCall runs at the start of every call, such as to let time pass.
	onCall func(call string)
}

func newFake() *fakeCloudFront {
	return &fakeCloudFront{byRef: map[string]*invalidation{}, byID: map[string]*invalidation{}, createErrsByDist: map[string][]error{}}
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
	if c.onCall != nil {
		c.onCall("Create")
	}
	if errs := c.createErrsByDist[aws.ToString(in.DistributionId)]; len(errs) > 0 {
		c.createErrsByDist[aws.ToString(in.DistributionId)] = errs[1:]
		return nil, errs[0]
	}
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
	if c.dropReplies > 0 {
		c.dropReplies--
		return nil, errDropped
	}
	return &cloudfront.CreateInvalidationOutput{Invalidation: &cftypes.Invalidation{Id: aws.String(existing.id), Status: aws.String(existing.status)}}, nil
}

func (c *fakeCloudFront) GetInvalidation(_ context.Context, in *cloudfront.GetInvalidationInput, _ ...func(*cloudfront.Options)) (*cloudfront.GetInvalidationOutput, error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.calls = append(c.calls, "Get "+aws.ToString(in.DistributionId)+" "+aws.ToString(in.Id))
	if c.onCall != nil {
		c.onCall("Get")
	}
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
	asked []string
	// signInErrs are returned for the credentials of that account.
	signInErrs map[string]error
	timeout    time.Duration
	// service is the service of the leg; "web" when empty.
	service string
	// try is which try of a retried step the leg is on; 0 is the first.
	try int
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
	service := f.service
	if service == "" {
		service = "web"
	}
	raw, err := json.Marshal(manifest.Manifest{ID: "m1", RunID: runNumber, AWSAccount: envAccount, Services: []manifest.Service{{Name: service, Group: "g", Steps: []manifest.StepPlan{f.plan}}}})
	if err != nil {
		f.t.Fatal(err)
	}
	task := queue.Claimed{
		Leg:  store.Leg{ID: legID, RunID: runNumber, Kind: "step", Service: service, Attempt: f.env.Attempt, Try: f.try},
		Run:  store.Run{ID: runNumber, AWSAccount: envAccount, Manifest: raw},
		Step: &store.RunStep{Name: "invalidate", Use: "cf-invalidation", Timeout: f.timeout},
	}
	d := Deps{
		AWS: func(_ context.Context, account, region, session string) (aws.Config, error) {
			f.asked = append(f.asked, account+" "+region)
			if !strings.HasPrefix(session, "yumdrake-runner-run-") {
				f.t.Errorf("session %q", session)
			}
			if err := f.signInErrs[account]; err != nil {
				return aws.Config{}, err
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

func TestEachLegOfARunGetsItsOwnInvalidationEvenForTheSamePaths(t *testing.T) {
	f := newFixture(t)
	f.want(f.run(1), "succeeded")
	f.plan.Paths = []string{"/*", "/index.html"} // the same set, written in another order
	f.service = "api"
	f.env = &runnertest.Env{Attempt: 1}
	f.want(f.run(2), "succeeded")
	if len(f.cf.byID) != 2 {
		t.Errorf("%d invalidations were created, want one per leg", len(f.cf.byID))
	}
	if f.cf.count("Create ") != 2 || f.cf.calls[0] == f.cf.calls[2] {
		t.Errorf("the legs must use different caller references: %v", f.cf.calls)
	}
}

func TestCallerReferencesDifferByRunStepServiceDistributionAndPaths(t *testing.T) {
	paths := []string{"/a", "/b"}
	base := callerReference(1, "invalidate", "web", "E1", paths)
	for name, other := range map[string]string{
		"run":          callerReference(2, "invalidate", "web", "E1", paths),
		"step":         callerReference(1, "other", "web", "E1", paths),
		"service":      callerReference(1, "invalidate", "api", "E1", paths),
		"distribution": callerReference(1, "invalidate", "web", "E2", paths),
		"paths":        callerReference(1, "invalidate", "web", "E1", []string{"/a"}),
	} {
		if other == base {
			t.Errorf("a different %s gave the same reference", name)
		}
	}
	if callerReference(1, "invalidate", "web", "E1", []string{"/b", "/a", "/a"}) != base {
		t.Error("the reference must not depend on the order or repeats of the paths")
	}
	if len(base) > 128 {
		t.Errorf("reference %q is longer than CloudFront allows", base)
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

func TestATakeoverFindsTheInvalidationTheDroppedRepliesHid(t *testing.T) {
	f := newFixture(t)
	f.cf.dropReplies = 1000
	out := f.run(1)
	f.want(out, "unknown")
	f.noRawText(out)
	f.cf.dropReplies = 0
	f.env.Attempt = 2
	f.want(f.run(1), "succeeded")
	if len(f.cf.byID) != 1 {
		t.Errorf("%d invalidations exist after the takeover, want 1", len(f.cf.byID))
	}
}

func TestAReferenceUsedForOtherPathsIsRefusedWithAClearReason(t *testing.T) {
	f := newFixture(t)
	ref := callerReference(runNumber, "invalidate", "web", "E2ABCDEF", f.plan.Paths)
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

// The reference is the same for every try of a leg on purpose. A try fails here
// only when CloudFront refused the request (nothing was made, so asking again
// makes the invalidation) or when the invalidation did not complete in time
// (it is still in progress, and asking again returns that same invalidation
// instead of making a second one). Adopting it is right in both cases.
func TestARetriedTryAdoptsTheInvalidationTheTimedOutTryLeftInProgressAndMakesNoSecondOne(t *testing.T) {
	f := newFixture(t)
	f.timeout = time.Minute
	f.cf.pollsToComplete = 1000
	f.want(f.run(1), "failed")
	f.cf.pollsToComplete = 0
	f.env, f.try = &runnertest.Env{Attempt: 1}, 2 // a new try starts with no records
	out := f.run(1)
	f.want(out, "succeeded")
	if len(f.cf.byID) != 1 {
		t.Errorf("invalidations = %d, want the one the first try made", len(f.cf.byID))
	}
	var res Result
	if err := json.Unmarshal(out.Result, &res); err != nil || res.InvalidationID != "I001" {
		t.Errorf("result = %s (%v)", out.Result, err)
	}
}

func TestARetriedTryMakesTheInvalidationTheRefusedTryCouldNotMake(t *testing.T) {
	f := newFixture(t)
	f.cf.createErrs = []error{refusal(403)}
	f.want(f.run(1), "failed")
	f.env, f.try = &runnertest.Env{Attempt: 1}, 2
	f.want(f.run(1), "succeeded")
	if len(f.cf.byID) != 1 {
		t.Errorf("invalidations = %d, want one", len(f.cf.byID))
	}
}

func TestARefusalToCreateFailsWithoutTheAwsMessage(t *testing.T) {
	f := newFixture(t)
	f.cf.createErrs = []error{refusal(403)}
	out := f.run(1)
	f.want(out, "failed")
	f.noRawText(out)
}

func TestACreateThatIsNeverAnsweredIsUnknownOnceTheTimeoutPasses(t *testing.T) {
	f := newFixture(t)
	f.timeout = time.Minute
	for i := 0; i < 1000; i++ {
		f.cf.createErrs = append(f.cf.createErrs, errDropped)
	}
	out := f.run(1)
	f.want(out, "unknown")
	f.noRawText(out)
	if f.cf.count("Create ") < 3 {
		t.Errorf("the request was asked only %d times before giving up", f.cf.count("Create "))
	}
	var waited time.Duration
	for _, d := range f.clock.sleeps {
		waited += d
	}
	if waited > time.Minute {
		t.Errorf("waited %s, more than the step's timeout", waited)
	}
}

func TestALostReplyIsAskedAgainWithTheSameReferenceAndSucceeds(t *testing.T) {
	f := newFixture(t)
	f.cf.dropReply = true // the invalidation is made, the answer is lost
	out := f.run(1)
	f.want(out, "succeeded")
	if f.cf.count("Create ") != 2 || len(f.cf.byID) != 1 {
		t.Errorf("calls = %v, invalidations = %d; want the same one found again", f.cf.calls, len(f.cf.byID))
	}
	if f.cf.calls[0] != f.cf.calls[1] {
		t.Errorf("the second ask must use the same reference: %v", f.cf.calls)
	}
}

func TestATakeoverKeepsTheDeadlineOfTheFirstAttempt(t *testing.T) {
	f := newFixture(t)
	f.timeout = time.Minute
	start := f.clock.now
	f.cf.dropReplies = 1000
	f.want(f.run(1), "unknown") // the first attempt retried until the deadline was near
	f.cf.dropReplies = 0
	f.cf.pollsToComplete = 1000
	f.clock.sleeps = nil
	f.env.Attempt = 2
	f.want(f.run(1), "failed")
	if end := start.Add(time.Minute); f.clock.now.After(end) {
		t.Errorf("the takeover ran until %s, past the first attempt's deadline %s", f.clock.now.Sub(start), time.Minute)
	}
}

// --- several distributions ---

func (f *fixture) several(arns ...string) {
	f.plan.Distribution, f.plan.Distributions = "", arns
}

// firstIndex returns the index of the first call with the prefix, or -1.
func (c *fakeCloudFront) firstIndex(prefix string) int {
	for i, call := range c.calls {
		if strings.HasPrefix(call, prefix) {
			return i
		}
	}
	return -1
}

func (c *fakeCloudFront) lastIndex(prefix string) int {
	last := -1
	for i, call := range c.calls {
		if strings.HasPrefix(call, prefix) {
			last = i
		}
	}
	return last
}

func TestEveryDistributionIsAskedForBeforeAnyIsPolled(t *testing.T) {
	f := newFixture(t)
	f.several(distribution, distributionB)
	f.cf.pollsToComplete = 1
	out := f.run(1)
	f.want(out, "succeeded")
	if f.cf.count("Create ") != 2 || f.cf.lastIndex("Create ") > f.cf.firstIndex("Get ") {
		t.Errorf("calls = %v, want both creates before the first poll", f.cf.calls)
	}
	var res Result
	if err := json.Unmarshal(out.Result, &res); err != nil {
		t.Fatal(err)
	}
	want := []Invalidation{{ID: "I001", Distribution: "E2ABCDEF"}, {ID: "I002", Distribution: "E3GHIJKL"}}
	if fmt.Sprint(res.Invalidations) != fmt.Sprint(want) || res.InvalidationID != "" || res.Distribution != "" || len(res.Paths) != 2 {
		t.Errorf("result = %s", out.Result)
	}
	// Both are polled in the same round and the wait is slept once per round.
	if len(f.clock.sleeps) != 1 {
		t.Errorf("waits = %v, want one wait for both", f.clock.sleeps)
	}
}

func TestEachAccountIsSignedInOnceAndKeysDoNotDependOnTheListOrder(t *testing.T) {
	f := newFixture(t)
	f.several(distribution, distributionB, distributionC)
	f.want(f.run(1), "succeeded")
	asked := strings.Join(f.asked, ",")
	if len(f.asked) != 2 || !strings.Contains(asked, cfAccount+" us-east-1") || !strings.Contains(asked, cfAccountB+" us-east-1") {
		t.Errorf("credentials asked for %v, want each account once", f.asked)
	}
	keys := f.env.DoKeys()
	f2 := newFixture(t)
	f2.several(distributionC, distribution, distributionB)
	f2.want(f2.run(1), "succeeded")
	sorted := func(k []string) string {
		k = append([]string(nil), k...)
		sort.Strings(k)
		return strings.Join(k, "\n")
	}
	if sorted(keys) != sorted(f2.env.DoKeys()) || len(keys) != 3 || keys[0] == keys[1] {
		t.Errorf("keys %v and %v must be the same set and distinct", keys, f2.env.DoKeys())
	}
}

func TestAListWithAnUnusableEntryCreatesNothing(t *testing.T) {
	f := newFixture(t)
	f.several(distribution, "arn:aws:cloudfront::123:not-a-distribution")
	out := f.run(1)
	f.want(out, "failed")
	if f.cf.count("Create ") != 0 || len(f.asked) != 0 || !strings.Contains(out.FailureDetail, "not-a-distribution") {
		t.Errorf("creates=%d asked=%v detail=%q", f.cf.count("Create "), f.asked, out.FailureDetail)
	}
}

func TestOneRefusedDistributionDoesNotStopTheOtherFromCompleting(t *testing.T) {
	f := newFixture(t)
	f.several(distribution, distributionB)
	f.cf.createErrsByDist["E2ABCDEF"] = []error{refusal(403)}
	out := f.run(1)
	f.want(out, "failed")
	if !strings.Contains(out.FailureShort, "E2ABCDEF") || strings.Contains(out.FailureShort, "E3GHIJKL") {
		t.Errorf("short = %q, want only the refused distribution named", out.FailureShort)
	}
	if f.cf.count("Get "+"E3GHIJKL") == 0 || !strings.Contains(f.log(), "E3GHIJKL: Invalidation") {
		t.Errorf("the other distribution was not waited for:\n%s", f.log())
	}
	f.noRawText(out)
}

func TestUnknownOnOneDistributionWinsOverFailedOnAnother(t *testing.T) {
	f := newFixture(t)
	f.timeout = time.Minute
	f.several(distribution, distributionB)
	for i := 0; i < 1000; i++ {
		f.cf.createErrsByDist["E2ABCDEF"] = append(f.cf.createErrsByDist["E2ABCDEF"], errDropped)
	}
	f.cf.createErrsByDist["E3GHIJKL"] = []error{refusal(403)}
	out := f.run(1)
	f.want(out, "unknown")
	if !strings.Contains(out.FailureShort, "E2ABCDEF") || !strings.Contains(out.FailureShort, "E3GHIJKL") {
		t.Errorf("short = %q, want both named", out.FailureShort)
	}
	f.noRawText(out)
}

func TestATakeoverAdoptsTheFirstInvalidationAndCreatesOnlyTheMissingOne(t *testing.T) {
	f := newFixture(t)
	f.timeout = time.Minute
	f.several(distribution, distributionB)
	for i := 0; i < 1000; i++ {
		f.cf.createErrsByDist["E3GHIJKL"] = append(f.cf.createErrsByDist["E3GHIJKL"], errDropped)
	}
	f.want(f.run(1), "unknown") // the first was made, the second never answered
	f.cf.createErrsByDist["E3GHIJKL"] = nil
	f.env.Attempt = 2
	f.want(f.run(1), "succeeded")
	if f.cf.count("Create E2ABCDEF") != 1 {
		t.Errorf("the first distribution was asked for again: %v", f.cf.calls)
	}
	if len(f.cf.byID) != 2 {
		t.Errorf("%d invalidations, want 2", len(f.cf.byID))
	}
}

func TestSeveralDistributionsShareOneDeadlineAndTheWaitsDoNotAddUp(t *testing.T) {
	f := newFixture(t)
	f.timeout = time.Minute
	f.several(distribution, distributionB)
	f.cf.pollsToComplete = 1000
	start := f.clock.now
	out := f.run(1)
	f.want(out, "failed")
	if f.clock.now.Sub(start) > time.Minute {
		t.Errorf("waited %s, more than the one timeout", f.clock.now.Sub(start))
	}
	if rounds := len(f.clock.sleeps) + 1; f.cf.count("Get ") != 2*rounds {
		t.Errorf("%d polls over %d rounds, want both polled every round", f.cf.count("Get "), rounds)
	}
	if !strings.Contains(out.FailureShort, "E2ABCDEF") || !strings.Contains(out.FailureShort, "E3GHIJKL") || !strings.Contains(out.FailureDetail, "may still complete") {
		t.Errorf("failure = %q / %q", out.FailureShort, out.FailureDetail)
	}
}

func TestTooManyInvalidationsOnTheFirstDistributionStillLetsTheSecondBeAsked(t *testing.T) {
	f := newFixture(t)
	f.timeout = time.Minute
	f.several(distribution, distributionB)
	for i := 0; i < 100; i++ {
		f.cf.createErrsByDist["E2ABCDEF"] = append(f.cf.createErrsByDist["E2ABCDEF"], &apiError{code: "TooManyInvalidationsInProgress", status: 429})
	}
	out := f.run(1)
	f.want(out, "failed")
	if f.cf.count("Create E3GHIJKL") == 0 || f.cf.count("Get ") == 0 {
		t.Errorf("the second distribution was not asked for and waited for: %v", f.cf.calls)
	}
	if !strings.Contains(out.FailureShort, "E2ABCDEF") || strings.Contains(out.FailureShort, "E3GHIJKL") {
		t.Errorf("short = %q", out.FailureShort)
	}
}

func TestACancelWhileWaitingStopsWaitingForAllAndSaysTheMadeOnesCarryOn(t *testing.T) {
	f := newFixture(t)
	f.several(distribution, distributionB)
	f.cf.pollsToComplete = 1000
	f.env.AfterDo = func(e *runnertest.Env) {
		if len(e.DoKeys()) == 2 {
			e.SetCancel(true)
		}
	}
	out := f.run(1)
	f.want(out, "cancelled")
	if f.cf.count("Get ") != 2 || !strings.Contains(f.log(), "carry on in CloudFront") {
		t.Errorf("calls = %v\n%s", f.cf.calls, f.log())
	}
}

func TestACancelWhileCreatingStartsNoFurtherCreateAndIsCancelled(t *testing.T) {
	f := newFixture(t)
	f.several(distribution, distributionB)
	f.env.AfterDo = func(e *runnertest.Env) { e.SetCancel(true) }
	out := f.run(1)
	f.want(out, "cancelled")
	if f.cf.count("Create ") != 1 || f.cf.count("Get ") != 0 {
		t.Errorf("calls = %v, want one create and no waiting", f.cf.calls)
	}
	if !strings.Contains(out.FailureShort+out.FailureDetail, "E3GHIJKL") || !strings.Contains(f.log(), "carry on") {
		t.Errorf("failure = %q / %q\n%s", out.FailureShort, out.FailureDetail, f.log())
	}
}

// A cancelled takeover must not say "nothing was made" of a distribution an
// earlier attempt may have asked for, wherever it is in the list.
func TestACancelledTakeoverStillSettlesTheRequestAnEarlierAttemptLeftOpen(t *testing.T) {
	f := newFixture(t)
	f.several(distribution, distributionB)
	f.env.Attempt = 2
	f.env.Cancel = true
	f.env.PresetOps = []store.Op{{ID: 1, Seq: 1, Name: opCreate, Key: "create-invalidation:1:" + cfAccountB + ":E3GHIJKL", State: "intended"}}
	out := f.run(1)
	f.want(out, "cancelled")
	if f.cf.count("Create E2ABCDEF") != 0 || f.cf.count("Create E3GHIJKL") != 1 {
		t.Errorf("calls = %v, want only the open request asked again", f.cf.calls)
	}
	if !strings.Contains(out.FailureDetail, "E3GHIJKL: cancelled; invalidation I001 was already made") {
		t.Errorf("detail = %q", out.FailureDetail)
	}
}

func TestALostReplyIsAskedAgainHoweverLongTheListIs(t *testing.T) {
	f := newFixture(t)
	f.timeout = time.Minute
	var arns []string
	for i := range 20 {
		arns = append(arns, fmt.Sprintf("arn:aws:cloudfront::%s:distribution/E%d", cfAccount, i))
	}
	f.several(arns...)
	f.cf.createErrsByDist["E0"] = []error{errDropped}
	f.want(f.run(1), "succeeded")
}

// A failed leg releases the run's locks, so a request that may have been made
// must stay unknown when the takeover cannot sign in to settle it.
func TestATakeoverThatCannotSignInKeepsAnOpenRequestUnknown(t *testing.T) {
	const single, listed = "create-invalidation:1", "create-invalidation:1:" + cfAccountB + ":E3GHIJKL"
	for name, tc := range map[string]struct {
		arns []string
		ops  []store.Op
		want string
	}{
		"list, open":            {[]string{distribution, distributionB}, []store.Op{{Key: listed, State: "intended"}}, "unknown"},
		"list, open retry":      {[]string{distribution, distributionB}, []store.Op{{Key: listed, State: "intended"}, {Key: listed + ":retry-2", State: "intended"}}, "unknown"},
		"list, settled retry":   {[]string{distribution, distributionB}, []store.Op{{Key: listed, State: "intended"}, {Key: listed + ":retry-2", State: "done", Result: []byte(`{"invalidation_id":"I9"}`)}}, "failed"},
		"list, never asked for": {[]string{distribution, distributionB}, nil, "failed"},
		"single, open":          {nil, []store.Op{{Key: single, State: "intended"}}, "unknown"},
	} {
		t.Run(name, func(t *testing.T) {
			f := newFixture(t)
			f.signInErrs = map[string]error{cfAccountB: errDropped}
			if tc.arns == nil {
				f.plan.Distribution = distributionB
			} else {
				f.several(tc.arns...)
			}
			f.env.Attempt = 3
			for i, op := range tc.ops {
				op.ID, op.Seq, op.Name = int64(i+1), i+1, opCreate
				f.env.PresetOps = append(f.env.PresetOps, op)
			}
			out := f.run(1)
			f.want(out, tc.want)
			f.noRawText(out)
		})
	}
}

func TestSlowAnswersDoNotCarryALongListPastTheTimeout(t *testing.T) {
	var arns []string
	for i := range 20 {
		arns = append(arns, fmt.Sprintf("arn:aws:cloudfront::%s:distribution/E%d", cfAccount, i))
	}
	for _, slow := range []string{"Create", "Get"} {
		t.Run(slow, func(t *testing.T) {
			f := newFixture(t)
			f.timeout = time.Minute
			f.several(arns...)
			f.cf.pollsToComplete = 1000
			start := f.clock.now
			f.cf.onCall = func(call string) {
				if call == slow {
					f.clock.now = f.clock.now.Add(25 * time.Second)
				}
			}
			f.want(f.run(1), "failed")
			if took := f.clock.now.Sub(start); took > 90*time.Second {
				t.Errorf("took %s, want at most the timeout and one slow call", took)
			}
		})
	}
}

func TestACancelIsSeenDuringARoundOfSlowReads(t *testing.T) {
	f := newFixture(t)
	f.several(distribution, distributionB, distributionC)
	f.cf.pollsToComplete = 1000
	f.cf.onCall = func(call string) {
		if call == "Get" {
			f.env.Cancel = true
			f.clock.now = f.clock.now.Add(25 * time.Second)
		}
	}
	f.want(f.run(1), "cancelled")
	if got := f.cf.count("Get "); got != 1 {
		t.Errorf("%d reads, want none after the cancel", got)
	}
}
