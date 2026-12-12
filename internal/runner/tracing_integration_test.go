//go:build integration

package runner

import (
	"context"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/rcss-labs/yumdrake/internal/queue"
	"github.com/rcss-labs/yumdrake/internal/store"
	"github.com/rcss-labs/yumdrake/internal/tracing"
)

// startTracedRunner is startRunner with a tracer; the existing helper is not
// changed so that no existing runner test is touched.
func (h *harness) startTracedRunner(tracer tracing.Tracer, o runnerOptions) *runningRunner {
	h.t.Helper()
	if o.id == "" {
		o.id = "runner-1"
	}
	if o.shutdown == 0 {
		o.shutdown = 5 * time.Second
	}
	r := New(h.q, &recordingSink{}, o.id, 1, 10*time.Millisecond, time.Hour, slog.New(slog.NewTextHandler(io.Discard, nil))).
		WithShutdownTimeout(o.shutdown).WithTracer(tracer)
	for kind, e := range o.executors {
		r.Register(kind, e)
	}
	ctx, cancel := context.WithCancel(context.Background())
	rr := &runningRunner{cancel: cancel, done: make(chan error, 1)}
	go func() { rr.done <- r.Run(ctx, nil) }()
	h.t.Cleanup(func() { rr.cancel() })
	return rr
}

// spansNamed returns the recorded spans whose name starts with prefix.
func spansNamed(rec *tracing.Recorder, prefix string) []tracing.Span {
	var out []tracing.Span
	for _, s := range rec.Spans() {
		if strings.HasPrefix(s.Name, prefix) {
			out = append(out, s)
		}
	}
	return out
}

// waitForSpans waits until n spans start with prefix, and returns them.
func waitForSpans(t *testing.T, rec *tracing.Recorder, prefix string, n int) []tracing.Span {
	t.Helper()
	var got []tracing.Span
	waitFor(t, fmt.Sprintf("%d %q spans", n, prefix), func() bool {
		got = spansNamed(rec, prefix)
		return len(got) >= n
	})
	return got
}

func attr(t *testing.T, s tracing.Span, key string) any {
	t.Helper()
	for _, a := range s.Attrs {
		if a.Key == key {
			return a.Value
		}
	}
	t.Fatalf("span %q has no attribute %q: %+v", s.Name, key, s.Attrs)
	return nil
}

func TestLegEmitsOneSpanWhenItSucceeds(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	leg := h.addLeg("billing")
	rec := &tracing.Recorder{}
	rr := h.startTracedRunner(rec, runnerOptions{executors: map[string]Executor{
		"ecs-deploy": execFunc(func(context.Context, Env, queue.Claimed) queue.Outcome {
			time.Sleep(5 * time.Millisecond)
			return succeed(`{}`)
		}),
	}})
	spans := waitForSpans(t, rec, "yumdrake.leg", 1)
	if err := rr.stop(t); err != nil {
		t.Fatalf("Run = %v", err)
	}
	if all := spansNamed(rec, "yumdrake.leg"); len(all) != 1 {
		t.Fatalf("%d leg spans, want exactly 1", len(all))
	}
	s := spans[0]
	run := h.run()
	_, exec := tracing.RunTraceIDs(run.ID, run.CreatedAt)
	if s.Name != "yumdrake.leg ecs-deploy" || attr(t, s, tracing.AttrLegOutcome) != "succeeded" || s.Status != tracing.StatusOK {
		t.Errorf("span = %q outcome %v status %v", s.Name, attr(t, s, tracing.AttrLegOutcome), s.Status)
	}
	if s.TraceID != exec || s.Parent != tracing.RunSpanID(run.ID) {
		t.Errorf("trace %v parent %v, want the run's execution trace under RunSpanID", s.TraceID, s.Parent)
	}
	if got := h.leg(leg.ID); s.SpanID != tracing.LegSpanID(leg.ID, got.Generation) {
		t.Errorf("span id %v is not the leg's", s.SpanID)
	}
	if !s.End.After(s.Start) {
		t.Errorf("end %v is not after start %v", s.End, s.Start)
	}
}

