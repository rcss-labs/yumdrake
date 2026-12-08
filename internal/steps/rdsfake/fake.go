// Package rdsfake is an in-memory RDS for the tests of the resolve package and
// the rds-action executor. Fake implements resolve.RDSAPI over a store of DB
// instances and DB clusters; a test adds databases, changes their state, makes
// the next call of an API fail and reads back the calls that were made.
//
// The store and the two Describe list calls live here (and are shared). The
// lifecycle calls (stop, start, reboot) are in lifecycle.go and the snapshot
// calls in snapshots.go; each file has its own state type held in Fake.
package rdsfake

import (
	"context"
	"fmt"
	"sort"
	"strconv"
	"sync"

	"github.com/aws/aws-sdk-go-v2/aws"
	"github.com/aws/aws-sdk-go-v2/service/rds"
	"github.com/aws/aws-sdk-go-v2/service/rds/types"
)

// Kinds of database, the values of manifest.DatabaseInstance and DatabaseCluster
// (repeated so this package needs nothing of Yumdrake).
const (
	KindInstance = "instance"
	KindCluster  = "cluster"
)

// InstanceSpec describes a DB instance to add. Cluster makes it a member of
// that DB cluster. ReadReplicaOf and ReadReplicas make it a read replica or a
// source of read replicas (identifiers of other instances).
type InstanceSpec struct {
	ID            string
	Engine        string // "postgres" when empty
	State         string // "available" when empty
	Tags          map[string]string
	Cluster       string
	ReadReplicaOf string
	ReadReplicas  []string
}

// ClusterSpec describes a DB cluster to add. Members are the identifiers of its
// member instances; an instance added with Cluster set to this cluster is a
// member too. ReadReplicaOf and ReadReplicas make it a replica cluster or the
// source of one.
type ClusterSpec struct {
	ID            string
	Engine        string // "aurora-postgresql" when empty
	EngineMode    string // "provisioned" when empty
	State         string // "available" when empty
	Tags          map[string]string
	Members       []string
	ReadReplicaOf string
	ReadReplicas  []string
}

// Call is one call made to the fake: the API method (such as
// "DescribeDBInstances") and the identifier it named ("" for a list call).
type Call struct {
	API string
	ID  string
}

// Fake is the in-memory RDS. The zero value is not usable; use New.
type Fake struct {
	// PageSize is how many databases one Describe call returns before it gives
	// a marker; 0 returns all in one page. A call's MaxRecords wins over it.
	PageSize int

	mu        sync.Mutex
	instances []*instance
	clusters  []*cluster
	calls     []Call
	failures  map[string][]error

	life  lifecycleState
	snaps snapshotState
}

type instance struct {
	InstanceSpec
	state string
}

type cluster struct {
	ClusterSpec
	state string
}

// New returns an empty fake.
func New() *Fake { return &Fake{failures: map[string][]error{}} }

// AddInstance adds a DB instance. Adding an identifier twice panics: a test
// that does so has a mistake.
func (f *Fake) AddInstance(spec InstanceSpec) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.findInstance(spec.ID) != nil {
		panic(fmt.Sprintf("rdsfake: instance %q added twice", spec.ID))
	}
	if spec.Engine == "" {
		spec.Engine = "postgres"
	}
	state := spec.State
	if state == "" {
		state = "available"
	}
	f.instances = append(f.instances, &instance{InstanceSpec: spec, state: state})
}

// AddCluster adds a DB cluster. Adding an identifier twice panics.
func (f *Fake) AddCluster(spec ClusterSpec) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.findCluster(spec.ID) != nil {
		panic(fmt.Sprintf("rdsfake: cluster %q added twice", spec.ID))
	}
	if spec.Engine == "" {
		spec.Engine = "aurora-postgresql"
	}
	if spec.EngineMode == "" {
		spec.EngineMode = "provisioned"
	}
	state := spec.State
	if state == "" {
		state = "available"
	}
	f.clusters = append(f.clusters, &cluster{ClusterSpec: spec, state: state})
}

// SetState sets the status of a database (kind is KindInstance or
// KindCluster). An unknown database panics.
func (f *Fake) SetState(kind, id, state string) {
	f.mu.Lock()
	defer f.mu.Unlock()
	switch kind {
	case KindInstance:
		if db := f.findInstance(id); db != nil {
			db.state = state
			return
		}
	case KindCluster:
		if db := f.findCluster(id); db != nil {
			db.state = state
			return
		}
	}
	panic(fmt.Sprintf("rdsfake: no %s %q to set the state of", kind, id))
}

// State reports the status of a database; false when there is none.
func (f *Fake) State(kind, id string) (string, bool) {
	f.mu.Lock()
	defer f.mu.Unlock()
	switch kind {
	case KindInstance:
		if db := f.findInstance(id); db != nil {
			return db.state, true
		}
	case KindCluster:
		if db := f.findCluster(id); db != nil {
			return db.state, true
		}
	}
	return "", false
}

// FailNext makes the next call of the API (its method name, such as
// "DescribeDBClusters") return err; calls queue, one error for one call.
func (f *Fake) FailNext(api string, err error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.failures[api] = append(f.failures[api], err)
}

// Calls returns the calls made so far, in order.
func (f *Fake) Calls() []Call {
	f.mu.Lock()
	defer f.mu.Unlock()
	return append([]Call(nil), f.calls...)
}

// begin records a call and returns the error a test queued for it. The caller
// holds f.mu. Every API method of the fake starts with it.
func (f *Fake) begin(api, id string) error {
	f.calls = append(f.calls, Call{API: api, ID: id})
	if queue := f.failures[api]; len(queue) > 0 {
		err := queue[0]
		f.failures[api] = queue[1:]
		return err
	}
	return nil
}

