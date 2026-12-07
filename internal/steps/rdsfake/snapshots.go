package rdsfake

import (
	"context"
	"fmt"

	"github.com/aws/aws-sdk-go-v2/aws"
	"github.com/aws/aws-sdk-go-v2/service/rds"
	rdstypes "github.com/aws/aws-sdk-go-v2/service/rds/types"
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

// DescribeDBSnapshots lists DB snapshots, one page at a time. Naming
// DBSnapshotIdentifier returns that one or DBSnapshotNotFoundFault. Otherwise
// DBInstanceIdentifier and SnapshotType filter the list; an empty SnapshotType
// is every type.
func (f *Fake) DescribeDBSnapshots(_ context.Context, in *rds.DescribeDBSnapshotsInput, _ ...func(*rds.Options)) (*rds.DescribeDBSnapshotsOutput, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if err := f.begin("DescribeDBSnapshots", aws.ToString(in.DBSnapshotIdentifier)); err != nil {
		return nil, err
	}
	if name := aws.ToString(in.DBSnapshotIdentifier); name != "" {
		i := f.findSnapshot(KindInstance, name)
		if i < 0 {
			return nil, &rdstypes.DBSnapshotNotFoundFault{Message: aws.String("DBSnapshot " + name + " not found")}
		}
		return &rds.DescribeDBSnapshotsOutput{DBSnapshots: []rdstypes.DBSnapshot{dbSnapshotOut(f.snaps.dbSnapshots[i])}}, nil
	}
	matched := filterSnapshots(f.snaps.dbSnapshots, aws.ToString(in.DBInstanceIdentifier), aws.ToString(in.SnapshotType))
	from, to, next := f.page(len(matched), in.Marker, in.MaxRecords)
	out := &rds.DescribeDBSnapshotsOutput{Marker: next}
	for _, snap := range matched[from:to] {
		out.DBSnapshots = append(out.DBSnapshots, dbSnapshotOut(snap))
	}
	return out, nil
}

// DescribeDBClusterSnapshots is DescribeDBSnapshots for DB cluster snapshots:
// DBClusterSnapshotIdentifier, DBClusterIdentifier and SnapshotType.
func (f *Fake) DescribeDBClusterSnapshots(_ context.Context, in *rds.DescribeDBClusterSnapshotsInput, _ ...func(*rds.Options)) (*rds.DescribeDBClusterSnapshotsOutput, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if err := f.begin("DescribeDBClusterSnapshots", aws.ToString(in.DBClusterSnapshotIdentifier)); err != nil {
		return nil, err
	}
	if name := aws.ToString(in.DBClusterSnapshotIdentifier); name != "" {
		i := f.findSnapshot(KindCluster, name)
		if i < 0 {
			return nil, &rdstypes.DBClusterSnapshotNotFoundFault{Message: aws.String("DBClusterSnapshot " + name + " not found")}
		}
		return &rds.DescribeDBClusterSnapshotsOutput{DBClusterSnapshots: []rdstypes.DBClusterSnapshot{dbClusterSnapshotOut(f.snaps.clusterSnapshots[i])}}, nil
	}
	matched := filterSnapshots(f.snaps.clusterSnapshots, aws.ToString(in.DBClusterIdentifier), aws.ToString(in.SnapshotType))
	from, to, next := f.page(len(matched), in.Marker, in.MaxRecords)
	out := &rds.DescribeDBClusterSnapshotsOutput{Marker: next}
	for _, snap := range matched[from:to] {
		out.DBClusterSnapshots = append(out.DBClusterSnapshots, dbClusterSnapshotOut(snap))
	}
	return out, nil
}

// CreateDBSnapshot takes a manual snapshot of a DB instance, which must be
// available (InvalidDBInstanceStateFault otherwise, as RDS). The snapshot is
// "creating" until a test sets it available with SetSnapshotStatus.
func (f *Fake) CreateDBSnapshot(_ context.Context, in *rds.CreateDBSnapshotInput, _ ...func(*rds.Options)) (*rds.CreateDBSnapshotOutput, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	name := aws.ToString(in.DBSnapshotIdentifier)
	if err := f.begin("CreateDBSnapshot", name); err != nil {
		return nil, err
	}
	source := aws.ToString(in.DBInstanceIdentifier)
	db := f.findInstance(source)
	if db == nil {
		return nil, &rdstypes.DBInstanceNotFoundFault{Message: aws.String("DBInstance " + source + " not found")}
	}
	if state, _ := f.stateLocked(KindInstance, source); state != "available" {
		return nil, instanceStateFault(db.ID, state)
	}
	if f.findSnapshot(KindInstance, name) >= 0 {
		return nil, &rdstypes.DBSnapshotAlreadyExistsFault{Message: aws.String("DBSnapshot " + name + " already exists")}
	}
	snap := SnapshotSpec{Name: name, Kind: KindInstance, Source: source, Status: "creating", Type: "manual", Tags: tagsOf(in.Tags)}
	f.snaps.dbSnapshots = append(f.snaps.dbSnapshots, snap)
	out := dbSnapshotOut(snap)
	return &rds.CreateDBSnapshotOutput{DBSnapshot: &out}, nil
}

// CreateDBClusterSnapshot takes a manual snapshot of an available DB cluster.
func (f *Fake) CreateDBClusterSnapshot(_ context.Context, in *rds.CreateDBClusterSnapshotInput, _ ...func(*rds.Options)) (*rds.CreateDBClusterSnapshotOutput, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	name := aws.ToString(in.DBClusterSnapshotIdentifier)
	if err := f.begin("CreateDBClusterSnapshot", name); err != nil {
		return nil, err
	}
	source := aws.ToString(in.DBClusterIdentifier)
	db := f.findCluster(source)
	if db == nil {
		return nil, &rdstypes.DBClusterNotFoundFault{Message: aws.String("DBCluster " + source + " not found")}
	}
	if state, _ := f.stateLocked(KindCluster, source); state != "available" {
		return nil, clusterStateFault(db.ID, state)
	}
	if f.findSnapshot(KindCluster, name) >= 0 {
		return nil, &rdstypes.DBClusterSnapshotAlreadyExistsFault{Message: aws.String("DBClusterSnapshot " + name + " already exists")}
	}
	snap := SnapshotSpec{Name: name, Kind: KindCluster, Source: source, Status: "creating", Type: "manual", Tags: tagsOf(in.Tags)}
	f.snaps.clusterSnapshots = append(f.snaps.clusterSnapshots, snap)
	out := dbClusterSnapshotOut(snap)
	return &rds.CreateDBClusterSnapshotOutput{DBClusterSnapshot: &out}, nil
}

// filterSnapshots keeps the snapshots of source ("" is any) and of snapType
// ("" is any type).
func filterSnapshots(list []SnapshotSpec, source, snapType string) []SnapshotSpec {
	var matched []SnapshotSpec
	for _, snap := range list {
		if (source == "" || snap.Source == source) && (snapType == "" || snap.Type == snapType) {
			matched = append(matched, snap)
		}
	}
	return matched
}

func dbSnapshotOut(snap SnapshotSpec) rdstypes.DBSnapshot {
	return rdstypes.DBSnapshot{
		DBSnapshotIdentifier: aws.String(snap.Name),
		DBInstanceIdentifier: aws.String(snap.Source),
		Status:               aws.String(snap.Status),
		SnapshotType:         aws.String(snap.Type),
		TagList:              tagList(snap.Tags),
	}
}

func dbClusterSnapshotOut(snap SnapshotSpec) rdstypes.DBClusterSnapshot {
	return rdstypes.DBClusterSnapshot{
		DBClusterSnapshotIdentifier: aws.String(snap.Name),
		DBClusterIdentifier:         aws.String(snap.Source),
		Status:                      aws.String(snap.Status),
		SnapshotType:                aws.String(snap.Type),
		TagList:                     tagList(snap.Tags),
	}
}

// tagsOf turns the tags of a create call into a map.
func tagsOf(list []rdstypes.Tag) map[string]string {
	tags := make(map[string]string, len(list))
	for _, tag := range list {
		tags[aws.ToString(tag.Key)] = aws.ToString(tag.Value)
	}
	return tags
}