func TestResolveLegSpanIsARootOfThePlanTrace(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	queuedAt := h.clock.Now()
	if _, err := store.InsertLeg(context.Background(), h.pool, store.Leg{
		RunID: h.runID, Kind: "resolve", State: "queued", QueuedAt: &queuedAt,
	}); err != nil {
		t.Fatalf("InsertLeg: %v", err)
	}
	rec := &tracing.Recorder{}
	rr := h.startTracedRunner(rec, runnerOptions{executors: map[string]Executor{
		"resolve": execFunc(func(context.Context, Env, queue.Claimed) queue.Outcome { return succeed(`{}`) }),
	}})
	spans := waitForSpans(t, rec, "yumdrake.leg", 1)
	if err := rr.stop(t); err != nil {
		t.Fatalf("Run = %v", err)
	}
	run := h.run()
	plan, _ := tracing.RunTraceIDs(run.ID, run.CreatedAt)
	s := spans[0]
	if s.Name != "yumdrake.leg resolve" || s.TraceID != plan || s.Parent != (tracing.SpanID{}) {
		t.Errorf("span = %q trace %v parent %v, want a root of the plan trace", s.Name, s.TraceID, s.Parent)
	}
}

func TestFailedLegSpanCarriesTheShortReason(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	h.addLeg("billing")
	rec := &tracing.Recorder{}
	rr := h.startTracedRunner(rec, runnerOptions{executors: map[string]Executor{
		"ecs-deploy": execFunc(func(context.Context, Env, queue.Claimed) queue.Outcome {
			return queue.Outcome{State: "failed", FailureShort: "task did not stabilise", FailureDetail: "DETAIL-ONLY-FOR-PEOPLE arn:aws:ecs:eu-west-1:111122223333:service/x"}
		}),
	}})
	spans := waitForSpans(t, rec, "yumdrake.leg", 1)
	if err := rr.stop(t); err != nil {
		t.Fatalf("Run = %v", err)
	}
	s := spans[0]
	if s.Status != tracing.StatusError || s.StatusMessage != "task did not stabilise" || attr(t, s, tracing.AttrLegOutcome) != "failed" {
		t.Errorf("status %v message %q outcome %v", s.Status, s.StatusMessage, attr(t, s, tracing.AttrLegOutcome))
	}
	if dump := fmt.Sprintf("%+v", s); strings.Contains(dump, "DETAIL-ONLY-FOR-PEOPLE") || strings.Contains(dump, "arn:aws") {
		t.Errorf("the failure detail reached the span: %s", dump)
	}
}

func TestCancelledBeforeStartEmitsACancelledSpan(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	leg := h.addLeg("billing")
	if err := store.FlagLegCancel(context.Background(), h.pool, leg.ID); err != nil {
		t.Fatalf("FlagLegCancel: %v", err)
	}
	rec := &tracing.Recorder{}
	rr := h.startTracedRunner(rec, runnerOptions{executors: map[string]Executor{
		"ecs-deploy": execFunc(func(context.Context, Env, queue.Claimed) queue.Outcome { return succeed(`{}`) }),
	}})
	spans := waitForSpans(t, rec, "yumdrake.leg", 1)
	if err := rr.stop(t); err != nil {
		t.Fatalf("Run = %v", err)
	}
	if got := attr(t, spans[0], tracing.AttrLegOutcome); got != "cancelled" || spans[0].Status != tracing.StatusUnset {
		t.Errorf("outcome %v status %v, want cancelled and unset", got, spans[0].Status)
	}
	if n := len(spansNamed(rec, "yumdrake.leg")); n != 1 {
		t.Errorf("%d leg spans, want 1", n)
	}
}

