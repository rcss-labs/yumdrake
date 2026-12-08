package resolve_test

import (
	"context"
	"fmt"
	"reflect"
	"strings"
	"testing"

	"github.com/aws/aws-sdk-go-v2/aws"
	"github.com/aws/smithy-go"

	"github.com/rcss-labs/yumdrake/internal/engine"
	"github.com/rcss-labs/yumdrake/internal/manifest"
	"github.com/rcss-labs/yumdrake/internal/queue"
	"github.com/rcss-labs/yumdrake/internal/spec"
	"github.com/rcss-labs/yumdrake/internal/steps/rdsfake"
	"github.com/rcss-labs/yumdrake/internal/steps/resolve"
)

// rdsHarness runs the resolve leg for a service "shop" in prod-1 whose RDS
// block is ordersSelector(), with the steps given. Its RDS is the in-memory fake.
type rdsHarness struct {
	*harness
	rds *rdsfake.Fake
}

func newRDSHarness(t *testing.T, steps []spec.Step) (*rdsHarness, queue.Claimed) {
	t.Helper()
	h := newHarness()
	fake := rdsfake.New()
	h.deps.Clients = func(aws.Config) resolve.Clients {
		return resolve.Clients{ECS: h.aws, ECR: h.aws, S3: h.aws, STS: h.aws, Scaling: h.aws, RDS: fake}
	}
	inv := inventory()
	selector := ordersSelector()
	inv.Services["shop"] = spec.Service{Name: "shop", Environments: map[string]spec.ServiceEnv{"prod-1": {RDS: &selector}}}
	h.deps.Inventory = func(context.Context, int64) (spec.Inventory, error) { return inv, nil }
	task := claimed(t, "prod", engine.Selection{"box": {Services: map[string]string{"shop": ""}}})
	task.Run.JobSnapshot = mustJSON(t, spec.Job{
		ID: testJobID, Groups: []spec.Group{{ID: "box", Services: []string{"shop"}}}, Steps: steps,
	})
	return &rdsHarness{harness: h, rds: fake}, task
}

func rdsStep(do string) spec.Step {
	return spec.Step{Name: "dbs", Use: "rds-action", Do: do, Group: "box"}
}

// rdsStepPlan returns the plan of the rds-action step "dbs" of service "shop".
func rdsStepPlan(t *testing.T, m manifest.Manifest) manifest.StepPlan {
	t.Helper()
	for _, step := range serviceOf(t, m, "shop").Steps {
		if step.Name == "dbs" {
			return step
		}
	}
	t.Fatalf("no plan for step dbs in %+v", m)
	return manifest.StepPlan{}
}

func TestRDSActionPlanPinsTheDatabasesAndLeavesOutTaggedMembers(t *testing.T) {
	h, task := newRDSHarness(t, []spec.Step{rdsStep("stop")})
	h.rds.AddCluster(rdsfake.ClusterSpec{ID: "orders", Tags: ordersTags, Members: []string{"orders-2"}})
	h.rds.AddInstance(rdsfake.InstanceSpec{ID: "orders-2", Cluster: "orders", Tags: ordersTags})
	h.rds.AddInstance(rdsfake.InstanceSpec{ID: "orders-solo", State: "stopped", Tags: ordersTags})
	h.rds.AddInstance(rdsfake.InstanceSpec{ID: "unrelated", Tags: map[string]string{"Role": "other"}})
	out, m := h.run(t, task)
	if out.State != "succeeded" {
		t.Fatalf("State = %q (%s: %s)", out.State, out.FailureShort, out.FailureDetail)
	}
	plan := rdsStepPlan(t, m)
	wantDatabases := []manifest.PinnedDatabase{
		{ID: "orders", Kind: manifest.DatabaseCluster, Engine: "aurora-postgresql", EngineMode: "provisioned", State: "available", Members: []string{"orders-2"}},
		{ID: "orders-solo", Kind: manifest.DatabaseInstance, Engine: "postgres", State: "stopped"},
	}
	if !reflect.DeepEqual(plan.Databases, wantDatabases) {
		t.Errorf("databases = %+v\nwant %+v", plan.Databases, wantDatabases)
	}
	wantLeftOut := []manifest.LeftOutMember{{ID: "orders-2", Cluster: "orders"}}
	if !reflect.DeepEqual(plan.LeftOut, wantLeftOut) {
		t.Errorf("left out = %+v, want %+v", plan.LeftOut, wantLeftOut)
	}
	if plan.Use != "rds-action" || plan.Do != "stop" || plan.Region != "eu-central-1" || plan.Tags["Role"] != "orders-db" || plan.Tags["Env"] != "dev-02" {
		t.Errorf("plan = %+v", plan)
	}
	for _, name := range []string{"databases found dbs", "database limit dbs", "cluster members dbs", "databases usable dbs", "can be stopped dbs"} {
		if c, ok := check(m, "shop", name); !ok || c.Status != "passed" {
			t.Errorf("%s = %+v, %v; want passed", name, c, ok)
		}
	}
}

