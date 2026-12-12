package api

import (
	"testing"
	"time"

	"github.com/rcss-labs/yumdrake/internal/store"
)

var waitsT0 = time.Date(2026, 12, 12, 10, 0, 0, 0, time.UTC)

func waitsAt(offset time.Duration) *time.Time {
	t := waitsT0.Add(offset)
	return &t
}

func batchedStep() store.RunStep {
	return store.RunStep{ID: 1, Name: "deploy", BatchSize: 1, BatchWait: 60 * time.Second}
}

func waveLeg(batch int, state string, queued, finished *time.Time) store.Leg {
	stepID := int64(1)
	return store.Leg{StepID: &stepID, Kind: "step", Batch: batch, State: state, QueuedAt: queued, StartedAt: queued, FinishedAt: finished}
}

func TestWaveWaitsClosedWaitBetweenTwoWaves(t *testing.T) {
	legs := []store.Leg{
		waveLeg(1, "succeeded", waitsAt(0), waitsAt(10*time.Second)),
		waveLeg(2, "succeeded", waitsAt(70*time.Second), waitsAt(80*time.Second)),
	}

	got := waveWaits([]store.RunStep{batchedStep()}, legs, waitsT0.Add(90*time.Second))

	if len(got) != 1 {
		t.Fatalf("got %d waits, want 1: %+v", len(got), got)
	}
	w := got[0]
	if w.Kind != store.WaitWave || w.Batch != 2 || w.StepID == nil || *w.StepID != 1 {
		t.Errorf("wait = kind %q batch %d step %v, want wave batch 2 step 1", w.Kind, w.Batch, w.StepID)
	}
	if !w.StartedAt.Equal(waitsT0.Add(10 * time.Second)) {
		t.Errorf("StartedAt = %v, want T+10s", w.StartedAt)
	}
	if w.EndedAt == nil || !w.EndedAt.Equal(waitsT0.Add(70*time.Second)) {
		t.Errorf("EndedAt = %v, want T+70s", w.EndedAt)
	}
	if want := "deploy: batch 2 of 2 waits after batch 1"; w.Reason != want {
		t.Errorf("Reason = %q, want %q", w.Reason, want)
	}
}

func TestWaveWaitsOpenWhileTheClockRuns(t *testing.T) {
	legs := []store.Leg{
		waveLeg(1, "succeeded", waitsAt(0), waitsAt(10*time.Second)),
		waveLeg(2, "pending", nil, nil),
	}

	got := waveWaits([]store.RunStep{batchedStep()}, legs, waitsT0.Add(30*time.Second))

	if len(got) != 1 {
		t.Fatalf("got %d waits, want 1: %+v", len(got), got)
	}
	if got[0].EndedAt != nil {
		t.Errorf("EndedAt = %v, want nil while the wait runs", got[0].EndedAt)
	}
	if got[0].Batch != 2 {
		t.Errorf("Batch = %d, want 2", got[0].Batch)
	}
}

func TestWaveWaitsNoneWhileThePreviousWaveRuns(t *testing.T) {
	legs := []store.Leg{
		waveLeg(1, "running", waitsAt(0), nil),
		waveLeg(2, "pending", nil, nil),
	}

	if got := waveWaits([]store.RunStep{batchedStep()}, legs, waitsT0.Add(30*time.Second)); len(got) != 0 {
		t.Errorf("got %d waits, want none: %+v", len(got), got)
	}
}

func TestWaveWaitsNoneWithoutBatchWait(t *testing.T) {
	step := batchedStep()
	step.BatchWait = 0
	legs := []store.Leg{
		waveLeg(1, "succeeded", waitsAt(0), waitsAt(10*time.Second)),
		waveLeg(2, "succeeded", waitsAt(10*time.Second), waitsAt(20*time.Second)),
	}

	if got := waveWaits([]store.RunStep{step}, legs, waitsT0.Add(30*time.Second)); len(got) != 0 {
		t.Errorf("got %d waits, want none: %+v", len(got), got)
	}
}

