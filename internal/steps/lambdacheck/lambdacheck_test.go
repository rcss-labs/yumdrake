package lambdacheck

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/aws/aws-sdk-go-v2/aws"

	"github.com/rcss-labs/yumdrake/internal/lambdametrics"
	"github.com/rcss-labs/yumdrake/internal/manifest"
	"github.com/rcss-labs/yumdrake/internal/queue"
	"github.com/rcss-labs/yumdrake/internal/runner/runnertest"
	"github.com/rcss-labs/yumdrake/internal/spec"
	"github.com/rcss-labs/yumdrake/internal/store"
)

type fakeClock struct {
	mu      sync.Mutex
	t       time.Time
	onSleep func()
}

func (c *fakeClock) Now() time.Time { c.mu.Lock(); defer c.mu.Unlock(); return c.t }
func (c *fakeClock) Sleep(ctx context.Context, d time.Duration) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	c.mu.Lock()
	c.t = c.t.Add(d)
	hook := c.onSleep
	c.mu.Unlock()
	if hook != nil {
		hook()
	}
	return nil
}

// fakeEvaluator answers from scripts, one entry per call of a function.
type fakeEvaluator struct {
	mu      sync.Mutex
	metrics map[string][]lambdametrics.MetricsVerdict // by function
	errs    map[string][]error
	alarms  []lambdametrics.AlarmsVerdict
	calls   []call
	alarmN  int
}

type call struct {
	target     lambdametrics.Target
	start, end time.Time
}

func (f *fakeEvaluator) Metrics(_ context.Context, target lambdametrics.Target, _ spec.LambdaCheck, start, end time.Time) (lambdametrics.MetricsVerdict, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.calls = append(f.calls, call{target, start, end})
	n := 0
	for _, c := range f.calls {
		if c.target.Function == target.Function {
			n++
		}
	}
	if errs := f.errs[target.Function]; n <= len(errs) && errs[n-1] != nil {
		return lambdametrics.MetricsVerdict{}, errs[n-1]
	}
	script := f.metrics[target.Function]
	v := script[min(n, len(script))-1]
	v.Target = target
	return v, nil
}

func (f *fakeEvaluator) Alarms(context.Context, spec.LambdaCheck) (lambdametrics.AlarmsVerdict, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if len(f.alarms) == 0 {
		return lambdametrics.AlarmsVerdict{}, nil
	}
	f.alarmN++
	return f.alarms[min(f.alarmN, len(f.alarms))-1], nil
}

func ptr[T any](v T) *T { return &v }

func measured(inv, errs, thr float64, rate, p99, age *float64) lambdametrics.Measured {
	return lambdametrics.Measured{Invocations: inv, Errors: errs, Throttles: thr, ErrorRate: rate, P99Ms: p99, IteratorAgeMs: age}
}

func pass(m lambdametrics.Measured) lambdametrics.MetricsVerdict {
	return lambdametrics.MetricsVerdict{Measured: m}
}

func failing(msg string) lambdametrics.MetricsVerdict {
	return lambdametrics.MetricsVerdict{Measured: measured(10, 1, 0, ptr(10.0), nil, nil), Failures: []string{msg}}
}

type fixture struct {
	t     *testing.T
	env   *runnertest.Env
	eval  *fakeEvaluator
	clock *fakeClock
	cfg   spec.LambdaCheck
	fns   []string
	qual  string
	step  spec.Step
	// timeout is RunStep.Timeout.
	timeout time.Duration
}

func newFixture(t *testing.T, check spec.LambdaCheck, fns ...string) *fixture {
	return &fixture{
		t: t, env: &runnertest.Env{Attempt: 1}, eval: &fakeEvaluator{metrics: map[string][]lambdametrics.MetricsVerdict{}},
		clock: &fakeClock{t: time.Date(2026, 12, 19, 12, 0, 0, 0, time.UTC)}, cfg: check, fns: fns, qual: "live",
	}
}

