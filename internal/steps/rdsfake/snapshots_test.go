package rdsfake_test

import (
	"context"
	"errors"
	"testing"

	"github.com/aws/aws-sdk-go-v2/aws"
	"github.com/aws/aws-sdk-go-v2/service/rds"
	rdstypes "github.com/aws/aws-sdk-go-v2/service/rds/types"

	"github.com/rcss-labs/yumdrake/internal/steps/rdsfake"
)

func snapshotTags(list []rdstypes.Tag) map[string]string {
	tags := map[string]string{}
	for _, tag := range list {
		tags[aws.ToString(tag.Key)] = aws.ToString(tag.Value)
	}
	return tags
}

func TestDescribeDBSnapshotsByNameReturnsTheSnapshotOrNotFound(t *testing.T) {
	fake := rdsfake.New()
	fake.AddInstance(rdsfake.InstanceSpec{ID: "orders-db"})
	fake.AddSnapshot(rdsfake.SnapshotSpec{Name: "yumdrake-7-orders-db", Kind: rdsfake.KindInstance, Source: "orders-db", Tags: map[string]string{"yumdrake:run": "7"}})

	out, err := fake.DescribeDBSnapshots(context.Background(), &rds.DescribeDBSnapshotsInput{DBSnapshotIdentifier: aws.String("yumdrake-7-orders-db")})
	if err != nil {
		t.Fatalf("DescribeDBSnapshots by name: %v", err)
	}
	if len(out.DBSnapshots) != 1 {
		t.Fatalf("got %d snapshots, want 1", len(out.DBSnapshots))
	}
	got := out.DBSnapshots[0]
	if aws.ToString(got.DBSnapshotIdentifier) != "yumdrake-7-orders-db" || aws.ToString(got.DBInstanceIdentifier) != "orders-db" {
		t.Errorf("snapshot = %s of %s, want yumdrake-7-orders-db of orders-db", aws.ToString(got.DBSnapshotIdentifier), aws.ToString(got.DBInstanceIdentifier))
	}
	if aws.ToString(got.Status) != "available" || aws.ToString(got.SnapshotType) != "manual" {
		t.Errorf("status %q type %q, want available and manual", aws.ToString(got.Status), aws.ToString(got.SnapshotType))
	}
	if snapshotTags(got.TagList)["yumdrake:run"] != "7" {
		t.Errorf("tags = %v, want yumdrake:run=7", snapshotTags(got.TagList))
	}

	_, err = fake.DescribeDBSnapshots(context.Background(), &rds.DescribeDBSnapshotsInput{DBSnapshotIdentifier: aws.String("missing")})
	var notFound *rdstypes.DBSnapshotNotFoundFault
	if !errors.As(err, &notFound) {
		t.Errorf("unknown name gave %v, want DBSnapshotNotFoundFault", err)
	}
}

func TestDescribeDBSnapshotsFiltersByInstanceAndType(t *testing.T) {
	fake := rdsfake.New()
	fake.AddInstance(rdsfake.InstanceSpec{ID: "orders-db"})
	fake.AddInstance(rdsfake.InstanceSpec{ID: "billing-db"})
	fake.AddSnapshot(rdsfake.SnapshotSpec{Name: "yumdrake-1-orders-db", Kind: rdsfake.KindInstance, Source: "orders-db", Type: "manual"})
	fake.AddSnapshot(rdsfake.SnapshotSpec{Name: "rds:orders-db-2026", Kind: rdsfake.KindInstance, Source: "orders-db", Type: "automated"})
	fake.AddSnapshot(rdsfake.SnapshotSpec{Name: "before-upgrade", Kind: rdsfake.KindInstance, Source: "orders-db", Type: "manual"})
	fake.AddSnapshot(rdsfake.SnapshotSpec{Name: "yumdrake-1-billing-db", Kind: rdsfake.KindInstance, Source: "billing-db", Type: "manual"})

	names := func(in *rds.DescribeDBSnapshotsInput) []string {
		t.Helper()
		out, err := fake.DescribeDBSnapshots(context.Background(), in)
		if err != nil {
			t.Fatalf("DescribeDBSnapshots: %v", err)
		}
		var got []string
		for _, snap := range out.DBSnapshots {
			got = append(got, aws.ToString(snap.DBSnapshotIdentifier))
		}
		return got
	}

	manual := names(&rds.DescribeDBSnapshotsInput{DBInstanceIdentifier: aws.String("orders-db"), SnapshotType: aws.String("manual")})
	if len(manual) != 2 || manual[0] != "yumdrake-1-orders-db" || manual[1] != "before-upgrade" {
		t.Errorf("manual snapshots of orders-db = %v, want [yumdrake-1-orders-db before-upgrade]", manual)
	}
	all := names(&rds.DescribeDBSnapshotsInput{DBInstanceIdentifier: aws.String("orders-db")})
	if len(all) != 3 {
		t.Errorf("all snapshots of orders-db = %v, want 3 (an empty SnapshotType means every type)", all)
	}
}

