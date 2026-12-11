package tracing

import (
	"fmt"
	"strings"
	"testing"
	"time"
	"unicode/utf8"

	"github.com/rcss-labs/yumdrake/internal/queue"
	"github.com/rcss-labs/yumdrake/internal/store"
)

var spanBase = time.Date(2026, 12, 10, 9, 0, 0, 0, time.UTC)

func at(d time.Duration) time.Time { return spanBase.Add(d) }

func ptr[T any](v T) *T { return &v }

func attrOf(s Span, key string) (any, bool) {
	for _, a := range s.Attrs {
		if a.Key == key {
			return a.Value, true
		}
	}
	return nil, false
}

func testRun(id int64) store.Run {
	return store.Run{
		ID:          id,
		Kind:        "deploy",
		JobID:       "web",
		Environment: "prod",
		Via:         "web",
		State:       "succeeded",
		CreatedAt:   at(-time.Hour),
	}
}

func sameLinks(got, want []Link) bool {
	if len(got) != len(want) {
		return false
	}
	for _, w := range want {
		found := false
		for _, g := range got {
			if g == w {
				found = true
				break
			}
		}
		if !found {
			return false
		}
	}
	return true
}

func TestRunSpanTimes(t *testing.T) {
	tests := []struct {
		name      string
		run       store.Run
		legs      []store.Leg
		wantStart time.Time
		wantEnd   time.Time
	}{
		{
			name: "earliest queue time of a non-resolve leg",
			run:  withTimes(testRun(7), ptr(at(0)), ptr(at(10*time.Minute))),
			legs: []store.Leg{
				{Kind: "resolve", QueuedAt: ptr(at(-5 * time.Minute))},
				{Kind: "step", QueuedAt: ptr(at(2 * time.Minute))},
				{Kind: "revalidate", QueuedAt: ptr(at(time.Minute))},
				{Kind: "step", QueuedAt: ptr(at(3 * time.Minute))},
			},
			wantStart: at(time.Minute),
			wantEnd:   at(10 * time.Minute),
		},
		{
			name:      "no queued legs starts at started_at",
			run:       withTimes(testRun(7), ptr(at(0)), ptr(at(10*time.Minute))),
			wantStart: at(0),
			wantEnd:   at(10 * time.Minute),
		},
		{
			name:      "never started starts at finished_at",
			run:       withTimes(testRun(7), nil, ptr(at(10*time.Minute))),
			wantStart: at(10 * time.Minute),
			wantEnd:   at(10 * time.Minute),
		},
		{
			name: "a leg queued after the run finished (clock skew) starts where it ends",
			run:  withTimes(testRun(7), ptr(at(0)), ptr(at(10*time.Minute))),
			legs: []store.Leg{
				{Kind: "step", QueuedAt: ptr(at(10*time.Minute + 3*time.Second))},
			},
			wantStart: at(10 * time.Minute),
			wantEnd:   at(10 * time.Minute),
		},
		{
			name:      "no finish time ends where it starts",
			run:       withTimes(testRun(7), ptr(at(0)), nil),
			wantStart: at(0),
			wantEnd:   at(0),
		},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			got := RunSpan(RunSpanInput{Run: tc.run, Legs: tc.legs})
			if !got.Start.Equal(tc.wantStart) || !got.End.Equal(tc.wantEnd) {
				t.Fatalf("start, end = %v, %v; want %v, %v", got.Start, got.End, tc.wantStart, tc.wantEnd)
			}
		})
	}
}

func withTimes(r store.Run, started, finished *time.Time) store.Run {
	r.StartedAt = started
	r.FinishedAt = finished
	return r
}

func TestRunSpanStatus(t *testing.T) {
	tests := []struct {
		state   string
		status  Status
		message string
	}{
		{"succeeded", StatusOK, ""},
		{"failed", StatusError, "failed"},
		{"partially_succeeded", StatusError, "partially_succeeded"},
		{"cancelled", StatusUnset, ""},
		{"rejected", StatusUnset, ""},
	}
	for _, tc := range tests {
		t.Run(tc.state, func(t *testing.T) {
			run := testRun(7)
			run.State = tc.state
			got := RunSpan(RunSpanInput{Run: run})
			if got.Status != tc.status || got.StatusMessage != tc.message {
				t.Fatalf("status = %v %q; want %v %q", got.Status, got.StatusMessage, tc.status, tc.message)
			}
		})
	}
}