func (f *fixture) run(ctx context.Context) queue.Outcome {
	f.t.Helper()
	var plan manifest.StepPlan
	plan.Name, plan.Use, plan.Qualifier = "gate", "lambda-check", f.qual
	for _, fn := range f.fns {
		plan.Lambdas = append(plan.Lambdas, manifest.PlannedLambda{Function: fn, Region: "eu-west-1", Qualifier: f.qual})
	}
	raw, _ := json.Marshal(manifest.Manifest{RunID: 9, Services: []manifest.Service{{Name: "orders", Steps: []manifest.StepPlan{plan}}}})
	step := spec.Step{Name: "gate", Use: "lambda-check", Qualifier: f.qual, Lambda: &spec.LambdaStep{Check: &f.cfg}}
	job, _ := json.Marshal(spec.Job{Steps: []spec.Step{step}})
	task := queue.Claimed{
		Leg:  store.Leg{ID: 3, RunID: 9, Kind: "step", Service: "orders", Attempt: 1},
		Run:  store.Run{ID: 9, AWSAccount: "123456789012", Manifest: raw, JobSnapshot: job},
		Step: &store.RunStep{Name: "gate", Use: "lambda-check", Timeout: f.timeout},
	}
	d := Deps{
		AWS: func(_ context.Context, account, region, session string) (aws.Config, error) {
			if account != "123456789012" || region != "eu-west-1" || session != "yumdrake-runner-run-9" {
				f.t.Errorf("credentials for %s %s %s", account, region, session)
			}
			return aws.Config{}, nil
		},
		CloudWatch: func(aws.Config) lambdametrics.CloudWatchAPI { return nil },
		Evaluator:  func(lambdametrics.CloudWatchAPI) lambdametrics.Evaluator { return f.eval },
		Clock:      f.clock,
	}
	return New(d).Execute(ctx, f.env, task)
}

func TestPassSetsOutputsAndResult(t *testing.T) {
	f := newFixture(t, spec.LambdaCheck{Window: 10 * time.Minute, MaxErrorRate: ptr(1.0)}, "api")
	f.eval.metrics["api"] = []lambdametrics.MetricsVerdict{pass(measured(200, 2, 0, ptr(1.0), ptr(88.0), nil))}
	out := f.run(context.Background())
	if out.State != "succeeded" {
		t.Fatalf("%+v", out)
	}
	want := map[string]string{"invocations": "200", "errors": "2", "error_rate": "1.0", "throttles": "0", "p99_ms": "88"}
	if len(out.Outputs) != len(want) {
		t.Fatalf("outputs %v", out.Outputs)
	}
	for k, v := range want {
		if out.Outputs[k] != v {
			t.Errorf("%s = %q, want %q", k, out.Outputs[k], v)
		}
	}
	if len(f.eval.calls) != 1 {
		t.Fatalf("calls %d", len(f.eval.calls))
	}
	c := f.eval.calls[0]
	if c.target != (lambdametrics.Target{Function: "api", Qualifier: "live"}) || !c.end.Equal(f.clock.t) || c.end.Sub(c.start) != 10*time.Minute {
		t.Fatalf("call %+v", c)
	}
	var result struct {
		Functions []struct {
			Function string
			Measured lambdametrics.Measured
		}
	}
	if err := json.Unmarshal(out.Result, &result); err != nil || len(result.Functions) != 1 || result.Functions[0].Function != "api" || result.Functions[0].Measured.Invocations != 200 {
		t.Fatalf("result %s (%v)", out.Result, err)
	}
}

func TestDefaultWindow(t *testing.T) {
	f := newFixture(t, spec.LambdaCheck{MaxThrottles: ptr(int64(0))}, "api")
	f.eval.metrics["api"] = []lambdametrics.MetricsVerdict{pass(measured(5, 0, 0, ptr(0.0), nil, nil))}
	f.run(context.Background())
	if c := f.eval.calls[0]; c.end.Sub(c.start) != spec.DefaultLambdaCheckWindow {
		t.Fatalf("window %v", c.end.Sub(c.start))
	}
}

