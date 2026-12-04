package lambdainvoke

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"net/http"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/aws/aws-sdk-go-v2/aws"
	awshttp "github.com/aws/aws-sdk-go-v2/aws/transport/http"
	"github.com/aws/aws-sdk-go-v2/service/lambda"
	"github.com/aws/smithy-go"
	smithyhttp "github.com/aws/smithy-go/transport/http"

	"github.com/rcss-labs/yumdrake/internal/manifest"
	"github.com/rcss-labs/yumdrake/internal/queue"
	"github.com/rcss-labs/yumdrake/internal/runner/runnertest"
	"github.com/rcss-labs/yumdrake/internal/steps/resolve"
	"github.com/rcss-labs/yumdrake/internal/store"
)

const (
	account  = "111122223333"
	region   = "eu-west-1"
	function = "orders-handler-prod"
	runID    = 77
	legID    = 902
)

var t0 = time.Date(2026, 3, 1, 12, 0, 0, 0, time.UTC)

type fakeClock struct {
	mu sync.Mutex
	t  time.Time
}

func (c *fakeClock) Now() time.Time { c.mu.Lock(); defer c.mu.Unlock(); return c.t }
func (c *fakeClock) Sleep(ctx context.Context, d time.Duration) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	c.mu.Lock()
	c.t = c.t.Add(d)
	c.mu.Unlock()
	return nil
}

func refusal(status int, code string) error {
	return &awshttp.ResponseError{RequestID: "req-" + code, ResponseError: &smithyhttp.ResponseError{
		Response: &smithyhttp.Response{Response: &http.Response{StatusCode: status}},
		Err:      &smithy.GenericAPIError{Code: code, Message: "secret detail"},
	}}
}

var errDropped = errors.New("connection reset by peer")

// fakeLambda answers each Invoke with the next scripted answer (the last one repeats).
type fakeLambda struct {
	resolve.LambdaAPI
	mu        sync.Mutex
	script    []func() (*lambda.InvokeOutput, error)
	calls     []*lambda.InvokeInput
	deadlines []time.Duration
}

func (f *fakeLambda) Invoke(ctx context.Context, in *lambda.InvokeInput, _ ...func(*lambda.Options)) (*lambda.InvokeOutput, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.calls = append(f.calls, in)
	if deadline, ok := ctx.Deadline(); ok {
		f.deadlines = append(f.deadlines, time.Until(deadline))
	}
	step := f.script[min(len(f.calls), len(f.script))-1]
	return step()
}

func answer(status int32, body string) func() (*lambda.InvokeOutput, error) {
	return func() (*lambda.InvokeOutput, error) {
		return &lambda.InvokeOutput{StatusCode: status, Payload: []byte(body), ExecutedVersion: aws.String("8"),
			LogResult: aws.String(base64.StdEncoding.EncodeToString([]byte("START RequestId: 1\nEND RequestId: 1\n")))}, nil
	}
}

func functionError(kind, body string) func() (*lambda.InvokeOutput, error) {
	return func() (*lambda.InvokeOutput, error) {
		return &lambda.InvokeOutput{StatusCode: 200, FunctionError: aws.String(kind), Payload: []byte(body),
			LogResult: aws.String(base64.StdEncoding.EncodeToString([]byte("ERROR Invoke Error\n")))}, nil
	}
}

func failWith(err error) func() (*lambda.InvokeOutput, error) {
	return func() (*lambda.InvokeOutput, error) { return nil, err }
}

type fixture struct {
	t       *testing.T
	aws     *fakeLambda
	env     *runnertest.Env
	clock   *fakeClock
	plan    manifest.StepPlan
	timeout time.Duration
	// masker is Deps.Masker; masks counts how often it was asked.
	masker func(ctx context.Context, manifestJSON []byte) (func(string) string, error)
	masks  int
}

