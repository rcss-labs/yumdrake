//go:build integration

package engine

import (
	"context"
	"testing"
	"time"
)

type finalCall struct {
	runID int64
	state string
}

// The workspace cleanup hangs off Deps.OnRunFinal: a run that reaches a final
// state calls it once with the run's id, after the transaction committed.
func TestARunReachingAFinalStateCallsOnRunFinalOnceAfterTheCommit(t *testing.T) {
	calls := make(chan finalCall, 8)
	var h *harness
	h = newHarness(t, harnessOptions{onRunFinal: func(_ context.Context, runID int64) {
		// The hook reads the run itself: what it sees is what was committed.
		calls <- finalCall{runID: runID, state: h.run(runID).State}
	}})
	run := h.planned(h.starter, "s1")
	select {
	case call := <-calls:
		t.Fatalf("the hook ran for a run that is not final: %+v", call)
	case <-time.After(100 * time.Millisecond):
	}

	if err := h.eng.Cancel(context.Background(), h.starter, run.ID); err != nil {
		t.Fatalf("Cancel: %v", err)
	}
	select {
	case call := <-calls:
		if call.runID != run.ID || call.state != "cancelled" {
			t.Errorf("hook call = %+v, want run %d already stored as cancelled", call, run.ID)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("the hook was not called")
	}
	select {
	case call := <-calls:
		t.Errorf("the hook ran twice: %+v", call)
	case <-time.After(200 * time.Millisecond):
	}
}
