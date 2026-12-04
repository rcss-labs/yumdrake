package resolve_test

import (
	"context"
	"strings"
	"testing"

	"github.com/rcss-labs/yumdrake/internal/spec"
)

// withHealthBlock gives the "site" service of the frontend harness a health
// block in prod-1.
func withHealthBlock(h *frontendHarness, block *spec.HealthBlock) {
	inv := inventory()
	inv.Services["site"] = spec.Service{Name: "site", Environments: map[string]spec.ServiceEnv{"prod-1": {
		Vars:   map[string]string{"bucket": "site-bucket", "dist": "E1"},
		Health: block,
	}}}
	h.deps.Inventory = func(context.Context, int64) (spec.Inventory, error) { return inv, nil }
}

func TestAHealthStepIsPlannedWithTheBlocksFilledInURLStatusAndText(t *testing.T) {
	h, task := newFrontendHarness(t, []spec.Step{{Name: "check", Use: "verify", Group: "site", Health: true}})
	withHealthBlock(h, &spec.HealthBlock{URL: "https://{bucket}.{env}.example.com/health", ExpectStatus: 204, ExpectText: `"ok"`})
	out, m := h.run(t, task)
	if out.State != "succeeded" {
		t.Fatalf("State = %q (%s: %s)", out.State, out.FailureShort, out.FailureDetail)
	}
	steps := serviceOf(t, m, "site").Steps
	if len(steps) != 1 {
		t.Fatalf("steps = %+v", steps)
	}
	got := steps[0]
	if got.URL != "https://site-bucket.prod-1.example.com/health" || got.ExpectStatus != 204 || got.ExpectText != `"ok"` || !got.Health {
		t.Errorf("plan = %+v", got)
	}
	for _, call := range []string{"ecs:DescribeServices", "ecr:DescribeImages"} {
		if h.aws.callCount(call) != 0 {
			t.Errorf("%s was called for a service without ECS fields", call)
		}
	}
}

func TestAHealthStepsOwnStatusAndTextWinOverTheBlocks(t *testing.T) {
	h, task := newFrontendHarness(t, []spec.Step{{Name: "check", Use: "verify", Group: "site", Health: true, ExpectStatus: 201, ExpectText: "up"}})
	withHealthBlock(h, &spec.HealthBlock{URL: "https://x.example.com/", ExpectStatus: 204, ExpectText: "block"})
	out, m := h.run(t, task)
	if out.State != "succeeded" {
		t.Fatalf("State = %q (%s)", out.State, out.FailureDetail)
	}
	if got := serviceOf(t, m, "site").Steps[0]; got.ExpectStatus != 201 || got.ExpectText != "up" {
		t.Errorf("plan = %+v", got)
	}
}

func TestAHealthStepForAServiceWithoutTheBlockIsNotPlanned(t *testing.T) {
	h, task := newFrontendHarness(t, []spec.Step{{Name: "check", Use: "verify", Group: "site", Health: true}})
	withHealthBlock(h, nil)
	out, m := h.run(t, task)
	if out.State != "succeeded" {
		t.Fatalf("State = %q (%s)", out.State, out.FailureDetail)
	}
	if steps := serviceOf(t, m, "site").Steps; len(steps) != 0 {
		t.Errorf("steps = %+v, want none", steps)
	}
}

func TestAHealthStepSkippedByWhenReadsNothing(t *testing.T) {
	h, task := newFrontendHarness(t, []spec.Step{{Name: "check", Use: "verify", Group: "site", Health: true, When: `{label} == "dev"`}})
	// A block that could not be filled in: a planned step would fail on it.
	withHealthBlock(h, &spec.HealthBlock{URL: "https://{nope}.example.com/"})
	out, m := h.run(t, task)
	if out.State != "succeeded" {
		t.Fatalf("State = %q (%s)", out.State, out.FailureDetail)
	}
	if steps := serviceOf(t, m, "site").Steps; len(steps) != 0 {
		t.Errorf("steps = %+v, want none", steps)
	}
}

func TestAHealthBlockURLGetsTheChecksOfAStepURL(t *testing.T) {
	for name, url := range map[string]string{
		"unknown placeholder":   "https://{nope}.example.com/",
		"not an address filled": "{bucket}",
	} {
		t.Run(name, func(t *testing.T) {
			h, task := newFrontendHarness(t, []spec.Step{{Name: "check", Use: "verify", Group: "site", Health: true}})
			withHealthBlock(h, &spec.HealthBlock{URL: url})
			out, m := h.run(t, task)
			if out.State != "failed" {
				t.Fatalf("State = %q, want failed", out.State)
			}
			c, found := check(m, "site", "placeholders check")
			if !found || c.Status != "failed" || !strings.Contains(c.Detail, "{nope}") && !strings.Contains(c.Detail, "http") {
				t.Errorf("check = %+v, %v", c, found)
			}
		})
	}
}
