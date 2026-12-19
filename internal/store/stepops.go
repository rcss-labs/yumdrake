package store

import (
	"context"
	"fmt"
)

// StepOperation is one done operation of a step leg, with the step it belongs
// to and what the leg recorded.
type StepOperation struct {
	Service, Step, Use, Operation string
	// State is the operation's state: "done", or "intended" for MaybeDoneStepOperations.
	State string
	// Result and Resume are the leg's result and its last checkpoint (JSON); nil when it has none.
	Result, Resume []byte
}

// DoneStepOperations returns the operations in state done with one of the
// given names, per step leg of the run, ordered by service, step and name.
func DoneStepOperations(ctx context.Context, db DBTX, runID int64, names ...string) ([]StepOperation, error) {
	rows, err := db.Query(ctx,
		`SELECT DISTINCT l.service, st.name, st.use, o.name, l.result, l.resume
		 FROM operations o JOIN legs l ON l.id = o.leg_id JOIN run_steps st ON st.id = l.step_id
		 WHERE l.run_id = $1 AND l.kind = 'step' AND o.state = 'done' AND o.name = ANY($2)
		 ORDER BY l.service, st.name, o.name`, runID, names)
	if err != nil {
		return nil, fmt.Errorf("done step operations: %w", mapError(err))
	}
	defer rows.Close()
	out := []StepOperation{}
	for rows.Next() {
		var op StepOperation
		if err := rows.Scan(&op.Service, &op.Step, &op.Use, &op.Operation, &op.Result, &op.Resume); err != nil {
			return nil, fmt.Errorf("done step operations: %w", mapError(err))
		}
		out = append(out, op)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("done step operations: %w", mapError(err))
	}
	return out, nil
}

// MaybeDoneStepOperations returns, like DoneStepOperations, the operations
// with one of the given names, but also those still intended: a change that was
// sent and whose outcome nobody recorded (the leg ended unknown, or was
// reconciled by a person). An intended operation counts only when its leg saved
// an archive, in its result or in its checkpoint ("archive.key" set): a leg
// that never saved one sent nothing. A failed operation never counts: it records
// a refusal before anything went out.
func MaybeDoneStepOperations(ctx context.Context, db DBTX, runID int64, names ...string) ([]StepOperation, error) {
	rows, err := db.Query(ctx,
		`SELECT DISTINCT l.service, st.name, st.use, o.name, o.state, l.result, l.resume
		 FROM operations o JOIN legs l ON l.id = o.leg_id JOIN run_steps st ON st.id = l.step_id
		 WHERE l.run_id = $1 AND l.kind = 'step' AND o.name = ANY($2)
		   AND (o.state = 'done' OR (o.state = 'intended' AND `+LegSavedArchiveSQL+`))
		 ORDER BY l.service, st.name, o.name, o.state`, runID, names)
	if err != nil {
		return nil, fmt.Errorf("step operations: %w", mapError(err))
	}
	defer rows.Close()
	out := []StepOperation{}
	for rows.Next() {
		var op StepOperation
		if err := rows.Scan(&op.Service, &op.Step, &op.Use, &op.Operation, &op.State, &op.Result, &op.Resume); err != nil {
			return nil, fmt.Errorf("step operations: %w", mapError(err))
		}
		out = append(out, op)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("step operations: %w", mapError(err))
	}
	return out, nil
}

// LegSavedArchiveSQL is true for a leg (alias l) whose result or checkpoint
// names a saved archive of the previous state.
const LegSavedArchiveSQL = `(coalesce(l.result -> 'archive' ->> 'key', '') <> '' OR coalesce(l.resume -> 'archive' ->> 'key', '') <> '')`

// StepIntent is one done operation of a step leg with the intent it was
// recorded with: a restore reads from it what the operation changed. LegID and
// Seq place it: operations of one leg with a higher Seq were recorded later.
type StepIntent struct {
	Service, Step, Use, Operation string
	Intent                        []byte
	LegID                         int64
	Seq                           int
}

