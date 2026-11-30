package store

import (
	"context"
	"fmt"
)

// StepOperation is one done operation of a step leg, with the step it belongs
// to and what the leg recorded.
type StepOperation struct {
	Service, Step, Use, Operation string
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
