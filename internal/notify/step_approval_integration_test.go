//go:build integration

package notify

import (
	"context"
	"testing"
	"time"
)

func TestEnqueueStepApprovalSameEventTwiceQueuesOneRow(t *testing.T) {
	ctx := context.Background()
	pool, run := runInDatabase(t)
	n := stepApprovalNotice(StepApprovalRequested)
	n.Approval.ID = 1
	n.Approval.RunID = run.ID
	now := time.Now()
	for i := 0; i < 2; i++ {
		if err := EnqueueStepApproval(ctx, pool, n, now); err != nil {
			t.Fatalf("EnqueueStepApproval #%d: %v", i+1, err)
		}
	}
	if count := countNotifications(t, pool, run.ID); count != 1 {
		t.Errorf("%d notifications after the same event twice, want 1", count)
	}
}
