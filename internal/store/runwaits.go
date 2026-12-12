package store

import (
	"context"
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
func WaitKindOf(state, reason string) string {
	return ""
}

// RunWaitsOfRun lists a run's stored waits, oldest first (started_at, then id).
// Always a list, empty when there are none.
func RunWaitsOfRun(ctx context.Context, db DBTX, runID int64) ([]RunWait, error) {
	return []RunWait{}, nil
}
