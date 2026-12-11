package runner

import (
	"time"

	"github.com/rcss-labs/yumdrake/internal/queue"
	"github.com/rcss-labs/yumdrake/internal/tracing"
)

// WithTracer sets where the runner sends its leg and operation spans. A nil
// tracer keeps tracing.Noop. Call it before Run.
func (r *Runner) WithTracer(t tracing.Tracer) *Runner {
	if t != nil {
		r.tracer = t
	}
	return r
}

// emitLegSpan sends the span of one leg attempt. It runs after the leg is
// settled, released or dropped, never changes that, and builds nothing when
// tracing is off. claimed is the queue's value, not the copy with outputs
// filled in.
func (r *Runner) emitLegSpan(claimed queue.Claimed, start time.Time, outcome, failureShort string) {
	if !r.tracer.Enabled() {
		return
	}
	r.tracer.Emit(tracing.LegSpan(tracing.LegSpanInput{
		Claimed: claimed, RunnerID: r.id, Start: start, End: time.Now(),
		Outcome: outcome, FailureShort: failureShort,
	}))
}

// emitOperationSpan sends the span of a change Do just made, under the leg's span.
func (e *legEnv) emitOperationSpan(name, state string, start time.Time) {
	if !e.tracer.Enabled() {
		return
	}
	leg := tracing.LegSpan(tracing.LegSpanInput{Claimed: e.claimed})
	e.tracer.Emit(tracing.OperationSpan(leg, e.leg.RunID, e.leg.ID, name, state, start, time.Now()))
}
