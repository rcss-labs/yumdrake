//go:build integration

package store

import (
	"context"
	"testing"
)

func TestDoneStepOperationsAndTheRestoreSourceOfAPublishedSite(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	pool := newPool(t)
	fx := newRunFixture(t, pool)

	insert := func(opName, opState string) int64 {
		run := fx.run("succeeded")
		run.Environment = "site-env"
		steps := []RunStep{{Name: "publish", Use: "s3-publish", GroupID: "g", Position: 0, Needs: []byte(`[]`)}}
		zero := int64(0)
		legs := []Leg{{StepID: &zero, Kind: "step", Service: "site", State: "succeeded"}}
		created, err := InsertRun(ctx, pool, run, steps, legs)
		if err != nil {
			t.Fatalf("InsertRun: %v", err)
		}
		if opName != "" {
			leg, err := LegsOfRun(ctx, pool, created.ID)
			if err != nil || len(leg) != 1 {
				t.Fatalf("legs = %v (%v)", leg, err)
			}
			if _, err := pool.Exec(ctx, `UPDATE legs SET result = '{"bucket":"b","prefix":"live/"}'::jsonb WHERE id = $1`, leg[0].ID); err != nil {
				t.Fatal(err)
			}
			if _, err := pool.Exec(ctx, `INSERT INTO operations (leg_id, seq, name, key, state, at) VALUES ($1, 1, $2, $2 || '-1', $3, now())`, leg[0].ID, opName, opState); err != nil {
				t.Fatalf("operation: %v", err)
			}
		}
		return created.ID
	}

	changed := insert("prune-objects", "done")
	unchanged := insert("", "")                       // a newer publish that changed nothing
	intended := insert("publish-objects", "intended") // and one whose change is not known to have been made

	ops, err := DoneStepOperations(ctx, pool, changed, "publish-objects", "prune-objects")
	if err != nil || len(ops) != 1 || ops[0].Service != "site" || ops[0].Step != "publish" || ops[0].Use != "s3-publish" || ops[0].Operation != "prune-objects" || len(ops[0].Result) == 0 {
		t.Fatalf("DoneStepOperations = %+v (%v)", ops, err)
	}
	for _, id := range []int64{unchanged, intended} {
		if ops, err := DoneStepOperations(ctx, pool, id, "publish-objects", "prune-objects"); err != nil || len(ops) != 0 {
			t.Errorf("run %d: DoneStepOperations = %+v (%v), want none", id, ops, err)
		}
	}

	// The service page offers the newest run of the environment that changed the site.
	sources, err := RestoreSources(ctx, pool, "site")
	if err != nil {
		t.Fatal(err)
	}
	if got := sources["site-env"]; got.RunID != changed {
		t.Errorf("restore source = %+v, want run %d (the runs %d and %d changed no site)", got, changed, unchanged, intended)
	}
}