func TestWaveWaitsNoneWhenTheWaveIsStopped(t *testing.T) {
	legs := []store.Leg{
		waveLeg(1, "failed", waitsAt(0), waitsAt(10*time.Second)),
		waveLeg(2, "skipped", nil, nil),
	}

	if got := waveWaits([]store.RunStep{batchedStep()}, legs, waitsT0.Add(200*time.Second)); len(got) != 0 {
		t.Errorf("got %d waits, want none: %+v", len(got), got)
	}
}

func TestWaveWaitsThreeWaves(t *testing.T) {
	legs := []store.Leg{
		waveLeg(1, "succeeded", waitsAt(0), waitsAt(10*time.Second)),
		waveLeg(2, "succeeded", waitsAt(70*time.Second), waitsAt(80*time.Second)),
		waveLeg(3, "succeeded", waitsAt(150*time.Second), waitsAt(160*time.Second)),
	}

	got := waveWaits([]store.RunStep{batchedStep()}, legs, waitsT0.Add(200*time.Second))

	if len(got) != 2 {
		t.Fatalf("got %d waits, want 2: %+v", len(got), got)
	}
	if got[0].Batch != 2 || got[1].Batch != 3 {
		t.Errorf("batches = %d, %d; want 2, 3", got[0].Batch, got[1].Batch)
	}
	if got[0].StepID == nil || got[1].StepID == nil || *got[0].StepID != 1 || *got[1].StepID != 1 {
		t.Fatalf("step ids = %v, %v; want both 1", got[0].StepID, got[1].StepID)
	}
	if got[0].StepID == got[1].StepID {
		t.Errorf("both waits share one StepID pointer")
	}
	if !got[1].StartedAt.Equal(waitsT0.Add(80*time.Second)) || got[1].EndedAt == nil || !got[1].EndedAt.Equal(waitsT0.Add(150*time.Second)) {
		t.Errorf("batch 3 wait = start %v end %v, want T+80s to T+150s", got[1].StartedAt, got[1].EndedAt)
	}
}

func TestShapeWaitsOrdersStoredAndDerivedByStart(t *testing.T) {
	stored := []store.RunWait{
		{Kind: store.WaitLock, Reason: "lock held", StartedAt: waitsT0.Add(5 * time.Second), EndedAt: waitsAt(8 * time.Second)},
		{Kind: store.WaitApproval, Reason: "needs approval", StartedAt: waitsT0.Add(10 * time.Second), EndedAt: waitsAt(12 * time.Second)},
		{Kind: store.WaitCapacity, Reason: "no capacity", StartedAt: waitsT0.Add(20 * time.Second)},
	}
	legs := []store.Leg{
		waveLeg(1, "succeeded", waitsAt(0), waitsAt(10*time.Second)),
		waveLeg(2, "succeeded", waitsAt(70*time.Second), waitsAt(80*time.Second)),
	}

	got := shapeWaits(stored, []store.RunStep{batchedStep()}, legs, waitsT0.Add(90*time.Second))

	wantKinds := []string{store.WaitLock, store.WaitApproval, store.WaitWave, store.WaitCapacity}
	if len(got) != len(wantKinds) {
		t.Fatalf("got %d waits, want %d: %+v", len(got), len(wantKinds), got)
	}
	for i, kind := range wantKinds {
		if got[i].Kind != kind {
			t.Errorf("wait %d kind = %q, want %q", i, got[i].Kind, kind)
		}
	}
	if got[0].StepID != nil || got[1].StepID != nil || got[3].StepID != nil {
		t.Errorf("stored waits carry a step id: %v, %v, %v", got[0].StepID, got[1].StepID, got[3].StepID)
	}
}

