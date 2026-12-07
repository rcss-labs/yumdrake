package resolve_test

import (
	"context"
	"strings"
	"testing"

	"github.com/aws/aws-sdk-go-v2/aws"
	ecstypes "github.com/aws/aws-sdk-go-v2/service/ecs/types"
	"github.com/aws/smithy-go"

	"github.com/rcss-labs/yumdrake/internal/queue"
	"github.com/rcss-labs/yumdrake/internal/spec"
)

func runInStep() spec.Step {
	step := runCodeStep()
	step.RunIn = "ai-use1"
	return step
}

// withRunLocation gives the run's account the location name in the inventory
// snapshot (region us-east-1, cluster ai-cluster) and makes the cluster exist.
func withRunLocation(h *frontendHarness, name string) {
	base := h.deps.Inventory
	h.deps.Inventory = func(ctx context.Context, id int64) (spec.Inventory, error) {
		inv, err := base(ctx, id)
		inv.RunLocations = map[string]map[string]spec.RunLocation{account: {name: {
			Region: "us-east-1", Cluster: "ai-cluster", Subnets: []string{"subnet-1"}, SecurityGroups: []string{"sg-1"},
			ExecutionRole: "arn:aws:iam::" + account + ":role/ai-exec", LogGroup: "/ai/run-code",
		}}}
		return inv, err
	}
	h.aws.clusters = map[string]ecstypes.Cluster{"ai-cluster": {ClusterName: aws.String("ai-cluster"), Status: aws.String("ACTIVE")}}
}

// runInHarness plans step with the location ai-use1; signedIn returns the
// account and region of each sign-in the plan asked for.
func runInHarness(t *testing.T, step spec.Step) (*frontendHarness, queue.Claimed, func() []string) {
	t.Helper()
	h, task := newFrontendHarness(t, []spec.Step{step})
	withRunLocation(h, "ai-use1")
	signedIn := []string{}
	signIn := h.deps.AWS
	h.deps.AWS = func(ctx context.Context, accountID, region, session string) (aws.Config, error) {
		signedIn = append(signedIn, accountID+" "+region)
		return signIn(ctx, accountID, region, session)
	}
	return h, task, func() []string { return signedIn }
}

func TestPlanShowsRunLocation(t *testing.T) {
	h, task, signedIn := runInHarness(t, runInStep())
	out, m := h.run(t, task)
	if out.State != "succeeded" {
		t.Fatalf("State = %q (%s: %s)", out.State, out.FailureShort, out.FailureDetail)
	}
	c, ok := check(m, "site", "run location is usable build")
	if !ok || c.Status != "passed" {
		t.Fatalf("check %+v (%v)", c, ok)
	}
	for _, want := range []string{account, `"ai-use1"`, "us-east-1", "ai-cluster"} {
		if !strings.Contains(c.Detail, want) {
			t.Errorf("the check does not say %s: %q", want, c.Detail)
		}
	}
	if got := signedIn(); len(got) != 1 || got[0] != account+" us-east-1" {
		t.Errorf("the plan signed in as %v, want the deployment role of the account in the location's region", got)
	}
}

func TestPlanRunLocationUsable(t *testing.T) {
	t.Run("a cluster the role cannot describe fails the check with the AWS error code", func(t *testing.T) {
		h, task, _ := runInHarness(t, runInStep())
		h.aws.clustersErr = &smithy.GenericAPIError{Code: "AccessDeniedException", Message: "secret detail arn:aws:iam::1:role/x"}
		out, m := h.run(t, task)
		c, ok := check(m, "site", "run location is usable build")
		if out.State != "failed" || !ok || c.Status != "failed" || !strings.Contains(c.Detail, "AccessDeniedException") {
			t.Fatalf("state %q, check %+v (%v)", out.State, c, ok)
		}
		if strings.Contains(c.Detail, "secret detail") {
			t.Errorf("AWS's message text is in the check: %q", c.Detail)
		}
	})
	t.Run("a cluster that does not exist fails it", func(t *testing.T) {
		h, task, _ := runInHarness(t, runInStep())
		h.aws.clusters = nil
		out, m := h.run(t, task)
		c, _ := check(m, "site", "run location is usable build")
		if out.State != "failed" || c.Status != "failed" || !strings.Contains(c.Detail, "ai-cluster") {
			t.Fatalf("state %q, check %+v", out.State, c)
		}
	})
	t.Run("the runner's own run-code settings are not needed", func(t *testing.T) {
		h, task, _ := runInHarness(t, runInStep())
		h.deps.RunCodeMissing = []string{"YUMDRAKE_RUN_CODE_CLUSTER", "AWS_REGION"}
		out, m := h.run(t, task)
		if out.State != "succeeded" {
			t.Fatalf("State = %q (%s: %s)", out.State, out.FailureShort, out.FailureDetail)
		}
		if _, ok := check(m, "site", "run-code is configured"); ok {
			t.Error("the own-account check was asked of a run_in step")
		}
	})
	t.Run("a step without run_in is still asked for them", func(t *testing.T) {
		h, task, _ := runInHarness(t, runCodeStep())
		h.deps.RunCodeMissing = []string{"YUMDRAKE_RUN_CODE_CLUSTER"}
		_, m := h.run(t, task)
		if c, ok := check(m, "site", "run-code is configured"); !ok || c.Status != "failed" {
			t.Errorf("check %+v (%v)", c, ok)
		}
		if _, ok := check(m, "site", "run location is usable build"); ok {
			t.Error("a location check was added to a step without run_in")
		}
	})
	t.Run("the workspace is still needed", func(t *testing.T) {
		h, task, _ := runInHarness(t, runInStep())
		h.deps.WorkspaceBucket = ""
		out, m := h.run(t, task)
		if c, ok := check(m, "site", "workspace configured"); out.State != "failed" || !ok || c.Status != "failed" {
			t.Errorf("state %q, check %+v (%v)", out.State, c, ok)
		}
	})
}