func newFixture(t *testing.T, script ...func() (*lambda.InvokeOutput, error)) *fixture {
	t.Helper()
	return &fixture{t: t, aws: &fakeLambda{script: script}, env: &runnertest.Env{Attempt: 1}, clock: &fakeClock{t: t0},
		plan: manifest.StepPlan{Name: "warm", Use: "lambda-invoke", Payload: `{"mode":"warm"}`, Qualifier: "live", ExpectText: `"ok":true`,
			Lambda: &manifest.PlannedLambda{Function: function, Region: region}}}
}

func (f *fixture) run() queue.Outcome {
	f.t.Helper()
	raw, err := json.Marshal(manifest.Manifest{ID: "m1", RunID: runID, AWSAccount: account,
		Services: []manifest.Service{{Name: "orders", Steps: []manifest.StepPlan{f.plan}}}})
	if err != nil {
		f.t.Fatal(err)
	}
	task := queue.Claimed{
		Leg:  store.Leg{ID: legID, RunID: runID, Kind: "step", Service: "orders", Attempt: f.env.Attempt},
		Run:  store.Run{ID: runID, AWSAccount: account, Manifest: raw},
		Step: &store.RunStep{Name: "warm", Use: "lambda-invoke", Timeout: f.timeout},
	}
	d := Deps{
		AWS: func(_ context.Context, acct, r, session string) (aws.Config, error) {
			if acct != account || r != region || !strings.HasPrefix(session, "yumdrake-runner-run-") {
				f.t.Errorf("credentials asked for %s in %s as %s", acct, r, session)
			}
			return aws.Config{}, nil
		},
		Clients:   func(aws.Config) Clients { return Clients{Lambda: f.aws} },
		PollEvery: 3 * time.Second, Clock: f.clock,
	}
	if f.masker != nil {
		d.Masker = func(ctx context.Context, manifestJSON []byte) (func(string) string, error) {
			f.masks++
			return f.masker(ctx, manifestJSON)
		}
	}
	return New(d).Execute(context.Background(), f.env, task)
}

func (f *fixture) want(out queue.Outcome, state string) {
	f.t.Helper()
	if out.State != state {
		f.t.Fatalf("outcome = %q %q (%s), want %q\nlog:\n%s", out.State, out.FailureShort, out.FailureDetail, state, f.log())
	}
}

func (f *fixture) log() string {
	var b strings.Builder
	for _, l := range f.env.Lines() {
		b.WriteString(l.Level + ": " + l.Text + "\n")
	}
	return b.String()
}

func (f *fixture) noRawAWSText(out queue.Outcome) {
	f.t.Helper()
	if all := out.FailureShort + out.FailureDetail + f.log(); strings.Contains(all, "secret detail") {
		f.t.Errorf("an AWS error message leaked:\n%s %s\n%s", out.FailureShort, out.FailureDetail, f.log())
	}
}

func TestACallThatAnswersWithTheExpectedTextSucceeds(t *testing.T) {
	f := newFixture(t, answer(200, `{"ok":true,"orders":3}`))
	out := f.run()
	f.want(out, "succeeded")
	if len(f.aws.calls) != 1 {
		t.Fatalf("calls = %d", len(f.aws.calls))
	}
	in := f.aws.calls[0]
	if aws.ToString(in.FunctionName) != function || aws.ToString(in.Qualifier) != "live" || string(in.Payload) != `{"mode":"warm"}` ||
		in.InvocationType != "RequestResponse" || in.LogType != "Tail" {
		t.Errorf("input = %+v", in)
	}
	var res Result
	if err := json.Unmarshal(out.Result, &res); err != nil || res.StatusCode != 200 || res.ExecutedVersion != "8" || res.Function != function {
		t.Errorf("result = %+v (%v)", res, err)
	}
	if !strings.Contains(f.log(), `{"ok":true,"orders":3}`) || !strings.Contains(f.log(), "END RequestId: 1") {
		t.Errorf("the log shows neither the answer nor the log tail:\n%s", f.log())
	}
}

func TestAnEmptyPayloadIsAnEmptyObjectAndNoQualifierMeansTheLatestAlias(t *testing.T) {
	f := newFixture(t, answer(200, "ok"))
	f.plan.Payload, f.plan.Qualifier, f.plan.ExpectText = "", "", ""
	f.want(f.run(), "succeeded")
	if in := f.aws.calls[0]; string(in.Payload) != "{}" || in.Qualifier != nil {
		t.Errorf("input = %+v", in)
	}
}

