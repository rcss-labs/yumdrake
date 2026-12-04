//go:build integration

package engine

import (
	"context"
	"strconv"
	"strings"
	"testing"

	"github.com/rcss-labs/yumdrake/internal/manifest"
	"github.com/rcss-labs/yumdrake/internal/spec"
)

// outputsParentSteps is a run-job step and a message, for every service of the
// group, that needs it and reads its fixed outputs.
func outputsParentSteps() []spec.Step {
	return []spec.Step{
		{Name: "deploy", Use: "ecs-deploy", Group: "g"},
		runJobChildStep("child"),
		{Name: "tell", Use: "slack-message", Group: "g", Channel: messageChannel,
			Text:  "child run {steps.child.run} {steps.child.result} for {service}",
			Needs: []spec.Need{{Step: "child", Scope: "step"}}},
	}
}

// startedWithMessages creates a run for the services whose plan keeps the
// placeholders of the message, starts it and lets its run-job step start the
// child.
func (h *harness) startedWithMessages(services ...string) (parentID, childID int64) {
	h.t.Helper()
	h.connectSlack()
	h.addJob(childJob("child", "s5", "s6"), h.folderID)
	run := h.create(h.starter, false, services...)
	h.advance(run.ID)
	h.resolvedWithTree(run.ID, func(m *manifest.Manifest) {
		m.Services = nil
		for _, name := range services {
			m.Services = append(m.Services, manifest.Service{
				Name: name, Version: "1.0", ImageDigest: "sha256:aaaa",
				Steps: []manifest.StepPlan{{Name: "tell", Use: "slack-message", Channel: messageChannel,
					Text: "child run {steps.child.run} {steps.child.result} for " + name, FillIn: []string{"text"}}},
			})
		}
	})
	h.advance(run.ID)
	h.expectState(run.ID, "planned")
	if err := h.eng.Start(context.Background(), h.starter, run.ID); err != nil {
		h.t.Fatalf("Start: %v", err)
	}
	h.pastRevalidation(run.ID)
	for _, service := range services {
		h.setLeg(h.stepLeg(run.ID, "deploy", service).ID, "succeeded")
	}
	h.advance(run.ID)
	return run.ID, h.onlyChild(run.ID).ID
}

func TestRunJobOutputsAreReadByTheMessageOfEachService(t *testing.T) {
	h := newHarness(t, harnessOptions{steps: outputsParentSteps()})
	parentID, childID := h.startedWithMessages("s1", "s2")
	h.finishChild(childID, "succeeded")
	h.advance(parentID)
	h.advance(parentID)

	want := "child run " + strconv.FormatInt(childID, 10) + " succeeded for "
	got := map[string]bool{}
	for _, m := range messagesOf(h, parentID) {
		got[strings.SplitN(m.Text, "\n", 2)[0]] = true
	}
	for _, service := range []string{"s1", "s2"} {
		if !got[want+service] {
			t.Errorf("no message %q for %s among %v: the reader of each service gets the one value of the run", want+service, service, got)
		}
		if leg := h.stepLeg(parentID, "tell", service); leg.State != "succeeded" {
			t.Errorf("tell leg of %s is %s %q", service, leg.State, leg.FailureShort)
		}
	}
}

// The message is posted in the very advance that settles the run-job leg: the
// leg's outputs are stored before it is.
func TestRunJobOutputsAreReadByAMessageInTheAdvanceThatSettlesTheLeg(t *testing.T) {
	h := newHarness(t, harnessOptions{steps: outputsParentSteps()})
	parentID, childID := h.startedWithMessages("s1")
	h.finishChild(childID, "succeeded")
	h.advance(parentID)

	want := "child run " + strconv.FormatInt(childID, 10) + " succeeded for s1"
	messages := messagesOf(h, parentID)
	if len(messages) != 1 || !strings.HasPrefix(messages[0].Text, want) {
		t.Errorf("messages = %+v, want one starting %q", messages, want)
	}
}