func TestShapeWaitsEmptyWhenNothingRecorded(t *testing.T) {
	got := shapeWaits(nil, nil, nil, waitsT0)
	if got == nil {
		t.Fatal("got nil, want an empty non-nil list")
	}
	if len(got) != 0 {
		t.Errorf("got %d waits, want none: %+v", len(got), got)
	}
}

func retriedLeg(batch, try int, state string, queued, finished *time.Time) store.Leg {
	leg := waveLeg(batch, state, queued, finished)
	leg.Try = try
	return leg
}

func requireOneClosedWave(t *testing.T, got []waitView, start, end time.Duration) {
	t.Helper()
	if len(got) != 1 {
		t.Fatalf("got %d waits, want 1: %+v", len(got), got)
	}
	if !got[0].StartedAt.Equal(waitsT0.Add(start)) {
		t.Errorf("StartedAt = %v, want T+%v", got[0].StartedAt, start)
	}
	if got[0].EndedAt == nil || !got[0].EndedAt.Equal(waitsT0.Add(end)) {
		t.Errorf("EndedAt = %v, want T+%v", got[0].EndedAt, end)
	}
}

func TestWaveWaitsSpanLatestFinishToEarliestQueue(t *testing.T) {
	legs := []store.Leg{
		waveLeg(1, "succeeded", waitsAt(0), waitsAt(10*time.Second)),
		waveLeg(1, "succeeded", waitsAt(0), waitsAt(20*time.Second)),
		waveLeg(2, "running", waitsAt(80*time.Second), nil),
		waveLeg(2, "running", waitsAt(85*time.Second), nil),
	}

	got := waveWaits([]store.RunStep{batchedStep()}, legs, waitsT0.Add(100*time.Second))

	requireOneClosedWave(t, got, 20*time.Second, 80*time.Second)
}

func TestWaveWaitsNoneWhileOneLegOfThePreviousWaveRuns(t *testing.T) {
	legs := []store.Leg{
		waveLeg(1, "succeeded", waitsAt(0), waitsAt(10*time.Second)),
		waveLeg(1, "running", waitsAt(0), nil),
		waveLeg(2, "pending", nil, nil),
	}

	got := waveWaits([]store.RunStep{batchedStep()}, legs, waitsT0.Add(30*time.Second))

	if len(got) != 0 {
		t.Errorf("got %d waits, want none: %+v", len(got), got)
	}
}

func TestWaveWaitsRetriedLegPendingKeepsTheWait(t *testing.T) {
	legs := []store.Leg{
		waveLeg(1, "succeeded", waitsAt(0), waitsAt(10*time.Second)),
		retriedLeg(2, 2, "pending", nil, nil),
	}

	got := waveWaits([]store.RunStep{batchedStep()}, legs, waitsT0.Add(200*time.Second))

	requireOneClosedWave(t, got, 10*time.Second, 70*time.Second)
}

func TestWaveWaitsRetriedLegRequeuedEndsAtTheOpening(t *testing.T) {
	legs := []store.Leg{
		waveLeg(1, "succeeded", waitsAt(0), waitsAt(10*time.Second)),
		retriedLeg(2, 2, "queued", waitsAt(200*time.Second), nil),
	}

	got := waveWaits([]store.RunStep{batchedStep()}, legs, waitsT0.Add(200*time.Second))

	requireOneClosedWave(t, got, 10*time.Second, 70*time.Second)
}

func TestWaveWaitsCancelledDuringThePause(t *testing.T) {
	legs := []store.Leg{
		waveLeg(1, "succeeded", waitsAt(0), waitsAt(10*time.Second)),
		waveLeg(2, "skipped", nil, waitsAt(40*time.Second)),
	}

	for _, now := range []time.Duration{40 * time.Second, 100 * time.Second} {
		got := waveWaits([]store.RunStep{batchedStep()}, legs, waitsT0.Add(now))
		requireOneClosedWave(t, got, 10*time.Second, 40*time.Second)
	}
}
