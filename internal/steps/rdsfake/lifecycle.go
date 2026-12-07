package rdsfake

import (
	"context"
	"errors"
	"fmt"

	"github.com/aws/aws-sdk-go-v2/aws"
	"github.com/aws/aws-sdk-go-v2/service/rds"
	"github.com/aws/aws-sdk-go-v2/service/rds/types"
)

// errNotImplemented is what the snapshot calls return until the stream that
// owns snapshots.go implements them.
var errNotImplemented = errors.New("not implemented in rdsfake yet")

// lifecycleState is the state of the stop, start and reboot calls: the part of
// Fake that lifecycle.go owns.
type lifecycleState struct {
	// transitions are the databases a call has put in a transitional state,
	// keyed "<kind>/<id>". Advance finishes them.
	transitions map[string]transition
	// forcedFailovers counts the reboots that asked for a forced failover.
	forcedFailovers int
}

// transition is a database on its way: it is in state now and Advance moves it
// to end, unless a test has set another state meanwhile.
type transition struct{ now, end string }

// Advance finishes every transitional state a lifecycle call started: stopping
// becomes stopped, starting and rebooting become available. A database whose
// state a test changed with SetState since the call is left as set. The fake
// does not move by itself: tests call Advance, or have their clock call it, to
// decide when the databases settle.
func (f *Fake) Advance() {
	f.mu.Lock()
	defer f.mu.Unlock()
	for key, t := range f.life.transitions {
		kind, id := splitKey(key)
		if state, ok := f.stateLocked(kind, id); ok && state == t.now {
			f.setStateLocked(kind, id, t.end)
		}
		delete(f.life.transitions, key)
	}
}

// ForcedFailovers is how many RebootDBInstance calls asked for a forced failover.
func (f *Fake) ForcedFailovers() int {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.life.forcedFailovers
}

func transitionKey(kind, id string) string { return kind + "/" + id }

func splitKey(key string) (kind, id string) {
	for i := 0; i < len(key); i++ {
		if key[i] == '/' {
			return key[:i], key[i+1:]
		}
	}
	return key, ""
}

