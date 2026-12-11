package tracing

import "time"

// RunSpanInput is what RunSpan reads. Stub: the fields are listed with the
// span builders task.
type RunSpanInput struct{}

// LegSpanInput is what LegSpan reads. Stub: the fields are listed with the
// span builders task.
type LegSpanInput struct{}

// RunSpan builds the root span of a final run. Stub.
func RunSpan(in RunSpanInput) Span { return Span{} }

// LegSpan builds the span of one leg attempt. Stub.
func LegSpan(in LegSpanInput) Span { return Span{} }

// OperationSpan builds the span of one external change under a leg span. Stub.
func OperationSpan(leg Span, runID, legID int64, name, state string, start, end time.Time) Span {
	return Span{}
}
