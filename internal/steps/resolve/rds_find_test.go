package resolve_test

import (
	"context"
	"errors"
	"fmt"
	"reflect"
	"testing"

	"github.com/rcss-labs/yumdrake/internal/manifest"
	"github.com/rcss-labs/yumdrake/internal/spec"
	"github.com/rcss-labs/yumdrake/internal/steps/rdsfake"
	"github.com/rcss-labs/yumdrake/internal/steps/resolve"
)

var _ resolve.RDSAPI = (*rdsfake.Fake)(nil)

var ordersTags = map[string]string{"Role": "orders-db", "Env": "dev-02"}

func ordersSelector() spec.TagSelector {
	return spec.TagSelector{Region: "eu-central-1", Tags: map[string]string{"Role": "orders-db", "Env": "dev-02"}}
}

func findDatabases(t *testing.T, fake *rdsfake.Fake) resolve.FoundDatabases {
	t.Helper()
	found, err := resolve.FindDatabases(context.Background(), fake, ordersSelector())
	if err != nil {
		t.Fatalf("FindDatabases: %v", err)
	}
	return found
}

func TestFindDatabasesFindsInstancesAndClustersThatHoldEveryTag(t *testing.T) {
	fake := rdsfake.New()
	fake.AddInstance(rdsfake.InstanceSpec{ID: "orders-standalone", Engine: "postgres", Tags: ordersTags})
	fake.AddCluster(rdsfake.ClusterSpec{ID: "orders", Engine: "aurora-postgresql", EngineMode: "provisioned", State: "stopped", Tags: ordersTags})
	got := findDatabases(t, fake)
	want := []manifest.PinnedDatabase{
		{ID: "orders", Kind: manifest.DatabaseCluster, Engine: "aurora-postgresql", EngineMode: "provisioned", State: "stopped"},
		{ID: "orders-standalone", Kind: manifest.DatabaseInstance, Engine: "postgres", State: "available"},
	}
	if !reflect.DeepEqual(got.Databases, want) {
		t.Fatalf("databases = %+v\nwant %+v", got.Databases, want)
	}
	if len(got.LeftOut) != 0 || len(got.Untagged) != 0 {
		t.Errorf("left out %v, untagged %v", got.LeftOut, got.Untagged)
	}
}

func TestFindDatabasesLeavesOutWhatLacksATag(t *testing.T) {
	fake := rdsfake.New()
	fake.AddInstance(rdsfake.InstanceSpec{ID: "no-tags"})
	fake.AddInstance(rdsfake.InstanceSpec{ID: "one-tag", Tags: map[string]string{"Role": "orders-db"}})
	fake.AddInstance(rdsfake.InstanceSpec{ID: "wrong-value", Tags: map[string]string{"Role": "orders-db", "Env": "dev-03"}})
	fake.AddCluster(rdsfake.ClusterSpec{ID: "cluster-one-tag", Tags: map[string]string{"Env": "dev-02"}})
	fake.AddInstance(rdsfake.InstanceSpec{ID: "extra-tags", Tags: map[string]string{"Role": "orders-db", "Env": "dev-02", "Owner": "x"}})
	got := findDatabases(t, fake)
	if len(got.Databases) != 1 || got.Databases[0].ID != "extra-tags" {
		t.Fatalf("databases = %+v, want only extra-tags", got.Databases)
	}
}

func TestFindDatabasesSkipsDeletingDatabases(t *testing.T) {
	fake := rdsfake.New()
	fake.AddInstance(rdsfake.InstanceSpec{ID: "gone-i", State: "deleting", Tags: ordersTags})
	fake.AddCluster(rdsfake.ClusterSpec{ID: "gone-c", State: "deleting", Tags: ordersTags})
	fake.AddInstance(rdsfake.InstanceSpec{ID: "kept", State: "stopped", Tags: ordersTags})
	got := findDatabases(t, fake)
	if len(got.Databases) != 1 || got.Databases[0].ID != "kept" || got.Databases[0].State != "stopped" {
		t.Fatalf("databases = %+v", got.Databases)
	}
}

