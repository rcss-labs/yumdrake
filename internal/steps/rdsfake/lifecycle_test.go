package rdsfake

import (
	"context"
	"errors"
	"testing"

	"github.com/aws/aws-sdk-go-v2/aws"
	"github.com/aws/aws-sdk-go-v2/service/rds"
	"github.com/aws/aws-sdk-go-v2/service/rds/types"
	"github.com/aws/smithy-go"
)

var ctx = context.Background()

func mustState(t *testing.T, f *Fake, kind, id, want string) {
	t.Helper()
	if got, _ := f.State(kind, id); got != want {
		t.Errorf("%s %s is %q, want %q", kind, id, got, want)
	}
}

func code(err error) string {
	var api smithy.APIError
	if errors.As(err, &api) {
		return api.ErrorCode()
	}
	return ""
}

func TestStopMovesAnAvailableInstanceThroughStoppingToStoppedWhenAdvanced(t *testing.T) {
	f := New()
	f.AddInstance(InstanceSpec{ID: "orders"})
	if _, err := f.StopDBInstance(ctx, &rds.StopDBInstanceInput{DBInstanceIdentifier: aws.String("orders")}); err != nil {
		t.Fatal(err)
	}
	mustState(t, f, KindInstance, "orders", "stopping")
	f.Advance()
	mustState(t, f, KindInstance, "orders", "stopped")
	f.Advance() // nothing is under way: nothing moves
	mustState(t, f, KindInstance, "orders", "stopped")
}

func TestStartMovesAStoppedInstanceThroughStartingToAvailable(t *testing.T) {
	f := New()
	f.AddInstance(InstanceSpec{ID: "orders", State: "stopped"})
	if _, err := f.StartDBInstance(ctx, &rds.StartDBInstanceInput{DBInstanceIdentifier: aws.String("orders")}); err != nil {
		t.Fatal(err)
	}
	mustState(t, f, KindInstance, "orders", "starting")
	f.Advance()
	mustState(t, f, KindInstance, "orders", "available")
}

func TestRebootMovesAnAvailableInstanceThroughRebootingBackToAvailable(t *testing.T) {
	f := New()
	f.AddInstance(InstanceSpec{ID: "orders"})
	if _, err := f.RebootDBInstance(ctx, &rds.RebootDBInstanceInput{DBInstanceIdentifier: aws.String("orders")}); err != nil {
		t.Fatal(err)
	}
	mustState(t, f, KindInstance, "orders", "rebooting")
	f.Advance()
	mustState(t, f, KindInstance, "orders", "available")
}

func TestARebootRecordsWhetherAFailoverWasForced(t *testing.T) {
	f := New()
	f.AddInstance(InstanceSpec{ID: "a"})
	f.AddInstance(InstanceSpec{ID: "b"})
	_, _ = f.RebootDBInstance(ctx, &rds.RebootDBInstanceInput{DBInstanceIdentifier: aws.String("a")})
	_, _ = f.RebootDBInstance(ctx, &rds.RebootDBInstanceInput{DBInstanceIdentifier: aws.String("b"), ForceFailover: aws.Bool(true)})
	if n := f.ForcedFailovers(); n != 1 {
		t.Errorf("ForcedFailovers = %d, want 1", n)
	}
}

func TestInstanceCallsRefuseTheWayRDSDoes(t *testing.T) {
	cases := []struct {
		name  string
		spec  InstanceSpec
		call  func(f *Fake) error
		fault string
	}{
		{"stop a stopped one", InstanceSpec{ID: "x", State: "stopped"}, func(f *Fake) error { return stopI(f, "x") }, "InvalidDBInstanceState"},
		{"stop one that is backing up", InstanceSpec{ID: "x", State: "backing-up"}, func(f *Fake) error { return stopI(f, "x") }, "InvalidDBInstanceState"},
		{"stop one that is already stopping", InstanceSpec{ID: "x", State: "stopping"}, func(f *Fake) error { return stopI(f, "x") }, "InvalidDBInstanceState"},
		{"stop a read replica", InstanceSpec{ID: "x", ReadReplicaOf: "y"}, func(f *Fake) error { return stopI(f, "x") }, "InvalidDBInstanceState"},
		{"stop a source of replicas", InstanceSpec{ID: "x", ReadReplicas: []string{"y"}}, func(f *Fake) error { return stopI(f, "x") }, "InvalidDBInstanceState"},
		{"stop a cluster member", InstanceSpec{ID: "x", Cluster: "c"}, func(f *Fake) error { return stopI(f, "x") }, "InvalidDBInstanceState"},
		{"start an available one", InstanceSpec{ID: "x"}, func(f *Fake) error { return startI(f, "x") }, "InvalidDBInstanceState"},
		{"start one that is stopping", InstanceSpec{ID: "x", State: "stopping"}, func(f *Fake) error { return startI(f, "x") }, "InvalidDBInstanceState"},
		{"reboot a stopped one", InstanceSpec{ID: "x", State: "stopped"}, func(f *Fake) error { return rebootI(f, "x") }, "InvalidDBInstanceState"},
		{"reboot one that is modifying", InstanceSpec{ID: "x", State: "modifying"}, func(f *Fake) error { return rebootI(f, "x") }, "InvalidDBInstanceState"},
		{"stop one that is not there", InstanceSpec{ID: "y"}, func(f *Fake) error { return stopI(f, "x") }, "DBInstanceNotFound"},
		{"start one that is not there", InstanceSpec{ID: "y"}, func(f *Fake) error { return startI(f, "x") }, "DBInstanceNotFound"},
		{"reboot one that is not there", InstanceSpec{ID: "y"}, func(f *Fake) error { return rebootI(f, "x") }, "DBInstanceNotFound"},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			f := New()
			f.AddInstance(c.spec)
			before, _ := f.State(KindInstance, c.spec.ID)
			err := c.call(f)
			if code(err) != c.fault {
				t.Fatalf("error = %v, want code %s", err, c.fault)
			}
			if after, _ := f.State(KindInstance, c.spec.ID); after != before {
				t.Errorf("a refused call changed the state from %s to %s", before, after)
			}
		})
	}
}