func TestDescribeDBSnapshotsPagesThroughEveryPage(t *testing.T) {
	fake := rdsfake.New()
	fake.PageSize = 2
	fake.AddInstance(rdsfake.InstanceSpec{ID: "orders-db"})
	for _, name := range []string{"a", "b", "c", "d", "e"} {
		fake.AddSnapshot(rdsfake.SnapshotSpec{Name: name, Kind: rdsfake.KindInstance, Source: "orders-db"})
	}

	var got []string
	var marker *string
	for {
		out, err := fake.DescribeDBSnapshots(context.Background(), &rds.DescribeDBSnapshotsInput{DBInstanceIdentifier: aws.String("orders-db"), Marker: marker})
		if err != nil {
			t.Fatalf("DescribeDBSnapshots: %v", err)
		}
		for _, snap := range out.DBSnapshots {
			got = append(got, aws.ToString(snap.DBSnapshotIdentifier))
		}
		if aws.ToString(out.Marker) == "" {
			break
		}
		marker = out.Marker
	}
	if len(got) != 5 {
		t.Errorf("paged through %d snapshots, want 5: %v", len(got), got)
	}
}

func TestDescribeDBClusterSnapshotsByNameFiltersAndNotFound(t *testing.T) {
	fake := rdsfake.New()
	fake.AddCluster(rdsfake.ClusterSpec{ID: "orders"})
	fake.AddSnapshot(rdsfake.SnapshotSpec{Name: "yumdrake-1-orders", Kind: rdsfake.KindCluster, Source: "orders"})
	fake.AddSnapshot(rdsfake.SnapshotSpec{Name: "rds:orders-auto", Kind: rdsfake.KindCluster, Source: "orders", Type: "automated"})

	out, err := fake.DescribeDBClusterSnapshots(context.Background(), &rds.DescribeDBClusterSnapshotsInput{DBClusterSnapshotIdentifier: aws.String("yumdrake-1-orders")})
	if err != nil || len(out.DBClusterSnapshots) != 1 || aws.ToString(out.DBClusterSnapshots[0].DBClusterIdentifier) != "orders" {
		t.Fatalf("by name = %+v, %v; want the snapshot of orders", out, err)
	}

	manual, err := fake.DescribeDBClusterSnapshots(context.Background(), &rds.DescribeDBClusterSnapshotsInput{DBClusterIdentifier: aws.String("orders"), SnapshotType: aws.String("manual")})
	if err != nil || len(manual.DBClusterSnapshots) != 1 || aws.ToString(manual.DBClusterSnapshots[0].DBClusterSnapshotIdentifier) != "yumdrake-1-orders" {
		t.Errorf("manual snapshots of orders = %+v, %v; want only yumdrake-1-orders", manual, err)
	}

	_, err = fake.DescribeDBClusterSnapshots(context.Background(), &rds.DescribeDBClusterSnapshotsInput{DBClusterSnapshotIdentifier: aws.String("missing")})
	var notFound *rdstypes.DBClusterSnapshotNotFoundFault
	if !errors.As(err, &notFound) {
		t.Errorf("unknown name gave %v, want DBClusterSnapshotNotFoundFault", err)
	}
}