func TestReleasedLegSpanSaysReleased(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	h.addLeg("billing")
	started := make(chan struct{})
	rec := &tracing.Recorder{}
	rr := h.startTracedRunner(rec, runnerOptions{shutdown: 100 * time.Millisecond, executors: map[string]Executor{
		"ecs-deploy": execFunc(func(ctx context.Context, _ Env, _ queue.Claimed) queue.Outcome {
			close(started)
			<-ctx.Done()
			return queue.Outcome{State: "cancelled"}
		}),
	}})
	<-started
	if err := rr.stop(t); err != nil {
		t.Fatalf("Run = %v", err)
	}
	spans := spansNamed(rec, "yumdrake.leg")
	if len(spans) != 1 || attr(t, spans[0], tracing.AttrLegOutcome) != "released" {
		t.Fatalf("spans = %+v, want one released leg span", spans)
	}
}

// failLegUpdates makes the database refuse an update of a leg to the given
// state, to the runner and the owner alike.
func failLegUpdates(t *testing.T, h *harness, toState string) {
	t.Helper()
	ddl := fmt.Sprintf(`CREATE FUNCTION refuse_leg_state() RETURNS trigger LANGUAGE plpgsql AS $$
		BEGIN RAISE EXCEPTION 'refused by the test'; END $$;
		CREATE TRIGGER refuse_leg_state BEFORE UPDATE ON legs FOR EACH ROW
		WHEN (NEW.state = '%s' AND OLD.state IS DISTINCT FROM NEW.state) EXECUTE FUNCTION refuse_leg_state()`, toState)
	if _, err := h.pool.Exec(context.Background(), ddl); err != nil {
		t.Fatalf("install trigger: %v", err)
	}
}

func TestLegSpanSaysUnsettledWhenTheResultCannotBeStored(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	h.addLeg("billing")
	failLegUpdates(t, h, "succeeded")
	rec := &tracing.Recorder{}
	rr := h.startTracedRunner(rec, runnerOptions{executors: map[string]Executor{
		"ecs-deploy": execFunc(func(context.Context, Env, queue.Claimed) queue.Outcome { return succeed(`{}`) }),
	}})
	spans := waitForSpans(t, rec, "yumdrake.leg", 1)
	if err := rr.stop(t); err != nil {
		t.Fatalf("Run = %v", err)
	}
	if got := attr(t, spans[0], tracing.AttrLegOutcome); got != "unsettled" {
		t.Errorf("outcome = %v, want unsettled", got)
	}
	if n := len(spansNamed(rec, "yumdrake.leg")); n != 1 {
		t.Errorf("%d leg spans, want 1", n)
	}
}

func TestLegSpanSaysUnsettledWhenTheReleaseFails(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	h.addLeg("billing")
	failLegUpdates(t, h, "queued")
	started := make(chan struct{})
	rec := &tracing.Recorder{}
	rr := h.startTracedRunner(rec, runnerOptions{shutdown: 100 * time.Millisecond, executors: map[string]Executor{
		"ecs-deploy": execFunc(func(ctx context.Context, _ Env, _ queue.Claimed) queue.Outcome {
			close(started)
			<-ctx.Done()
			return queue.Outcome{State: "cancelled"}
		}),
	}})
	<-started
	if err := rr.stop(t); err != nil {
		t.Fatalf("Run = %v", err)
	}
	spans := spansNamed(rec, "yumdrake.leg")
	if len(spans) != 1 || attr(t, spans[0], tracing.AttrLegOutcome) != "unsettled" {
		t.Fatalf("spans = %+v, want one unsettled leg span", spans)
	}
}

func TestLegSpanStartsAfterMarkRunning(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	h.addLeg("billing")
	// Starting the leg takes a while; the span is the execution, not the wait.
	if _, err := h.pool.Exec(context.Background(), `CREATE FUNCTION slow_start() RETURNS trigger LANGUAGE plpgsql AS $$
		BEGIN PERFORM pg_sleep(0.6); RETURN NEW; END $$;
		CREATE TRIGGER slow_start BEFORE UPDATE ON legs FOR EACH ROW
		WHEN (NEW.state = 'running' AND OLD.state IS DISTINCT FROM NEW.state) EXECUTE FUNCTION slow_start()`); err != nil {
		t.Fatalf("install trigger: %v", err)
	}
	rec := &tracing.Recorder{}
	rr := h.startTracedRunner(rec, runnerOptions{executors: map[string]Executor{
		"ecs-deploy": execFunc(func(context.Context, Env, queue.Claimed) queue.Outcome { return succeed(`{}`) }),
	}})
	spans := waitForSpans(t, rec, "yumdrake.leg", 1)
	if err := rr.stop(t); err != nil {
		t.Fatalf("Run = %v", err)
	}
	if d := spans[0].End.Sub(spans[0].Start); d > 300*time.Millisecond {
		t.Errorf("span lasts %v: it started before MarkRunning returned", d)
	}
}

