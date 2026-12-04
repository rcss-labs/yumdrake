//go:build integration

package engine

import (
	"context"
	"encoding/json"
	"errors"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/rcss-labs/yumdrake/internal/spec"
	"github.com/rcss-labs/yumdrake/internal/store"
)

func inputsHarness(t *testing.T) *harness {
	t.Helper()
	four, zero, twenty := "4", 0, 20
	no := "false"
	return newHarness(t, harnessOptions{
		inputs: []spec.Input{
			{Name: "workers", Type: spec.InputInteger, Title: "workers", Default: &four, Min: &zero, Max: &twenty},
			{Name: "clear_cdn", Type: spec.InputBoolean, Title: "clear_cdn", Default: &no},
			{Name: "reason", Type: spec.InputText, Title: "reason", Required: true, MaxLength: 100},
			{Name: "address", Type: spec.InputText, Title: "address", MaxLength: 100},
		},
		steps: []spec.Step{
			{Name: "deploy", Use: "ecs-deploy", Group: "g"},
			{Name: "invalidate", Use: "ecs-restart", Group: "g", When: `{input.clear_cdn} == "true"`},
		},
	})
}

func (h *harness) createWithInputs(inputs map[string]string, services ...string) (store.Run, error) {
	h.t.Helper()
	return h.eng.CreateWithInputs(context.Background(), h.starter, h.sourceID, testEnvironment, selection(services...), inputs, "web", false)
}

func (h *harness) runInputs(id int64) map[string]string {
	h.t.Helper()
	var got map[string]string
	if err := json.Unmarshal(h.run(id).Inputs, &got); err != nil {
		h.t.Fatalf("decode the inputs of run %d: %v", id, err)
	}
	return got
}

func TestARunStoresItsFinalInputsAndPlansWithThem(t *testing.T) {
	h := inputsHarness(t)
	run, err := h.createWithInputs(map[string]string{"reason": "why not", "clear_cdn": "true"}, "s1")
	if err != nil {
		t.Fatalf("CreateWithInputs: %v", err)
	}
	want := map[string]string{"workers": "4", "clear_cdn": "true", "reason": "why not", "address": ""}
	if got := h.runInputs(run.ID); !reflect.DeepEqual(got, want) {
		t.Errorf("stored inputs = %v, want %v (defaults filled in)", got, want)
	}
	if got := string(h.run(run.ID).SkippedSteps); got != "[]" {
		t.Errorf("skipped = %s, want none: clear_cdn is true", got)
	}
	var audited store.AuditEntry
	for _, entry := range h.audits("run.create") {
		audited = entry
	}
	var detail struct{ Inputs map[string]string }
	if err := json.Unmarshal(audited.Detail, &detail); err != nil || !reflect.DeepEqual(detail.Inputs, want) {
		t.Errorf("run.create detail = %s (%v), want the inputs %v", audited.Detail, err, want)
	}

	off, err := h.createWithInputs(map[string]string{"reason": "r"}, "s1")
	if err != nil {
		t.Fatalf("CreateWithInputs: %v", err)
	}
	var skipped []SkippedStep
	if err := json.Unmarshal(h.run(off.ID).SkippedSteps, &skipped); err != nil || len(skipped) != 1 || skipped[0].Step != "invalidate" {
		t.Errorf("skipped = %s (%v), want invalidate skipped by the default false", h.run(off.ID).SkippedSteps, err)
	}
}

func TestBadInputsRefuseTheRunAndStoreNothing(t *testing.T) {
	h := inputsHarness(t)
	cases := []struct {
		name   string
		inputs map[string]string
		want   string
	}{
		{"required missing", map[string]string{}, `input "reason" is required`},
		{"unknown", map[string]string{"reason": "r", "nope": "1"}, `input "nope" is not an input of this job`},
		{"out of range", map[string]string{"reason": "r", "workers": "99"}, `input "workers" is 99, must be between 0 and 20`},
		{"brace", map[string]string{"reason": "{run}"}, `input "reason" must not contain braces`},
		{"two at once", map[string]string{"workers": "x", "clear_cdn": "maybe"}, `input "clear_cdn" must be true or false`},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			_, err := h.createWithInputs(tc.inputs, "s1")
			var inputs *InputsError
			if !errors.As(err, &inputs) || !strings.Contains(inputs.Error(), tc.want) {
				t.Fatalf("err = %v, want an InputsError containing %q", err, tc.want)
			}
			if got := h.runCount(); got != 0 {
				t.Errorf("%d runs stored after a refusal", got)
			}
		})
	}
}

func TestAFieldFilledFromAnInputIsCheckedBeforeAnythingIsStored(t *testing.T) {
	h := newHarness(t, harnessOptions{
		inputs: []spec.Input{{Name: "address", Type: spec.InputText, Title: "address", Required: true, MaxLength: 100}},
		steps:  []spec.Step{{Name: "deploy", Use: "ecs-deploy", Group: "g"}, {Name: "check", Use: "verify", Group: "g", URL: "{input.address}"}},
	})
	_, err := h.createWithInputs(map[string]string{"address": "not a url"}, "s1")
	var selectionErr *SelectionError
	if !errors.As(err, &selectionErr) || !strings.Contains(selectionErr.Error(), `step "check"`) || !strings.Contains(selectionErr.Error(), "is not an http or https address once the placeholders are filled in") {
		t.Fatalf("err = %v, want the step and field named", err)
	}
	if got := h.runCount(); got != 0 {
		t.Errorf("%d runs stored", got)
	}
	if _, err := h.createWithInputs(map[string]string{"address": "https://example.com"}, "s1"); err != nil {
		t.Errorf("a good address: %v", err)
	}
}