func TestSeveralFunctionsWorstValues(t *testing.T) {
	f := newFixture(t, spec.LambdaCheck{MaxErrorRate: ptr(5.0)}, "a", "b")
	f.eval.metrics["a"] = []lambdametrics.MetricsVerdict{pass(measured(100, 1, 0, ptr(1.0), ptr(300.0), nil))}
	f.eval.metrics["b"] = []lambdametrics.MetricsVerdict{pass(measured(40, 2, 3, ptr(5.0), ptr(120.0), ptr(900.0)))}
	out := f.run(context.Background())
	if out.State != "succeeded" {
		t.Fatalf("%+v", out)
	}
	want := map[string]string{"invocations": "40", "errors": "2", "error_rate": "5.0", "throttles": "3", "p99_ms": "300", "iterator_age_ms": "900"}
	for k, v := range want {
		if out.Outputs[k] != v {
			t.Errorf("%s = %q, want %q", k, out.Outputs[k], v)
		}
	}
}

func TestFailureWithoutWaitFailsAtOnce(t *testing.T) {
	f := newFixture(t, spec.LambdaCheck{MaxErrorRate: ptr(1.0)}, "a", "b")
	f.eval.metrics["a"] = []lambdametrics.MetricsVerdict{pass(measured(10, 0, 0, ptr(0.0), nil, nil))}
	f.eval.metrics["b"] = []lambdametrics.MetricsVerdict{failing("error rate 10.0% is above the 1% allowed")}
	out := f.run(context.Background())
	if out.State != "failed" || !strings.Contains(out.FailureShort, "b: error rate 10.0% is above the 1% allowed") || strings.Contains(out.FailureShort, "a:") {
		t.Fatalf("%+v", out)
	}
	if len(f.eval.calls) != 2 {
		t.Fatalf("calls %d", len(f.eval.calls))
	}
}

func TestSingleFunctionFailureHasNoPrefix(t *testing.T) {
	f := newFixture(t, spec.LambdaCheck{MaxErrorRate: ptr(1.0)}, "a")
	f.eval.metrics["a"] = []lambdametrics.MetricsVerdict{failing("error rate 10.0% is above the 1% allowed")}
	out := f.run(context.Background())
	if out.State != "failed" || out.FailureShort != "error rate 10.0% is above the 1% allowed" {
		t.Fatalf("%+v", out)
	}
}

func TestAlarmFailureFails(t *testing.T) {
	f := newFixture(t, spec.LambdaCheck{Alarms: []string{"x"}}, "a")
	f.eval.metrics["a"] = []lambdametrics.MetricsVerdict{pass(measured(10, 0, 0, ptr(0.0), nil, nil))}
	f.eval.alarms = []lambdametrics.AlarmsVerdict{{Failures: []string{"alarm x is in the ALARM state"}}}
	out := f.run(context.Background())
	if out.State != "failed" || !strings.Contains(out.FailureShort, "alarm x is in the ALARM state") {
		t.Fatalf("%+v", out)
	}
}

func TestWaitThenPass(t *testing.T) {
	f := newFixture(t, spec.LambdaCheck{MaxErrorRate: ptr(1.0), Wait: true}, "a")
	f.eval.metrics["a"] = []lambdametrics.MetricsVerdict{failing("x"), failing("x"), pass(measured(10, 0, 0, ptr(0.0), nil, nil))}
	start := f.clock.t
	out := f.run(context.Background())
	if out.State != "succeeded" || len(f.eval.calls) != 3 {
		t.Fatalf("%+v calls %d", out, len(f.eval.calls))
	}
	if got := f.clock.t.Sub(start); got != 2*time.Minute {
		t.Fatalf("waited %v", got)
	}
}

func TestWaitTimesOutAtStepTimeout(t *testing.T) {
	f := newFixture(t, spec.LambdaCheck{MaxErrorRate: ptr(1.0), Wait: true}, "a")
	f.timeout = 3 * time.Minute
	f.eval.metrics["a"] = []lambdametrics.MetricsVerdict{failing("error rate 10.0% is above the 1% allowed")}
	start := f.clock.t
	out := f.run(context.Background())
	if out.State != "failed" || out.FailureShort != "still failing after 3m: error rate 10.0% is above the 1% allowed" {
		t.Fatalf("%+v", out)
	}
	if f.clock.t.Sub(start) != 3*time.Minute || len(f.eval.calls) != 4 {
		t.Fatalf("waited %v, calls %d", f.clock.t.Sub(start), len(f.eval.calls))
	}
}

