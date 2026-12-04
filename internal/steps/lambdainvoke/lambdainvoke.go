// Package lambdainvoke is the "lambda-invoke" step: call the Lambda function the
// service's lambda block names, wait for its answer, and check it.
//
// The call is the one change a leg makes, and it goes through Env.Do once. A
// call that gets no answer may have run the function, so it is never repeated:
// the leg ends unknown, and so does a later attempt that finds the call
// intended and unrecorded. An answer is recorded with the call, and a later
// attempt judges that record instead of calling again. A call AWS turned away
// before running anything (a throttle) is asked again under a new key.
//
// A function that fails answers with status 200 and the header FunctionError;
// that fails the leg, with the function's own error type and message (the
// function's text, not AWS's) and the tail of its log. The payload is the one the
// plan pinned, sent as it is.
//
// Log lines and outcomes name AWS failures by error code and request id; AWS
// error messages are not copied.
//
// IAM action called: lambda:InvokeFunction.
package lambdainvoke

import (
	"context"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"strconv"
	"strings"
	"time"

	"github.com/aws/aws-sdk-go-v2/aws"
	"github.com/aws/aws-sdk-go-v2/aws/retry"
	awshttp "github.com/aws/aws-sdk-go-v2/aws/transport/http"
	"github.com/aws/aws-sdk-go-v2/service/lambda"
	lambdatypes "github.com/aws/aws-sdk-go-v2/service/lambda/types"

	"github.com/rcss-labs/yumdrake/internal/awsx"
	"github.com/rcss-labs/yumdrake/internal/manifest"
	"github.com/rcss-labs/yumdrake/internal/queue"
	"github.com/rcss-labs/yumdrake/internal/runner"
	"github.com/rcss-labs/yumdrake/internal/spec"
	"github.com/rcss-labs/yumdrake/internal/steps/resolve"
)

// OpInvoke is the name of the one operation of the step.
const OpInvoke = "invoke"

const (
	sessionPrefix = "yumdrake-runner-run-"
	// storedAnswerBytes bounds the answer kept with the operation.
	storedAnswerBytes = 256 << 10
	// shownAnswerChars is how much of the answer the log shows.
	shownAnswerChars = 2000
	// shownErrorChars bounds the function's own error text in an outcome.
	shownErrorChars = 300
	maxTries        = 50
	// searchedAnswerBytes is how much of the answer expect_text is looked for in.
	searchedAnswerBytes = 1 << 20
)

// Clock lets tests run the waits without real time.
type Clock interface {
	Now() time.Time
	// Sleep waits d or until ctx ends, and returns ctx's error in that case.
	Sleep(ctx context.Context, d time.Duration) error
}

type realClock struct{}

func (realClock) Now() time.Time { return time.Now() }
func (realClock) Sleep(ctx context.Context, d time.Duration) error {
	timer := time.NewTimer(d)
	defer timer.Stop()
	select {
	case <-ctx.Done():
		return ctx.Err()
	case <-timer.C:
		return nil
	}
}

// Deps are what the executor needs from the outside.
type Deps struct {
	// AWS returns an SDK configuration with the deployment credentials of an
	// account. session names the assumed role session.
	AWS func(ctx context.Context, accountID, region, session string) (aws.Config, error)
	// Clients builds the AWS clients; nil means NewClients(cfg, Options).
	Clients   func(cfg aws.Config) Clients
	Options   awsx.Options
	PollEvery time.Duration // the pause before a turned-away call is asked again; default 3s
	Clock     Clock         // nil means real time
	// Masker returns, for the manifest of the run, the function that masks the
	// values of the secrets the run's steps read; nil when the run has none (and
	// then nothing was read). nil Masker means no masking. An error means the
	// secrets could not be read, so the answer is not shown.
	Masker func(ctx context.Context, manifestJSON []byte) (func(string) string, error)
}

// Result is the leg's result.
type Result struct {
	Function        string `json:"function"`
	Region          string `json:"region"`
	Qualifier       string `json:"qualifier,omitempty"`
	StatusCode      int32  `json:"status_code"`
	ExecutedVersion string `json:"executed_version,omitempty"`
	FunctionError   string `json:"function_error,omitempty"`
}

