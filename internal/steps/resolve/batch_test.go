package resolve_test

import (
	"context"
	"testing"
	"time"

	"github.com/rcss-labs/yumdrake/internal/spec"
)

func TestTheBatchOfAStepIsPinnedInThePlan(t *testing.T) {
	h := newHarness()
	inv := inventory()
	web := inv.Services["web"]
	env := web.Environments["prod-1"]
	env.Logs = &spec.LogsBlock{Group: "/yumdrake/web", Region: "eu-central-1"}
	web.Environments["prod-1"] = env
	h.deps.Inventory = func(context.Context, int64) (spec.Inventory, error) { return inv, nil }

	step := spec.Step{Pattern: "?ERROR {service}", Max: "5", Watch: time.Minute, Batch: &spec.Batch{Size: 2, Wait: 90 * time.Second}}
	out, m := h.run(t, withLogCheck(t, claimed(t, "prod", selectionOf("ops")), step))
	if out.State != "succeeded" {
		t.Fatalf("State = %q (%s %s)", out.State, out.FailureShort, out.FailureDetail)
	}
	plan := serviceOf(t, m, "web").Steps[0]
	if plan.Batch == nil || plan.Batch.Size != 2 || plan.Batch.Wait != 90*time.Second {
		t.Fatalf("plan batch = %+v, want size 2, wait 1m30s", plan.Batch)
	}
}