func TestWaitDefaultTimeoutIs15Minutes(t *testing.T) {
	f := newFixture(t, spec.LambdaCheck{MaxErrorRate: ptr(1.0), Wait: true}, "a")
	f.eval.metrics["a"] = []lambdametrics.MetricsVerdict{failing("x")}
	start := f.clock.t
	out := f.run(context.Background())
	if out.State != "failed" || !strings.HasPrefix(out.FailureShort, "still failing after 15m: ") || f.clock.t.Sub(start) != 15*time.Minute {
		t.Fatalf("%+v waited %v", out, f.clock.t.Sub(start))
	}
}

func TestCancelWhileWaiting(t *testing.T) {
	f := newFixture(t, spec.LambdaCheck{MaxErrorRate: ptr(1.0), Wait: true}, "a")
	f.eval.metrics["a"] = []lambdametrics.MetricsVerdict{failing("x")}
	f.clock.onSleep = func() { f.env.Cancel = true }
	out := f.run(context.Background())
	if out.State != "cancelled" || len(f.eval.calls) != 1 {
		t.Fatalf("%+v calls %d", out, len(f.eval.calls))
	}
}

func TestContextCancelled(t *testing.T) {
	f := newFixture(t, spec.LambdaCheck{MaxErrorRate: ptr(1.0), Wait: true}, "a")
	f.eval.metrics["a"] = []lambdametrics.MetricsVerdict{failing("x")}
	ctx, cancel := context.WithCancel(context.Background())
	f.clock.onSleep = cancel
	if out := f.run(ctx); out.State != "cancelled" {
		t.Fatalf("%+v", out)
	}
}

func TestCloudWatchErrorWithoutWaitFails(t *testing.T) {
	f := newFixture(t, spec.LambdaCheck{MaxErrorRate: ptr(1.0)}, "a")
	f.eval.errs = map[string][]error{"a": {errors.New("secret detail")}}
	out := f.run(context.Background())
	if out.State != "failed" || !strings.Contains(out.FailureShort, "CloudWatch") || strings.Contains(out.FailureShort+out.FailureDetail, "secret detail") || out.FailureDetail == "" {
		t.Fatalf("%+v", out)
	}
}

func TestCloudWatchErrorWithWaitRetriesNextPoll(t *testing.T) {
	f := newFixture(t, spec.LambdaCheck{MaxErrorRate: ptr(1.0), Wait: true}, "a")
	f.eval.errs = map[string][]error{"a": {errors.New("throttled")}}
	f.eval.metrics["a"] = []lambdametrics.MetricsVerdict{pass(measured(10, 0, 0, ptr(0.0), nil, nil))}
	if out := f.run(context.Background()); out.State != "succeeded" || len(f.eval.calls) != 2 {
		t.Fatalf("%+v calls %d", out, len(f.eval.calls))
	}
}

func TestPlanWithoutFunctionsFails(t *testing.T) {
	f := newFixture(t, spec.LambdaCheck{MaxErrorRate: ptr(1.0)})
	if out := f.run(context.Background()); out.State != "failed" || !strings.Contains(out.FailureShort, "plan") {
		t.Fatalf("%+v", out)
	}
}

func TestQualifierFallsBackToTheStep(t *testing.T) {
	f := newFixture(t, spec.LambdaCheck{MaxErrorRate: ptr(1.0)}, "a")
	f.qual = ""
	f.eval.metrics["a"] = []lambdametrics.MetricsVerdict{pass(measured(10, 0, 0, ptr(0.0), nil, nil))}
	f.run(context.Background())
	if q := f.eval.calls[0].target.Qualifier; q != "" {
		t.Fatalf("qualifier %q", q)
	}
}
