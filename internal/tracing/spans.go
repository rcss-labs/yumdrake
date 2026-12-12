package tracing

import (
	"time"

	"github.com/rcss-labs/yumdrake/internal/queue"
	"github.com/rcss-labs/yumdrake/internal/store"
)

// RunSpanInput is what RunSpan reads.
type RunSpanInput struct {
	Run      store.Run
	Legs     []store.Leg
	Approval *store.Approval // the latest; nil when the run never asked
	Related  []store.Run     // the parent run and the run that started this one, when they exist
}

// LegSpanInput is what LegSpan reads.
type LegSpanInput struct {
	Claimed      queue.Claimed
	RunnerID     string
	Start, End   time.Time
	Outcome      string // succeeded, failed, unknown, cancelled, released, lease_lost, unsettled
	FailureShort string
}

// statusMessageRunes caps the failure text sent as a span status message.
const statusMessageRunes = 200

// RunSpan builds the root span of a final run, in the execution trace.
func RunSpan(in RunSpanInput) Span {
	run := in.Run
	_, exec := RunTraceIDs(run.ID, run.CreatedAt)
	start, end := runTimes(run, in.Legs)
	legCount, failedCount := countLegs(in.Legs)
	attrs := []Attr{
		{AttrRunID, run.ID},
		{AttrRunKind, run.Kind},
		{AttrRunState, run.State},
		{AttrRunVia, run.Via},
		{AttrJobID, run.JobID},
		{AttrEnvironment, run.Environment},
		{AttrJobCommit, run.JobCommit},
		{AttrInventoryCommit, run.InventoryCommit},
		{AttrRunApprovalRequired, run.ApprovalRequired},
		{AttrRunLegs, int64(legCount)},
		{AttrRunLegsFailed, int64(failedCount)},
	}
	if run.ParentRunID != nil {
		attrs = append(attrs, Attr{AttrRunParentID, *run.ParentRunID})
	}
	attrs = append(attrs, approvalAttrs(in.Approval)...)
	span := Span{
		TraceID: exec,
		SpanID:  RunSpanID(run.ID),
		Name:    "yumdrake.run",
		Start:   start,
		End:     end,
		Attrs:   attrs,
		Links:   runLinks(run, in.Legs, in.Related),
	}
	span.Status, span.StatusMessage = runStatus(run.State)
	return span
}

// runTimes is the span's start and end. The start is the earliest queue time
// of a leg that is not resolve, else the start of the run, else its end; never
// after the end.
func runTimes(run store.Run, legs []store.Leg) (start, end time.Time) {
	var first *time.Time
	for _, leg := range legs {
		if leg.Kind == "resolve" || leg.QueuedAt == nil {
			continue
		}
		if first == nil || leg.QueuedAt.Before(*first) {
			first = leg.QueuedAt
		}
	}
	switch {
	case first != nil:
		start = *first
	case run.StartedAt != nil:
		start = *run.StartedAt
	case run.FinishedAt != nil:
		start = *run.FinishedAt
	}
	end = start
	if run.FinishedAt != nil {
		end = *run.FinishedAt
	}
	// The queue time comes from the database clock and the finish time from the
	// engine's, so skew can put the end first; an inverted span is refused.
	if end.Before(start) {
		start = end
	}
	return start, end
}

func runStatus(state string) (Status, string) {
	switch state {
	case "succeeded":
		return StatusOK, ""
	case "failed", "partially_succeeded":
		return StatusError, state
	}
	return StatusUnset, ""
}

func countLegs(legs []store.Leg) (total, failed int) {
	for _, leg := range legs {
		if leg.Kind == "resolve" {
			continue
		}
		total++
		if leg.State == "failed" || leg.State == "unknown" {
			failed++
		}
	}
	return total, failed
}

// approvalAttrs reports the latest approval: its decision once decided, and
// the wait from the request to the decision.
func approvalAttrs(approval *store.Approval) []Attr {
	if approval == nil {
		return nil
	}
	var attrs []Attr
	if approval.Decision != "" {
		attrs = append(attrs, Attr{AttrRunApprovalDecision, approval.Decision})
	}
	if approval.DecidedAt != nil {
		wait := approval.DecidedAt.Sub(approval.RequestedAt).Milliseconds()
		attrs = append(attrs, Attr{AttrRunApprovalWaitMS, wait})
	}
	return attrs
}

