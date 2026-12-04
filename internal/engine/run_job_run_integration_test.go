//go:build integration

package engine

import (
	"context"
	"encoding/json"
	"errors"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/rcss-labs/yumdrake/internal/manifest"
	"github.com/rcss-labs/yumdrake/internal/spec"
	"github.com/rcss-labs/yumdrake/internal/store"
)

// resolvedWithTree settles the resolve leg with a plan that holds the plan of
// each job the run's tree starts, as the runner's resolve does.
func (h *harness) resolvedWithTree(runID int64, shape ...func(*manifest.Manifest)) {
	h.t.Helper()
	m := sampleManifest(runID)
	for _, change := range shape {
		change(&m)
	}
	m.Children = h.childPlans(h.treeOf(runID))
	m.ID = manifest.Identity(m)
	h.settleResolve(runID, "succeeded", m)
}

// childPlans is the plan of each job of a tree, with the plans of the jobs they
// start inside them. h.childShape, when set, changes each plan before it is
// pinned.
func (h *harness) childPlans(tree []PlannedChild) []manifest.ChildPlan {
	var plans []manifest.ChildPlan
	for _, child := range tree {
		cm := manifest.Manifest{
			Environment: testEnvironment, Label: testLabel, AWSAccount: testAWSAccount, InventoryCommit: "inv-commit", JobCommit: "job-commit-child",
			Checks: []manifest.Check{},
		}
		for _, group := range child.Selection {
			for name := range group.Services {
				cm.Services = append(cm.Services, manifest.Service{Name: name, Group: "g", Version: group.Version, ImageDigest: "sha256:cccc", ECSService: "arn:aws:ecs:eu-west-1:1:service/c/" + name,
					PreviousTaskDefinition: taskDefinitionOf(name, 1), PreviousVersion: "0.9",
					Config: []manifest.ConfigItem{{Kind: "toml", Name: "app", Destination: "s3://cfg/staging/" + name + ".toml", SHA256: "child-new", ArtifactKey: "child-" + name + "-new",
						PreviousExists: true, PreviousSHA256: "planned-" + name, PreviousArtifactKey: "planned-" + name + "-copy", Change: "changed"}}})
			}
		}
		cm.Children = h.childPlans(child.Children)
		if h.childShape != nil {
			h.childShape(child.Job, &cm)
		}
		cm.ID = manifest.Identity(cm)
		plans = append(plans, manifest.ChildPlan{Step: child.Step, Job: child.Job, Manifest: cm})
	}
	return plans
}

// parentWithChild registers the child job, creates the parent for s1 and moves
// it to running, past its revalidation, with the deploy leg still to run.
func (h *harness) parentWithChild(child spec.Job, registered ...bool) store.Run {
	h.t.Helper()
	if len(registered) == 0 {
		h.addJob(child, h.folderID)
	}
	run := h.create(h.starter, false, "s1")
	h.advance(run.ID)
	h.resolvedWithTree(run.ID)
	h.advance(run.ID)
	h.expectState(run.ID, "planned")
	if err := h.eng.Start(context.Background(), h.starter, run.ID); err != nil {
		h.t.Fatalf("Start: %v", err)
	}
	if h.run(run.ID).State == "waiting_approval" {
		if err := h.eng.Approve(context.Background(), h.approver, run.ID, h.run(run.ID).ManifestID, ""); err != nil {
			h.t.Fatalf("Approve: %v", err)
		}
		h.advance(run.ID)
	}
	h.expectState(run.ID, "running")
	h.pastRevalidation(run.ID)
	return h.run(run.ID)
}

// childStarted runs the deploy leg of the parent to success and advances, so the
// parent's run-job leg starts its child; it returns the parent and the child.
func (h *harness) childStarted(opts ...spec.Job) (parent, child store.Run) {
	h.t.Helper()
	job := childJob("child", "s5", "s6")
	if len(opts) > 0 {
		job = opts[0]
	}
	parent = h.parentWithChild(job)
	h.setLeg(h.stepLeg(parent.ID, "deploy", "s1").ID, "succeeded")
	h.advance(parent.ID)
	return h.run(parent.ID), h.onlyChild(parent.ID)
}

func (h *harness) onlyChild(parentID int64) store.Run {
	h.t.Helper()
	children, err := store.ChildrenOfRun(context.Background(), h.pool, parentID)
	if err != nil {
		h.t.Fatalf("ChildrenOfRun: %v", err)
	}
	if len(children) != 1 {
		h.t.Fatalf("run %d has %d child runs, want exactly one", parentID, len(children))
	}
	return children[0]
}