// AppliedStepIntents returns the operations with one of the given names that
// changed something, per step leg of the run, with their intents, ordered by
// service, step, name and the order they were recorded in: those in state
// done, and those still intended on a leg that succeeded (a takeover confirmed
// the change by reading it and could not record it as done). One row per leg,
// name, function and alias (the "function" and "alias" of the intent, which
// operations that name none leave empty): a change tried under several keys (an
// unanswered try, then the takeover's) is one change, a leg that changes
// several functions gives one per function, and a done row wins over an
// intended one.
func AppliedStepIntents(ctx context.Context, db DBTX, runID int64, names ...string) ([]StepIntent, error) {
	rows, err := db.Query(ctx,
		`SELECT service, step, use, name, intent, leg_id, seq FROM (
		   SELECT DISTINCT ON (l.id, o.name, o.intent ->> 'function', o.intent ->> 'alias')
		     l.service, st.name AS step, st.use, o.name, o.intent, l.id AS leg_id, o.seq
		   FROM operations o JOIN legs l ON l.id = o.leg_id JOIN run_steps st ON st.id = l.step_id
		   WHERE l.run_id = $1 AND l.kind = 'step' AND (o.state = 'done' OR (o.state = 'intended' AND l.state = 'succeeded')) AND o.name = ANY($2)
		   ORDER BY l.id, o.name, o.intent ->> 'function', o.intent ->> 'alias', (o.state = 'done') DESC, o.seq DESC
		 ) applied
		 ORDER BY service, step, name, leg_id, seq`, runID, names)
	if err != nil {
		return nil, fmt.Errorf("applied step intents: %w", mapError(err))
	}
	defer rows.Close()
	out := []StepIntent{}
	for rows.Next() {
		var op StepIntent
		if err := rows.Scan(&op.Service, &op.Step, &op.Use, &op.Operation, &op.Intent, &op.LegID, &op.Seq); err != nil {
			return nil, fmt.Errorf("applied step intents: %w", mapError(err))
		}
		out = append(out, op)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("applied step intents: %w", mapError(err))
	}
	return out, nil
}

// TreeOperation is one done operation of a step leg of a run in a run-job tree,
// with the intent and result the executor recorded.
type TreeOperation struct {
	RunID          int64
	Service, Name  string
	Intent, Result []byte
}

// TreeDoneOperations returns, oldest first, the operations in state done with one
// of the given names, written by step legs of every run in the tree that runID
// belongs to: the run at the top of the started_by_run_id chain and every run
// started below it, runID itself included. A run that no run started is its own
// tree, so it sees only its own operations.
func TreeDoneOperations(ctx context.Context, db DBTX, runID int64, names ...string) ([]TreeOperation, error) {
	rows, err := db.Query(ctx,
		`WITH RECURSIVE up AS (
		     SELECT id, started_by_run_id FROM runs WHERE id = $1
		     UNION ALL
		     SELECT r.id, r.started_by_run_id FROM runs r JOIN up ON r.id = up.started_by_run_id
		 ), down AS (
		     SELECT id FROM up WHERE started_by_run_id IS NULL
		     UNION ALL
		     SELECT r.id FROM runs r JOIN down ON r.started_by_run_id = down.id
		 )
		 SELECT l.run_id, l.service, o.name, o.intent, o.result
		 FROM operations o JOIN legs l ON l.id = o.leg_id
		 WHERE l.run_id IN (SELECT id FROM down) AND l.kind = 'step' AND o.state = 'done' AND o.name = ANY($2)
		 ORDER BY o.id`, runID, names)
	if err != nil {
		return nil, fmt.Errorf("tree operations: %w", mapError(err))
	}
	defer rows.Close()
	out := []TreeOperation{}
	for rows.Next() {
		var op TreeOperation
		if err := rows.Scan(&op.RunID, &op.Service, &op.Name, &op.Intent, &op.Result); err != nil {
			return nil, fmt.Errorf("tree operations: %w", mapError(err))
		}
		out = append(out, op)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("tree operations: %w", mapError(err))
	}
	return out, nil
}
