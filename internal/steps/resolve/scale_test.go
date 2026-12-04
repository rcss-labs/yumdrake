package resolve_test

import (
	"testing"

	"github.com/rcss-labs/yumdrake/internal/engine"
	"github.com/rcss-labs/yumdrake/internal/queue"
	"github.com/rcss-labs/yumdrake/internal/spec"
)

// withScaleStep gives the run a job with one ecs-scale step on group "sized".
func withScaleStep(t *testing.T, task queue.Claimed, min, max, desired string) queue.Claimed {
	t.Helper()
	job := spec.Job{
		ID:     testJobID,
		Groups: []spec.Group{{ID: "sized", Services: []string{"web", "api"}}},
		Steps:  []spec.Step{{Name: "size", Use: "ecs-scale", Group: "sized", Min: min, Max: max, Desired: desired}},
	}
	task.Run.JobSnapshot = mustJSON(t, job)
	return task
}

func scaleSelection() engine.Selection { return selectionOf("sized") }

func TestScalePlanPinsTheSizesAndShowsWhatTheServiceHasNow(t *testing.T) {
	h := newHarness()
	h.aws.setService("web", 3, 3, "")
	h.aws.setScalable("web", 2, 10)
	out, m := h.run(t, withScaleStep(t, claimed(t, "prod", scaleSelection()), "1", "", "6"))
	if out.State != "succeeded" {
		t.Fatalf("State = %q (%s %s)", out.State, out.FailureShort, out.FailureDetail)
	}
	web := serviceOf(t, m, "web")
	if len(web.Steps) != 1 || web.Steps[0].Use != "ecs-scale" || web.Steps[0].Set == nil {
		t.Fatalf("steps = %+v", web.Steps)
	}
	set := web.Steps[0].Set
	if set.Min == nil || *set.Min != 1 || set.Max != nil || set.Desired == nil || *set.Desired != 6 {
		t.Errorf("set = %+v", set)
	}
	if web.DesiredCount == nil || *web.DesiredCount != 3 || web.Scaling == nil || web.Scaling.Min != 2 || web.Scaling.Max != 10 {
		t.Errorf("what the plan saw: desired %v, scaling %+v", web.DesiredCount, web.Scaling)
	}
	if c, ok := check(m, "web", "scale applies size"); !ok || c.Status != "passed" {
		t.Errorf("check = %+v, %v", c, ok)
	}
}

func TestScalePlanChecks(t *testing.T) {
	cases := []struct {
		name               string
		desired            int32
		scalable           bool
		tag                string
		min, max, want     string
		status, detailPart string
	}{
		{"fits", 3, true, "", "", "", "5", "passed", ""},
		{"desired above the current max", 3, true, "", "", "", "12", "failed", "desired 12 is outside the auto scaling range 2 to 10"},
		{"desired below the current min", 3, true, "", "", "", "1", "failed", "desired 1 is outside the auto scaling range 2 to 10"},
		{"a new max that makes room", 3, true, "", "", "20", "12", "passed", ""},
		{"a new min above the current count", 3, true, "", "5", "", "", "failed", "desired 3 is outside the auto scaling range 5 to 10"},
		{"bounds on a service without auto scaling", 3, false, "", "1", "", "", "failed", `service "web" has no auto scaling, so min and max cannot be set`},
		{"only the count without auto scaling", 3, false, "", "", "", "9", "passed", ""},
		// Review focus 4: nothing is changed and the plan refuses it.
		{"a service that ecs-shutdown stopped", 0, true, savedTag, "", "", "4", "failed", `service "web" was stopped by ecs-shutdown; use ecs-resume to start it`},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			h := newHarness()
			h.aws.setService("web", tc.desired, tc.desired, tc.tag)
			if tc.scalable {
				h.aws.setScalable("web", 2, 10)
			}
			out, m := h.run(t, withScaleStep(t, claimed(t, "prod", scaleSelection()), tc.min, tc.max, tc.want))
			c, ok := check(m, "web", "scale applies size")
			if !ok || c.Status != tc.status || (tc.detailPart != "" && c.Detail != tc.detailPart) {
				t.Fatalf("check = %+v (%v), want %s %q", c, ok, tc.status, tc.detailPart)
			}
			if (tc.status == "failed") != (out.State == "failed") {
				t.Errorf("State = %q", out.State)
			}
		})
	}
}

func TestScalePlanReadsNothingWhenNoStepScales(t *testing.T) {
	h := newHarness()
	h.run(t, withSteps(t, claimed(t, "prod", selectionOf("ops")), 0))
	if h.aws.callCount("aas:DescribeScalableTargets") != 0 {
		t.Errorf("calls: %v", h.aws.calls)
	}
}
