package tracing

import (
	"bytes"
	"fmt"
	"testing"
	"time"
)

var idsCreatedAt = time.Date(2026, 12, 11, 9, 30, 0, 123456000, time.UTC)

func TestRunTraceIDsAreStable(t *testing.T) {
	planA, execA := RunTraceIDs(42, idsCreatedAt)
	planB, execB := RunTraceIDs(42, idsCreatedAt)
	if planA != planB || execA != execB {
		t.Fatalf("same input gave different ids: %x %x vs %x %x", planA, execA, planB, execB)
	}
	const wantPlan = "00b551e4761951840922acb46d0e105a"
	const wantExec = "da8373affbe950d40922acb46d0e105a"
	if got := fmt.Sprintf("%x", planA); got != wantPlan {
		t.Errorf("plan trace id of run 42 = %s, want %s", got, wantPlan)
	}
	if got := fmt.Sprintf("%x", execA); got != wantExec {
		t.Errorf("exec trace id of run 42 = %s, want %s", got, wantExec)
	}
}

func TestPlanAndExecShareTheLowHalf(t *testing.T) {
	plan, exec := RunTraceIDs(42, idsCreatedAt)
	if !bytes.Equal(plan[8:16], exec[8:16]) {
		t.Errorf("low halves differ: plan %x, exec %x", plan[8:16], exec[8:16])
	}
	if bytes.Equal(plan[0:8], exec[0:8]) {
		t.Errorf("high halves are equal: %x", plan[0:8])
	}
}

func TestTraceIDsDifferByRunAndByCreationTime(t *testing.T) {
	planOne, _ := RunTraceIDs(1, idsCreatedAt)
	planTwo, _ := RunTraceIDs(2, idsCreatedAt)
	if planOne == planTwo {
		t.Errorf("runs 1 and 2 share a plan trace id %x", planOne)
	}
	planLater, _ := RunTraceIDs(1, idsCreatedAt.Add(time.Microsecond))
	if planOne == planLater {
		t.Errorf("a one-microsecond later created_at gives the same plan trace id %x", planOne)
	}
}

func TestSpanIDs(t *testing.T) {
	if RunSpanID(1) == RunSpanID(2) {
		t.Errorf("runs 1 and 2 share a root span id %x", RunSpanID(1))
	}
	if LegSpanID(10, 1) == LegSpanID(11, 1) {
		t.Errorf("legs 10 and 11 share a span id at generation 1")
	}
	if LegSpanID(10, 1) == LegSpanID(10, 2) {
		t.Errorf("generations 1 and 2 of leg 10 share a span id")
	}
	var zero SpanID
	for name, id := range map[string]SpanID{
		"RunSpanID":       RunSpanID(1),
		"LegSpanID":       LegSpanID(10, 1),
		"LegSpanID gen 2": LegSpanID(10, 2),
	} {
		if id == zero {
			t.Errorf("%s is all zero", name)
		}
	}
}

func TestNewSpanIDIsRandom(t *testing.T) {
	seen := make(map[SpanID]bool, 1000)
	var zero SpanID
	for range 1000 {
		id := NewSpanID()
		if id == zero {
			t.Fatal("NewSpanID returned all zero")
		}
		if seen[id] {
			t.Fatalf("NewSpanID repeated %x", id)
		}
		seen[id] = true
	}
}

func TestSampled(t *testing.T) {
	const runs = 20000
	var sampled int
	for run := int64(1); run <= runs; run++ {
		plan, exec := RunTraceIDs(run, idsCreatedAt)
		if !Sampled(exec, 1) || !Sampled(plan, 1) {
			t.Fatalf("run %d: ratio 1 must keep every trace", run)
		}
		if Sampled(exec, 0) || Sampled(plan, 0) {
			t.Fatalf("run %d: ratio 0 must keep no trace", run)
		}
		if Sampled(plan, 0.25) != Sampled(exec, 0.25) {
			t.Fatalf("run %d: plan and exec traces got different decisions", run)
		}
		if Sampled(exec, 0.25) {
			sampled++
		}
	}
	if sampled < runs*23/100 || sampled > runs*27/100 {
		t.Errorf("ratio 0.25 kept %d of %d runs, want 23%% to 27%%", sampled, runs)
	}
}