// stateLocked and setStateLocked read and write a status; the caller holds f.mu.
func (f *Fake) stateLocked(kind, id string) (string, bool) {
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

func (f *Fake) setStateLocked(kind, id, state string) {
	switch kind {
	case KindInstance:
		if db := f.findInstance(id); db != nil {
			db.state = state
		}
	case KindCluster:
		if db := f.findCluster(id); db != nil {
			db.state = state
		}
	}
}

// startTransition moves a database to now and records that Advance takes it to end.
func (f *Fake) startTransition(kind, id, now, end string) {
	if f.life.transitions == nil {
		f.life.transitions = map[string]transition{}
	}
	f.setStateLocked(kind, id, now)
	f.life.transitions[transitionKey(kind, id)] = transition{now: now, end: end}
}

func instanceStateFault(id, state string) error {
	return &types.InvalidDBInstanceStateFault{Message: aws.String(fmt.Sprintf("DB instance %s is in state %s, which does not allow this call.", id, state))}
}

func clusterStateFault(id, state string) error {
	return &types.InvalidDBClusterStateFault{Message: aws.String(fmt.Sprintf("DB cluster %s is in state %s, which does not allow this call.", id, state))}
}

func instanceNotFound(id string) error {
	return &types.DBInstanceNotFoundFault{Message: aws.String("DBInstance " + id + " not found")}
}

func clusterNotFound(id string) error {
	return &types.DBClusterNotFoundFault{Message: aws.String("DBCluster " + id + " not found")}
}

// StopDBInstance stops an available standalone instance: it becomes stopping
// and, on Advance, stopped. RDS refuses an instance in any other state, a read
// replica, an instance with read replicas and a member of a DB cluster.
func (f *Fake) StopDBInstance(_ context.Context, in *rds.StopDBInstanceInput, _ ...func(*rds.Options)) (*rds.StopDBInstanceOutput, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	id := aws.ToString(in.DBInstanceIdentifier)
	if err := f.begin("StopDBInstance", id); err != nil {
		return nil, err
	}
	db := f.findInstance(id)
	if db == nil {
		return nil, instanceNotFound(id)
	}
	if db.state != "available" || db.ReadReplicaOf != "" || len(db.ReadReplicas) > 0 || db.Cluster != "" {
		return nil, instanceStateFault(id, db.state)
	}
	f.startTransition(KindInstance, id, "stopping", "stopped")
	return &rds.StopDBInstanceOutput{DBInstance: &types.DBInstance{DBInstanceIdentifier: aws.String(id), DBInstanceStatus: aws.String("stopping")}}, nil
}

// StartDBInstance starts a stopped instance: starting, then available.
func (f *Fake) StartDBInstance(_ context.Context, in *rds.StartDBInstanceInput, _ ...func(*rds.Options)) (*rds.StartDBInstanceOutput, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	id := aws.ToString(in.DBInstanceIdentifier)
	if err := f.begin("StartDBInstance", id); err != nil {
		return nil, err
	}
	db := f.findInstance(id)
	if db == nil {
		return nil, instanceNotFound(id)
	}
	if db.state != "stopped" || db.Cluster != "" {
		return nil, instanceStateFault(id, db.state)
	}
	f.startTransition(KindInstance, id, "starting", "available")
	return &rds.StartDBInstanceOutput{DBInstance: &types.DBInstance{DBInstanceIdentifier: aws.String(id), DBInstanceStatus: aws.String("starting")}}, nil
}

// RebootDBInstance reboots an available instance: rebooting, then available.
// Calls that ask for a forced failover are counted (ForcedFailovers).
func (f *Fake) RebootDBInstance(_ context.Context, in *rds.RebootDBInstanceInput, _ ...func(*rds.Options)) (*rds.RebootDBInstanceOutput, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	id := aws.ToString(in.DBInstanceIdentifier)
	if err := f.begin("RebootDBInstance", id); err != nil {
		return nil, err
	}
	db := f.findInstance(id)
	if db == nil {
		return nil, instanceNotFound(id)
	}
	if db.state != "available" {
		return nil, instanceStateFault(id, db.state)
	}
	if aws.ToBool(in.ForceFailover) {
		f.life.forcedFailovers++
	}
	f.startTransition(KindInstance, id, "rebooting", "available")
	return &rds.RebootDBInstanceOutput{DBInstance: &types.DBInstance{DBInstanceIdentifier: aws.String(id), DBInstanceStatus: aws.String("rebooting")}}, nil
}

// StopDBCluster stops an available cluster and, with it, its member instances.
func (f *Fake) StopDBCluster(_ context.Context, in *rds.StopDBClusterInput, _ ...func(*rds.Options)) (*rds.StopDBClusterOutput, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	id := aws.ToString(in.DBClusterIdentifier)
	if err := f.begin("StopDBCluster", id); err != nil {
		return nil, err
	}
	db := f.findCluster(id)
	if db == nil {
		return nil, clusterNotFound(id)
	}
	if db.state != "available" {
		return nil, clusterStateFault(id, db.state)
	}
	f.startTransition(KindCluster, id, "stopping", "stopped")
	f.moveMembers(id, "available", "stopping", "stopped")
	return &rds.StopDBClusterOutput{DBCluster: &types.DBCluster{DBClusterIdentifier: aws.String(id), Status: aws.String("stopping")}}, nil
}

// StartDBCluster starts a stopped cluster and its member instances.
func (f *Fake) StartDBCluster(_ context.Context, in *rds.StartDBClusterInput, _ ...func(*rds.Options)) (*rds.StartDBClusterOutput, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	id := aws.ToString(in.DBClusterIdentifier)
	if err := f.begin("StartDBCluster", id); err != nil {
		return nil, err
	}
	db := f.findCluster(id)
	if db == nil {
		return nil, clusterNotFound(id)
	}
	if db.state != "stopped" {
		return nil, clusterStateFault(id, db.state)
	}
	f.startTransition(KindCluster, id, "starting", "available")
	f.moveMembers(id, "stopped", "starting", "available")
	return &rds.StartDBClusterOutput{DBCluster: &types.DBCluster{DBClusterIdentifier: aws.String(id), Status: aws.String("starting")}}, nil
}

// moveMembers puts the member instances of a cluster that are in state from
// into the transition now -> end. The caller holds f.mu.
func (f *Fake) moveMembers(clusterID, from, now, end string) {
	for _, member := range f.instances {
		if member.Cluster == clusterID && member.state == from {
			f.startTransition(KindInstance, member.ID, now, end)
		}
	}
}
