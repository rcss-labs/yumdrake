package app

import (
	"context"
	"errors"
	"log/slog"
	"net/http"
	"net/url"
	"sync/atomic"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/rcss-labs/yumdrake/internal/config"
	"github.com/rcss-labs/yumdrake/internal/metrics"
	"github.com/rcss-labs/yumdrake/internal/store"
	"github.com/rcss-labs/yumdrake/internal/tracing"
	"github.com/rcss-labs/yumdrake/internal/version"
)

const (
	// traceRunFinalTimeout bounds the reads that build a run's root span.
	traceRunFinalTimeout = 10 * time.Second
	// TracerShutdownTimeout bounds how long a service waits to send the spans
	// that are still queued when it stops.
	TracerShutdownTimeout = 5 * time.Second
)

// metricsServer is the extra listener that serves the Prometheus exposition. It
// reports false unless the orchestrator is set to export "prometheus".
func metricsServer(cfg config.Orchestrator, pool *pgxpool.Pool, log *slog.Logger) (Server, bool) {
	if !cfg.Metrics.Prometheus {
		return Server{}, false
	}
	collect := func(ctx context.Context) ([]metrics.Family, error) {
		return metrics.CollectProm(ctx, pool, time.Now(), version.String())
	}
	return Server{Name: "metrics", Addr: cfg.MetricsAddr, Handler: newMetricsHandler(collect, cfg.MetricsToken.Reveal(), log)}, true
}

// newMetricsHandler routes only the exact path /metrics; anything else is 404.
func newMetricsHandler(collect func(context.Context) ([]metrics.Family, error), token string, log *slog.Logger) http.Handler {
	mux := http.NewServeMux()
	mux.Handle("/metrics", metrics.NewPromHandler(metrics.PromHandlerOptions{Collect: collect, Token: token, Log: log}))
	return mux
}

// NewTracer returns the tracer of one service, the background functions that
// drive it and the function that sends what is still queued (the caller bounds
// it with a context). With tracing off it is tracing.Noop with nothing to run.
func NewTracer(c config.Traces, service, instanceID string, log *slog.Logger) (tracing.Tracer, []func(context.Context), func(context.Context)) {
	if !c.Enabled {
		return tracing.Noop{}, nil, func(context.Context) {}
	}
	exporter := tracing.FromConfig(c, service, version.String(), instanceID, log)
	// Scheme and host only: a path or query string may carry a credential.
	target := "unparsable"
	if u, err := url.Parse(c.Endpoint); err == nil && u.Host != "" {
		target = u.Scheme + "://" + u.Host
	}
	log.Info("trace export enabled", "endpoint", target, "sample_ratio", c.SampleRatio)
	shutdown := func(ctx context.Context) {
		if err := exporter.Shutdown(ctx); err != nil {
			log.Warn("could not send the last spans", "error", err.Error())
		}
	}
	return exporter, []func(context.Context){exporter.Run}, shutdown
}

// traceRunFinal returns the run-final hook that emits the root span of a run.
// It reads what the span needs, emits once and reports every failure as one
// warning; it never panics its caller's goroutine.
func traceRunFinal(pool *pgxpool.Pool, t tracing.Tracer, log *slog.Logger) func(ctx context.Context, runID int64) {
	return func(ctx context.Context, runID int64) {
		defer func() {
			if r := recover(); r != nil {
				log.Warn("could not build the span of a finished run", "run", runID, "error", "panic")
			}
		}()
		ctx, cancel := context.WithTimeout(ctx, traceRunFinalTimeout)
		defer cancel()
		run, err := store.GetRun(ctx, pool, runID)
		if err != nil {
			log.Warn("could not build the span of a finished run", "run", runID, "error", err.Error())
			return
		}
		// The run span is in the execution trace; skip the other reads when it
		// is not kept.
		if sampler, ok := t.(tracing.Sampler); ok {
			if _, exec := tracing.RunTraceIDs(run.ID, run.CreatedAt); !sampler.Sampled(exec) {
				return
			}
		}
		in, err := readRunSpanInput(ctx, pool, run)
		if err != nil {
			log.Warn("could not build the span of a finished run", "run", runID, "error", err.Error())
			return
		}
		t.Emit(tracing.RunSpan(in))
	}
}

func readRunSpanInput(ctx context.Context, pool *pgxpool.Pool, run store.Run) (tracing.RunSpanInput, error) {
	runID := run.ID
	legs, err := store.LegsOfRun(ctx, pool, runID)
	if err != nil {
		return tracing.RunSpanInput{}, err
	}
	in := tracing.RunSpanInput{Run: run, Legs: legs}
	approval, ok, err := store.LatestApproval(ctx, pool, runID)
	if err != nil {
		return tracing.RunSpanInput{}, err
	}
	if ok {
		in.Approval = &approval
	}
	for _, id := range []*int64{run.ParentRunID, run.StartedByRunID} {
		if id == nil {
			continue
		}
		other, err := store.GetRun(ctx, pool, *id)
		if errors.Is(err, store.ErrNotFound) {
			continue // the related run no longer exists
		}
		if err != nil {
			return tracing.RunSpanInput{}, err
		}
		in.Related = append(in.Related, other)
	}
	return in, nil
}

// chainRunFinal combines the run-final hooks: first, then second. A nil hook is
// skipped; with both nil the result is nil, so the engine starts no goroutine.
func chainRunFinal(first, second func(context.Context, int64)) func(context.Context, int64) {
	switch {
	case first == nil:
		return second
	case second == nil:
		return first
	}
	return func(ctx context.Context, runID int64) {
		// second is deferred so it still runs if first panics.
		defer second(ctx, runID)
		first(ctx, runID)
	}
}

// runFinalsInFlight counts the span hooks that are running, so shutdown
// can wait for their spans before it closes the exporter.
type runFinalsInFlight struct{ running atomic.Int64 }

// track wraps hook (nil stays nil) to count its calls.
func (f *runFinalsInFlight) track(hook func(context.Context, int64)) func(context.Context, int64) {
	if hook == nil {
		return nil
	}
	return func(ctx context.Context, runID int64) {
		f.running.Add(1)
		defer f.running.Add(-1)
		hook(ctx, runID)
	}
}

// wait returns when no hook is running or ctx ends.
func (f *runFinalsInFlight) wait(ctx context.Context) {
	for f.running.Load() > 0 {
		select {
		case <-ctx.Done():
			return
		case <-time.After(20 * time.Millisecond):
		}
	}
}