func TestAMemberOfAMatchingClusterIsLeftOutAndTheClusterIsPinnedWithItsMembers(t *testing.T) {
	fake := rdsfake.New()
	fake.AddCluster(rdsfake.ClusterSpec{ID: "orders", Tags: ordersTags, Members: []string{"orders-2"}})
	fake.AddInstance(rdsfake.InstanceSpec{ID: "orders-3", Cluster: "orders", Tags: ordersTags})
	fake.AddInstance(rdsfake.InstanceSpec{ID: "orders-2", Cluster: "orders", Tags: ordersTags})
	fake.AddInstance(rdsfake.InstanceSpec{ID: "orders-1", Cluster: "orders"}) // a member without tags is no news
	got := findDatabases(t, fake)
	if len(got.Databases) != 1 || got.Databases[0].ID != "orders" || got.Databases[0].Kind != manifest.DatabaseCluster {
		t.Fatalf("databases = %+v, want only the cluster", got.Databases)
	}
	if want := []string{"orders-1", "orders-2", "orders-3"}; !reflect.DeepEqual(got.Databases[0].Members, want) {
		t.Errorf("members = %v, want %v sorted", got.Databases[0].Members, want)
	}
	wantLeft := []manifest.LeftOutMember{{ID: "orders-2", Cluster: "orders"}, {ID: "orders-3", Cluster: "orders"}}
	if !reflect.DeepEqual(got.LeftOut, wantLeft) || len(got.Untagged) != 0 {
		t.Errorf("left out = %v, untagged = %v, want %v and none", got.LeftOut, got.Untagged, wantLeft)
	}
}

func TestAMemberWhoseClusterDoesNotMatchIsUntaggedNotPinned(t *testing.T) {
	fake := rdsfake.New()
	fake.AddCluster(rdsfake.ClusterSpec{ID: "orders", Tags: map[string]string{"Role": "orders-db"}}) // lacks Env
	fake.AddInstance(rdsfake.InstanceSpec{ID: "orders-1", Cluster: "orders", Tags: ordersTags})
	fake.AddInstance(rdsfake.InstanceSpec{ID: "ghost-1", Cluster: "not-listed", Tags: ordersTags})
	got := findDatabases(t, fake)
	if len(got.Databases) != 0 || len(got.LeftOut) != 0 {
		t.Fatalf("databases = %+v, left out = %v", got.Databases, got.LeftOut)
	}
	want := []manifest.LeftOutMember{{ID: "ghost-1", Cluster: "not-listed"}, {ID: "orders-1", Cluster: "orders"}}
	if !reflect.DeepEqual(got.Untagged, want) {
		t.Errorf("untagged = %v, want %v", got.Untagged, want)
	}
}

func TestAMemberOfADeletingClusterIsUntagged(t *testing.T) {
	fake := rdsfake.New()
	fake.AddCluster(rdsfake.ClusterSpec{ID: "orders", State: "deleting", Tags: ordersTags})
	fake.AddInstance(rdsfake.InstanceSpec{ID: "orders-1", Cluster: "orders", Tags: ordersTags})
	got := findDatabases(t, fake)
	if len(got.Databases) != 0 || len(got.Untagged) != 1 {
		t.Fatalf("databases = %+v, untagged = %v", got.Databases, got.Untagged)
	}
}

func TestFindDatabasesSortsByIDThenKind(t *testing.T) {
	fake := rdsfake.New()
	fake.AddInstance(rdsfake.InstanceSpec{ID: "b", Tags: ordersTags})
	fake.AddCluster(rdsfake.ClusterSpec{ID: "b", Tags: ordersTags})
	fake.AddInstance(rdsfake.InstanceSpec{ID: "a", Tags: ordersTags})
	fake.AddCluster(rdsfake.ClusterSpec{ID: "c", Tags: ordersTags})
	var order []string
	for _, db := range findDatabases(t, fake).Databases {
		order = append(order, db.ID+"/"+db.Kind)
	}
	if want := []string{"a/instance", "b/cluster", "b/instance", "c/cluster"}; !reflect.DeepEqual(order, want) {
		t.Errorf("order = %v, want %v", order, want)
	}
}