// Review focus 5: a function error comes with status 200.
func TestAFunctionErrorWithStatus200FailsTheLeg(t *testing.T) {
	f := newFixture(t, functionError("Unhandled", `{"errorType":"TypeError","errorMessage":"x is not a function"}`))
	out := f.run()
	f.want(out, "failed")
	if !strings.Contains(out.FailureShort, "function returned an error (Unhandled)") || !strings.Contains(out.FailureDetail, "TypeError: x is not a function") {
		t.Errorf("%q / %q", out.FailureShort, out.FailureDetail)
	}
	if !strings.Contains(f.log(), "ERROR Invoke Error") {
		t.Errorf("the log tail is not shown:\n%s", f.log())
	}
	if len(f.aws.calls) != 1 {
		t.Errorf("calls = %d", len(f.aws.calls))
	}
}

func TestAnAnswerWithoutTheExpectedTextFailsAndShowsWhatItSaid(t *testing.T) {
	f := newFixture(t, answer(200, `{"ok":false}`))
	out := f.run()
	f.want(out, "failed")
	if out.FailureShort != `the answer does not contain "\"ok\":true"` && !strings.Contains(out.FailureShort, "does not contain") || !strings.Contains(out.FailureDetail, `{"ok":false}`) {
		t.Errorf("%q / %q", out.FailureShort, out.FailureDetail)
	}
}

func TestAStatusOtherThan200Fails(t *testing.T) {
	f := newFixture(t, answer(204, ""))
	f.plan.ExpectText = ""
	out := f.run()
	f.want(out, "failed")
	if !strings.Contains(out.FailureShort, "status 204") {
		t.Errorf("FailureShort = %q", out.FailureShort)
	}
}

// Review focus 5: an unanswered call may have run the function; it is never repeated.
func TestAnUnansweredCallEndsUnknownAndIsNeverRepeated(t *testing.T) {
	f := newFixture(t, failWith(errDropped), answer(200, `{"ok":true}`))
	first := f.run()
	f.want(first, "unknown")
	f.noRawAWSText(first)
	f.env.Attempt = 2
	second := f.run()
	f.want(second, "unknown")
	if len(f.aws.calls) != 1 {
		t.Errorf("the function was called %d times", len(f.aws.calls))
	}
	if !strings.Contains(second.FailureShort, "an earlier attempt called the function and its answer was not recorded") {
		t.Errorf("FailureShort = %q", second.FailureShort)
	}
}

func TestACallWhoseDeadlineEndedEndsUnknown(t *testing.T) {
	f := newFixture(t, failWith(context.DeadlineExceeded))
	f.want(f.run(), "unknown")
}

// An answer that was recorded is judged again after a restart; the function is not called again.
func TestARecordedAnswerIsJudgedAgainAfterARestartWithoutAnotherCall(t *testing.T) {
	f := newFixture(t, answer(200, `{"ok":true}`))
	f.want(f.run(), "succeeded")
	again := &fixture{t: t, aws: f.aws, env: &runnertest.Env{Attempt: 2, PresetOps: f.env.OpsSnapshot()}, clock: f.clock, plan: f.plan}
	again.want(again.run(), "succeeded")
	if len(f.aws.calls) != 1 {
		t.Errorf("the function was called %d times", len(f.aws.calls))
	}
}

func TestARefusalFailsNamingThePermissionAndNotCopyingAWSText(t *testing.T) {
	f := newFixture(t, failWith(refusal(403, "AccessDeniedException")))
	out := f.run()
	f.want(out, "failed")
	f.noRawAWSText(out)
	if !strings.Contains(out.FailureShort, "AccessDeniedException on lambda:InvokeFunction") || !strings.Contains(out.FailureDetail, "the deployment role needs lambda:InvokeFunction") {
		t.Errorf("%q / %q", out.FailureShort, out.FailureDetail)
	}
}