func (h *harness) runJobLeg(parentID int64) store.Leg { return h.stepLeg(parentID, "child", "") }

// finishChild drives the child to the end: every leg of its steps ends in state
// (succeeded or failed), as a runner would settle them.
func (h *harness) finishChild(childID int64, state string) {
	h.t.Helper()
	if h.run(childID).State == "running" && h.legByKind(childID, "revalidate").State != "succeeded" {
		h.pastRevalidation(childID)
	}
	for range 6 {
		for _, l := range h.legs(childID) {
			if l.Kind == "step" && (l.State == "queued" || l.State == "pending" || l.State == "claimed") {
				if l.State == "pending" {
					continue
				}
				h.setLeg(l.ID, state)
			}
		}
		h.advance(childID)
	}
}

func TestRunJobStartsExactlyOneChildFromThePinnedPlan(t *testing.T) {
	h := newHarness(t, harnessOptions{steps: runJobParentSteps()})
	parent := h.parentWithChild(childJob("child", "s5", "s6"))
	pinned := h.run(parent.ID).Tree

	// The job file, the inventory and the version rule all change after the
	// parent was created and approved: the child runs what was approved.
	changed := childJob("child", "s7")
	changed.Steps = []spec.Step{{Name: "restart", Use: "ecs-restart", Group: "g"}}
	h.saveJobOf(h.jobSourceID("child"), changed, "jobcommit-child-2")
	h.changeActiveInventory(func(inv *spec.Inventory) { delete(inv.Services, "s5") })

	h.setLeg(h.stepLeg(parent.ID, "deploy", "s1").ID, "succeeded")
	var wg sync.WaitGroup
	for range 4 { // several orchestrators advance the parent at the same moment
		wg.Add(1)
		go func() {
			defer wg.Done()
			_ = h.eng.Advance(context.Background(), parent.ID)
		}()
	}
	wg.Wait()
	h.advance(parent.ID)

	child := h.onlyChild(parent.ID)
	if string(h.run(parent.ID).Tree) != string(pinned) {
		t.Error("the parent's pinned tree changed")
	}
	if child.JobID != "child" || child.Via != "run-job" || child.RequestedBy != parent.RequestedBy || child.StartedByRunID == nil || *child.StartedByRunID != parent.ID {
		t.Errorf("child = %+v", child)
	}
	leg := h.runJobLeg(parent.ID)
	if child.StartedByLegID == nil || *child.StartedByLegID != leg.ID || leg.State != "running" {
		t.Errorf("the child's id is recorded on the leg: leg %+v, child %+v", leg, child)
	}
	if child.ApprovalRequired || len(child.LockResources) != 0 || child.TriggerID != nil || child.ScheduleID != nil {
		t.Errorf("the child is approved by the parent's approval and holds no locks of its own: %+v", child)
	}
	steps, _ := store.StepsOfRun(context.Background(), h.pool, child.ID)
	names := []string{}
	for _, s := range steps {
		names = append(names, s.Name)
	}
	if strings.Join(names, ",") != "config,deploy" {
		t.Errorf("the child runs the pinned job, not the one in the files now: steps %v", names)
	}
	services := map[string]bool{}
	for _, l := range h.legs(child.ID) {
		if l.Kind == "step" {
			services[l.Service] = true
		}
	}
	if len(services) != 2 || !services["s5"] || !services["s6"] {
		t.Errorf("the child's legs are the pinned selection: %v", services)
	}
	var m manifest.Manifest
	if err := jsonUnmarshal(child.Manifest, &m); err != nil || m.RunID != child.ID || m.ID != manifest.Identity(m) || child.ManifestID != m.ID {
		t.Errorf("the child's manifest is the pinned plan made its own: %v %+v", err, m)
	}
	h.expectState(child.ID, "running")
}

func TestRunJobEndsTheLegWithTheChildsResult(t *testing.T) {
	cases := []struct {
		name, finish, want, reason string
	}{
		{"succeeded", "succeeded", "succeeded", ""},
		{"failed", "failed", "failed", "failed"},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			h := newHarness(t, harnessOptions{steps: runJobParentSteps()})
			parent, child := h.childStarted()
			h.finishChild(child.ID, c.finish)
			h.advance(parent.ID)
			leg := h.runJobLeg(parent.ID)
			if leg.State != c.want {
				t.Fatalf("leg is %s, want %s", leg.State, c.want)
			}
			if c.reason != "" && (!strings.Contains(leg.FailureDetail, "run #") || !strings.Contains(leg.FailureShort, c.reason)) {
				t.Errorf("the reason names the child run and how it ended: %q", leg.FailureShort)
			}
			h.expectState(parent.ID, map[string]string{"succeeded": "succeeded", "failed": "partially_succeeded"}[c.want]) // the deploy step before it succeeded
			outputs, err := store.LegOutputs(context.Background(), h.pool, parent.ID, "child", "")
			if c.want == "succeeded" && (err != nil || outputs["run"] == "" || outputs["result"] != "succeeded") {
				t.Errorf("fixed outputs run and result: %v %v", outputs, err)
			}
		})
	}
}

