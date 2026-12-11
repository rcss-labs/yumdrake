package tracing

import "time"

// RunTraceIDs returns the plan and execution trace ids of a run. Stub.
func RunTraceIDs(runID int64, createdAt time.Time) (plan, exec TraceID) { return }

// RunSpanID returns the id of a run's root span. Stub.
func RunSpanID(runID int64) SpanID { return SpanID{} }

// LegSpanID returns the id of one attempt's leg span. Stub.
func LegSpanID(legID, generation int64) SpanID { return SpanID{} }

// NewSpanID returns a random span id. Stub.
func NewSpanID() SpanID { return SpanID{} }

// Sampled reports whether the trace is kept at ratio. Stub.
func Sampled(id TraceID, ratio float64) bool { return false }