func TestLeaseLostLegSpanSaysLeaseLost(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	h.addLeg("billing")
	started := make(chan struct{})
	sawCancel := make(chan struct{})
	letGo := make(chan struct{})
	rec := &tracing.Recorder{}
	rr := h.startTracedRunner(rec, runnerOptions{id: "stale", executors: map[string]Executor{
		"ecs-deploy": execFunc(func(ctx context.Context, _ Env, _ queue.Claimed) queue.Outcome {
			close(started)
			select {
			case <-ctx.Done():
			case <-time.After(20 * time.Second):
			}
			close(sawCancel)
			<-letGo
			return succeed(`{}`)
		}),
	}})
	<-started
	h.expireAndSweep()
	var fresh *queue.Claimed
	var err error
	for range 200 {
		if fresh, err = h.q.Claim(context.Background(), "fresh"); err != nil || fresh != nil {
			break
		}
		time.Sleep(10 * time.Millisecond)
	}
	if err != nil || fresh == nil {
		t.Fatalf("Claim by fresh = %+v, %v", fresh, err)
	}
	<-sawCancel
	close(letGo)
	if err := rr.stop(t); err != nil {
		t.Fatalf("Run = %v", err)
	}
	spans := spansNamed(rec, "yumdrake.leg")
	if len(spans) != 1 || attr(t, spans[0], tracing.AttrLegOutcome) != "lease_lost" {
		t.Fatalf("spans = %+v, want one lease_lost leg span", spans)
	}
}

func TestDoEmitsAnOperationSpanOnlyWhenItRuns(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	leg := h.addLeg("billing")
	rec := &tracing.Recorder{}
	var attempts atomic.Int32
	exec := execFunc(func(ctx context.Context, env Env, _ queue.Claimed) queue.Outcome {
		n := attempts.Add(1)
		if _, err := env.Do(ctx, "deploy", "deploy-1", map[string]string{"image": "app:1"}, func() (any, error) {
			return map[string]bool{"ok": true}, nil
		}); err != nil {
			return queue.Outcome{State: "failed", FailureShort: err.Error()}
		}
		if n == 1 {
			<-ctx.Done() // shut down: the leg is released and a second attempt follows
			return queue.Outcome{State: "cancelled"}
		}
		_, err := env.Do(ctx, "scale", "scale-1", nil, func() (any, error) { return nil, errors.New("refused") })
		if err == nil {
			return queue.Outcome{State: "failed", FailureShort: "expected a refusal"}
		}
		return succeed(`{}`)
	})
	first := h.startTracedRunner(rec, runnerOptions{shutdown: 100 * time.Millisecond, executors: map[string]Executor{"ecs-deploy": exec}})
	ops := waitForSpans(t, rec, "yumdrake.operation", 1)
	if err := first.stop(t); err != nil {
		t.Fatalf("Run = %v", err)
	}
	legSpans := waitForSpans(t, rec, "yumdrake.leg", 1)
	if ops[0].Name != "yumdrake.operation deploy" || attr(t, ops[0], tracing.AttrOperationState) != "done" || ops[0].Status != tracing.StatusOK {
		t.Errorf("first operation span = %+v", ops[0])
	}
	if ops[0].Parent != legSpans[0].SpanID || ops[0].TraceID != legSpans[0].TraceID {
		t.Errorf("operation parent %v trace %v, want the leg span %v", ops[0].Parent, ops[0].TraceID, legSpans[0].SpanID)
	}
	if !ops[0].End.After(ops[0].Start) || ops[0].End.After(legSpans[0].End) {
		t.Errorf("operation %v..%v must sit inside the leg ending %v", ops[0].Start, ops[0].End, legSpans[0].End)
	}

	second := h.startTracedRunner(rec, runnerOptions{id: "runner-2", executors: map[string]Executor{"ecs-deploy": exec}})
	waitFor(t, "the leg to settle", func() bool { return h.leg(leg.ID).State == "succeeded" })
	if err := second.stop(t); err != nil {
		t.Fatalf("Run = %v", err)
	}
	all := spansNamed(rec, "yumdrake.operation")
	if len(all) != 2 {
		t.Fatalf("%d operation spans, want 2 (deploy once, the refused scale): the done deploy of attempt 2 must emit none", len(all))
	}
	if all[1].Name != "yumdrake.operation scale" || attr(t, all[1], tracing.AttrOperationState) != "failed" || all[1].Status != tracing.StatusError {
		t.Errorf("second operation span = %+v, want a failed scale", all[1])
	}
}