// findInstance and findCluster look a database up; the caller holds f.mu.
func (f *Fake) findInstance(id string) *instance {
	for _, db := range f.instances {
		if db.ID == id {
			return db
		}
	}
	return nil
}

func (f *Fake) findCluster(id string) *cluster {
	for _, db := range f.clusters {
		if db.ID == id {
			return db
		}
	}
	return nil
}

// tagList turns a map into RDS tags, sorted by key.
func tagList(tags map[string]string) []types.Tag {
	keys := make([]string, 0, len(tags))
	for key := range tags {
		keys = append(keys, key)
	}
	sort.Strings(keys)
	list := make([]types.Tag, 0, len(keys))
	for _, key := range keys {
		list = append(list, types.Tag{Key: aws.String(key), Value: aws.String(tags[key])})
	}
	return list
}

// page cuts items [from, from+size) for a Describe call: from comes from the
// marker, size from MaxRecords or PageSize. It returns the bounds and the next
// marker (nil on the last page).
func (f *Fake) page(total int, marker *string, maxRecords *int32) (from, to int, next *string) {
	if marker != nil && aws.ToString(marker) != "" {
		from, _ = strconv.Atoi(aws.ToString(marker))
	}
	size := f.PageSize
	if maxRecords != nil && *maxRecords > 0 {
		size = int(*maxRecords)
	}
	to = total
	if size > 0 && from+size < total {
		to = from + size
		next = aws.String(strconv.Itoa(to))
	}
	if from > total {
		from = total
	}
	return from, to, next
}

// DescribeDBInstances lists DB instances, one page at a time, with their tags.
// Naming DBInstanceIdentifier returns that one or DBInstanceNotFoundFault.
func (f *Fake) DescribeDBInstances(_ context.Context, in *rds.DescribeDBInstancesInput, _ ...func(*rds.Options)) (*rds.DescribeDBInstancesOutput, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if err := f.begin("DescribeDBInstances", aws.ToString(in.DBInstanceIdentifier)); err != nil {
		return nil, err
	}
	if id := aws.ToString(in.DBInstanceIdentifier); id != "" {
		db := f.findInstance(id)
		if db == nil {
			return nil, &types.DBInstanceNotFoundFault{Message: aws.String("DBInstance " + id + " not found")}
		}
		return &rds.DescribeDBInstancesOutput{DBInstances: []types.DBInstance{f.instanceOut(db)}}, nil
	}
	from, to, next := f.page(len(f.instances), in.Marker, in.MaxRecords)
	out := &rds.DescribeDBInstancesOutput{Marker: next}
	for _, db := range f.instances[from:to] {
		out.DBInstances = append(out.DBInstances, f.instanceOut(db))
	}
	return out, nil
}

// DescribeDBClusters lists DB clusters, one page at a time, with their tags and
// members. Naming DBClusterIdentifier returns that one or DBClusterNotFoundFault.
func (f *Fake) DescribeDBClusters(_ context.Context, in *rds.DescribeDBClustersInput, _ ...func(*rds.Options)) (*rds.DescribeDBClustersOutput, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if err := f.begin("DescribeDBClusters", aws.ToString(in.DBClusterIdentifier)); err != nil {
		return nil, err
	}
	if id := aws.ToString(in.DBClusterIdentifier); id != "" {
		db := f.findCluster(id)
		if db == nil {
			return nil, &types.DBClusterNotFoundFault{Message: aws.String("DBCluster " + id + " not found")}
		}
		return &rds.DescribeDBClustersOutput{DBClusters: []types.DBCluster{f.clusterOut(db)}}, nil
	}
	from, to, next := f.page(len(f.clusters), in.Marker, in.MaxRecords)
	out := &rds.DescribeDBClustersOutput{Marker: next}
	for _, db := range f.clusters[from:to] {
		out.DBClusters = append(out.DBClusters, f.clusterOut(db))
	}
	return out, nil
}

func (f *Fake) instanceOut(db *instance) types.DBInstance {
	out := types.DBInstance{
		DBInstanceIdentifier:             aws.String(db.ID),
		DBInstanceStatus:                 aws.String(db.state),
		Engine:                           aws.String(db.Engine),
		TagList:                          tagList(db.Tags),
		ReadReplicaDBInstanceIdentifiers: append([]string(nil), db.ReadReplicas...),
	}
	if db.Cluster != "" {
		out.DBClusterIdentifier = aws.String(db.Cluster)
	}
	if db.ReadReplicaOf != "" {
		out.ReadReplicaSourceDBInstanceIdentifier = aws.String(db.ReadReplicaOf)
	}
	return out
}

func (f *Fake) clusterOut(db *cluster) types.DBCluster {
	out := types.DBCluster{
		DBClusterIdentifier:    aws.String(db.ID),
		Status:                 aws.String(db.state),
		Engine:                 aws.String(db.Engine),
		EngineMode:             aws.String(db.EngineMode),
		TagList:                tagList(db.Tags),
		ReadReplicaIdentifiers: append([]string(nil), db.ReadReplicas...),
	}
	if db.ReadReplicaOf != "" {
		out.ReplicationSourceIdentifier = aws.String(db.ReadReplicaOf)
	}
	members := map[string]bool{}
	for _, id := range db.Members {
		members[id] = true
	}
	for _, member := range f.instances {
		if member.Cluster == db.ID {
			members[member.ID] = true
		}
	}
	ids := make([]string, 0, len(members))
	for id := range members {
		ids = append(ids, id)
	}
	sort.Strings(ids)
	for i, id := range ids {
		out.DBClusterMembers = append(out.DBClusterMembers, types.DBClusterMember{DBInstanceIdentifier: aws.String(id), IsClusterWriter: aws.Bool(i == 0)})
	}
	return out
}