func TestRunJobCancelledChildFailsTheLegAndAPartialResultToo(t *testing.T) {
	h := newHarness(t, harnessOptions{steps: runJobParentSteps()})
	parent, child := h.childStarted()
	if err := h.eng.Cancel(context.Background(), h.starter, child.ID); err != nil {
		t.Fatalf("Cancel child: %v", err)
	}
	h.advance(child.ID)
	h.expectState(child.ID, "cancelled")
	h.advance(parent.ID)
	leg := h.runJobLeg(parent.ID)
	if leg.State != "failed" || !strings.Contains(leg.FailureShort, "cancelled") || !strings.Contains(leg.FailureDetail, "#") {
		t.Errorf("cancelling the child fails the parent's leg: %+v", leg)
	}
	h.expectState(parent.ID, "partially_succeeded")
}

func TestRunJobChildNeedingReconciliationKeepsTheLegWaiting(t *testing.T) {
	h := newHarness(t, harnessOptions{steps: runJobParentSteps()})
	parent, child := h.childStarted()
	h.setLeg(h.legByKind(child.ID, "revalidate").ID, "unknown")
	h.advance(child.ID)
	h.expectState(child.ID, "needs_reconciliation")
	h.advance(parent.ID)
	got := h.expectState(parent.ID, "running")
	if h.runJobLeg(parent.ID).State != "running" {
		t.Errorf("the leg keeps waiting: %+v", h.runJobLeg(parent.ID))
	}
	if !strings.Contains(got.WaitReason, "#") || !strings.Contains(got.WaitReason, "reconciliation") {
		t.Errorf("the parent shows why it waits: %q", got.WaitReason)
	}
}

func TestRunJobChildIsNotCreatedTwiceAcrossARestart(t *testing.T) {
	h := newHarness(t, harnessOptions{steps: runJobParentSteps()})
	parent, child := h.childStarted()
	// A restart: a new orchestrator takes over the run and the wait goes on.
	restarted := New(Deps{DB: h.pool, Now: h.clock.Now, Publisher: h.pub, PublicURL: "https://yum.example"})
	for range 3 {
		if err := restarted.Advance(context.Background(), parent.ID); err != nil {
			t.Fatalf("Advance after the restart: %v", err)
		}
	}
	if got := h.onlyChild(parent.ID); got.ID != child.ID {
		t.Fatalf("a second child was made: %d and %d", child.ID, got.ID)
	}
	h.finishChild(child.ID, "succeeded")
	for range 2 {
		if err := restarted.Advance(context.Background(), parent.ID); err != nil {
			t.Fatalf("Advance: %v", err)
		}
	}
	if h.runJobLeg(parent.ID).State != "succeeded" || h.run(parent.ID).State != "succeeded" {
		t.Errorf("after the restart the leg takes the child's end: %+v / %s", h.runJobLeg(parent.ID), h.run(parent.ID).State)
	}
}

func TestRunJobCancellingTheParentCancelsTheChild(t *testing.T) {
	h := newHarness(t, harnessOptions{steps: runJobParentSteps()})
	parent, child := h.childStarted()
	if err := h.eng.Cancel(context.Background(), h.starter, parent.ID); err != nil {
		t.Fatalf("Cancel: %v", err)
	}
	if h.run(child.ID).CancelRequestedAt == nil {
		t.Fatal("the child was asked to cancel in the transaction of the parent's cancel")
	}
	// A restart between the cancel and the end of the child.
	restarted := New(Deps{DB: h.pool, Now: h.clock.Now, Publisher: h.pub, PublicURL: "https://yum.example"})
	if err := restarted.Advance(context.Background(), parent.ID); err != nil {
		t.Fatalf("Advance: %v", err)
	}
	h.expectState(parent.ID, "cancelling")
	h.advance(child.ID)
	h.expectState(child.ID, "cancelled")
	if err := restarted.Advance(context.Background(), parent.ID); err != nil {
		t.Fatalf("Advance: %v", err)
	}
	h.expectState(parent.ID, "cancelled")
	if got := h.runJobLeg(parent.ID).State; got != "cancelled" {
		t.Errorf("leg is %s", got)
	}
}