func TestRunSpanLinks(t *testing.T) {
	resolveOld := store.Leg{ID: 101, RunID: 7, Kind: "resolve", Generation: 1}
	resolveNew := store.Leg{ID: 102, RunID: 7, Kind: "resolve", Generation: 3}
	resolveZero := store.Leg{ID: 103, RunID: 7, Kind: "resolve", Generation: 0}
	stepLeg := store.Leg{ID: 104, RunID: 7, Kind: "step", Generation: 9}

	parent := testRun(5)
	starter := testRun(6)
	unrelated := testRun(8)
	planTrace, _ := RunTraceIDs(7, testRun(7).CreatedAt)
	_, parentExec := RunTraceIDs(parent.ID, parent.CreatedAt)
	_, starterExec := RunTraceIDs(starter.ID, starter.CreatedAt)

	tests := []struct {
		name    string
		run     store.Run
		legs    []store.Leg
		related []store.Run
		want    []Link
	}{
		{
			name: "resolve leg with the highest generation above zero",
			run:  testRun(7),
			legs: []store.Leg{resolveOld, resolveNew, resolveZero, stepLeg},
			want: []Link{{TraceID: planTrace, SpanID: LegSpanID(resolveNew.ID, resolveNew.Generation)}},
		},
		{
			name: "no resolve leg above generation zero",
			run:  testRun(7),
			legs: []store.Leg{resolveZero, stepLeg},
		},
		{
			name:    "parent run in related",
			run:     func() store.Run { r := testRun(7); r.ParentRunID = ptr(parent.ID); return r }(),
			related: []store.Run{parent},
			want:    []Link{{TraceID: parentExec, SpanID: RunSpanID(parent.ID)}},
		},
		{
			name:    "run that started this one, in related",
			run:     func() store.Run { r := testRun(7); r.StartedByRunID = ptr(starter.ID); return r }(),
			related: []store.Run{starter},
			want:    []Link{{TraceID: starterExec, SpanID: RunSpanID(starter.ID)}},
		},
		{
			name:    "a related run that is neither parent nor starter is ignored",
			run:     testRun(7),
			related: []store.Run{unrelated},
		},
		{
			name: "parent that also started the run gives one link",
			run: func() store.Run {
				r := testRun(7)
				r.ParentRunID = ptr(parent.ID)
				r.StartedByRunID = ptr(parent.ID)
				return r
			}(),
			related: []store.Run{parent},
			want:    []Link{{TraceID: parentExec, SpanID: RunSpanID(parent.ID)}},
		},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			got := RunSpan(RunSpanInput{Run: tc.run, Legs: tc.legs, Related: tc.related})
			if !sameLinks(got.Links, tc.want) {
				t.Fatalf("links = %v; want %v", got.Links, tc.want)
			}
		})
	}
}

func TestRunSpanApprovalAttributes(t *testing.T) {
	requested := at(0)
	t.Run("no approval", func(t *testing.T) {
		run := testRun(7)
		got := RunSpan(RunSpanInput{Run: run})
		if v, ok := attrOf(got, AttrRunApprovalRequired); !ok || v != false {
			t.Fatalf("required = %v, %v; want false", v, ok)
		}
		for _, key := range []string{AttrRunApprovalDecision, AttrRunApprovalWaitMS} {
			if _, ok := attrOf(got, key); ok {
				t.Fatalf("%s set without an approval", key)
			}
		}
	})
	t.Run("open approval", func(t *testing.T) {
		run := testRun(7)
		run.ApprovalRequired = true
		open := store.Approval{RunID: 7, RequestedAt: requested, ExpiresAt: at(24 * time.Hour)}
		got := RunSpan(RunSpanInput{Run: run, Approval: &open})
		if v, ok := attrOf(got, AttrRunApprovalRequired); !ok || v != true {
			t.Fatalf("required = %v, %v; want true", v, ok)
		}
		for _, key := range []string{AttrRunApprovalDecision, AttrRunApprovalWaitMS} {
			if _, ok := attrOf(got, key); ok {
				t.Fatalf("%s set for an undecided approval", key)
			}
		}
	})
	t.Run("approved after 90 minutes", func(t *testing.T) {
		run := testRun(7)
		run.ApprovalRequired = true
		approved := store.Approval{
			RunID:       7,
			RequestedAt: requested,
			ExpiresAt:   at(24 * time.Hour),
			DecidedAt:   ptr(at(90 * time.Minute)),
			Decision:    "approved",
		}
		got := RunSpan(RunSpanInput{Run: run, Approval: &approved})
		if v, _ := attrOf(got, AttrRunApprovalDecision); v != "approved" {
			t.Fatalf("decision = %v; want approved", v)
		}
		if v, _ := attrOf(got, AttrRunApprovalWaitMS); v != int64(5400000) {
			t.Fatalf("wait_ms = %v; want 5400000", v)
		}
	})
}

