package rdsfake

import (
	"context"

	"github.com/aws/aws-sdk-go-v2/service/rds"
)

// snapshotState is the snapshots the fake holds: the part of Fake that
// snapshots.go owns. It is empty until the snapshot calls are implemented.
type snapshotState struct{}

func (f *Fake) DescribeDBSnapshots(context.Context, *rds.DescribeDBSnapshotsInput, ...func(*rds.Options)) (*rds.DescribeDBSnapshotsOutput, error) {
	return nil, errNotImplemented
}

func (f *Fake) DescribeDBClusterSnapshots(context.Context, *rds.DescribeDBClusterSnapshotsInput, ...func(*rds.Options)) (*rds.DescribeDBClusterSnapshotsOutput, error) {
	return nil, errNotImplemented
}

func (f *Fake) CreateDBSnapshot(context.Context, *rds.CreateDBSnapshotInput, ...func(*rds.Options)) (*rds.CreateDBSnapshotOutput, error) {
	return nil, errNotImplemented
}

func (f *Fake) CreateDBClusterSnapshot(context.Context, *rds.CreateDBClusterSnapshotInput, ...func(*rds.Options)) (*rds.CreateDBClusterSnapshotOutput, error) {
	return nil, errNotImplemented
}
