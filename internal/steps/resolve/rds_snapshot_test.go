package resolve

import (
	"context"
	"errors"
	"testing"

	"github.com/aws/aws-sdk-go-v2/aws"
	"github.com/aws/aws-sdk-go-v2/service/rds"
	"github.com/aws/smithy-go"

	"github.com/rcss-labs/yumdrake/internal/manifest"
	"github.com/rcss-labs/yumdrake/internal/runner/runnertest"
	"github.com/rcss-labs/yumdrake/internal/spec"
	"github.com/rcss-labs/yumdrake/internal/steps/rdsfake"
	"github.com/rcss-labs/yumdrake/internal/store"
)

const snapshotCheck = "snapshot name free snap"

// planSnapshotsOf runs planSnapshots of a do: snapshot step over the given
// databases and returns the plan and the checks the plan added.
func planSnapshotsOf(t *testing.T, api RDSAPI, databases ...manifest.PinnedDatabase) (manifest.StepPlan, []manifest.Check) {
	t.Helper()
	env := &runnertest.Env{}
	s := &serviceRun{r: &resolution{env: env, run: store.Run{ID: 1042}}, t: target{name: "orders-api"}}
	plan := manifest.StepPlan{Databases: databases}
	s.planSnapshots(context.Background(), api, spec.Step{Name: "snap", Use: "rds-action", Do: "snapshot"}, &plan)
	return plan, s.core
}

func checkNamed(t *testing.T, checks []manifest.Check, name string) manifest.Check {
	t.Helper()
	for _, c := range checks {
		if c.Name == name {
			return c
		}
	}
	t.Fatalf("no check %q in %+v", name, checks)
	return manifest.Check{}
}

func ordersInstance() manifest.PinnedDatabase {
	return manifest.PinnedDatabase{ID: "orders-db", Kind: manifest.DatabaseInstance, State: "available"}
}

func ordersCluster() manifest.PinnedDatabase {
	return manifest.PinnedDatabase{ID: "orders", Kind: manifest.DatabaseCluster, State: "available"}
}

func TestSnapshotPlanNamesEachDatabaseAfterTheRun(t *testing.T) {
	fake := rdsfake.New()
	fake.AddInstance(rdsfake.InstanceSpec{ID: "orders-db"})
	fake.AddCluster(rdsfake.ClusterSpec{ID: "orders"})

	plan, _ := planSnapshotsOf(t, fake, ordersInstance(), ordersCluster())

	if got := plan.Databases[0].Snapshot; got != "yumdrake-1042-orders-db" {
		t.Errorf("instance snapshot name = %q, want yumdrake-1042-orders-db", got)
	}
	if got := plan.Databases[1].Snapshot; got != "yumdrake-1042-orders" {
		t.Errorf("cluster snapshot name = %q, want yumdrake-1042-orders", got)
	}
}

func TestSnapshotPlanCountsOnlyManualYumdrakeSnapshotsOfTheDatabase(t *testing.T) {
	fake := rdsfake.New()
	fake.PageSize = 1 // the count reads every page
	fake.AddInstance(rdsfake.InstanceSpec{ID: "orders-db"})
	fake.AddInstance(rdsfake.InstanceSpec{ID: "billing-db"})
	fake.AddCluster(rdsfake.ClusterSpec{ID: "orders"})
	fake.AddSnapshot(rdsfake.SnapshotSpec{Name: "yumdrake-1040-orders-db", Kind: rdsfake.KindInstance, Source: "orders-db", Type: "manual"})
	fake.AddSnapshot(rdsfake.SnapshotSpec{Name: "yumdrake-1041-orders-db", Kind: rdsfake.KindInstance, Source: "orders-db", Type: "manual"})
	fake.AddSnapshot(rdsfake.SnapshotSpec{Name: "rds:orders-db-2026-07-01", Kind: rdsfake.KindInstance, Source: "orders-db", Type: "automated"})
	fake.AddSnapshot(rdsfake.SnapshotSpec{Name: "before-upgrade", Kind: rdsfake.KindInstance, Source: "orders-db", Type: "manual"})
	fake.AddSnapshot(rdsfake.SnapshotSpec{Name: "yumdrake-1041-billing-db", Kind: rdsfake.KindInstance, Source: "billing-db", Type: "manual"})
	fake.AddSnapshot(rdsfake.SnapshotSpec{Name: "yumdrake-1040-orders", Kind: rdsfake.KindCluster, Source: "orders", Type: "manual"})
	fake.AddSnapshot(rdsfake.SnapshotSpec{Name: "yumdrake-1041-orders", Kind: rdsfake.KindCluster, Source: "orders", Type: "manual"})
	fake.AddSnapshot(rdsfake.SnapshotSpec{Name: "rds:orders-auto", Kind: rdsfake.KindCluster, Source: "orders", Type: "automated"})

	plan, _ := planSnapshotsOf(t, fake, ordersInstance(), ordersCluster())

	if got := plan.Databases[0].Snapshots; got != 2 {
		t.Errorf("orders-db has %d snapshots counted, want 2 (its two manual yumdrake- snapshots)", got)
	}
	if got := plan.Databases[1].Snapshots; got != 2 {
		t.Errorf("orders has %d snapshots counted, want 2 (its two manual yumdrake- cluster snapshots)", got)
	}
}

