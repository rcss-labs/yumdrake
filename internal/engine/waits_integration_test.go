//go:build integration

package engine

import (
	"context"
	"testing"
	"time"

	"github.com/rcss-labs/yumdrake/internal/store"
)

// The reason text the engine writes must be one WaitKindOf recognises.
func TestFrozenQueuedRunRecordsAFreezeWait(t *testing.T) {
	h := newHarness(t, harnessOptions{})
	h.freeze(testEnvironment, nil, "quarter-end change freeze", 2*time.Hour)
	run := h.queuedRun("s1")
	h.advance(run.ID)

	waits, err := store.RunWaitsOfRun(context.Background(), h.pool, run.ID)
	if err != nil {
		t.Fatalf("RunWaitsOfRun: %v", err)
	}
	if len(waits) != 1 || waits[0].Kind != store.WaitFreeze || waits[0].EndedAt != nil {
		t.Fatalf("waits = %+v, want one open freeze wait", waits)
	}
	if want := h.run(run.ID).WaitReason; waits[0].Reason != want {
		t.Fatalf("wait reason %q, want the run's %q", waits[0].Reason, want)
	}
}
