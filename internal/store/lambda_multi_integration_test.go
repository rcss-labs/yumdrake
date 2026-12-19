//go:build integration

package store

import (
	"context"
	"fmt"
	"testing"

	"github.com/jackc/pgx/v5/pgxpool"
)

// aliasOp is one operation of a lambda leg, with the function it concerns.
type aliasOp struct {
	name, state, function string
}

// insertLambdaRun records a succeeded run of one step with the use given whose
// leg recorded the operations given, in order.
func insertLambdaRun(t *testing.T, pool *pgxpool.Pool, fx runFixture, environment, service, use string, ops ...aliasOp) int64 {
	t.Helper()
	ctx := context.Background()
	run := fx.run("succeeded")
	run.Environment = environment
	steps := []RunStep{{Name: "move", Use: use, GroupID: "g", Position: 0, Needs: []byte(`[]`)}}
	zero := int64(0)
	created, err := InsertRun(ctx, pool, run, steps, []Leg{{StepID: &zero, Kind: "step", Service: service, State: "succeeded"}})
	if err != nil {
		t.Fatalf("InsertRun: %v", err)
	}
	legs, err := LegsOfRun(ctx, pool, created.ID)
	if err != nil || len(legs) != 1 {
		t.Fatalf("legs = %v (%v)", legs, err)
	}
	for i, op := range ops {
		intent := fmt.Sprintf(`{"function":%q,"region":"eu-west-1","alias":"live","from":"7","to":"8"}`, op.function)
		if _, err := pool.Exec(ctx, `INSERT INTO operations (leg_id, seq, name, key, intent, state, at) VALUES ($1, $2::int, $3, $6, $4::jsonb, $5, now())`,
			legs[0].ID, i+1, op.name, intent, op.state, fmt.Sprintf("%s-%d", op.name, i+1)); err != nil {
			t.Fatalf("operation: %v", err)
		}
	}
	return created.ID
}

// A lambda-alias or lambda-shift leg that moved an alias is a restore source
// like a lambda-deploy, and a leg that moved several functions gives one
// applied intent per function.
func TestAnAliasMoveOfALambdaAliasOrShiftStepIsARestoreSource(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	pool := newPool(t)
	fx := newRunFixture(t, pool)

	alias := insertLambdaRun(t, pool, fx, "multi-alias", "orders-a", "lambda-alias",
		aliasOp{"update-alias", "done", "fn-a"}, aliasOp{"update-alias", "done", "fn-b"})
	shift := insertLambdaRun(t, pool, fx, "multi-shift", "orders-s", "lambda-shift",
		aliasOp{"shift-alias", "done", "fn-a"}, aliasOp{"update-alias", "done", "fn-a"})
	for service, want := range map[string]struct {
		environment string
		run         int64
	}{"orders-a": {"multi-alias", alias}, "orders-s": {"multi-shift", shift}} {
		sources, err := RestoreSources(ctx, pool, service)
		if err != nil {
			t.Fatal(err)
		}
		if got := sources[want.environment]; got.RunID != want.run {
			t.Errorf("%s: restore source = %+v, want run %d", service, got, want.run)
		}
	}
	ops, err := AppliedStepIntents(ctx, pool, alias, "update-alias")
	if err != nil || len(ops) != 2 {
		t.Fatalf("AppliedStepIntents = %+v (%v), want one per function", ops, err)
	}
	if ops[0].Seq >= ops[1].Seq || ops[0].LegID != ops[1].LegID || ops[0].LegID == 0 {
		t.Errorf("seq and leg: %+v", ops)
	}
}

// A move the same leg moved back (revert-alias of the same function and alias,
// recorded after it) changed nothing that stays: it does not make a run a restore source.
func TestAnAliasMoveTheSameLegMovedBackIsNotARestoreSource(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	pool := newPool(t)
	fx := newRunFixture(t, pool)

	reverted := insertLambdaRun(t, pool, fx, "rev-all", "orders-r1", "lambda-alias",
		aliasOp{"update-alias", "done", "fn-a"}, aliasOp{"revert-alias", "done", "fn-a"})
	oneKept := insertLambdaRun(t, pool, fx, "rev-one", "orders-r2", "lambda-deploy",
		aliasOp{"update-alias", "done", "fn-a"}, aliasOp{"update-alias", "done", "fn-b"}, aliasOp{"revert-alias", "done", "fn-b"})
	otherFunction := insertLambdaRun(t, pool, fx, "rev-other", "orders-r3", "lambda-alias",
		aliasOp{"update-alias", "done", "fn-a"}, aliasOp{"revert-alias", "done", "fn-b"})
	movedAgain := insertLambdaRun(t, pool, fx, "rev-again", "orders-r4", "lambda-alias",
		aliasOp{"update-alias", "done", "fn-a"}, aliasOp{"revert-alias", "done", "fn-a"}, aliasOp{"update-alias", "done", "fn-a"})
	notDone := insertLambdaRun(t, pool, fx, "rev-failed", "orders-r5", "lambda-alias",
		aliasOp{"update-alias", "done", "fn-a"}, aliasOp{"revert-alias", "failed", "fn-a"})

	for service, want := range map[string]struct {
		environment string
		run         int64
		offered     bool
	}{
		"orders-r1": {"rev-all", reverted, false},
		"orders-r2": {"rev-one", oneKept, true},
		"orders-r3": {"rev-other", otherFunction, true},
		"orders-r4": {"rev-again", movedAgain, true},
		"orders-r5": {"rev-failed", notDone, true},
	} {
		sources, err := RestoreSources(ctx, pool, service)
		if err != nil {
			t.Fatal(err)
		}
		got, ok := sources[want.environment]
		if ok != want.offered || (ok && got.RunID != want.run) {
			t.Errorf("%s: source %+v (offered %v), want offered %v run %d", service, got, ok, want.offered, want.run)
		}
	}
}