// runLinks are the resolve leg of the plan trace with the highest generation
// above zero, then each related run that is the parent or the starter, once.
func runLinks(run store.Run, legs []store.Leg, related []store.Run) []Link {
	var links []Link
	plan, _ := RunTraceIDs(run.ID, run.CreatedAt)
	var planned *store.Leg
	for i := range legs {
		leg := &legs[i]
		if leg.Kind != "resolve" || leg.Generation <= 0 {
			continue
		}
		if planned == nil || leg.Generation > planned.Generation {
			planned = leg
		}
	}
	if planned != nil {
		links = append(links, Link{TraceID: plan, SpanID: LegSpanID(planned.ID, planned.Generation)})
	}
	seen := make(map[int64]bool)
	for _, other := range related {
		if seen[other.ID] || !isLinkedRun(run, other.ID) {
			continue
		}
		seen[other.ID] = true
		_, otherExec := RunTraceIDs(other.ID, other.CreatedAt)
		links = append(links, Link{TraceID: otherExec, SpanID: RunSpanID(other.ID)})
	}
	return links
}

func isLinkedRun(run store.Run, id int64) bool {
	return (run.ParentRunID != nil && *run.ParentRunID == id) ||
		(run.StartedByRunID != nil && *run.StartedByRunID == id)
}

// LegSpan builds the span of one leg attempt. A resolve leg is a root in the
// plan trace; any other leg is a child of its run's root span.
func LegSpan(in LegSpanInput) Span {
	claimed := in.Claimed
	run, leg := claimed.Run, claimed.Leg
	plan, exec := RunTraceIDs(run.ID, run.CreatedAt)
	action := legAction(claimed)
	span := Span{
		TraceID: exec,
		SpanID:  LegSpanID(leg.ID, leg.Generation),
		Name:    "yumdrake.leg " + action,
		Start:   in.Start,
		End:     in.End,
		Attrs:   legAttrs(in, action),
	}
	if leg.Kind == "resolve" {
		span.TraceID = plan
	} else {
		span.Parent = RunSpanID(run.ID)
	}
	span.Status, span.StatusMessage = legStatus(in.Outcome, in.FailureShort)
	return span
}

func legAction(claimed queue.Claimed) string {
	switch claimed.Leg.Kind {
	case "resolve", "revalidate":
		return claimed.Leg.Kind
	}
	if claimed.Step == nil {
		return "step"
	}
	return claimed.Step.Use
}

func legAttrs(in LegSpanInput, action string) []Attr {
	claimed := in.Claimed
	run, leg := claimed.Run, claimed.Leg
	attrs := []Attr{
		{AttrRunID, run.ID},
		{AttrRunKind, run.Kind},
		{AttrJobID, run.JobID},
		{AttrEnvironment, run.Environment},
		{AttrLegID, leg.ID},
		{AttrLegKind, leg.Kind},
		{AttrLegAction, action},
		{AttrService, leg.Service},
		{AttrLegAttempt, int64(leg.Attempt)},
		{AttrLegTry, int64(leg.Try)},
		{AttrLegGeneration, leg.Generation},
		{AttrLegOutcome, in.Outcome},
		{AttrRunnerID, in.RunnerID},
	}
	if leg.Kind == "step" && claimed.Step != nil {
		attrs = append(attrs, Attr{AttrStepName, claimed.Step.Name})
	}
	if leg.Version != "" {
		attrs = append(attrs, Attr{AttrVersion, leg.Version})
	}
	if leg.Batch != 0 {
		attrs = append(attrs, Attr{AttrLegBatch, int64(leg.Batch)})
	}
	if leg.QueuedAt != nil && !leg.QueuedAt.After(in.Start) {
		wait := in.Start.Sub(*leg.QueuedAt).Milliseconds()
		attrs = append(attrs, Attr{AttrLegQueueWaitMS, wait})
	}
	return attrs
}

func legStatus(outcome, failureShort string) (Status, string) {
	switch outcome {
	case "succeeded":
		return StatusOK, ""
	case "failed", "unknown":
		return StatusError, truncateRunes(failureShort, statusMessageRunes)
	}
	return StatusUnset, ""
}

// truncateRunes keeps the first n runes of s, never cutting one in half.
func truncateRunes(s string, n int) string {
	count := 0
	for i := range s {
		if count == n {
			return s[:i]
		}
		count++
	}
	return s
}

// OperationSpan builds the span of one external change under a leg span.
func OperationSpan(leg Span, runID, legID int64, name, state string, start, end time.Time) Span {
	span := Span{
		TraceID: leg.TraceID,
		SpanID:  NewSpanID(),
		Parent:  leg.SpanID,
		Name:    "yumdrake.operation " + name,
		Start:   start,
		End:     end,
		Attrs: []Attr{
			{AttrRunID, runID},
			{AttrLegID, legID},
			{AttrOperationName, name},
			{AttrOperationState, state},
		},
	}
	switch state {
	case "done":
		span.Status = StatusOK
	case "failed", "maybe_applied":
		span.Status = StatusError
		span.StatusMessage = state
	}
	return span
}