func TestSecondAttemptHasItsOwnSpanID(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	leg := h.addLeg("billing")
	rec := &tracing.Recorder{}
	started := make(chan struct{})
	first := h.startTracedRunner(rec, runnerOptions{shutdown: 100 * time.Millisecond, executors: map[string]Executor{
		"ecs-deploy": execFunc(func(ctx context.Context, _ Env, _ queue.Claimed) queue.Outcome {
			close(started)
			<-ctx.Done()
			return queue.Outcome{State: "cancelled"}
		}),
	}})
	<-started
	if err := first.stop(t); err != nil {
		t.Fatalf("Run = %v", err)
	}
	second := h.startTracedRunner(rec, runnerOptions{id: "runner-2", executors: map[string]Executor{
		"ecs-deploy": execFunc(func(context.Context, Env, queue.Claimed) queue.Outcome { return succeed(`{}`) }),
	}})
	waitFor(t, "the leg to settle", func() bool { return h.leg(leg.ID).State == "succeeded" })
	if err := second.stop(t); err != nil {
		t.Fatalf("Run = %v", err)
	}
	spans := spansNamed(rec, "yumdrake.leg")
	if len(spans) != 2 {
		t.Fatalf("%d leg spans, want 2", len(spans))
	}
	if spans[0].SpanID == spans[1].SpanID {
		t.Errorf("both attempts have span id %v", spans[0].SpanID)
	}
	if a, b := attr(t, spans[0], tracing.AttrLegAttempt), attr(t, spans[1], tracing.AttrLegAttempt); a != int64(1) || b != int64(2) {
		t.Errorf("attempts = %v, %v, want 1 and 2", a, b)
	}
}

func TestRunnerWithoutATracerRunsAsBefore(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	leg := h.addLeg("billing")
	other := &tracing.Recorder{}
	rr := h.startTracedRunner(nil, runnerOptions{executors: map[string]Executor{
		"ecs-deploy": execFunc(func(ctx context.Context, env Env, _ queue.Claimed) queue.Outcome {
			if _, err := env.Do(ctx, "deploy", "k", nil, func() (any, error) { return nil, nil }); err != nil {
				return queue.Outcome{State: "failed", FailureShort: err.Error()}
			}
			return succeed(`{}`)
		}),
	}})
	waitFor(t, "the leg to settle", func() bool { return h.leg(leg.ID).State == "succeeded" })
	if err := rr.stop(t); err != nil {
		t.Fatalf("Run = %v", err)
	}
	if n := len(other.Spans()); n != 0 {
		t.Errorf("a recorder nobody gave to a runner holds %d spans", n)
	}
}

func (h *harness) run() store.Run {
	h.t.Helper()
	run, err := store.GetRun(context.Background(), h.pool, h.runID)
	if err != nil {
		h.t.Fatalf("GetRun: %v", err)
	}
	return run
}
