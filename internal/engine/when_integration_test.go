//go:build integration

package engine

import (
	"encoding/json"
	"reflect"
	"testing"

	"github.com/rcss-labs/yumdrake/internal/spec"
)

func TestARunStoresTheStepsItSkipped(t *testing.T) {
	h := newHarness(t, harnessOptions{steps: []spec.Step{
		{Name: "config", Use: "copy-config", Group: "g"},
		{Name: "invalidate-cdn", Use: "ecs-restart", Group: "g", When: `{label} == "prod"`},
	}})
	run := h.create(h.starter, false, "s1", "s2")
	var got []SkippedStep
	if err := json.Unmarshal(h.run(run.ID).SkippedSteps, &got); err != nil {
		t.Fatal(err)
	}
	want := []SkippedStep{{Step: "invalidate-cdn", Services: []string{"s1", "s2"}, Reason: `{label} == "prod", and {label} is "dev"`}}
	if !reflect.DeepEqual(got, want) {
		t.Errorf("skipped steps = %+v, want %+v", got, want)
	}

	// A job without a when stores an empty list.
	plain := newHarness(t, harnessOptions{})
	if string(plain.run(plain.create(plain.starter, false, "s1").ID).SkippedSteps) != "[]" {
		t.Error("a run without skipped steps must hold []")
	}
}

// Review focus 3: a service-scoped need on a step that has no leg for this
// service (its when is false there) must not hold the dependent leg back.
func TestServiceScopedNeedOnAStepSkippedForOneServiceStartsTheDependentLeg(t *testing.T) {
	h := newHarness(t, harnessOptions{steps: []spec.Step{
		{Name: "publish", Use: "ecs-deploy", Group: "g", When: `{service} == "s1"`},
		{Name: "invalidate", Use: "ecs-restart", Group: "g", Needs: []spec.Need{{Step: "publish", Scope: "service"}}},
	}})
	run := h.running("s1", "s2")
	h.pastRevalidation(run.ID)

	// s2 has no publish leg, so its invalidate leg starts at once; s1's waits for publish.
	if got := h.stepLeg(run.ID, "invalidate", "s2").State; got != "queued" {
		t.Errorf("invalidate for s2 is %q, want queued", got)
	}
	if got := h.stepLeg(run.ID, "invalidate", "s1").State; got != "pending" {
		t.Errorf("invalidate for s1 is %q, want pending until publish ends", got)
	}
	h.setLeg(h.stepLeg(run.ID, "publish", "s1").ID, "succeeded")
	h.advance(run.ID)
	if got := h.stepLeg(run.ID, "invalidate", "s1").State; got != "queued" {
		t.Errorf("invalidate for s1 is %q, want queued once publish succeeded", got)
	}
}
