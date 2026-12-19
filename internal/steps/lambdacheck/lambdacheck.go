// Package lambdacheck is the "lambda-check" step: a read-only gate on the
// CloudWatch metrics and alarms of the functions of the service's lambda block
// (or the subset the step names), for the step's qualifier, over the step's
// window. It evaluates with lambdametrics, once, or with wait: true every
// minute until the check passes or the step's timeout ends. It changes
// nothing, takes no lock and is not restorable. Its outputs are the measured
// values (the worst over the functions).
//
// IAM actions called: cloudwatch:GetMetricData and cloudwatch:DescribeAlarms.
package lambdacheck

import (
	"context"
	"encoding/json"
	"fmt"
	"strconv"
	"strings"
	"time"

	"github.com/aws/aws-sdk-go-v2/aws"
	"github.com/aws/aws-sdk-go-v2/service/cloudwatch"

	"github.com/rcss-labs/yumdrake/internal/awsx"
	"github.com/rcss-labs/yumdrake/internal/lambdametrics"
	"github.com/rcss-labs/yumdrake/internal/manifest"
	"github.com/rcss-labs/yumdrake/internal/queue"
	"github.com/rcss-labs/yumdrake/internal/runner"
	"github.com/rcss-labs/yumdrake/internal/spec"
	"github.com/rcss-labs/yumdrake/internal/steps/resolve"
)

// Clock lets tests run the waits without real time.
type Clock interface {
	Now() time.Time
	// Sleep waits d or until ctx ends, and returns ctx's error in that case.
	Sleep(ctx context.Context, d time.Duration) error
}