func TestRunJobTimeoutCancelsTheChildAndFailsTheLeg(t *testing.T) {
	h := newHarness(t, harnessOptions{steps: runJobParentSteps()})
	parent, child := h.childStarted()
	h.clock.Advance(2*time.Hour + time.Minute)
	h.advance(parent.ID)
	if h.run(child.ID).CancelRequestedAt == nil {
		t.Fatal("the parent's timeout cancels the child")
	}
	h.advance(child.ID)
	h.expectState(child.ID, "cancelled")
	h.advance(parent.ID)
	leg := h.runJobLeg(parent.ID)
	if leg.State != "failed" || !strings.Contains(leg.FailureShort, "timed out") {
		t.Errorf("the leg fails with the timeout: %+v", leg)
	}
	h.expectState(parent.ID, "partially_succeeded")
}

func TestRunJobParentHoldsTheLocksOfTheTreeForTheWholeRun(t *testing.T) {
	h := newHarness(t, harnessOptions{steps: runJobParentSteps()})
	parent, child := h.childStarted()
	if len(h.locks(parent.ID)) == 0 || len(h.locks(child.ID)) != 0 {
		t.Fatalf("the parent holds the tree's locks, the child takes none: %v / %v", h.locks(parent.ID), h.locks(child.ID))
	}
	h.expectState(child.ID, "running")
	// A foreign run on the child's services cannot take its locks meanwhile.
	h.job.Steps = []spec.Step{{Name: "deploy", Use: "ecs-deploy", Group: "g"}}
	foreign := h.queuedRun("s5")
	h.advance(foreign.ID)
	got := h.expectState(foreign.ID, "queued")
	if !strings.Contains(got.WaitReason, "waiting for run #") {
		t.Errorf("the foreign run waits for the parent: %q", got.WaitReason)
	}
	h.finishChild(child.ID, "succeeded")
	h.advance(parent.ID)
	h.expectState(parent.ID, "succeeded")
	h.advance(foreign.ID)
	h.expectState(foreign.ID, "running")
}

func TestRunJobWaitingLegDoesNotCountAgainstCapacity(t *testing.T) {
	h := newHarness(t, harnessOptions{steps: runJobParentSteps(), limits: Limits{PerEnvironment: 2, PerAccount: 2}})
	_, child := h.childStarted()
	h.pastRevalidation(child.ID)
	queued := 0
	for _, l := range h.legs(child.ID) {
		if l.Kind == "step" && l.State == "queued" {
			queued++
		}
	}
	if queued == 0 {
		t.Errorf("the child's legs are queued although the parent's leg that waits for it is running: capacity is not taken by the wait")
	}
}

func jsonUnmarshal(data []byte, v any) error { return json.Unmarshal(data, v) }

func (h *harness) jobSourceID(jobID string) int64 {
	h.t.Helper()
	source, err := store.GetJobSourceByJobID(context.Background(), h.pool, jobID)
	if err != nil {
		h.t.Fatalf("GetJobSourceByJobID %s: %v", jobID, err)
	}
	return source.ID
}

func TestRunJobFinishedMessageNamesTheRunsItStarted(t *testing.T) {
	h := newHarness(t, harnessOptions{steps: runJobParentSteps(), slackChannel: testSlackChannel})
	parent, child := h.childStarted()
	h.finishChild(child.ID, "succeeded")
	h.advance(parent.ID)
	h.expectState(parent.ID, "succeeded")
	var finished string
	for _, m := range h.notifications(parent.ID) {
		if m.Kind == "finished" || m.Kind == "finished_final" {
			finished = m.Text
		}
	}
	want := "#" + strconv.FormatInt(child.ID, 10) + " child (succeeded)"
	if !strings.Contains(finished, want) {
		t.Errorf("the finished message %q does not name the run it started (%q)", finished, want)
	}
}

func TestRunJobParentWithAChildCannotBeRestoredAndNamesIt(t *testing.T) {
	h := newHarness(t, harnessOptions{steps: runJobParentSteps()})
	parent, child := h.childStarted()
	h.finishChild(child.ID, "succeeded")
	h.advance(parent.ID)
	_, err := h.eng.CreateRestore(context.Background(), h.starter, parent.ID, nil, "web", false)
	if !errors.Is(err, ErrWrongState) || !strings.Contains(err.Error(), "#"+strconv.FormatInt(child.ID, 10)) {
		t.Fatalf("restore of a tree is refused naming the child run: %v", err)
	}
}