func TestSnapshotNameTakenFailsTheCheck(t *testing.T) {
	fake := rdsfake.New()
	fake.AddInstance(rdsfake.InstanceSpec{ID: "orders-db"})
	fake.AddSnapshot(rdsfake.SnapshotSpec{Name: "yumdrake-1042-orders-db", Kind: rdsfake.KindInstance, Source: "orders-db"})

	_, checks := planSnapshotsOf(t, fake, ordersInstance())

	got := checkNamed(t, checks, snapshotCheck)
	if got.Status != "failed" || got.Detail != "snapshot name yumdrake-1042-orders-db is already taken" {
		t.Errorf("check = %q %q, want failed with the name taken", got.Status, got.Detail)
	}
}

func TestClusterSnapshotNameIsCheckedInTheClusterNamespace(t *testing.T) {
	fake := rdsfake.New()
	fake.AddInstance(rdsfake.InstanceSpec{ID: "orders-db"})
	fake.AddCluster(rdsfake.ClusterSpec{ID: "orders"})
	fake.AddSnapshot(rdsfake.SnapshotSpec{Name: "yumdrake-1042-orders", Kind: rdsfake.KindInstance, Source: "orders-db"})

	_, checks := planSnapshotsOf(t, fake, ordersCluster())

	if got := checkNamed(t, checks, snapshotCheck); got.Status != "passed" {
		t.Errorf("a DB snapshot of the same name blocked a cluster: check %q %q", got.Status, got.Detail)
	}

	fake.AddSnapshot(rdsfake.SnapshotSpec{Name: "yumdrake-1042-orders", Kind: rdsfake.KindCluster, Source: "orders"})
	_, checks = planSnapshotsOf(t, fake, ordersCluster())
	if got := checkNamed(t, checks, snapshotCheck); got.Status != "failed" || got.Detail != "snapshot name yumdrake-1042-orders is already taken" {
		t.Errorf("cluster snapshot of the name: check %q %q, want failed with the name taken", got.Status, got.Detail)
	}
}

// deniedNameCheck answers the list calls of the fake but refuses the call
// that looks a snapshot up by name, as an IAM policy without that action would.
type deniedNameCheck struct{ *rdsfake.Fake }

func (d deniedNameCheck) DescribeDBSnapshots(ctx context.Context, in *rds.DescribeDBSnapshotsInput, opts ...func(*rds.Options)) (*rds.DescribeDBSnapshotsOutput, error) {
	if aws.ToString(in.DBSnapshotIdentifier) != "" {
		return nil, &smithy.GenericAPIError{Code: "AccessDenied", Message: "not authorized"}
	}
	return d.Fake.DescribeDBSnapshots(ctx, in, opts...)
}

func TestSnapshotNameCheckDeniedNamesTheAction(t *testing.T) {
	fake := rdsfake.New()
	fake.AddInstance(rdsfake.InstanceSpec{ID: "orders-db"})

	_, checks := planSnapshotsOf(t, deniedNameCheck{fake}, ordersInstance())

	got := checkNamed(t, checks, snapshotCheck)
	if got.Status != "failed" || got.Detail != "rds:DescribeDBSnapshots failed: AccessDenied" {
		t.Errorf("check = %q %q, want failed naming rds:DescribeDBSnapshots and AccessDenied", got.Status, got.Detail)
	}
}

func TestSnapshotCountReadErrorLeavesZeroAndFailsNothing(t *testing.T) {
	fake := rdsfake.New()
	fake.AddInstance(rdsfake.InstanceSpec{ID: "orders-db"})
	fake.AddSnapshot(rdsfake.SnapshotSpec{Name: "yumdrake-1041-orders-db", Kind: rdsfake.KindInstance, Source: "orders-db", Type: "manual"})
	// The count is the first DescribeDBSnapshots call for the database: it fails.
	fake.FailNext("DescribeDBSnapshots", errors.New("connection reset"))

	plan, checks := planSnapshotsOf(t, fake, ordersInstance())

	if got := plan.Databases[0].Snapshots; got != 0 {
		t.Errorf("Snapshots = %d after a failed read, want 0", got)
	}
	if got := checkNamed(t, checks, snapshotCheck); got.Status != "passed" {
		t.Errorf("a failed count failed the name check: %q %q", got.Status, got.Detail)
	}
	for _, c := range checks {
		if c.Status == "failed" {
			t.Errorf("check %q failed because of the count: %q", c.Name, c.Detail)
		}
	}
}
