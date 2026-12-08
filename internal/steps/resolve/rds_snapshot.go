package resolve

import (
	"context"
	"errors"
	"fmt"
	"strings"

	"github.com/aws/aws-sdk-go-v2/aws"
	"github.com/aws/aws-sdk-go-v2/service/rds"
	rdstypes "github.com/aws/aws-sdk-go-v2/service/rds/types"

	"github.com/rcss-labs/yumdrake/internal/manifest"
	"github.com/rcss-labs/yumdrake/internal/spec"
)

// checkSnapshotName is the check that the names a do: snapshot step gives are
// free; it is followed by " <step name>".
const checkSnapshotName = "snapshot name free"

// yumdrakeSnapshotPrefix marks the snapshots a run's name rule gives; the count
// in the plan is of manual snapshots with this prefix.
const yumdrakeSnapshotPrefix = "yumdrake-"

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
// do: snapshot step's plan and checks that none of the names is taken. A read
// error leaves a count at 0 and fails nothing: the count is informational.
func (s *serviceRun) planSnapshots(ctx context.Context, api RDSAPI, step spec.Step, plan *manifest.StepPlan) {
	for i := range plan.Databases {
		db := &plan.Databases[i]
		db.Snapshot = SnapshotName(s.r.run.ID, db.ID)
		db.Snapshots = s.countYumdrakeSnapshots(ctx, api, *db)
	}

	name := checkSnapshotName + " " + step.Name
	var failed []string
	for _, db := range plan.Databases {
		taken, err := s.snapshotNameTaken(ctx, api, db)
		switch {
		case err != nil:
			failed = append(failed, ErrorDetail(APIOf(err, snapshotReadAPI(db)), err))
		case taken:
			failed = append(failed, fmt.Sprintf("snapshot name %s is already taken", db.Snapshot))
		}
	}
	if len(failed) > 0 {
		s.add(&s.core, name, "failed", strings.Join(failed, "; "))
		return
	}
	s.add(&s.core, name, "passed", "no snapshot has the names this run will use")
}

// snapshotReadAPI names the AWS call that reads the snapshots of a database.
func snapshotReadAPI(db manifest.PinnedDatabase) string {
	if db.Kind == manifest.DatabaseCluster {
		return "rds:DescribeDBClusterSnapshots"
	}
	return "rds:DescribeDBSnapshots"
}

// countYumdrakeSnapshots counts the manual snapshots of db whose identifier
// starts with yumdrakeSnapshotPrefix, over every page. A read error gives 0.
func (s *serviceRun) countYumdrakeSnapshots(ctx context.Context, api RDSAPI, db manifest.PinnedDatabase) int {
	count := 0
	var marker *string
	for {
		var page pageOfSnapshots
		err := s.call(ctx, snapshotReadAPI(db), db.ID, func(ctx context.Context) error {
			var callErr error
			page, callErr = listSnapshotsPage(ctx, api, db, marker)
			return callErr
		})
		if err != nil {
			return 0
		}
		for _, name := range page.names {
			if strings.HasPrefix(name, yumdrakeSnapshotPrefix) {
				count++
			}
		}
		if page.marker == nil || *page.marker == "" {
			return count
		}
		marker = page.marker
	}
}

// pageOfSnapshots is one Describe page of the manual snapshots of a database.
type pageOfSnapshots struct {
	names  []string
	marker *string
}

// listSnapshotsPage reads one page of the manual snapshots of db.
func listSnapshotsPage(ctx context.Context, api RDSAPI, db manifest.PinnedDatabase, marker *string) (pageOfSnapshots, error) {
	if db.Kind == manifest.DatabaseCluster {
		out, err := api.DescribeDBClusterSnapshots(ctx, &rds.DescribeDBClusterSnapshotsInput{DBClusterIdentifier: aws.String(db.ID), SnapshotType: aws.String("manual"), Marker: marker})
		if err != nil {
			return pageOfSnapshots{}, err
		}
		page := pageOfSnapshots{marker: out.Marker}
		for _, snap := range out.DBClusterSnapshots {
			page.names = append(page.names, aws.ToString(snap.DBClusterSnapshotIdentifier))
		}
		return page, nil
	}
	out, err := api.DescribeDBSnapshots(ctx, &rds.DescribeDBSnapshotsInput{DBInstanceIdentifier: aws.String(db.ID), SnapshotType: aws.String("manual"), Marker: marker})
	if err != nil {
		return pageOfSnapshots{}, err
	}
	page := pageOfSnapshots{marker: out.Marker}
	for _, snap := range out.DBSnapshots {
		page.names = append(page.names, aws.ToString(snap.DBSnapshotIdentifier))
	}
	return page, nil
}

// snapshotNameTaken reports whether a snapshot of db's kind already has the
// name the run will give it. A NotFound answer means the name is free.
func (s *serviceRun) snapshotNameTaken(ctx context.Context, api RDSAPI, db manifest.PinnedDatabase) (bool, error) {
	taken := false
	err := s.call(ctx, snapshotReadAPI(db), db.Snapshot, func(ctx context.Context) error {
		if db.Kind == manifest.DatabaseCluster {
			out, callErr := api.DescribeDBClusterSnapshots(ctx, &rds.DescribeDBClusterSnapshotsInput{DBClusterSnapshotIdentifier: aws.String(db.Snapshot)})
			var notFound *rdstypes.DBClusterSnapshotNotFoundFault
			if errors.As(callErr, &notFound) {
				return nil
			}
			taken = callErr == nil && len(out.DBClusterSnapshots) > 0
			return callErr
		}
		out, callErr := api.DescribeDBSnapshots(ctx, &rds.DescribeDBSnapshotsInput{DBSnapshotIdentifier: aws.String(db.Snapshot)})
		var notFound *rdstypes.DBSnapshotNotFoundFault
		if errors.As(callErr, &notFound) {
			return nil
		}
		taken = callErr == nil && len(out.DBSnapshots) > 0
		return callErr
	})
	return taken, err
}