func TestRunJobRerunStartsTheChildAgainOnlyWhenItDidNotSucceed(t *testing.T) {
	// The child failed: the services of the parent that did not succeed (the
	// run-job leg is not a service) are not the reason, so the re-run says so.
	h := newHarness(t, harnessOptions{steps: runJobParentSteps()})
	parent, child := h.childStarted()
	h.finishChild(child.ID, "failed")
	h.advance(parent.ID)
	_, _, _, err := h.eng.RerunSelection(context.Background(), h.starter, parent.ID)
	if !errors.Is(err, ErrWrongState) || !strings.Contains(err.Error(), "did not succeed") {
		t.Fatalf("a re-run with only the child failed names it: %v", err)
	}

	// A service failed as well as the child: the new run starts a fresh child.
	h2 := newHarness(t, harnessOptions{steps: runJobParentSteps()})
	p2 := h2.parentWithChild(childJob("child", "s5", "s6"))
	h2.setLeg(h2.stepLeg(p2.ID, "deploy", "s1").ID, "failed")
	h2.advance(p2.ID)
	h2.advance(p2.ID)
	again, err := h2.eng.CreateRerun(context.Background(), h2.starter, p2.ID, "web", false)
	if err != nil {
		t.Fatalf("CreateRerun: %v", err)
	}
	if got := h2.treeOf(again.ID); len(got) != 1 || got[0].Job != "child" {
		t.Errorf("the child did not run before: the re-run plans it again: %+v", got)
	}

	// The child succeeded: it is not started again.
	h3 := newHarness(t, harnessOptions{steps: []spec.Step{
		{Name: "child", Use: "run-job", Job: "child", Versions: "same"},
		{Name: "deploy", Use: "ecs-deploy", Group: "g", Needs: []spec.Need{{Step: "child", Scope: "step"}}},
	}})
	p3 := h3.parentWithChild(childJob("child", "s5", "s6"))
	h3.advance(p3.ID)
	c3 := h3.onlyChild(p3.ID)
	h3.finishChild(c3.ID, "succeeded")
	h3.advance(p3.ID)
	h3.setLeg(h3.stepLeg(p3.ID, "deploy", "s1").ID, "failed")
	h3.advance(p3.ID)
	h3.advance(p3.ID)
	again, err = h3.eng.CreateRerun(context.Background(), h3.starter, p3.ID, "web", false)
	if err != nil {
		t.Fatalf("CreateRerun: %v", err)
	}
	if got := h3.treeOf(again.ID); len(got) != 0 {
		t.Errorf("the child succeeded before: it is not planned again: %+v", got)
	}
	leg := h3.runJobLeg(again.ID)
	if leg.State != "succeeded" || leg.Outputs["run"] != strconv.FormatInt(c3.ID, 10) {
		t.Errorf("the leg is done and points at the earlier child: %+v", leg)
	}
}

func TestRunJobStepFailsWhenWhatWasPinnedCannotBeCarriedOut(t *testing.T) {
	h := newHarness(t, harnessOptions{steps: runJobParentSteps()})
	parent := h.parentWithChild(childJob("child", "s5", "s6"))
	// The inventory snapshot the parent was planned against is gone.
	if _, err := h.pool.Exec(context.Background(), `UPDATE runs SET tree = '[{"step":"child","job":"child","job_snapshot":"null","selection":{}}]' WHERE id = $1`, parent.ID); err != nil {
		t.Fatal(err)
	}
	h.setLeg(h.stepLeg(parent.ID, "deploy", "s1").ID, "succeeded")
	h.advance(parent.ID)
	leg := h.runJobLeg(parent.ID)
	if leg.State != "failed" || leg.FailureShort == "" {
		t.Errorf("the leg fails with the reason: %+v", leg)
	}
	if children, _ := store.ChildrenOfRun(context.Background(), h.pool, parent.ID); len(children) != 0 {
		t.Errorf("no child is made: %d", len(children))
	}
}

func TestRunJobChildThatSucceededWithWarningsGivesASucceededLegCarryingThem(t *testing.T) {
	h := newHarness(t, harnessOptions{steps: runJobParentSteps()})
	parent, child := h.childStarted()
	h.finishChild(child.ID, "succeeded")
	if _, err := h.pool.Exec(context.Background(), `UPDATE runs SET end_reason = 'Succeeded with warnings: 1 step was allowed to fail' WHERE id = $1`, child.ID); err != nil {
		t.Fatal(err)
	}
	h.advance(parent.ID)
	leg := h.runJobLeg(parent.ID)
	if leg.State != "succeeded" || !strings.Contains(leg.FailureDetail, "warnings") {
		t.Errorf("the leg succeeded and carries the child's warnings: %+v", leg)
	}
}