func TestRunSpanCountsLegs(t *testing.T) {
	legs := []store.Leg{
		{Kind: "resolve", State: "succeeded"},
		{Kind: "revalidate", State: "failed"},
		{Kind: "step", State: "succeeded"},
		{Kind: "step", State: "failed"},
		{Kind: "step", State: "unknown"},
		{Kind: "step", State: "cancelled"},
	}
	got := RunSpan(RunSpanInput{Run: testRun(7), Legs: legs})
	if v, _ := attrOf(got, AttrRunLegs); v != int64(5) {
		t.Fatalf("legs = %v; want 5", v)
	}
	if v, _ := attrOf(got, AttrRunLegsFailed); v != int64(3) {
		t.Fatalf("legs_failed = %v; want 3", v)
	}
}

func TestLegSpanTraceAndParent(t *testing.T) {
	run := testRun(7)
	planTrace, execTrace := RunTraceIDs(run.ID, run.CreatedAt)
	tests := []struct {
		name       string
		leg        store.Leg
		step       *store.RunStep
		wantTrace  TraceID
		wantParent SpanID
	}{
		{
			name:       "resolve leg is a root in the plan trace",
			leg:        store.Leg{ID: 1, RunID: 7, Kind: "resolve", Generation: 1},
			wantTrace:  planTrace,
			wantParent: SpanID{},
		},
		{
			name:       "revalidate leg is a child of the run span",
			leg:        store.Leg{ID: 2, RunID: 7, Kind: "revalidate", Generation: 1},
			wantTrace:  execTrace,
			wantParent: RunSpanID(run.ID),
		},
		{
			name:       "step leg is a child of the run span",
			leg:        store.Leg{ID: 3, RunID: 7, Kind: "step", Generation: 2},
			step:       &store.RunStep{Use: "ecs-deploy"},
			wantTrace:  execTrace,
			wantParent: RunSpanID(run.ID),
		},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			got := LegSpan(LegSpanInput{Claimed: queue.Claimed{Leg: tc.leg, Run: run, Step: tc.step}})
			if got.TraceID != tc.wantTrace || got.Parent != tc.wantParent {
				t.Fatalf("trace, parent = %v, %v; want %v, %v", got.TraceID, got.Parent, tc.wantTrace, tc.wantParent)
			}
			if want := LegSpanID(tc.leg.ID, tc.leg.Generation); got.SpanID != want {
				t.Fatalf("span id = %v; want %v", got.SpanID, want)
			}
		})
	}
}

func TestLegSpanName(t *testing.T) {
	tests := []struct {
		name string
		leg  store.Leg
		step *store.RunStep
		want string
	}{
		{"resolve", store.Leg{Kind: "resolve"}, nil, "yumdrake.leg resolve"},
		{"revalidate", store.Leg{Kind: "revalidate"}, nil, "yumdrake.leg revalidate"},
		{"step uses its action", store.Leg{Kind: "step"}, &store.RunStep{Use: "ecs-deploy"}, "yumdrake.leg ecs-deploy"},
		{"step without its step", store.Leg{Kind: "step"}, nil, "yumdrake.leg step"},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			got := LegSpan(LegSpanInput{Claimed: queue.Claimed{Leg: tc.leg, Run: testRun(7), Step: tc.step}})
			if got.Name != tc.want {
				t.Fatalf("name = %q; want %q", got.Name, tc.want)
			}
		})
	}
}

func legInput(outcome, failureShort string) LegSpanInput {
	return LegSpanInput{
		Claimed:      queue.Claimed{Leg: store.Leg{ID: 1, RunID: 7, Kind: "resolve"}, Run: testRun(7)},
		Start:        at(0),
		End:          at(time.Second),
		Outcome:      outcome,
		FailureShort: failureShort,
	}
}