func TestRDSActionChecks(t *testing.T) {
	cases := []struct {
		name      string
		do        string
		setup     func(h *rdsHarness)
		checkName string
		status    string
		detail    string
	}{
		{"no database", "stop", func(h *rdsHarness) {},
			"databases found dbs", "failed", "no RDS database in eu-central-1 has the tags Env=dev-02, Role=orders-db"},
		{"denied", "stop", func(h *rdsHarness) {
			h.rds.FailNext("DescribeDBInstances", &smithy.GenericAPIError{Code: "AccessDenied", Message: "denied"})
		}, "databases found dbs", "failed", "rds:DescribeDBInstances failed: AccessDenied"},
		{"denied on clusters", "stop", func(h *rdsHarness) {
			h.rds.FailNext("DescribeDBClusters", &smithy.GenericAPIError{Code: "AccessDenied", Message: "denied"})
		}, "databases found dbs", "failed", "rds:DescribeDBClusters failed: AccessDenied"},
		{"more than a thousand", "stop", func(h *rdsHarness) {
			for i := 0; i < 1001; i++ {
				h.rds.AddInstance(rdsfake.InstanceSpec{ID: fmt.Sprintf("db-%04d", i), Tags: ordersTags})
			}
		}, "database limit dbs", "failed", "more than 1000 databases match, at most 10 are allowed"},
		{"11 databases", "stop", func(h *rdsHarness) {
			for i := 0; i < 11; i++ {
				h.rds.AddInstance(rdsfake.InstanceSpec{ID: fmt.Sprintf("db-%02d", i), Tags: ordersTags})
			}
		}, "database limit dbs", "failed", "11 databases match, at most 10 are allowed"},
		{"10 databases", "stop", func(h *rdsHarness) {
			for i := 0; i < 10; i++ {
				h.rds.AddInstance(rdsfake.InstanceSpec{ID: fmt.Sprintf("db-%02d", i), Tags: ordersTags})
			}
		}, "database limit dbs", "passed", "10 of at most 10"},
		{"untagged cluster member", "stop", func(h *rdsHarness) {
			h.rds.AddCluster(rdsfake.ClusterSpec{ID: "orders", Tags: map[string]string{"Role": "orders-db"}})
			h.rds.AddInstance(rdsfake.InstanceSpec{ID: "orders-1", Cluster: "orders", Tags: ordersTags})
			h.rds.AddInstance(rdsfake.InstanceSpec{ID: "solo", Tags: ordersTags})
		}, "cluster members dbs", "failed", "orders-1 belongs to cluster orders, which does not have the tags: tag the cluster"},
		{"only an untagged cluster member", "stop", func(h *rdsHarness) {
			h.rds.AddCluster(rdsfake.ClusterSpec{ID: "orders", Tags: map[string]string{"Role": "orders-db"}})
			h.rds.AddInstance(rdsfake.InstanceSpec{ID: "orders-1", Cluster: "orders", Tags: ordersTags})
		}, "cluster members dbs", "failed", "orders-1 belongs to cluster orders, which does not have the tags: tag the cluster"},
		{"reboot of a stopped instance", "reboot", func(h *rdsHarness) {
			h.rds.AddInstance(rdsfake.InstanceSpec{ID: "orders-db", State: "stopped", Tags: ordersTags})
		}, "databases usable dbs", "failed", "orders-db is stopped, not available: nothing was rebooted"},
		{"reboot of an available instance", "reboot", func(h *rdsHarness) {
			h.rds.AddInstance(rdsfake.InstanceSpec{ID: "orders-db", Tags: ordersTags})
		}, "instances only dbs", "passed", "every database is an instance"},
		{"reboot of a cluster", "reboot", func(h *rdsHarness) {
			h.rds.AddCluster(rdsfake.ClusterSpec{ID: "orders", Tags: ordersTags})
		}, "instances only dbs", "failed", "orders is a cluster: reboot works on instances only in this version"},
		{"stop of a read replica", "stop", func(h *rdsHarness) {
			h.rds.AddInstance(rdsfake.InstanceSpec{ID: "replica", ReadReplicaOf: "primary", Tags: ordersTags})
		}, "can be stopped dbs", "failed", "replica has read replicas or is one: RDS cannot stop it"},
		{"start of a source of read replicas", "start", func(h *rdsHarness) {
			h.rds.AddInstance(rdsfake.InstanceSpec{ID: "primary", ReadReplicas: []string{"replica"}, Tags: ordersTags})
		}, "can be stopped dbs", "failed", "primary has read replicas or is one: RDS cannot stop it"},
		{"stop of a Multi-AZ DB cluster", "stop", func(h *rdsHarness) {
			h.rds.AddCluster(rdsfake.ClusterSpec{ID: "orders", Engine: "postgres", Tags: ordersTags})
		}, "can be stopped dbs", "failed", "orders is a Multi-AZ DB cluster: RDS cannot stop it"},
		{"stop of an Aurora Serverless v1 cluster", "stop", func(h *rdsHarness) {
			h.rds.AddCluster(rdsfake.ClusterSpec{ID: "orders", Engine: "aurora-mysql", EngineMode: "serverless", Tags: ordersTags})
		}, "can be stopped dbs", "failed", "orders is an Aurora Serverless v1 cluster: RDS cannot stop it"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			h, task := newRDSHarness(t, []spec.Step{rdsStep(tc.do)})
			tc.setup(h)
			_, m := h.run(t, task)
			c, ok := check(m, "shop", tc.checkName)
			if !ok {
				t.Fatalf("no check %q in %+v", tc.checkName, m.Checks)
			}
			if c.Status != tc.status || !strings.Contains(c.Detail, tc.detail) {
				t.Errorf("check = %+v, want %s containing %q", c, tc.status, tc.detail)
			}
		})
	}
}

func TestRDSActionCheckNamesEndWithTheStepName(t *testing.T) {
	h, task := newRDSHarness(t, []spec.Step{rdsStep("reboot")})
	h.rds.AddCluster(rdsfake.ClusterSpec{ID: "orders", Tags: ordersTags})
	_, m := h.run(t, task)
	for _, name := range []string{"databases found dbs", "database limit dbs", "cluster members dbs", "databases usable dbs", "instances only dbs"} {
		if _, ok := check(m, "shop", name); !ok {
			t.Errorf("no check %q in %+v", name, m.Checks)
		}
	}
}