// record is what the operation keeps of the call, enough to judge it again.
type record struct {
	StatusCode      int32  `json:"status_code"`
	FunctionError   string `json:"function_error,omitempty"`
	ExecutedVersion string `json:"executed_version,omitempty"`
	Answer          string `json:"answer"`
	AnswerCut       int    `json:"answer_cut,omitempty"` // characters left out of Answer
	Log             string `json:"log,omitempty"`
	// Matched says the answer held the step's expect_text when it came.
	Matched bool `json:"matched"`
	// Searched says the answer was longer than the part expect_text is looked for in.
	Searched bool `json:"searched_part,omitempty"`
}

type executor struct{ d Deps }

// New returns the "lambda-invoke" executor.
func New(d Deps) runner.Executor {
	if d.Clients == nil {
		options := d.Options
		d.Clients = func(cfg aws.Config) Clients { return NewClients(cfg, options) }
	}
	if d.PollEvery <= 0 {
		d.PollEvery = 3 * time.Second
	}
	if d.Clock == nil {
		d.Clock = realClock{}
	}
	return &executor{d: d}
}

type leg struct {
	x       *executor
	ctx     context.Context
	env     runner.Env
	task    queue.Claimed
	plan    manifest.StepPlan
	cl      Clients
	timeout time.Duration
	started time.Time
}

// Execute runs the step for one service.
func (x *executor) Execute(ctx context.Context, env runner.Env, task queue.Claimed) queue.Outcome {
	l := &leg{x: x, ctx: ctx, env: env, task: task, timeout: spec.DefaultInvokeTimeout, started: x.d.Clock.Now()}
	if task.Step != nil && task.Step.Timeout > 0 {
		l.timeout = min(task.Step.Timeout, spec.MaxInvokeTimeout)
	}
	if !l.readPlan() || l.plan.Unreadable || l.plan.Lambda == nil || l.plan.Lambda.Function == "" || l.plan.Lambda.Region == "" {
		env.Log("error", "The run's plan has no usable entry for this step.")
		return fail("the run's plan has no usable entry for this step", "")
	}
	payload := l.plan.Payload
	if payload == "" {
		payload = "{}"
	}
	if !json.Valid([]byte(payload)) {
		env.Log("error", "The payload is not valid JSON; the function was not called.")
		return fail("the payload is not valid JSON once the placeholders are filled in: the function was not called", "")
	}
	ops, err := env.Ops(ctx)
	if err != nil {
		env.Log("error", "The leg's earlier operations could not be read.")
		return queue.Outcome{State: "unknown", FailureShort: "could not read the leg's earlier operations", FailureDetail: resolve.ErrorDetail("reading operations", err)}
	}
	if len(ops) == 0 && env.CancelRequested(ctx) {
		env.Log("warn", "Cancelled before the function was called.")
		return queue.Outcome{State: "cancelled", FailureShort: "cancelled before the function was called"}
	}
	cfg, err := x.d.AWS(ctx, task.Run.AWSAccount, l.plan.Lambda.Region, sessionPrefix+strconv.FormatInt(task.Run.ID, 10))
	if err != nil {
		env.Log("error", fmt.Sprintf("Could not get credentials for account %s.", task.Run.AWSAccount))
		return fail("could not get credentials for account "+task.Run.AWSAccount, resolve.ErrorDetail("sign-in", err))
	}
	l.cl = x.d.Clients(cfg)
	rec, out := l.call(payload)
	if out != nil {
		return *out
	}
	return l.judge(rec)
}

func (l *leg) readPlan() bool {
	if l.task.Step == nil {
		return false
	}
	var m manifest.Manifest
	if json.Unmarshal(l.task.Run.Manifest, &m) != nil {
		return false
	}
	for _, service := range m.Services {
		if service.Name != l.task.Leg.Service {
			continue
		}
		for _, step := range service.Steps {
			if step.Name == l.task.Step.Name {
				l.plan = step
				return true
			}
		}
	}
	return false
}

func fail(short, detail string) queue.Outcome {
	return queue.Outcome{State: "failed", FailureShort: short, FailureDetail: detail}
}

func unknown(short, detail string) *queue.Outcome {
	return &queue.Outcome{State: "unknown", FailureShort: short, FailureDetail: detail}
}

func failed(short, detail string) *queue.Outcome {
	out := fail(short, detail)
	return &out
}