func TestLegSpanStatus(t *testing.T) {
	tests := []struct {
		outcome string
		status  Status
		message string
	}{
		{"succeeded", StatusOK, ""},
		{"failed", StatusError, "boom"},
		{"unknown", StatusError, "boom"},
		{"cancelled", StatusUnset, ""},
		{"released", StatusUnset, ""},
		{"lease_lost", StatusUnset, ""},
		{"unsettled", StatusUnset, ""},
	}
	for _, tc := range tests {
		t.Run(tc.outcome, func(t *testing.T) {
			got := LegSpan(legInput(tc.outcome, "boom"))
			if got.Status != tc.status || got.StatusMessage != tc.message {
				t.Fatalf("status = %v %q; want %v %q", got.Status, got.StatusMessage, tc.status, tc.message)
			}
		})
	}
}

func TestLegSpanCutsFailureShort(t *testing.T) {
	t.Run("500 ASCII characters become 200", func(t *testing.T) {
		got := LegSpan(legInput("failed", strings.Repeat("a", 500)))
		if want := strings.Repeat("a", 200); got.StatusMessage != want {
			t.Fatalf("message has %d characters; want 200", utf8.RuneCountInString(got.StatusMessage))
		}
	})
	t.Run("multi-byte text is cut between runes", func(t *testing.T) {
		got := LegSpan(legInput("unknown", strings.Repeat("é", 300)))
		if want := strings.Repeat("é", 200); got.StatusMessage != want {
			t.Fatalf("message = %d runes; want the first 200 whole runes", utf8.RuneCountInString(got.StatusMessage))
		}
	})
	t.Run("succeeded leg carries no message", func(t *testing.T) {
		got := LegSpan(legInput("succeeded", "boom"))
		if got.StatusMessage != "" {
			t.Fatalf("message = %q; want none", got.StatusMessage)
		}
	})
}

func TestLegSpanAttributes(t *testing.T) {
	base := store.Leg{ID: 1, RunID: 7, Kind: "step", Service: "api", Generation: 2, Attempt: 3, Try: 1}
	withLeg := func(mutate func(*store.Leg), in func(*LegSpanInput)) Span {
		leg := base
		mutate(&leg)
		input := LegSpanInput{
			Claimed:  queue.Claimed{Leg: leg, Run: testRun(7), Step: &store.RunStep{Name: "deploy-api", Use: "ecs-deploy"}},
			RunnerID: "runner-1",
			Start:    at(2500 * time.Millisecond),
			End:      at(3 * time.Second),
			Outcome:  "succeeded",
		}
		in(&input)
		return LegSpan(input)
	}
	noChange := func(*LegSpanInput) {}

	t.Run("queue wait in milliseconds", func(t *testing.T) {
		got := withLeg(func(l *store.Leg) { l.QueuedAt = ptr(at(0)) }, noChange)
		if v, _ := attrOf(got, AttrLegQueueWaitMS); v != int64(2500) {
			t.Fatalf("queue_wait_ms = %v; want 2500", v)
		}
	})
	t.Run("no queue wait when queued after start", func(t *testing.T) {
		got := withLeg(func(l *store.Leg) { l.QueuedAt = ptr(at(time.Minute)) }, noChange)
		if _, ok := attrOf(got, AttrLegQueueWaitMS); ok {
			t.Fatal("queue_wait_ms set for a leg queued after it started")
		}
	})
	t.Run("batch only when not zero", func(t *testing.T) {
		if _, ok := attrOf(withLeg(func(*store.Leg) {}, noChange), AttrLegBatch); ok {
			t.Fatal("batch set for a leg without a batch")
		}
		got := withLeg(func(l *store.Leg) { l.Batch = 2 }, noChange)
		if v, _ := attrOf(got, AttrLegBatch); v != int64(2) {
			t.Fatalf("batch = %v; want 2", v)
		}
	})
	t.Run("version only when set", func(t *testing.T) {
		if _, ok := attrOf(withLeg(func(*store.Leg) {}, noChange), AttrVersion); ok {
			t.Fatal("version set for a leg without one")
		}
		got := withLeg(func(l *store.Leg) { l.Version = "1.4.0" }, noChange)
		if v, _ := attrOf(got, AttrVersion); v != "1.4.0" {
			t.Fatalf("version = %v; want 1.4.0", v)
		}
	})
	t.Run("step name only on a step leg", func(t *testing.T) {
		got := withLeg(func(*store.Leg) {}, noChange)
		if v, _ := attrOf(got, AttrStepName); v != "deploy-api" {
			t.Fatalf("step name = %v; want deploy-api", v)
		}
		revalidate := withLeg(func(l *store.Leg) { l.Kind = "revalidate" }, noChange)
		if _, ok := attrOf(revalidate, AttrStepName); ok {
			t.Fatal("step name set on a revalidate leg")
		}
	})
	t.Run("runner and attempt numbers", func(t *testing.T) {
		got := withLeg(func(*store.Leg) {}, noChange)
		if v, _ := attrOf(got, AttrRunnerID); v != "runner-1" {
			t.Fatalf("runner id = %v; want runner-1", v)
		}
		if v, _ := attrOf(got, AttrLegAttempt); v != int64(3) {
			t.Fatalf("attempt = %v; want 3", v)
		}
	})
}