func TestDBAndClusterSnapshotsAreSeparateNamespaces(t *testing.T) {
	fake := rdsfake.New()
	fake.AddInstance(rdsfake.InstanceSpec{ID: "orders-db"})
	fake.AddCluster(rdsfake.ClusterSpec{ID: "orders"})
	fake.AddSnapshot(rdsfake.SnapshotSpec{Name: "yumdrake-1-orders", Kind: rdsfake.KindInstance, Source: "orders-db"})

	_, err := fake.DescribeDBClusterSnapshots(context.Background(), &rds.DescribeDBClusterSnapshotsInput{DBClusterSnapshotIdentifier: aws.String("yumdrake-1-orders")})
	var notFound *rdstypes.DBClusterSnapshotNotFoundFault
	if !errors.As(err, &notFound) {
		t.Errorf("a DB snapshot named yumdrake-1-orders was found as a cluster snapshot: %v", err)
	}

	_, err = fake.CreateDBClusterSnapshot(context.Background(), &rds.CreateDBClusterSnapshotInput{
		DBClusterSnapshotIdentifier: aws.String("yumdrake-1-orders"),
		DBClusterIdentifier:         aws.String("orders"),
	})
	if err != nil {
		t.Errorf("cluster snapshot with a DB snapshot's name: %v; the namespaces are separate", err)
	}
}

func TestCreateDBSnapshotStoresACreatingSnapshotWithTags(t *testing.T) {
	fake := rdsfake.New()
	fake.AddInstance(rdsfake.InstanceSpec{ID: "orders-db"})

	out, err := fake.CreateDBSnapshot(context.Background(), &rds.CreateDBSnapshotInput{
		DBSnapshotIdentifier: aws.String("yumdrake-7-orders-db"),
		DBInstanceIdentifier: aws.String("orders-db"),
		Tags: []rdstypes.Tag{
			{Key: aws.String("yumdrake:run"), Value: aws.String("7")},
			{Key: aws.String("yumdrake:step"), Value: aws.String("snap")},
		},
	})
	if err != nil {
		t.Fatalf("CreateDBSnapshot: %v", err)
	}
	if aws.ToString(out.DBSnapshot.DBSnapshotIdentifier) != "yumdrake-7-orders-db" || aws.ToString(out.DBSnapshot.Status) != "creating" || aws.ToString(out.DBSnapshot.SnapshotType) != "manual" {
		t.Errorf("output = %s %s %s, want yumdrake-7-orders-db creating manual", aws.ToString(out.DBSnapshot.DBSnapshotIdentifier), aws.ToString(out.DBSnapshot.Status), aws.ToString(out.DBSnapshot.SnapshotType))
	}
	if snapshotTags(out.DBSnapshot.TagList)["yumdrake:step"] != "snap" {
		t.Errorf("output tags = %v, want the tags of the input", snapshotTags(out.DBSnapshot.TagList))
	}
	if snap, ok := fake.Snapshot(rdsfake.KindInstance, "yumdrake-7-orders-db"); !ok || snap.Status != "creating" {
		t.Errorf("stored snapshot = %+v, %v; want it creating", snap, ok)
	}
}

func TestCreateDBSnapshotFaults(t *testing.T) {
	fake := rdsfake.New()
	fake.AddInstance(rdsfake.InstanceSpec{ID: "orders-db"})
	fake.AddSnapshot(rdsfake.SnapshotSpec{Name: "taken", Kind: rdsfake.KindInstance, Source: "orders-db"})

	_, err := fake.CreateDBSnapshot(context.Background(), &rds.CreateDBSnapshotInput{DBSnapshotIdentifier: aws.String("new"), DBInstanceIdentifier: aws.String("missing")})
	var noInstance *rdstypes.DBInstanceNotFoundFault
	if !errors.As(err, &noInstance) {
		t.Errorf("unknown instance gave %v, want DBInstanceNotFoundFault", err)
	}

	_, err = fake.CreateDBSnapshot(context.Background(), &rds.CreateDBSnapshotInput{DBSnapshotIdentifier: aws.String("taken"), DBInstanceIdentifier: aws.String("orders-db")})
	var exists *rdstypes.DBSnapshotAlreadyExistsFault
	if !errors.As(err, &exists) {
		t.Errorf("taken name gave %v, want DBSnapshotAlreadyExistsFault", err)
	}
}