func stopI(f *Fake, id string) error {
	_, err := f.StopDBInstance(ctx, &rds.StopDBInstanceInput{DBInstanceIdentifier: aws.String(id)})
	return err
}
func startI(f *Fake, id string) error {
	_, err := f.StartDBInstance(ctx, &rds.StartDBInstanceInput{DBInstanceIdentifier: aws.String(id)})
	return err
}
func rebootI(f *Fake, id string) error {
	_, err := f.RebootDBInstance(ctx, &rds.RebootDBInstanceInput{DBInstanceIdentifier: aws.String(id)})
	return err
}

func TestClusterStopAndStartMoveTheClusterAndItsMembers(t *testing.T) {
	f := New()
	f.AddCluster(ClusterSpec{ID: "orders"})
	f.AddInstance(InstanceSpec{ID: "orders-1", Engine: "aurora-postgresql", Cluster: "orders"})
	if _, err := f.StopDBCluster(ctx, &rds.StopDBClusterInput{DBClusterIdentifier: aws.String("orders")}); err != nil {
		t.Fatal(err)
	}
	mustState(t, f, KindCluster, "orders", "stopping")
	f.Advance()
	mustState(t, f, KindCluster, "orders", "stopped")
	mustState(t, f, KindInstance, "orders-1", "stopped")
	if _, err := f.StartDBCluster(ctx, &rds.StartDBClusterInput{DBClusterIdentifier: aws.String("orders")}); err != nil {
		t.Fatal(err)
	}
	mustState(t, f, KindCluster, "orders", "starting")
	f.Advance()
	mustState(t, f, KindCluster, "orders", "available")
	mustState(t, f, KindInstance, "orders-1", "available")
}

func TestClusterCallsRefuseTheWayRDSDoes(t *testing.T) {
	f := New()
	f.AddCluster(ClusterSpec{ID: "up"})
	f.AddCluster(ClusterSpec{ID: "down", State: "stopped"})
	if err := func() error {
		_, err := f.StopDBCluster(ctx, &rds.StopDBClusterInput{DBClusterIdentifier: aws.String("down")})
		return err
	}(); code(err) != "InvalidDBClusterStateFault" {
		t.Errorf("stop of a stopped cluster: %v", err)
	}
	if _, err := f.StartDBCluster(ctx, &rds.StartDBClusterInput{DBClusterIdentifier: aws.String("up")}); code(err) != "InvalidDBClusterStateFault" {
		t.Errorf("start of an available cluster: %v", err)
	}
	if _, err := f.StopDBCluster(ctx, &rds.StopDBClusterInput{DBClusterIdentifier: aws.String("nope")}); code(err) != "DBClusterNotFoundFault" {
		t.Errorf("stop of a missing cluster: %v", err)
	}
	if _, err := f.StartDBCluster(ctx, &rds.StartDBClusterInput{DBClusterIdentifier: aws.String("nope")}); code(err) != "DBClusterNotFoundFault" {
		t.Errorf("start of a missing cluster: %v", err)
	}
}

func TestAStateSetByATestWhileACallIsUnderWayIsNotOverwrittenByAdvance(t *testing.T) {
	f := New()
	f.AddInstance(InstanceSpec{ID: "orders"})
	_ = stopI(f, "orders")
	f.SetState(KindInstance, "orders", "failed")
	f.Advance()
	mustState(t, f, KindInstance, "orders", "failed")
}

func TestLifecycleCallsAreRecordedAndFailNextAppliesToThem(t *testing.T) {
	f := New()
	f.AddInstance(InstanceSpec{ID: "orders"})
	boom := errors.New("connection reset")
	f.FailNext("StopDBInstance", boom)
	if err := stopI(f, "orders"); !errors.Is(err, boom) {
		t.Fatalf("error = %v, want the queued one", err)
	}
	mustState(t, f, KindInstance, "orders", "available") // a failed call changes nothing
	if err := stopI(f, "orders"); err != nil {
		t.Fatal(err)
	}
	calls := f.Calls()
	if len(calls) != 2 || calls[0] != (Call{API: "StopDBInstance", ID: "orders"}) {
		t.Errorf("calls = %v", calls)
	}
}

var _ = types.DBInstance{}
