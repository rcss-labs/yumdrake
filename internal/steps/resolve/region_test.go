package resolve_test

import (
	"context"
	"testing"

	"github.com/rcss-labs/yumdrake/internal/spec"
)

func TestAPlanWhoseBucketRegionCannotBeFoundFailsTheCheckInsteadOfGuessing(t *testing.T) {
	h, task := newFrontendHarness(t, []spec.Step{getStep("s3://builds/{version}/site.zip", "")})
	h.deps.BucketRegion = func(context.Context, string) string { return "" }
	out, m := h.run(t, task)
	c, _ := check(m, "site", "source readable pull")
	if out.State != "failed" || c.Status != "failed" || c.Detail != "could not find the region of bucket builds" {
		t.Errorf("state %q, check %+v", out.State, c)
	}
	if calls := h.world.callsBy(account); len(calls) != 0 {
		t.Errorf("S3 was called: %v", calls)
	}
}
