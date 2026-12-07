package rdsfake

import (
	"context"
	"fmt"

	"github.com/aws/aws-sdk-go-v2/service/rds"
)

// SnapshotSpec describes a snapshot to add. Kind is KindInstance (a DB
// snapshot of Source, a DB instance) or KindCluster (a DB cluster snapshot of
// Source, a DB cluster). Status defaults to "available" and Type to "manual".
type SnapshotSpec struct {
	Name   string
	Kind   string
	Source string
	Status string
	Type   string
	Tags   map[string]string
}

// snapshotState is the snapshots the fake holds: DB snapshots and DB cluster
// snapshots are separate namespaces, so each kind has its own list.
type snapshotState struct {
	dbSnapshots      []SnapshotSpec
	clusterSnapshots []SnapshotSpec
}

// snapshotsOf returns the list of one kind; the caller holds f.mu.
func (f *Fake) snapshotsOf(kind string) *[]SnapshotSpec {
	switch kind {
	case KindInstance:
		return &f.snaps.dbSnapshots
	case KindCluster:
		return &f.snaps.clusterSnapshots
	}
	panic(fmt.Sprintf("rdsfake: snapshot kind %q is not %q or %q", kind, KindInstance, KindCluster))
}

// findSnapshot returns the index of a snapshot of the kind, or -1; the caller
// holds f.mu.
func (f *Fake) findSnapshot(kind, name string) int {
	for i, snap := range *f.snapshotsOf(kind) {
		if snap.Name == name {
			return i
		}
	}
	return -1
}

// AddSnapshot adds a snapshot. Adding a name twice within a kind panics: a
// test that does so has a mistake.
func (f *Fake) AddSnapshot(spec SnapshotSpec) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.findSnapshot(spec.Kind, spec.Name) >= 0 {
		panic(fmt.Sprintf("rdsfake: %s snapshot %q added twice", spec.Kind, spec.Name))
	}
	if spec.Status == "" {
		spec.Status = "available"
	}
	if spec.Type == "" {
		spec.Type = "manual"
	}
	list := f.snapshotsOf(spec.Kind)
	*list = append(*list, spec)
}

// SetSnapshotStatus sets the status of a snapshot. An unknown snapshot panics.
func (f *Fake) SetSnapshotStatus(kind, name, status string) {
	f.mu.Lock()
	defer f.mu.Unlock()
	i := f.findSnapshot(kind, name)
	if i < 0 {
		panic(fmt.Sprintf("rdsfake: no %s snapshot %q to set the status of", kind, name))
	}
	(*f.snapshotsOf(kind))[i].Status = status
}

// RemoveSnapshot deletes a snapshot. An unknown snapshot panics.
func (f *Fake) RemoveSnapshot(kind, name string) {
	f.mu.Lock()
	defer f.mu.Unlock()
	i := f.findSnapshot(kind, name)
	if i < 0 {
		panic(fmt.Sprintf("rdsfake: no %s snapshot %q to remove", kind, name))
	}
	list := f.snapshotsOf(kind)
	*list = append((*list)[:i], (*list)[i+1:]...)
}

// Snapshot reports a snapshot of the kind; false when there is none.
func (f *Fake) Snapshot(kind, name string) (SnapshotSpec, bool) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if i := f.findSnapshot(kind, name); i >= 0 {
		return (*f.snapshotsOf(kind))[i], true
	}
	return SnapshotSpec{}, false
}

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