func TestFindDatabasesReportsReadReplicas(t *testing.T) {
	fake := rdsfake.New()
	fake.AddInstance(rdsfake.InstanceSpec{ID: "plain", Tags: ordersTags})
	fake.AddInstance(rdsfake.InstanceSpec{ID: "replica", ReadReplicaOf: "plain-source", Tags: ordersTags})
	fake.AddInstance(rdsfake.InstanceSpec{ID: "source", ReadReplicas: []string{"x"}, Tags: ordersTags})
	got := map[string]bool{}
	for _, db := range findDatabases(t, fake).Databases {
		got[db.ID] = db.ReadReplica
	}
	if want := map[string]bool{"plain": false, "replica": true, "source": true}; !reflect.DeepEqual(got, want) {
		t.Errorf("read replica flags = %v, want %v", got, want)
	}
}

func TestFindDatabasesReadsEveryPageOfBothCalls(t *testing.T) {
	fake := rdsfake.New()
	fake.PageSize = 2
	for i := 0; i < 5; i++ {
		fake.AddInstance(rdsfake.InstanceSpec{ID: fmt.Sprintf("i-%d", i), Tags: ordersTags})
		fake.AddCluster(rdsfake.ClusterSpec{ID: fmt.Sprintf("c-%d", i), Tags: ordersTags})
	}
	got := findDatabases(t, fake)
	if len(got.Databases) != 10 {
		t.Fatalf("found %d databases, want 10", len(got.Databases))
	}
	calls := map[string]int{}
	for _, call := range fake.Calls() {
		calls[call.API]++
	}
	if calls["DescribeDBInstances"] != 3 || calls["DescribeDBClusters"] != 3 {
		t.Errorf("calls = %v, want 3 pages of each", calls)
	}
}

func TestMoreThanAThousandResourcesReadIsTooMany(t *testing.T) {
	fake := rdsfake.New()
	fake.PageSize = 300
	for i := 0; i < 600; i++ {
		fake.AddInstance(rdsfake.InstanceSpec{ID: fmt.Sprintf("i-%d", i)})
	}
	for i := 0; i < 401; i++ {
		fake.AddCluster(rdsfake.ClusterSpec{ID: fmt.Sprintf("c-%d", i)})
	}
	if _, err := resolve.FindDatabases(context.Background(), fake, ordersSelector()); !errors.Is(err, resolve.ErrTooManyResources) {
		t.Fatalf("err = %v, want ErrTooManyResources", err)
	}
	// 1000 exactly is still fine.
	small := rdsfake.New()
	small.PageSize = 300
	for i := 0; i < 600; i++ {
		small.AddInstance(rdsfake.InstanceSpec{ID: fmt.Sprintf("i-%d", i)})
	}
	for i := 0; i < 400; i++ {
		small.AddCluster(rdsfake.ClusterSpec{ID: fmt.Sprintf("c-%d", i)})
	}
	if _, err := resolve.FindDatabases(context.Background(), small, ordersSelector()); err != nil {
		t.Fatalf("1000 resources: %v", err)
	}
}

func TestFindDatabasesNamesTheCallThatFailed(t *testing.T) {
	for _, api := range []string{"DescribeDBInstances", "DescribeDBClusters"} {
		fake := rdsfake.New()
		fake.FailNext(api, errors.New("access denied"))
		_, err := resolve.FindDatabases(context.Background(), fake, ordersSelector())
		if got, want := resolve.APIOf(err, "fallback"), "rds:"+api; got != want {
			t.Errorf("%s failing: API = %q, want %q", api, got, want)
		}
	}
}

func TestFindDatabasesReturnsTheErrorOfEitherCall(t *testing.T) {
	for _, api := range []string{"DescribeDBInstances", "DescribeDBClusters"} {
		fake := rdsfake.New()
		boom := errors.New("access denied")
		fake.FailNext(api, boom)
		if _, err := resolve.FindDatabases(context.Background(), fake, ordersSelector()); !errors.Is(err, boom) {
			t.Errorf("%s failing: err = %v", api, err)
		}
	}
}
