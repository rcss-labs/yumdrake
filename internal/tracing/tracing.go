// Package tracing builds the spans of runs, legs and external changes and sends
// them over OTLP/HTTP. Only this package builds span attributes and knows OTLP.
// It may import store, queue and config; it must not import runner, engine or
// app.
package tracing

import (
	"sync"
	"time"
)

// TraceID and SpanID are the W3C trace context identifiers.
type (
	TraceID [16]byte
	SpanID  [8]byte
)

// Attr is one span attribute. Value is a string, int64, bool or float64.
type Attr struct {
	Key   string
	Value any
}

// Link points at a span in another (or the same) trace.
type Link struct {
	TraceID TraceID
	SpanID  SpanID
}

// Status is a span's outcome.
type Status int

const (
	StatusUnset Status = iota
	StatusOK
	StatusError
)

// Span is one finished span.
type Span struct {
	TraceID       TraceID
	SpanID        SpanID
	Parent        SpanID // zero: a root span
	Name          string
	Start, End    time.Time
	Attrs         []Attr
	Links         []Link
	Status        Status
	StatusMessage string
}

// Resource describes the process that sends the spans.
type Resource struct{ Attrs []Attr }

// Tracer takes finished spans. Emit never blocks and never fails the caller.
type Tracer interface {
	Emit(Span)
	Enabled() bool
}

// Sampler is implemented by a Tracer that keeps only some traces. A caller that
// would read a lot to build a span can ask first.
type Sampler interface{ Sampled(TraceID) bool }

// Noop is the Tracer that does nothing.
type Noop struct{}

// Emit does nothing.
func (Noop) Emit(Span) {}

// Enabled is false.
func (Noop) Enabled() bool { return false }

// Recorder is a Tracer for tests: it keeps every span. It is safe for
// concurrent use.
type Recorder struct {
	mu    sync.Mutex
	spans []Span
}

// Emit keeps the span.
func (r *Recorder) Emit(s Span) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.spans = append(r.spans, s)
}

// Enabled is true.
func (r *Recorder) Enabled() bool { return true }

// Spans returns a copy of the spans emitted so far.
func (r *Recorder) Spans() []Span {
	r.mu.Lock()
	defer r.mu.Unlock()
	return append([]Span(nil), r.spans...)
}

// ScopeName is the instrumentation scope of every span.
const ScopeName = "github.com/rcss-labs/yumdrake"

// Attribute keys (spec: 6).
const (
	AttrRunID               = "yumdrake.run.id"
	AttrRunKind             = "yumdrake.run.kind"
	AttrRunState            = "yumdrake.run.state"
	AttrRunVia              = "yumdrake.run.via"
	AttrJobID               = "yumdrake.job.id"
	AttrEnvironment         = "yumdrake.environment"
	AttrJobCommit           = "yumdrake.job.commit"
	AttrInventoryCommit     = "yumdrake.inventory.commit"
	AttrRunParentID         = "yumdrake.run.parent_id"
	AttrRunApprovalRequired = "yumdrake.run.approval.required"
	AttrRunApprovalDecision = "yumdrake.run.approval.decision"
	AttrRunApprovalWaitMS   = "yumdrake.run.approval.wait_ms"
	AttrRunLegs             = "yumdrake.run.legs"
	AttrRunLegsFailed       = "yumdrake.run.legs_failed"
	AttrLegID               = "yumdrake.leg.id"
	AttrLegKind             = "yumdrake.leg.kind"
	AttrLegAction           = "yumdrake.leg.action"
	AttrStepName            = "yumdrake.step.name"
	AttrService             = "yumdrake.service"
	AttrVersion             = "yumdrake.version"
	AttrLegAttempt          = "yumdrake.leg.attempt"
	AttrLegTry              = "yumdrake.leg.try"
	AttrLegBatch            = "yumdrake.leg.batch"
	AttrLegGeneration       = "yumdrake.leg.generation"
	AttrLegOutcome          = "yumdrake.leg.outcome"
	AttrLegQueueWaitMS      = "yumdrake.leg.queue_wait_ms"
	AttrRunnerID            = "yumdrake.runner.id"
	AttrOperationName       = "yumdrake.operation.name"
	AttrOperationState      = "yumdrake.operation.state"
)

// AttributeKeys is every attribute key a span may carry (spec: 6).
var AttributeKeys = []string{
	AttrRunID, AttrRunKind, AttrRunState, AttrRunVia, AttrJobID, AttrEnvironment,
	AttrJobCommit, AttrInventoryCommit, AttrRunParentID,
	AttrRunApprovalRequired, AttrRunApprovalDecision, AttrRunApprovalWaitMS,
	AttrRunLegs, AttrRunLegsFailed,
	AttrLegID, AttrLegKind, AttrLegAction, AttrStepName, AttrService, AttrVersion,
	AttrLegAttempt, AttrLegTry, AttrLegBatch, AttrLegGeneration, AttrLegOutcome,
	AttrLegQueueWaitMS, AttrRunnerID,
	AttrOperationName, AttrOperationState,
}
