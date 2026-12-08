//go:build integration

package store

import (
	"context"
	"errors"
	"testing"
	"time"
)

func TestInsertRunKeepsTheBatchOfAStepAndTheWaveOfItsLegs(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	pool := newPool(t)
	fx := newRunFixture(t, pool)

	zero, one := int64(0), int64(1)
	steps := []RunStep{
		{Name: "deploy", Use: "ecs-deploy", GroupID: "g1", Position: 0, Needs: []byte(`[]`), BatchSize: 2, BatchWait: 90 * time.Second},
		{Name: "check", Use: "verify", GroupID: "g1", Position: 1, Needs: []byte(`[]`)},
	}
	legs := []Leg{
		{Kind: "resolve", State: "queued"},
		{Kind: "step", StepID: &zero, Service: "a", State: "pending", Batch: 1},
		{Kind: "step", StepID: &zero, Service: "b", State: "pending", Batch: 2},
		{Kind: "step", StepID: &one, Service: "a", State: "pending"},
	}
	run, err := InsertRun(ctx, pool, fx.run("resolving"), steps, legs)
	if err != nil {
		t.Fatalf("InsertRun: %v", err)
	}
	gotSteps, err := StepsOfRun(ctx, pool, run.ID)
	if err != nil || len(gotSteps) != 2 {
		t.Fatalf("StepsOfRun = %+v, %v", gotSteps, err)
	}
	if gotSteps[0].BatchSize != 2 || gotSteps[0].BatchWait != 90*time.Second || gotSteps[1].BatchSize != 0 || gotSteps[1].BatchWait != 0 {
		t.Errorf("batch of steps = %d/%v and %d/%v, want 2/1m30s and 0/0", gotSteps[0].BatchSize, gotSteps[0].BatchWait, gotSteps[1].BatchSize, gotSteps[1].BatchWait)
	}
	gotLegs, err := LegsOfRun(ctx, pool, run.ID)
	if err != nil || len(gotLegs) != 4 {
		t.Fatalf("LegsOfRun = %+v, %v", gotLegs, err)
	}
	for i, want := range []int{0, 1, 2, 0} {
		if gotLegs[i].Batch != want {
			t.Errorf("leg %d batch = %d, want %d", i, gotLegs[i].Batch, want)
		}
	}
	one1, err := GetLeg(ctx, pool, gotLegs[2].ID)
	if err != nil || one1.Batch != 2 {
		t.Errorf("GetLeg = %+v, %v, want batch 2", one1, err)
	}
}

func TestSkipLegMovesOnlyAPendingLeg(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	pool := newPool(t)
	fx := newRunFixture(t, pool)
	run := fx.insert(t, pool, "running")
	at := nanosecondNow()

	pending, err := InsertLeg(ctx, pool, Leg{RunID: run.ID, Kind: "step", State: "pending", Batch: 2})
	if err != nil {
		t.Fatal(err)
	}
	reason := "not started: batch 1 of 2 did not succeed (api failed)"
	if err := SkipLeg(ctx, pool, pending.ID, reason, at); err != nil {
		t.Fatalf("SkipLeg on a pending leg: %v", err)
	}
	got, err := GetLeg(ctx, pool, pending.ID)
	if err != nil {
		t.Fatal(err)
	}
	if got.State != "skipped" || got.FailureShort != reason || got.FinishedAt == nil || !got.FinishedAt.Equal(micro(at)) {
		t.Fatalf("skipped leg = %+v, want state skipped, the reason and finished_at %v", got, micro(at))
	}
	// A second skip finds the leg no longer pending.
	if err := SkipLeg(ctx, pool, pending.ID, "again", at); !errors.Is(err, ErrLegMoved) {
		t.Errorf("SkipLeg on a skipped leg: %v, want ErrLegMoved", err)
	}

	// A leg that already has a finish time keeps it (coalesce).
	earlier := at.Add(-time.Hour)
	withFinish, err := InsertLeg(ctx, pool, Leg{RunID: run.ID, Kind: "step", State: "pending", FinishedAt: &earlier})
	if err != nil {
		t.Fatal(err)
	}
	if err := SkipLeg(ctx, pool, withFinish.ID, "r", at); err != nil {
		t.Fatal(err)
	}
	if got, _ := GetLeg(ctx, pool, withFinish.ID); got.FinishedAt == nil || !got.FinishedAt.Equal(micro(earlier)) {
		t.Errorf("finished_at = %v, want the existing %v", got.FinishedAt, micro(earlier))
	}

	for _, state := range []string{"queued", "claimed", "running", "succeeded", "failed"} {
		leg, err := InsertLeg(ctx, pool, Leg{RunID: run.ID, Kind: "step", State: state})
		if err != nil {
			t.Fatal(err)
		}
		if err := SkipLeg(ctx, pool, leg.ID, "r", at); !errors.Is(err, ErrLegMoved) {
			t.Errorf("SkipLeg on a %s leg: %v, want ErrLegMoved", state, err)
		}
		if got, _ := GetLeg(ctx, pool, leg.ID); got.State != state {
			t.Errorf("a %s leg became %s", state, got.State)
		}
	}

	if err := SkipLeg(ctx, pool, 999999999, "r", at); !errors.Is(err, ErrNotFound) {
		t.Errorf("SkipLeg on no leg: %v, want ErrNotFound", err)
	}
}