// Deps are what the executor needs from the outside.
type Deps struct {
	// AWS returns an SDK configuration with the deployment credentials of an
	// account. session names the assumed role session.
	AWS func(ctx context.Context, accountID, region, session string) (aws.Config, error)
	// CloudWatch builds the CloudWatch client; nil means the SDK client
	// (pointed at Options.EndpointURL when set).
	CloudWatch func(cfg aws.Config) lambdametrics.CloudWatchAPI
	// Evaluator builds the evaluator over the client; nil means lambdametrics.New.
	Evaluator func(api lambdametrics.CloudWatchAPI) lambdametrics.Evaluator
	Options   awsx.Options
	// PollEvery is the wait between evaluations with wait: true; default 1m.
	PollEvery time.Duration
	// DefaultTimeout bounds a wait: true check whose step sets no timeout; default 15m.
	DefaultTimeout time.Duration
	Clock          Clock // nil means real time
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

const (
	sessionPrefix = "yumdrake-runner-run-"
	// shownFailures bounds the failures an outcome lists.
	shownFailures = 3
)

type executor struct{ d Deps }

// New returns the "lambda-check" executor.
func New(d Deps) runner.Executor {
	if d.PollEvery <= 0 {
		d.PollEvery = time.Minute
	}
	if d.DefaultTimeout <= 0 {
		d.DefaultTimeout = spec.DefaultLambdaCheckTimeout
	}
	if d.Clock == nil {
		d.Clock = realClock{}
	}
	if d.CloudWatch == nil {
		options := d.Options
		d.CloudWatch = func(cfg aws.Config) lambdametrics.CloudWatchAPI {
			return cloudwatch.NewFromConfig(cfg, func(o *cloudwatch.Options) {
				if options.EndpointURL != "" {
					o.BaseEndpoint = aws.String(options.EndpointURL)
				}
			})
		}
	}
	if d.Evaluator == nil {
		d.Evaluator = lambdametrics.New
	}
	return &executor{d: d}
}

// FunctionResult is one function's part of the leg's result.
type FunctionResult struct {
	Function string                 `json:"function"`
	Measured lambdametrics.Measured `json:"measured"`
	Failures []string               `json:"failures,omitempty"`
}

// Result is the leg's result.
type Result struct {
	Functions []FunctionResult           `json:"functions"`
	Alarms    []lambdametrics.AlarmState `json:"alarms,omitempty"`
}

type leg struct {
	x     *executor
	env   runner.Env
	task  queue.Claimed
	check spec.LambdaCheck
	// targets are the functions to read, with the qualifier of each.
	targets []manifest.PlannedLambda
	qualify string
	// evaluators are built once per region.
	evaluators map[string]lambdametrics.Evaluator
}

// evaluation is one pass over every function and the alarms.
type evaluation struct {
	result   Result
	failures []string
	// err is a CloudWatch call that failed: the check could not be evaluated.
	err error
}

// Execute runs the step for one service.
func (x *executor) Execute(ctx context.Context, env runner.Env, task queue.Claimed) queue.Outcome {
	l := &leg{x: x, env: env, task: task, evaluators: map[string]lambdametrics.Evaluator{}}
	if !l.readPlan() {
		env.Log("error", "The run's plan has no usable entry for this step.")
		return fail("the run's plan has no usable entry for this step", "")
	}
	timeout := x.d.DefaultTimeout
	if task.Step.Timeout > 0 {
		timeout = task.Step.Timeout
	}
	deadline := x.d.Clock.Now().Add(timeout)
	for {
		if ctx.Err() != nil || env.CancelRequested(ctx) {
			env.Log("warn", "Cancelled.")
			return queue.Outcome{State: "cancelled", FailureShort: "cancelled while checking"}
		}
		ev := l.evaluate(ctx)
		if ctx.Err() != nil {
			return queue.Outcome{State: "cancelled", FailureShort: "cancelled while checking"}
		}
		if ev.err == nil && len(ev.failures) == 0 {
			return l.succeeded(ev.result)
		}
		now := x.d.Clock.Now()
		if !l.check.Wait {
			return l.failed(ev, "")
		}
		if ev.err != nil {
			env.Log("warn", resolve.ErrorDetail("reading CloudWatch", ev.err)+"; trying again.")
		} else {
			env.Log("warn", "The check does not pass yet: "+shown(ev.failures))
		}
		if !now.Before(deadline) {
			return l.failed(ev, "still failing after "+shortDuration(timeout)+": ")
		}
		if err := x.d.Clock.Sleep(ctx, min(x.d.PollEvery, deadline.Sub(now))); err != nil {
			env.Log("warn", "Cancelled.")
			return queue.Outcome{State: "cancelled", FailureShort: "cancelled while waiting for the check to pass"}
		}
	}
}

func (l *leg) readPlan() bool {
	if l.task.Step == nil {
		return false
	}
	plan, ok := manifest.StepPlanOf(l.task.Run.Manifest, l.task.Leg.Service, l.task.Step.Name)
	if !ok || plan.Unreadable {
		return false
	}
	l.targets = plan.LambdaTargets()
	if len(l.targets) == 0 {
		return false
	}
	var job spec.Job
	if json.Unmarshal(l.task.Run.JobSnapshot, &job) != nil {
		return false
	}
	for _, step := range job.AllSteps() {
		if step.Name != l.task.Step.Name {
			continue
		}
		if step.Lambda == nil || step.Lambda.Check == nil {
			return false
		}
		l.check = *step.Lambda.Check
		l.qualify = plan.Qualifier
		if l.qualify == "" {
			l.qualify = step.Qualifier
		}
		return true
	}
	return false
}

func (l *leg) evaluatorFor(ctx context.Context, region string) (lambdametrics.Evaluator, error) {
	if e, ok := l.evaluators[region]; ok {
		return e, nil
	}
	cfg, err := l.x.d.AWS(ctx, l.task.Run.AWSAccount, region, sessionPrefix+strconv.FormatInt(l.task.Run.ID, 10))
	if err != nil {
		return nil, err
	}
	e := l.x.d.Evaluator(l.x.d.CloudWatch(cfg))
	l.evaluators[region] = e
	return e, nil
}

// evaluate reads every function's metrics over the window ending now, and the alarms.
func (l *leg) evaluate(ctx context.Context) evaluation {
	var ev evaluation
	end := l.x.d.Clock.Now()
	start := end.Add(-l.check.EffectiveWindow())
	several := len(l.targets) > 1
	for _, target := range l.targets {
		evaluator, err := l.evaluatorFor(ctx, target.Region)
		if err != nil {
			ev.err = fmt.Errorf("sign-in: %w", err)
			return ev
		}
		qualifier := target.Qualifier
		if qualifier == "" {
			qualifier = l.qualify
		}
		verdict, err := evaluator.Metrics(ctx, lambdametrics.Target{Function: target.Function, Qualifier: qualifier}, l.check, start, end)
		if err != nil {
			ev.err = err
			return ev
		}
		ev.result.Functions = append(ev.result.Functions, FunctionResult{Function: target.Function, Measured: verdict.Measured, Failures: verdict.Failures})
		for _, f := range verdict.Failures {
			if several {
				f = target.Function + ": " + f
			}
			ev.failures = append(ev.failures, f)
		}
	}
	if len(l.check.Alarms) > 0 {
		// The alarms are in the region of the first function.
		evaluator, err := l.evaluatorFor(ctx, l.targets[0].Region)
		if err != nil {
			ev.err = fmt.Errorf("sign-in: %w", err)
			return ev
		}
		verdict, err := evaluator.Alarms(ctx, l.check)
		if err != nil {
			ev.err = err
			return ev
		}
		ev.result.Alarms = verdict.Alarms
		ev.failures = append(ev.failures, verdict.Failures...)
	}
	return ev
}

func (l *leg) succeeded(result Result) queue.Outcome {
	raw, _ := json.Marshal(result)
	outputs := worst(result.Functions)
	l.env.Log("ok", "The check passes for "+strconv.Itoa(len(result.Functions))+" function(s).")
	return queue.Outcome{State: "succeeded", Result: raw, Outputs: outputs}
}

func (l *leg) failed(ev evaluation, prefix string) queue.Outcome {
	if ev.err != nil {
		l.env.Log("error", "The CloudWatch read failed.")
		return fail(prefix+"could not read CloudWatch", resolve.ErrorDetail("reading CloudWatch", ev.err))
	}
	raw, _ := json.Marshal(ev.result)
	l.env.Log("error", "The check fails: "+shown(ev.failures))
	out := fail(prefix+shown(ev.failures), strings.Join(ev.failures, "\n"))
	out.Result = raw
	return out
}

func fail(short, detail string) queue.Outcome {
	return queue.Outcome{State: "failed", FailureShort: short, FailureDetail: detail}
}

// shown lists the first failures on one line.
func shown(failures []string) string {
	if len(failures) <= shownFailures {
		return strings.Join(failures, "; ")
	}
	return strings.Join(failures[:shownFailures], "; ") + fmt.Sprintf("; and %d more", len(failures)-shownFailures)
}

func shortDuration(d time.Duration) string {
	switch {
	case d >= time.Hour && d%time.Hour == 0:
		return fmt.Sprintf("%dh", d/time.Hour)
	case d >= time.Minute && d%time.Minute == 0:
		return fmt.Sprintf("%dm", d/time.Minute)
	}
	return d.String()
}

// worst gives the worst value of each measure over the functions: the fewest
// invocations, the most of everything else. A measure no function had data for
// is left out.
func worst(fns []FunctionResult) map[string]string {
	out := map[string]string{}
	var inv, errs, thr float64
	var rate, p99, age *float64
	for i, f := range fns {
		m := f.Measured
		if i == 0 || m.Invocations < inv {
			inv = m.Invocations
		}
		errs, thr = max(errs, m.Errors), max(thr, m.Throttles)
		rate, p99, age = maxOf(rate, m.ErrorRate), maxOf(p99, m.P99Ms), maxOf(age, m.IteratorAgeMs)
	}
	out["invocations"] = strconv.FormatFloat(inv, 'f', 0, 64)
	out["errors"] = strconv.FormatFloat(errs, 'f', 0, 64)
	out["throttles"] = strconv.FormatFloat(thr, 'f', 0, 64)
	if rate != nil {
		out["error_rate"] = strconv.FormatFloat(*rate, 'f', 1, 64)
	}
	if p99 != nil {
		out["p99_ms"] = strconv.FormatFloat(*p99, 'f', 0, 64)
	}
	if age != nil {
		out["iterator_age_ms"] = strconv.FormatFloat(*age, 'f', 0, 64)
	}
	return out
}

func maxOf(current, v *float64) *float64 {
	if v == nil || (current != nil && *current >= *v) {
		return current
	}
	return v
}