// call makes the call through Env.Do and returns what it recorded. It never
// repeats a call that may have run the function.
func (l *leg) call(payload string) (record, *queue.Outcome) {
	function, qualifier := l.plan.Lambda.Function, l.plan.Qualifier
	sum := sha256.Sum256([]byte(payload))
	intent := map[string]string{"function": function, "qualifier": qualifier, "payload_sha256": hex.EncodeToString(sum[:])}
	base := OpInvoke + ":" + strconv.FormatInt(l.task.Leg.ID, 10)
	for try := 1; try <= maxTries; try++ {
		key := base
		if try > 1 {
			key = fmt.Sprintf("%s:t%d", base, try)
		}
		var rec record
		var ran, throttled, refused bool
		var callErr error
		op, err := l.env.Do(l.ctx, OpInvoke, key, intent, func() (any, error) {
			ran = true
			callCtx, cancel := context.WithTimeout(l.ctx, l.timeout)
			defer cancel()
			input := &lambda.InvokeInput{
				FunctionName: aws.String(function), Payload: []byte(payload),
				InvocationType: lambdatypes.InvocationTypeRequestResponse, LogType: lambdatypes.LogTypeTail,
			}
			if qualifier != "" {
				input.Qualifier = aws.String(qualifier)
			}
			out, err := l.cl.Lambda.Invoke(callCtx, input)
			if err != nil {
				callErr = err
				switch {
				case isBusy(err):
					throttled = true
					return nil, fmt.Errorf("yumdrake-throttled: %w", err)
				case isRefusal(err) && l.ctx.Err() == nil:
					refused = true
					return nil, err
				}
				return nil, fmt.Errorf("%w: no answer: %w", runner.ErrMaybeApplied, err)
			}
			rec = l.recordOf(out)
			return rec, nil
		})
		switch {
		case err == nil:
			if !ran { // an earlier attempt's answer
				if json.Unmarshal(op.Result, &rec) != nil {
					return rec, unknown("the answer an earlier attempt recorded cannot be read", "")
				}
				l.env.Log("info", "Using the answer an earlier attempt recorded; the function is not called again.")
			}
			return rec, nil
		case errors.Is(err, runner.ErrPreviouslyFailed):
			if strings.Contains(string(op.Result), "yumdrake-throttled: ") {
				continue // an earlier try was turned away before it ran: ask under the next key
			}
			l.env.Log("error", "An earlier attempt's call was refused and is not repeated.")
			return rec, failed("an earlier attempt's call was refused", "")
		case errors.Is(err, runner.ErrAmbiguous):
			l.env.Log("error", "An earlier attempt called the function and its answer was not recorded; it is not called again.")
			return rec, unknown("an earlier attempt called the function and its answer was not recorded: it may have run, so it was not called again", "")
		case throttled:
			if l.x.d.Clock.Now().Sub(l.started) > l.timeout {
				return rec, failed(fmt.Sprintf("%s was turned away for %s, so the function was not called", codeOf(callErr), l.timeout), resolve.ErrorDetail("lambda:InvokeFunction", callErr))
			}
			l.env.Log("warn", fmt.Sprintf("lambda:InvokeFunction was turned away (%s); trying again.", codeOf(callErr)))
			if err := l.x.d.Clock.Sleep(l.ctx, l.x.d.PollEvery); err != nil {
				return rec, unknown("stopped while waiting to call the function again", "")
			}
		case refused:
			code := codeOf(callErr)
			l.env.Log("error", fmt.Sprintf("lambda:InvokeFunction was refused (%s).", code))
			return rec, failed(code+" on lambda:InvokeFunction", resolve.LambdaErrorDetail("lambda:InvokeFunction", callErr))
		case !ran:
			l.env.Log("error", "The call could not be recorded; the function was not called.")
			return rec, unknown("could not record the call", resolve.ErrorDetail("recording the call", err))
		default:
			l.env.Log("error", "The function gave no answer; it may have run, so it is not called again.")
			return rec, unknown("no answer from the function: it may have run, so it was not called again", resolve.ErrorDetail("lambda:InvokeFunction", callErr))
		}
	}
	return record{}, failed("the call was turned away too often", "")
}

// recordOf keeps the parts of an answer that judge needs.
func (l *leg) recordOf(out *lambda.InvokeOutput) record {
	rec := record{StatusCode: out.StatusCode, FunctionError: aws.ToString(out.FunctionError), ExecutedVersion: aws.ToString(out.ExecutedVersion)}
	answer := string(out.Payload)
	searched := answer
	if len(searched) > searchedAnswerBytes {
		searched = searched[:searchedAnswerBytes]
	}
	rec.Matched = l.plan.ExpectText == "" || strings.Contains(searched, l.plan.ExpectText)
	rec.Searched = searched != answer
	if len(answer) > storedAnswerBytes {
		rec.AnswerCut = len(answer) - storedAnswerBytes
		answer = strings.ToValidUTF8(answer[:storedAnswerBytes], "")
	}
	rec.Answer = answer
	if tail, err := base64.StdEncoding.DecodeString(aws.ToString(out.LogResult)); err == nil {
		rec.Log = strings.ToValidUTF8(string(tail), "")
	}
	return rec
}

