package store

import (
	"context"
	"fmt"
	"strings"
	"time"
)

// The kinds of wait the run timeline shows. The first four are run-level and
// stored in run_waits by UpdateRunState; WaitWave is a pause between the waves
// of a batched step, derived by the API from the legs and never stored.
const (
	WaitApproval = "approval"
	WaitLock     = "lock"
	WaitFreeze   = "freeze"
	WaitCapacity = "capacity"
	WaitWave     = "wave"
)

// ApprovalWaitReason is the reason stored for an approval wait: the run's own
// wait_reason is empty while it waits for approval.
const ApprovalWaitReason = "waiting for approval"

// RunWait is one stored run-level wait. EndedAt is nil while the run still
// waits for it.
type RunWait struct {
	ID        int64
	RunID     int64
	Kind      string
	Reason    string
	StartedAt time.Time
	EndedAt   *time.Time
}

// WaitKindOf names the kind of wait a run in state with wait reason is in, or
// "" when it waits for nothing the timeline shows (it is running, or the
// reason is not one of the four).
//
// The prefixes are the texts internal/engine writes into wait_reason.
func WaitKindOf(state, reason string) string {
	if state == "waiting_approval" {
		return WaitApproval
	}
	// A final run waits for nothing, whatever reason it was written with.
	if strings.Contains(FinalRunStatesSQL, "'"+state+"'") {
		return ""
	}
	switch {
	case strings.HasPrefix(reason, "waiting for run #"):
		return WaitLock
	case strings.HasPrefix(reason, "frozen: "):
		return WaitFreeze
	case strings.HasPrefix(reason, "waiting for capacity in "):
		return WaitCapacity
	}
	return ""
}

// recordRunWait keeps run_waits in step with a run's new state and reason. It
// runs in the transaction of UpdateRunState, after the run row changed: it
// closes the open wait unless it is the same kind and reason as the new one,
// then opens the new wait unless an identical one is already open. A
// same-state, same-reason write therefore changes nothing.
func recordRunWait(ctx context.Context, tx DBTX, runID int64, state, reason string, at time.Time) error {
	kind := WaitKindOf(state, reason)
	if kind == WaitApproval && reason == "" {
		reason = ApprovalWaitReason
	}
	if _, err := tx.Exec(ctx,
		`UPDATE run_waits SET ended_at = greatest($2, started_at)
		WHERE run_id = $1 AND ended_at IS NULL AND (kind, reason) IS DISTINCT FROM ($3::text, $4::text)`,
		runID, dbTime(at), kind, reason); err != nil {
		return err
	}
	if kind == "" {
		return nil
	}
	_, err := tx.Exec(ctx,
		`INSERT INTO run_waits (run_id, kind, reason, started_at)
		SELECT $1, $3, $4, $2
		WHERE NOT EXISTS (SELECT 1 FROM run_waits WHERE run_id = $1 AND ended_at IS NULL AND kind = $3 AND reason = $4)`,
		runID, dbTime(at), kind, reason)
	return err
}

// RunWaitsOfRun lists a run's stored waits, oldest first (started_at, then id).
// Always a list, empty when there are none.
func RunWaitsOfRun(ctx context.Context, db DBTX, runID int64) ([]RunWait, error) {
	rows, err := db.Query(ctx,
		`SELECT id, run_id, kind, reason, started_at, ended_at FROM run_waits
		WHERE run_id = $1 ORDER BY started_at, id`, runID)
	if err != nil {
		return nil, fmt.Errorf("run waits: %w", mapError(err))
	}
	defer rows.Close()
	waits := []RunWait{}
	for rows.Next() {
		var w RunWait
		if err := rows.Scan(&w.ID, &w.RunID, &w.Kind, &w.Reason, &w.StartedAt, &w.EndedAt); err != nil {
			return nil, fmt.Errorf("run waits: %w", mapError(err))
		}
		waits = append(waits, w)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("run waits: %w", mapError(err))
	}
	return waits, nil
}