func TestAThrottledCallWasNotRunAndIsAskedAgain(t *testing.T) {
	f := newFixture(t, failWith(refusal(429, "TooManyRequestsException")), answer(200, `{"ok":true}`))
	f.want(f.run(), "succeeded")
	if len(f.aws.calls) != 2 {
		t.Errorf("calls = %d", len(f.aws.calls))
	}
}

func TestAPayloadThatIsNotJSONIsRefusedBeforeTheCall(t *testing.T) {
	f := newFixture(t, answer(200, `{"ok":true}`))
	f.plan.Payload = `{"say": "he said "hi""}`
	out := f.run()
	f.want(out, "failed")
	if len(f.aws.calls) != 0 || !strings.Contains(out.FailureShort, "payload is not valid JSON") {
		t.Errorf("calls %d, %q", len(f.aws.calls), out.FailureShort)
	}
}

// Review focus 5: a var with a quote is sent as the JSON the plan pinned, byte for byte.
func TestAPayloadWithAnEscapedQuoteIsSentAsPinned(t *testing.T) {
	f := newFixture(t, answer(200, `{"ok":true}`))
	f.plan.Payload = `{"say": "he said \"hi\""}`
	f.want(f.run(), "succeeded")
	if got := string(f.aws.calls[0].Payload); got != f.plan.Payload {
		t.Errorf("payload = %q", got)
	}
}

func TestTheCallIsBoundedByTheStepTimeoutWithinTheLimits(t *testing.T) {
	for _, tc := range []struct {
		name    string
		timeout time.Duration
		want    time.Duration
	}{
		{"default one minute", 0, time.Minute},
		{"the step's own", 5 * time.Minute, 5 * time.Minute},
		{"never above fifteen minutes", 40 * time.Minute, 15 * time.Minute},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := newFixture(t, answer(200, `{"ok":true}`))
			f.timeout = tc.timeout
			f.want(f.run(), "succeeded")
			if len(f.aws.deadlines) != 1 || f.aws.deadlines[0] > tc.want || f.aws.deadlines[0] < tc.want-10*time.Second {
				t.Errorf("deadline in %v, want about %v", f.aws.deadlines, tc.want)
			}
		})
	}
}

func TestALongAnswerIsShownByItsFirstPartOnly(t *testing.T) {
	f := newFixture(t, answer(200, `{"ok":true,"rows":"`+strings.Repeat("x", 5000)+`"}`))
	f.want(f.run(), "succeeded")
	if strings.Contains(f.log(), strings.Repeat("x", 3000)) || !strings.Contains(f.log(), "more characters") {
		t.Errorf("the log has the whole answer or no note that it was cut: %d bytes", len(f.log()))
	}
}

func TestCancelledBeforeTheCallNothingIsCalled(t *testing.T) {
	f := newFixture(t, answer(200, `{"ok":true}`))
	f.env.Cancel = true
	f.want(f.run(), "cancelled")
	if len(f.aws.calls) != 0 {
		t.Errorf("calls = %d", len(f.aws.calls))
	}
}

func TestAnUnreadablePlanIsNotRun(t *testing.T) {
	f := newFixture(t, answer(200, `{"ok":true}`))
	f.plan.Unreadable = true
	f.want(f.run(), "failed")
	if len(f.aws.calls) != 0 {
		t.Errorf("calls = %d", len(f.aws.calls))
	}
}

func TestTheExpectedTextIsLookedForInTheFirstMebibyteOfTheAnswerOnly(t *testing.T) {
	late := `{"pad":"` + strings.Repeat("x", 1<<20) + `","ok":true}`
	f := newFixture(t, answer(200, late))
	out := f.run()
	f.want(out, "failed")
	if !strings.Contains(out.FailureShort, "first 1 MiB") {
		t.Errorf("FailureShort = %q", out.FailureShort)
	}
	early := `{"ok":true,"pad":"` + strings.Repeat("x", 1<<20) + `"}`
	g := newFixture(t, answer(200, early))
	g.want(g.run(), "succeeded")
}