// judge logs the answer and decides the outcome.
func (l *leg) judge(rec record) queue.Outcome {
	// What the function said and logged may hold a secret of the run: it is
	// shown masked, or not at all when the run's secrets cannot be read.
	shown, shownLog := rec.Answer, rec.Log
	if l.x.d.Masker != nil {
		mask, err := l.x.d.Masker(l.ctx, l.task.Run.Manifest)
		switch {
		case err != nil:
			l.env.Log("warn", "answer not shown: the run's secrets could not be read to mask it")
			shown, shownLog = "", ""
		case mask != nil:
			shown, shownLog = mask(rec.Answer), mask(rec.Log)
		}
	}
	if shown != "" || l.x.d.Masker == nil || rec.Answer == "" {
		l.env.Log("info", "Answer: "+excerpt(shown, shownAnswerChars))
	}
	if shownLog != "" {
		l.env.Log("info", "Log of the call (its tail):\n"+strings.TrimRight(shownLog, "\n"))
	}
	function := l.plan.Lambda.Function
	switch {
	case rec.FunctionError != "":
		var body struct {
			ErrorType    string `json:"errorType"`
			ErrorMessage string `json:"errorMessage"`
		}
		detail := ""
		if json.Unmarshal([]byte(shown), &body) == nil && (body.ErrorType != "" || body.ErrorMessage != "") {
			detail = excerpt(strings.TrimPrefix(body.ErrorType+": "+body.ErrorMessage, ": "), shownErrorChars)
		}
		short := fmt.Sprintf("function returned an error (%s)", rec.FunctionError)
		l.env.Log("error", short+".")
		return fail(short, detail)
	case rec.StatusCode != 200:
		short := fmt.Sprintf("the call answered with status %d, not 200", rec.StatusCode)
		l.env.Log("error", short+".")
		return fail(short, excerpt(shown, shownErrorChars))
	case !rec.Matched:
		short := fmt.Sprintf("the answer does not contain %q", l.plan.ExpectText)
		if rec.Searched {
			short = fmt.Sprintf("the answer does not contain %q in its first 1 MiB (the part that is searched)", l.plan.ExpectText)
		}
		l.env.Log("error", short+".")
		return fail(short, "the answer begins: "+excerpt(shown, shownErrorChars))
	}
	l.env.Log("ok", fmt.Sprintf("%s answered with status 200.", function))
	// The answer is what the function chose to say: the guard around the executor
	// cuts it, takes control characters out and refuses it when it holds a secret.
	out := queue.Outcome{State: "succeeded", Outputs: map[string]string{"status": strconv.Itoa(int(rec.StatusCode)), "result": rec.Answer}}
	out.Result, _ = json.Marshal(Result{Function: function, Region: l.plan.Lambda.Region, Qualifier: l.plan.Qualifier, StatusCode: rec.StatusCode, ExecutedVersion: rec.ExecutedVersion})
	return out
}

// excerpt is the first max characters of text, with a note of how many were left out.
func excerpt(text string, max int) string {
	runes := []rune(text)
	if len(runes) <= max {
		return text
	}
	return string(runes[:max]) + fmt.Sprintf("... (%d more characters)", len(runes)-max)
}

func codeOf(err error) string {
	if code := resolve.ErrorCode(err); code != "" {
		return code
	}
	return "RequestFailed"
}

// isBusy says AWS turned the call away before running the function.
func isBusy(err error) bool {
	code := resolve.ErrorCode(err)
	_, throttled := retry.DefaultThrottleErrorCodes[code]
	return throttled || code == "TooManyRequestsException"
}

// isRefusal reports whether err is an HTTP 4xx answer that is not a throttle.
func isRefusal(err error) bool {
	if isBusy(err) {
		return false
	}
	var response *awshttp.ResponseError
	if !errors.As(err, &response) {
		return false
	}
	status := response.HTTPStatusCode()
	return status >= 400 && status < 500 && status != http.StatusRequestTimeout
}