func TestAJobWithoutInputsRunsAsBefore(t *testing.T) {
	h := newHarness(t, harnessOptions{})
	run := h.create(h.starter, false, "s1")
	if string(h.run(run.ID).Inputs) != "{}" {
		t.Errorf("inputs = %s, want {}", h.run(run.ID).Inputs)
	}
	if _, err := h.createWithInputs(map[string]string{"x": "1"}, "s1"); err == nil {
		t.Error("a job without inputs refuses an input")
	}
}

func TestRerunReusesTheInputsAndChecksThemAgain(t *testing.T) {
	h := inputsHarness(t)
	ctx := context.Background()
	source, err := h.createWithInputs(map[string]string{"reason": "first", "workers": "7"}, "s1")
	if err != nil {
		t.Fatalf("CreateWithInputs: %v", err)
	}
	h.advance(source.ID)
	h.resolved(source.ID)
	h.advance(source.ID)
	h.endRun(source.ID, "partially_succeeded")
	h.setLeg(h.stepLeg(source.ID, "deploy", "s1").ID, "failed")

	rerun, err := h.eng.CreateRerun(ctx, h.starter, source.ID, "web", false)
	if err != nil {
		t.Fatalf("CreateRerun: %v", err)
	}
	if got, want := h.runInputs(rerun.ID), h.runInputs(source.ID); !reflect.DeepEqual(got, want) || got["workers"] != "7" {
		t.Errorf("rerun inputs = %v, want the source's %v", got, want)
	}

	// The job has since gained a required input: the stored inputs no longer fit.
	gained := h.job
	gained.Inputs = append(append([]spec.Input(nil), gained.Inputs...), spec.Input{Name: "ticket", Type: spec.InputText, Title: "ticket", Required: true, MaxLength: 20})
	if err := store.SaveJobGood(ctx, h.pool, h.sourceID, mustJSON(t, gained), "", gained.ID, gained.Title, "jobcommit2", h.clock.Now()); err != nil {
		t.Fatalf("SaveJobGood: %v", err)
	}
	_, err = h.eng.CreateRerun(ctx, h.starter, source.ID, "web", false)
	var inputsErr *InputsError
	if !errors.As(err, &inputsErr) || !strings.Contains(inputsErr.Error(), `input "ticket" is required`) {
		t.Fatalf("CreateRerun after the job gained an input = %v, want it refused naming ticket", err)
	}
}

func (h *harness) saveJob(job spec.Job, commit string) {
	h.t.Helper()
	if err := store.SaveJobGood(context.Background(), h.pool, h.sourceID, mustJSON(h.t, job), "", job.ID, job.Title, commit, h.clock.Now()); err != nil {
		h.t.Fatalf("SaveJobGood: %v", err)
	}
}

func TestAScheduleKeepsItsInputsAndFiresWithThem(t *testing.T) {
	h := inputsHarness(t)
	s := h.saveSchedule(h.starter, "Nightly", time.Minute, func(s *store.Schedule) {
		s.Inputs = []byte(`{"reason":"nightly","workers":"9"}`)
	})
	final, err := h.eng.CheckSchedulableWithInputs(context.Background(), h.starter, h.sourceID, testEnvironment, selection("s1"), map[string]string{"reason": "x"})
	if err != nil {
		t.Fatalf("CheckSchedulableWithInputs: %v", err)
	}
	if want := map[string]string{"workers": "4", "clear_cdn": "false", "reason": "x", "address": ""}; !reflect.DeepEqual(final, want) {
		t.Errorf("final values = %v, want the defaults filled in: %v", final, want)
	}
	var inputsErr *InputsError
	if _, err := h.eng.CheckSchedulableWithInputs(context.Background(), h.starter, h.sourceID, testEnvironment, selection("s1"), nil); !errors.As(err, &inputsErr) {
		t.Errorf("a schedule without the required reason: %v, want an InputsError", err)
	}

	h.fire()
	firings := h.firings(s.ID)
	if len(firings) != 1 || firings[0].Outcome != "created" || firings[0].RunID == nil {
		t.Fatalf("firings = %+v, want a created run", firings)
	}
	want := map[string]string{"workers": "9", "clear_cdn": "false", "reason": "nightly", "address": ""}
	if got := h.runInputs(*firings[0].RunID); !reflect.DeepEqual(got, want) {
		t.Errorf("scheduled run inputs = %v, want %v", got, want)
	}
}

// Review focus 5: not run with an empty value, refused with the reason.
func TestAScheduleWhoseJobGainedARequiredInputIsRefused(t *testing.T) {
	h := inputsHarness(t)
	s := h.saveSchedule(h.starter, "Nightly", time.Minute, func(s *store.Schedule) { s.Inputs = []byte(`{"reason":"nightly"}`) })
	gained := h.job
	gained.Inputs = append(append([]spec.Input(nil), gained.Inputs...), spec.Input{Name: "ticket", Type: spec.InputText, Title: "ticket", Required: true, MaxLength: 20})
	h.saveJob(gained, "jobcommit2")

	h.fire()
	h.expectRefused(s, `the inputs are no longer valid: input "ticket" is required`)
}

func TestARestoreTakesNoInputs(t *testing.T) {
	h := newHarness(t, harnessOptions{})
	restore := h.plannedRestore()
	if string(h.run(restore.ID).Inputs) != "{}" {
		t.Errorf("restore inputs = %s, want {}", h.run(restore.ID).Inputs)
	}
}