func TestOperationSpan(t *testing.T) {
	leg := Span{TraceID: TraceID{1}, SpanID: SpanID{2}}
	tests := []struct {
		state   string
		status  Status
		message string
	}{
		{"done", StatusOK, ""},
		{"failed", StatusError, "failed"},
		{"maybe_applied", StatusError, "maybe_applied"},
		{"intended", StatusUnset, ""},
	}
	for _, tc := range tests {
		t.Run(tc.state, func(t *testing.T) {
			got := OperationSpan(leg, 7, 9, "create-snapshot", tc.state, at(0), at(time.Second))
			if got.Name != "yumdrake.operation create-snapshot" {
				t.Fatalf("name = %q", got.Name)
			}
			if got.TraceID != leg.TraceID || got.Parent != leg.SpanID {
				t.Fatalf("trace, parent = %v, %v; want the leg's", got.TraceID, got.Parent)
			}
			if got.Status != tc.status || got.StatusMessage != tc.message {
				t.Fatalf("status = %v %q; want %v %q", got.Status, got.StatusMessage, tc.status, tc.message)
			}
			if v, _ := attrOf(got, AttrRunID); v != int64(7) {
				t.Fatalf("run id = %v; want 7", v)
			}
			if v, _ := attrOf(got, AttrLegID); v != int64(9) {
				t.Fatalf("leg id = %v; want 9", v)
			}
			if v, _ := attrOf(got, AttrOperationState); v != tc.state {
				t.Fatalf("operation state = %v; want %s", v, tc.state)
			}
		})
	}
}

const secretMarker = "SECRET-MARKER"

func markerBytes() []byte { return []byte(secretMarker) }

// fullRunInput fills every field of the run, its legs, step and approval. The
// free-form fields carry the marker; the others hold ordinary values.
func fullRunInput() RunSpanInput {
	parentID, starterID := int64(5), int64(6)
	scheduleID, triggerID, cancelledBy := int64(3), int64(4), int64(2)
	legsStepID := int64(10)
	run := store.Run{
		ID: 7, Kind: "deploy", JobSourceID: 1, JobID: "web", JobSnapshot: markerBytes(),
		InventoryCommit: "inv-commit", JobCommit: "job-commit", InventorySnapshotID: 3,
		Environment: "prod", Label: secretMarker, AWSAccount: secretMarker, FolderID: 4,
		Selection: markerBytes(), LockResources: []string{secretMarker}, Manifest: markerBytes(),
		SkippedSteps: markerBytes(), Inputs: markerBytes(), ManifestID: secretMarker,
		ApprovalRequired: true, AutoStart: true, State: "failed", WaitReason: secretMarker,
		EndReason: secretMarker, RequestedBy: 5, Via: "run-job", ParentRunID: &parentID,
		ScheduleID: &scheduleID, TriggerID: &triggerID, CancelRequestedBy: &cancelledBy,
		CreatedAt: at(-time.Hour), StateChangedAt: at(-time.Minute), StartedAt: ptr(at(0)),
		FinishedAt: ptr(at(10 * time.Minute)), CancelRequestedAt: ptr(at(time.Minute)),
		FailureStepsStartedAt: ptr(at(2 * time.Minute)), SuccessStepsStartedAt: ptr(at(3 * time.Minute)),
		AlwaysStepsStartedAt: ptr(at(4 * time.Minute)), RestoreNote: secretMarker,
		StartedByRunID: &starterID, StartedByLegID: ptr(int64(11)), Tree: markerBytes(),
		RequiresMet: markerBytes(),
	}
	parent := store.Run{ID: parentID, Kind: "deploy", Environment: "prod", Label: secretMarker, CreatedAt: at(-2 * time.Hour)}
	starter := store.Run{ID: starterID, Kind: "restore", Environment: "prod", Label: secretMarker, CreatedAt: at(-3 * time.Hour)}
	resolve := store.Leg{
		ID: 1, RunID: 7, Kind: "resolve", Service: "svc", Version: "v1", State: "succeeded",
		Attempt: 1, Try: 1, Generation: 1, LeaseExpiries: 2, RunnerID: "runner-1",
		LeaseUntil: ptr(at(time.Hour)), CancelRequested: true, Resume: markerBytes(),
		Result: markerBytes(), FailureShort: "step failed", FailureDetail: secretMarker,
		QueuedAt: ptr(at(-5 * time.Minute)), StartedAt: ptr(at(0)), FinishedAt: ptr(at(time.Minute)),
		Input: markerBytes(), Outputs: map[string]string{"key": secretMarker},
	}
	stepLeg := store.Leg{
		ID: 2, RunID: 7, StepID: &legsStepID, Kind: "step", Service: "api", Version: "v2",
		State: "failed", Attempt: 2, Try: 2, Batch: 1, Generation: 3, LeaseExpiries: 1,
		RunnerID: "runner-2", LeaseUntil: ptr(at(time.Hour)), CancelRequested: true,
		Resume: markerBytes(), Result: markerBytes(), FailureShort: "step failed",
		FailureDetail: secretMarker, QueuedAt: ptr(at(2 * time.Minute)), StartedAt: ptr(at(3 * time.Minute)),
		FinishedAt: ptr(at(4 * time.Minute)), Input: markerBytes(), Outputs: map[string]string{"key": secretMarker},
	}
	approval := store.Approval{
		ID: 1, RunID: 7, ManifestID: secretMarker, RequestedBy: 5, RequestedAt: at(-30 * time.Minute),
		ExpiresAt: at(24 * time.Hour), DecidedBy: ptr(int64(8)), DecidedAt: ptr(at(-10 * time.Minute)),
		Decision: "approved", Comment: secretMarker,
	}
	return RunSpanInput{
		Run:      run,
		Legs:     []store.Leg{resolve, stepLeg},
		Approval: &approval,
		Related:  []store.Run{parent, starter},
	}
}

