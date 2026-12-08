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
