package resolve

import (
	"context"
	"fmt"

	"github.com/rcss-labs/yumdrake/internal/manifest"
	"github.com/rcss-labs/yumdrake/internal/spec"
)

// Tags the snapshot of an rds-action step carries from the create call: they
// mark it as the snapshot of one run, job, step and service.
const (
	TagRun     = "yumdrake:run"
	TagJob     = "yumdrake:job"
	TagStep    = "yumdrake:step"
	TagService = "yumdrake:service"
)

// SnapshotName is the name Yumdrake gives the snapshot of a database in a run:
// fixed, so the plan can show it and the executor can find it again.
func SnapshotName(runID int64, database string) string {
	return fmt.Sprintf("yumdrake-%d-%s", runID, database)
}

// planSnapshots fills in the snapshot name and count of each database of a
// do: snapshot step's plan and runs the snapshot checks. It does nothing yet.
func (s *serviceRun) planSnapshots(ctx context.Context, api RDSAPI, step spec.Step, plan *manifest.StepPlan) {
}
