package store

import (
	"context"
	"fmt"
)

// Advisory-lock classes for the open-run caps. pg_advisory_xact_lock(class, key)
// takes two int4 values, so these locks live in a key space of their own and
// cannot collide with the single-bigint keys of the other advisory locks.
const (
	openRunsUserLockClass        int32 = 0x79755552 // "yuUR"
	openRunsEnvironmentLockClass int32 = 0x7975454e // "yuEN"
)

// OpenRunStates are the states of a run that has been asked for but has not
// started executing steps: its plan is being worked out (resolving), waits for
// a person to start it (planned), for an approval (waiting_approval) or for
// its turn to take locks (queued). Such a run holds no locks and changes
// nothing, yet its resolve leg or later legs sit in the shared leg queue. The
// caps on open runs count exactly these.
var OpenRunStates = []string{"resolving", "planned", "waiting_approval", "queued"}

// LockAndCountOpenRuns takes the transaction-scoped advisory locks that
// serialise run creation for the person and for the environment, then counts
// the person's open runs (in any environment) and the environment's open runs.
// Call it first in the transaction that inserts the run, so that the count and
// the insert cannot interleave with another creation.
//
// Lock order: person, then environment, always. Both locks are taken before
// any other lock of the creating transaction (the run row does not exist yet,
// freeze rows are only read), and no other code path takes either of them, so
// two creators can only wait on each other in this one order and cannot form a
// cycle. The locks end with the transaction.
func LockAndCountOpenRuns(ctx context.Context, tx DBTX, userID int64, environment string) (byUser, byEnvironment int, err error) {
	if _, err = tx.Exec(ctx, "SELECT pg_advisory_xact_lock($1, $2)", openRunsUserLockClass, int32(userID)); err != nil { //nolint:gosec // only a hash key
		return 0, 0, fmt.Errorf("lock open runs of user: %w", err)
	}
	if _, err = tx.Exec(ctx, "SELECT pg_advisory_xact_lock($1, hashtext($2))", openRunsEnvironmentLockClass, environment); err != nil {
		return 0, 0, fmt.Errorf("lock open runs of environment: %w", err)
	}
	err = tx.QueryRow(ctx, `SELECT
		count(*) FILTER (WHERE requested_by = $1),
		count(*) FILTER (WHERE environment = $2)
		FROM runs WHERE state = ANY($3)`, userID, environment, OpenRunStates).Scan(&byUser, &byEnvironment)
	if err != nil {
		return 0, 0, fmt.Errorf("count open runs: %w", mapError(err))
	}
	return byUser, byEnvironment, nil
}