func TestCreateDBClusterSnapshotStoresAndFaults(t *testing.T) {
	fake := rdsfake.New()
	fake.AddCluster(rdsfake.ClusterSpec{ID: "orders"})
	fake.AddSnapshot(rdsfake.SnapshotSpec{Name: "taken", Kind: rdsfake.KindCluster, Source: "orders"})

	out, err := fake.CreateDBClusterSnapshot(context.Background(), &rds.CreateDBClusterSnapshotInput{
		DBClusterSnapshotIdentifier: aws.String("yumdrake-7-orders"),
		DBClusterIdentifier:         aws.String("orders"),
		Tags:                        []rdstypes.Tag{{Key: aws.String("yumdrake:run"), Value: aws.String("7")}},
	})
	if err != nil {
		t.Fatalf("CreateDBClusterSnapshot: %v", err)
	}
	if aws.ToString(out.DBClusterSnapshot.Status) != "creating" || aws.ToString(out.DBClusterSnapshot.SnapshotType) != "manual" {
		t.Errorf("output status %q type %q, want creating and manual", aws.ToString(out.DBClusterSnapshot.Status), aws.ToString(out.DBClusterSnapshot.SnapshotType))
	}
	if snapshotTags(out.DBClusterSnapshot.TagList)["yumdrake:run"] != "7" {
		t.Errorf("output tags = %v, want yumdrake:run=7", snapshotTags(out.DBClusterSnapshot.TagList))
	}

	_, err = fake.CreateDBClusterSnapshot(context.Background(), &rds.CreateDBClusterSnapshotInput{DBClusterSnapshotIdentifier: aws.String("new"), DBClusterIdentifier: aws.String("missing")})
	var noCluster *rdstypes.DBClusterNotFoundFault
	if !errors.As(err, &noCluster) {
		t.Errorf("unknown cluster gave %v, want DBClusterNotFoundFault", err)
	}

	_, err = fake.CreateDBClusterSnapshot(context.Background(), &rds.CreateDBClusterSnapshotInput{DBClusterSnapshotIdentifier: aws.String("taken"), DBClusterIdentifier: aws.String("orders")})
	var exists *rdstypes.DBClusterSnapshotAlreadyExistsFault
	if !errors.As(err, &exists) {
		t.Errorf("taken name gave %v, want DBClusterSnapshotAlreadyExistsFault", err)
	}
}

func TestFailNextAppliesToSnapshotCalls(t *testing.T) {
	fake := rdsfake.New()
	fake.AddInstance(rdsfake.InstanceSpec{ID: "orders-db"})
	boom := errors.New("throttled")
	fake.FailNext("DescribeDBSnapshots", boom)

	_, err := fake.DescribeDBSnapshots(context.Background(), &rds.DescribeDBSnapshotsInput{DBInstanceIdentifier: aws.String("orders-db")})
	if !errors.Is(err, boom) {
		t.Errorf("queued failure gave %v, want %v", err, boom)
	}
	calls := fake.Calls()
	if len(calls) != 1 || calls[0].API != "DescribeDBSnapshots" {
		t.Errorf("calls = %+v, want one DescribeDBSnapshots", calls)
	}
}

func TestCreateSnapshotsRefuseASourceThatIsNotAvailable(t *testing.T) {
	fake := rdsfake.New()
	fake.AddInstance(rdsfake.InstanceSpec{ID: "orders-db", State: "backing-up"})
	fake.AddCluster(rdsfake.ClusterSpec{ID: "orders", State: "modifying"})
	_, err := fake.CreateDBSnapshot(context.Background(), &rds.CreateDBSnapshotInput{DBInstanceIdentifier: aws.String("orders-db"), DBSnapshotIdentifier: aws.String("s1")})
	var instanceFault *rdstypes.InvalidDBInstanceStateFault
	if !errors.As(err, &instanceFault) {
		t.Errorf("CreateDBSnapshot of a backing-up instance = %v, want InvalidDBInstanceStateFault", err)
	}
	_, err = fake.CreateDBClusterSnapshot(context.Background(), &rds.CreateDBClusterSnapshotInput{DBClusterIdentifier: aws.String("orders"), DBClusterSnapshotIdentifier: aws.String("s2")})
	var clusterFault *rdstypes.InvalidDBClusterStateFault
	if !errors.As(err, &clusterFault) {
		t.Errorf("CreateDBClusterSnapshot of a modifying cluster = %v, want InvalidDBClusterStateFault", err)
	}
	if _, ok := fake.Snapshot(rdsfake.KindInstance, "s1"); ok {
		t.Error("a snapshot of a busy instance was stored")
	}
}