func TestSpansOnlyUseAllowedAttributeKeys(t *testing.T) {
	allowed := make(map[string]bool, len(AttributeKeys))
	for _, key := range AttributeKeys {
		allowed[key] = true
	}
	in := fullRunInput()
	step := &store.RunStep{
		ID: 10, RunID: 7, Name: "deploy-api", Use: "ecs-deploy", GroupID: secretMarker,
		Position: 1, MaxParallel: 2, Timeout: time.Minute, Needs: markerBytes(),
		RetryAttempts: 3, RetryWait: time.Second, BatchSize: 2, BatchWait: time.Second,
		Phase: "run", AllowFailure: true,
	}
	stepLeg := in.Legs[1]

	run := RunSpan(in)
	stepSpan := LegSpan(LegSpanInput{
		Claimed:      queue.Claimed{Leg: stepLeg, Run: in.Run, Step: step, PreviousRunnerID: secretMarker},
		RunnerID:     "runner-2",
		Start:        at(3 * time.Minute),
		End:          at(4 * time.Minute),
		Outcome:      "failed",
		FailureShort: "step failed",
	})
	resolveSpan := LegSpan(LegSpanInput{
		Claimed: queue.Claimed{Leg: in.Legs[0], Run: in.Run},
		Start:   at(-5 * time.Minute),
		End:     at(time.Minute),
		Outcome: "succeeded",
	})
	operation := OperationSpan(stepSpan, 7, 2, "create-snapshot", "maybe_applied", at(3*time.Minute), at(4*time.Minute))

	for _, s := range []Span{run, stepSpan, resolveSpan, operation} {
		for _, a := range s.Attrs {
			if !allowed[a.Key] {
				t.Errorf("span %q carries %q, which is not in AttributeKeys", s.Name, a.Key)
			}
			switch a.Value.(type) {
			case string, int64, bool, float64:
			default:
				t.Errorf("span %q attribute %q has type %T, want string, int64, bool or float64", s.Name, a.Key, a.Value)
			}
			if strings.Contains(fmt.Sprintf("%s", a.Value), secretMarker) { //nolint:gosimple // %s prints []byte as text; Sprint prints numbers
				t.Errorf("span %q carries the marker in %q", s.Name, a.Key)
			}
		}
		if strings.Contains(s.Name, secretMarker) || strings.Contains(s.StatusMessage, secretMarker) {
			t.Errorf("span %q carries the marker in its name or status message", s.Name)
		}
	}
	if len(run.Attrs) == 0 {
		t.Fatal("run span has no attributes")
	}
}
