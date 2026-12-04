//go:build integration

package engine

import (
	"context"
	"errors"
	"slices"
	"testing"

	"github.com/rcss-labs/yumdrake/internal/manifest"
	"github.com/rcss-labs/yumdrake/internal/store"
)

// recordOpWithIntent records an operation of a leg with the intent the executor wrote.
func (h *harness) recordOpWithIntent(legID int64, name, state, intent string) {
	h.t.Helper()
	if _, err := h.pool.Exec(context.Background(),
		`INSERT INTO operations (leg_id, seq, name, key, intent, state, at)
		 VALUES ($1, (SELECT coalesce(max(seq), 0) + 1 FROM operations WHERE leg_id = $1), $2, $2 || '-' || $3, $4::jsonb, $3, now())`,
		legID, name, state, intent); err != nil {
		h.t.Fatalf("record op: %v", err)
	}
}

// finishedLambdaRun is a succeeded run in which the step "copy" of the service
// misc was a lambda-deploy (the harness job has no such step; the use is
// changed after planning, which is all the restore reads).
func (h *harness) finishedLambdaRun(ops ...string) store.Run {
	h.t.Helper()
	service := manifest.Service{Name: "misc", Group: "r", Steps: []manifest.StepPlan{{Name: "copy", Use: "lambda-deploy",
		Lambda: &manifest.PlannedLambda{Function: "orders-fn", Region: "eu-west-1", Alias: "live", AliasVersion: "7", Restorable: true}}}}
	run := h.plannedSite(h.starter, Selection{"r": {Services: map[string]string{"misc": ""}}}, []manifest.Service{service})
	h.endRun(run.ID, "succeeded")
	if _, err := h.pool.Exec(context.Background(), `UPDATE run_steps SET use = 'lambda-deploy' WHERE run_id = $1 AND name = 'copy'`, run.ID); err != nil {
		h.t.Fatal(err)
	}
	leg := h.stepLeg(run.ID, "copy", "misc")
	for _, op := range ops {
		h.recordOpWithIntent(leg.ID, op, "done", `{"function":"orders-fn","region":"eu-west-1","alias":"live","from":"7","to":"8"}`)
	}
	return h.run(run.ID)
}

func TestAFunctionWhoseAliasWasMovedIsRestorableByAStepOfItsOwnAndLocksTheFunction(t *testing.T) {
	h := newSiteHarness(t, harnessOptions{})
	source := h.finishedLambdaRun("update-code", "publish-version", "update-alias")
	restore, err := h.eng.CreateRestore(context.Background(), h.starter, source.ID, nil, "cli", false)
	if err != nil {
		t.Fatalf("CreateRestore: %v", err)
	}
	steps := h.stepsOf(restore.ID)
	if got := stepNames(steps); !slices.Equal(got, []string{"restore-lambda-copy"}) || steps[0].Use != "restore-lambda" || steps[0].GroupID != "restore" {
		t.Fatalf("steps = %+v", steps)
	}
	if got := h.run(restore.ID).LockResources; !slices.Equal(got, []string{"lambda:" + testAWSAccount + ":eu-west-1:orders-fn"}) {
		t.Errorf("lock resources = %v", got)
	}
}

// Without an alias there is no done update-alias operation: nothing records which version was live.
func TestAFunctionDeployedWithoutAnAliasIsNotRestorable(t *testing.T) {
	h := newSiteHarness(t, harnessOptions{})
	source := h.finishedLambdaRun("update-code")
	_, err := h.eng.CreateRestore(context.Background(), h.starter, source.ID, nil, "cli", false)
	if !errors.Is(err, ErrWrongState) {
		t.Fatalf("CreateRestore = %v, want ErrWrongState", err)
	}
}

// A takeover that confirmed the alias move by reading it leaves the operation
// intended on a leg that succeeded: the run is still restorable.
func TestAFunctionWhoseAliasMoveWasConfirmedByReadingIsRestorable(t *testing.T) {
	h := newSiteHarness(t, harnessOptions{})
	source := h.finishedLambdaRun()
	leg := h.stepLeg(source.ID, "copy", "misc")
	if _, err := h.pool.Exec(context.Background(), `UPDATE legs SET state = 'succeeded' WHERE id = $1`, leg.ID); err != nil {
		t.Fatal(err)
	}
	h.recordOpWithIntent(leg.ID, "update-alias", "intended", `{"function":"orders-fn","region":"eu-west-1","alias":"live","from":"7","to":"8"}`)
	restore, err := h.eng.CreateRestore(context.Background(), h.starter, source.ID, nil, "cli", false)
	if err != nil {
		t.Fatalf("CreateRestore: %v", err)
	}
	if got := stepNames(h.stepsOf(restore.ID)); !slices.Equal(got, []string{"restore-lambda-copy"}) {
		t.Fatalf("steps = %v", got)
	}
}
