//go:build integration

package engine

import (
	"context"
	"encoding/json"
	"errors"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/rcss-labs/yumdrake/internal/auth"
	"github.com/rcss-labs/yumdrake/internal/manifest"
	"github.com/rcss-labs/yumdrake/internal/spec"
	"github.com/rcss-labs/yumdrake/internal/store"
)

// foreignChildHarness is the foreign-account harness whose job deploys group h
// and starts "fchild", a job that changes the foreign account (group g's wipe
// step) and asks for approval in prod. The parent itself changes nothing foreign.
func newForeignChildHarness(t *testing.T) *harness {
	t.Helper()
	h := newForeignHarness(t, harnessOptions{})
	child := h.job
	child.ID, child.Title = "fchild", "fchild"
	child.Groups = []spec.Group{h.job.Groups[0]}
	child.Steps = h.job.Steps[:2]
	child.Approval = &spec.Approval{Labels: []string{"prod"}}
	h.addJob(child, h.folderID)
	parent := h.job
	parent.Steps = []spec.Step{
		{Name: "deploy-h", Use: "ecs-deploy", Group: "h"},
		{Name: "go", Use: "run-job", Job: "fchild", GroupVersions: map[string]string{"g": "1.0"}, Needs: []spec.Need{{Step: "deploy-h", Scope: "step"}}},
	}
	h.job = parent
	h.saveJobOf(h.sourceID, parent, "jobcommit3")
	return h
}

func (h *harness) foreignChildPlanned(p auth.Principal) store.Run {
	h.t.Helper()
	run, err := h.createIn(p, selectionOf("h", "s5"))
	if err != nil {
		h.t.Fatalf("Create: %v", err)
	}
	h.advance(run.ID)
	h.resolvedWithTree(run.ID)
	h.advance(run.ID)
	return h.expectState(run.ID, "planned")
}

func TestRunJobChildsForeignAccountNeedsTheRequestersRunPermissionAtEveryStage(t *testing.T) {
	ctx := context.Background()
	h := newForeignChildHarness(t)
	devOnly, _ := h.scopedPerson("dev-only", grant("run", "dev", ""))
	if _, err := h.createIn(devOnly, selectionOf("h", "s5")); !errors.Is(err, ErrForbidden) || !strings.Contains(err.Error(), "prod-1") {
		t.Fatalf("Create without run in the child's foreign account = %v, want a refusal naming prod-1", err)
	}
	both, ids := h.scopedPerson("both", grant("run", "dev", ""), grant("run", "prod", ""))
	run := h.foreignChildPlanned(both)

	stale := both
	stale.Grants = []store.Grant{grant("run", "dev", "")}
	if err := h.eng.Start(ctx, stale, run.ID); !errors.Is(err, ErrForbidden) {
		t.Fatalf("Start after losing prod = %v, want ErrForbidden", err)
	}
	h.expectState(run.ID, "planned")

	// queued behind a freeze, then the permission goes: the queued re-check fails the run
	h.freeze(testEnvironment, nil, "hold", time.Hour)
	if err := h.eng.Start(ctx, both, run.ID); err != nil {
		t.Fatal(err)
	}
	if h.run(run.ID).State == "waiting_approval" {
		full, _ := h.scopedPerson("foreign-approver", grant("approve", "dev", ""), grant("approve", "prod", ""))
		if err := h.eng.Approve(ctx, full, run.ID, h.run(run.ID).ManifestID, ""); err != nil {
			t.Fatal(err)
		}
	}
	h.expectState(run.ID, "queued")
	if err := store.DeleteGrant(ctx, h.pool, ids[1]); err != nil {
		t.Fatal(err)
	}
	h.advance(run.ID)
	failed := h.expectState(run.ID, "failed")
	if !strings.Contains(failed.EndReason, "no longer has permission") || !strings.Contains(failed.EndReason, "fchild") {
		t.Errorf("end reason = %q, want the lost permission naming job fchild", failed.EndReason)
	}
}

func TestRunJobApproverMustMayApproveTheChildsForeignAccount(t *testing.T) {
	ctx := context.Background()
	h := newForeignChildHarness(t)
	both, _ := h.scopedPerson("both", grant("run", "dev", ""), grant("run", "prod", ""))
	run := h.foreignChildPlanned(both)
	if !run.ApprovalRequired {
		t.Fatal("the child needs approval in prod: the parent needs it")
	}
	if err := h.eng.Start(ctx, both, run.ID); err != nil {
		t.Fatal(err)
	}
	run = h.expectState(run.ID, "waiting_approval")
	devOnly, _ := h.scopedPerson("dev-approver", grant("approve", "dev", ""))
	err := h.eng.Approve(ctx, devOnly, run.ID, run.ManifestID, "")
	if !errors.Is(err, ErrForbidden) || !strings.Contains(err.Error(), "fchild") {
		t.Fatalf("an approver without approve in the child's foreign account = %v, want a refusal naming fchild", err)
	}
	h.expectState(run.ID, "waiting_approval")
	full, _ := h.scopedPerson("full", grant("approve", "dev", ""), grant("approve", "prod", ""))
	if err := h.eng.Approve(ctx, full, run.ID, run.ManifestID, ""); err != nil {
		t.Fatalf("Approve with both: %v", err)
	}
}

func TestRunJobFreezeOnTheChildsForeignEnvironmentHoldsTheParent(t *testing.T) {
	ctx := context.Background()
	h := newForeignChildHarness(t)
	both, _ := h.scopedPerson("both", grant("run", "dev", ""), grant("run", "prod", ""))
	run := h.foreignChildPlanned(both)
	h.freeze("prod-2", nil, "prod freeze", time.Hour)
	if err := h.eng.Start(ctx, both, run.ID); err != nil {
		t.Fatal(err)
	}
	full, _ := h.scopedPerson("full", grant("approve", "dev", ""), grant("approve", "prod", ""))
	if h.run(run.ID).State == "waiting_approval" {
		if err := h.eng.Approve(ctx, full, run.ID, h.run(run.ID).ManifestID, ""); err != nil {
			t.Fatal(err)
		}
	}
	h.advance(run.ID)
	got := h.expectState(run.ID, "queued")
	if !strings.Contains(got.WaitReason, "prod freeze") || !strings.Contains(got.WaitReason, "prod-2") {
		t.Errorf("wait reason %q, want the freeze on the child's foreign environment", got.WaitReason)
	}
}

// ---- tree authority through the public path ----------------------------------

func TestRunJobStartAndQueuedRecheckRefuseWithoutRunOnTheChildsFolder(t *testing.T) {
	ctx := context.Background()
	h := newHarness(t, harnessOptions{steps: runJobParentSteps()})
	other, err := store.CreateFolder(ctx, h.pool, "restricted")
	if err != nil {
		t.Fatal(err)
	}
	h.addJob(childJob("child", "s5"), other.ID)
	person, ids := h.scopedPerson("both-folders", store.Grant{Action: "run", FolderID: h.folderID}, store.Grant{Action: "run", FolderID: other.ID})
	run := h.planned(person, "s1")

	stale := person
	stale.Grants = []store.Grant{{Action: "run", FolderID: h.folderID}}
	if err := h.eng.Start(ctx, stale, run.ID); !errors.Is(err, ErrForbidden) || !strings.Contains(err.Error(), `job "child"`) {
		t.Fatalf("Start without run on the child's folder = %v, want a refusal naming the child", err)
	}
	h.expectState(run.ID, "planned")

	h.freeze(testEnvironment, nil, "hold", time.Hour)
	if err := h.eng.Start(ctx, person, run.ID); err != nil {
		t.Fatal(err)
	}
	h.expectState(run.ID, "queued")
	if err := store.DeleteGrant(ctx, h.pool, ids[1]); err != nil {
		t.Fatal(err)
	}
	h.advance(run.ID)
	failed := h.expectState(run.ID, "failed")
	if !strings.Contains(failed.EndReason, "child") {
		t.Errorf("end reason %q, want it to name the child job", failed.EndReason)
	}
}

// ---- approval of the whole tree ------------------------------------------------

func TestTreeApprovalLooksAtEveryDepth(t *testing.T) {
	deep := []PlannedChild{{Step: "a", Job: "a"}, {Step: "b", Job: "b", Children: []PlannedChild{{Step: "c", Job: "c", Children: []PlannedChild{{Step: "d", Job: "d", ApprovalNeeds: true}}}}}}
	if !treeApprovalOf(deep) {
		t.Error("a job three levels down that needs approval makes the tree need it")
	}
	if treeApprovalOf(deep[:1]) {
		t.Error("no job needs approval")
	}
}

// ---- schedules and triggers -------------------------------------------------------

func TestRunJobScheduleIsRefusedWhenAChildNeedsApproval(t *testing.T) {
	h := newHarness(t, harnessOptions{steps: runJobParentSteps()})
	child := childJob("child", "s5")
	child.Approval = &spec.Approval{Labels: []string{testLabel}}
	h.addJob(child, h.folderID)
	err := h.eng.CheckSchedulable(context.Background(), h.starter, h.sourceID, testEnvironment, selection("s1"))
	var notSchedulable *NotSchedulableError
	if !errors.As(err, &notSchedulable) || notSchedulable.Job != "child" || !strings.Contains(err.Error(), `Job "child", which this job starts, needs approval in `+testEnvironment) {
		t.Fatalf("CheckSchedulable = %v, want a refusal naming the child job", err)
	}
}

// ---- order between steps of one tree ---------------------------------------------

func TestRunJobUnorderedStepsOnOneServiceAreRefusedAndOrderedOnesAccepted(t *testing.T) {
	ctx := context.Background()
	h := newHarness(t, harnessOptions{steps: []spec.Step{
		{Name: "deploy", Use: "ecs-deploy", Group: "g"},
		{Name: "frontends", Use: "run-job", Job: "child", Versions: "same"},
	}})
	h.addJob(childJob("child", "s1"), h.folderID)
	_, err := h.eng.Create(ctx, h.starter, h.sourceID, testEnvironment, selection("s1"), "web", false)
	var refusal *SelectionError
	if !errors.As(err, &refusal) || !strings.Contains(err.Error(), `steps "deploy" and "frontends" both change service "s1" and neither needs the other`) {
		t.Fatalf("an unordered parent step and child on one service = %v", err)
	}
	if runs, _ := store.ListRuns(ctx, h.pool, store.RunFilter{}); len(runs) != 0 {
		t.Errorf("nothing was created: %d runs", len(runs))
	}

	h.job.Steps[1].Needs = []spec.Need{{Step: "deploy", Scope: "step"}}
	h.saveJobOf(h.sourceID, h.job, "jobcommit-ordered")
	parent := h.parentWithChild(childJob("child", "s1"), true)
	if got := h.runJobLegOf(parent.ID, "frontends").State; got != "pending" {
		t.Errorf("the run-job leg is %s before the deploy ended, want pending: they must never be in flight together", got)
	}
	h.setLeg(h.stepLeg(parent.ID, "deploy", "s1").ID, "succeeded")
	h.advance(parent.ID)
	if got := h.runJobLegOf(parent.ID, "frontends").State; got != "running" {
		t.Errorf("after the deploy ended the run-job leg is %s, want running", got)
	}
}

func (h *harness) runJobLegOf(parentID int64, step string) store.Leg {
	return h.stepLeg(parentID, step, "")
}

func TestRunJobTwoChildrenSharingAServiceMustBeOrdered(t *testing.T) {
	h := newHarness(t, harnessOptions{steps: []spec.Step{
		{Name: "deploy", Use: "ecs-deploy", Group: "g"},
		{Name: "one", Use: "run-job", Job: "a", Versions: "same"},
		{Name: "two", Use: "run-job", Job: "b", Versions: "same"},
	}})
	h.addJob(childJob("a", "s5"), h.folderID)
	h.addJob(childJob("b", "s5"), h.folderID)
	_, err := h.eng.Create(context.Background(), h.starter, h.sourceID, testEnvironment, selection("s1"), "web", false)
	if err == nil || !strings.Contains(err.Error(), `steps "one" and "two" both change service "s5" and neither needs the other`) {
		t.Fatalf("two unordered children of one service = %v", err)
	}
	h.job.Steps[2].Needs = []spec.Need{{Step: "one", Scope: "step"}}
	h.saveJobOf(h.sourceID, h.job, "jobcommit-ordered")
	if _, err := h.eng.Create(context.Background(), h.starter, h.sourceID, testEnvironment, selection("s1"), "web", false); err != nil {
		t.Errorf("ordered children: %v", err)
	}
}

func TestRunJobOrderIsCheckedInsideEachChildAtDepth(t *testing.T) {
	h := newHarness(t, harnessOptions{steps: []spec.Step{{Name: "deploy", Use: "ecs-deploy", Group: "g"}, {Name: "go", Use: "run-job", Job: "b", Versions: "same"}}})
	b := childJob("b", "s5")
	b.Steps = append(b.Steps, spec.Step{Name: "deeper", Use: "run-job", Job: "c", Versions: "same"})
	h.addJob(b, h.folderID)
	h.addJob(childJob("c", "s5"), h.folderID)
	_, err := h.eng.Create(context.Background(), h.starter, h.sourceID, testEnvironment, selection("s1"), "web", false)
	if err == nil || !strings.Contains(err.Error(), `job "b"`) || !strings.Contains(err.Error(), `both change service "s5"`) {
		t.Fatalf("an unordered step inside a child = %v, want the problem naming job b", err)
	}
}

// ---- {run} of a started job -------------------------------------------------------

func TestRunJobChildsRunPlaceholderIsItsOwnNumber(t *testing.T) {
	h := newHarness(t, harnessOptions{steps: []spec.Step{
		{Name: "deploy", Use: "ecs-deploy", Group: "g"},
		{Name: "one", Use: "run-job", Job: "child", Versions: "same"},
		{Name: "two", Use: "run-job", Job: "child", Versions: "same", Needs: []spec.Need{{Step: "one", Scope: "step"}}},
	}})
	h.addJob(childJob("child", "s5"), h.folderID)
	run := h.create(h.starter, false, "s1")
	h.advance(run.ID)
	m := sampleManifest(run.ID)
	for _, planned := range h.treeOf(run.ID) {
		cm := manifest.Manifest{Environment: testEnvironment, Label: testLabel, AWSAccount: testAWSAccount, InventoryCommit: "inv-commit", JobCommit: "job-commit-child", Checks: []manifest.Check{}}
		for name := range planned.Selection["g"].Services {
			cm.Services = append(cm.Services, manifest.Service{Name: name, Group: "g", Version: planned.Selection["g"].Version, ImageDigest: "sha256:cccc",
				Steps: []manifest.StepPlan{{Name: "note", Use: "s3-action", Env: map[string]string{"RUN": ChildRunToken}}}})
		}
		cm.ID = manifest.Identity(cm)
		m.Children = append(m.Children, manifest.ChildPlan{Step: planned.Step, Job: planned.Job, Manifest: cm})
	}
	m.ID = manifest.Identity(m)
	h.settleResolve(run.ID, "succeeded", m)
	h.advance(run.ID)
	if err := h.eng.Start(context.Background(), h.starter, run.ID); err != nil {
		t.Fatal(err)
	}
	h.pastRevalidation(run.ID)
	h.advance(run.ID)
	for _, step := range []string{"one", "two"} {
		h.advance(run.ID)
		children, _ := store.ChildrenOfRun(context.Background(), h.pool, run.ID)
		var started *store.Run
		for i := range children {
			if children[i].StartedByLegID != nil && *children[i].StartedByLegID == h.runJobLegOf(run.ID, step).ID {
				started = &children[i]
			}
		}
		if started == nil {
			t.Fatalf("step %s started no run", step)
		}
		var got manifest.Manifest
		if err := json.Unmarshal(started.Manifest, &got); err != nil {
			t.Fatal(err)
		}
		if value := got.Services[0].Steps[0].Env["RUN"]; value != strconv.FormatInt(started.ID, 10) {
			t.Errorf("step %s: {run} in the child's plan = %q, want the child's own number %d", step, value, started.ID)
		}
		if strings.Contains(string(started.Manifest), ChildRunToken) {
			t.Errorf("step %s: the token is left in the child's plan", step)
		}
		h.finishChild(started.ID, "succeeded")
		h.advance(run.ID)
	}
}

// ---- capacity and wake-up ---------------------------------------------------------

func TestRunJobWaitingLegDoesNotFillAnEnvironmentLimitOfOne(t *testing.T) {
	h := newHarness(t, harnessOptions{steps: runJobParentSteps(), limits: Limits{PerEnvironment: 1, PerAccount: 1}})
	_, child := h.childStarted()
	h.pastRevalidation(child.ID)
	legs := 0
	for _, l := range h.legs(child.ID) {
		if l.Kind == "step" && (l.State == "queued" || l.State == "claimed" || l.State == "running") {
			legs++
		}
	}
	if legs == 0 {
		t.Errorf("with a limit of one the child still gets its leg: the wait of the parent's run-job leg takes no capacity (wait reason %q)", h.run(child.ID).WaitReason)
	}
}

func TestRunJobChildsEndWakesTheParent(t *testing.T) {
	h := newHarness(t, harnessOptions{steps: runJobParentSteps()})
	parent, child := h.childStarted()
	h.pub.events = nil
	h.finishChild(child.ID, "succeeded")
	if h.run(child.ID).State != "succeeded" {
		t.Fatalf("child is %s", h.run(child.ID).State)
	}
	if !h.pub.has("runs", parent.ID) && !h.pub.has("legs", parent.ID) {
		t.Errorf("the child's end published no wake-up for the parent %d: %v", parent.ID, h.pub.events)
	}
}

func TestRunJobWaitingLegDoesNotBlockTheParentsOwnLegsAtALimitOfTwo(t *testing.T) {
	h := newHarness(t, harnessOptions{
		steps: []spec.Step{
			{Name: "child", Use: "run-job", Job: "child", Versions: "same"},
			{Name: "pre", Use: "copy-config", Group: "g"},
			{Name: "deploy", Use: "ecs-deploy", Group: "g", Needs: []spec.Need{{Step: "pre", Scope: "service"}}},
		},
		limits: Limits{PerEnvironment: 2, PerAccount: 2}, // the child's revalidation takes one place, the waiting leg must not take the other
	})
	parent := h.parentWithChild(childJob("child", "s5"))
	h.advance(parent.ID)
	if got := h.runJobLeg(parent.ID).State; got != "running" {
		t.Fatalf("the run-job leg is %s, want running (waiting for its child)", got)
	}
	h.setLeg(h.stepLeg(parent.ID, "pre", "s1").ID, "succeeded")
	h.advance(parent.ID)
	if got := h.stepLeg(parent.ID, "deploy", "s1").State; got == "pending" {
		t.Errorf("the parent's own deploy leg is still pending: the waiting run-job leg took a place of the limit (wait reason %q)", h.run(parent.ID).WaitReason)
	}
}

func TestRunJobScheduleFiringIsRefusedWhenAChildNeedsApprovalSinceItWasSaved(t *testing.T) {
	h := newHarness(t, harnessOptions{steps: runJobParentSteps()})
	h.addJob(childJob("child", "s5"), h.folderID)
	s := h.saveSchedule(h.starter, "Nightly", time.Minute)
	needsApproval := childJob("child", "s5")
	needsApproval.Approval = &spec.Approval{Labels: []string{testLabel}}
	h.saveJobOf(h.jobSourceID("child"), needsApproval, "jobcommit-child-approval")
	h.fire()
	f := h.firings(s.ID)
	if len(f) != 1 || f[0].Outcome != "refused" || !strings.Contains(f[0].Reason, `Job "child", which this job starts, needs approval`) {
		t.Fatalf("firings = %+v, want a refusal naming the child job", f)
	}
	if runs, _ := store.ListRuns(context.Background(), h.pool, store.RunFilter{}); len(runs) != 0 {
		t.Errorf("a refused firing created %d runs", len(runs))
	}
}

// withRunToken plans a started job's tree the way resolve does: each service
// carries a step whose value holds {run} as the token.
func withRunToken(children []PlannedChild) []manifest.ChildPlan {
	var plans []manifest.ChildPlan
	for _, planned := range children {
		cm := manifest.Manifest{Environment: testEnvironment, Label: testLabel, AWSAccount: testAWSAccount, InventoryCommit: "inv-commit", JobCommit: "job-commit-child", Checks: []manifest.Check{}}
		for name := range planned.Selection["g"].Services {
			cm.Services = append(cm.Services, manifest.Service{Name: name, Group: "g", Version: planned.Selection["g"].Version, ImageDigest: "sha256:cccc",
				Steps: []manifest.StepPlan{{Name: "note", Use: "s3-action", Env: map[string]string{"RUN": ChildRunToken}}}})
		}
		cm.Children = withRunToken(planned.Children)
		cm.ID = manifest.Identity(cm)
		plans = append(plans, manifest.ChildPlan{Step: planned.Step, Job: planned.Job, Manifest: cm})
	}
	return plans
}

func runTokenOf(t *testing.T, run store.Run) string {
	t.Helper()
	var m manifest.Manifest
	if err := json.Unmarshal(run.Manifest, &m); err != nil {
		t.Fatal(err)
	}
	return m.Services[0].Steps[0].Env["RUN"]
}

func TestRunJobEachLevelGetsItsOwnRunNumber(t *testing.T) {
	ctx := context.Background()
	h := newHarness(t, harnessOptions{steps: []spec.Step{
		{Name: "deploy", Use: "ecs-deploy", Group: "g"},
		{Name: "go", Use: "run-job", Job: "b", Versions: "same", Needs: []spec.Need{{Step: "deploy", Scope: "step"}}},
	}})
	b := childJob("b", "s5")
	b.Steps = append(b.Steps, spec.Step{Name: "go-c", Use: "run-job", Job: "c", Versions: "same", Needs: []spec.Need{{Step: "deploy", Scope: "step"}}})
	h.addJob(b, h.folderID)
	h.addJob(childJob("c", "s6"), h.folderID)
	run := h.create(h.starter, false, "s1")
	h.advance(run.ID)
	m := sampleManifest(run.ID)
	m.Children = withRunToken(h.treeOf(run.ID))
	m.ID = manifest.Identity(m)
	h.settleResolve(run.ID, "succeeded", m)
	h.advance(run.ID)
	if err := h.eng.Start(ctx, h.starter, run.ID); err != nil {
		t.Fatal(err)
	}
	h.pastRevalidation(run.ID)
	h.setLeg(h.stepLeg(run.ID, "deploy", "s1").ID, "succeeded")
	h.advance(run.ID)
	childB := h.onlyChild(run.ID)
	h.finishChild(childB.ID, "succeeded")
	childC := h.onlyChild(childB.ID)

	gotB, gotC := runTokenOf(t, h.run(childB.ID)), runTokenOf(t, h.run(childC.ID))
	if gotB != strconv.FormatInt(childB.ID, 10) || gotC != strconv.FormatInt(childC.ID, 10) || gotB == gotC {
		t.Errorf("{run} in B = %q (run %d), in C = %q (run %d): each level gets its own number", gotB, childB.ID, gotC, childC.ID)
	}
}

func TestRunJobReservedRunTextIsRefusedInInputsAndVersions(t *testing.T) {
	h := newHarness(t, harnessOptions{steps: runJobParentSteps()})
	h.addJob(childJob("child", "s5"), h.folderID)
	sel := Selection{"g": {Version: "1.0" + ChildRunToken, Services: map[string]string{"s1": ""}}}
	_, err := h.eng.Create(context.Background(), h.starter, h.sourceID, testEnvironment, sel, "web", false)
	if err == nil || !strings.Contains(err.Error(), "is reserved") {
		t.Fatalf("a version holding the reserved text = %v", err)
	}
	h.job.Inputs = []spec.Input{{Name: "note", Type: spec.InputText}}
	h.saveJobOf(h.sourceID, h.job, "jobcommit-inputs")
	_, err = h.eng.CreateWithInputs(context.Background(), h.starter, h.sourceID, testEnvironment, selection("s1"), map[string]string{"note": "a " + ChildRunToken}, "web", false)
	if err == nil || !strings.Contains(err.Error(), "is reserved") {
		t.Fatalf("an input holding the reserved text = %v", err)
	}
}

// ---- the re-run of a tree with a grandchild that needs approval ------------------

func TestRunJobRerunStillNeedsApprovalForAGrandchildOfAKeptChild(t *testing.T) {
	h := newHarness(t, harnessOptions{steps: []spec.Step{
		{Name: "deploy", Use: "ecs-deploy", Group: "g"},
		{Name: "go", Use: "run-job", Job: "b", Versions: "same"},
		{Name: "goa", Use: "run-job", Job: "a", Versions: "same"},
	}})
	b := childJob("b", "s5")
	b.Steps = append(b.Steps, spec.Step{Name: "go-c", Use: "run-job", Job: "c", Versions: "same", Needs: []spec.Need{{Step: "deploy", Scope: "step"}}})
	h.addJob(b, h.folderID)
	c := childJob("c", "s6")
	c.Approval = &spec.Approval{Labels: []string{testLabel}}
	h.addJob(c, h.folderID)
	h.addJob(childJob("a", "s7"), h.folderID)
	parent := h.parentWithChild(b, true)
	if !parent.ApprovalRequired {
		t.Fatal("a grandchild needs approval: the run does")
	}
	h.advance(parent.ID) // the run-job leg starts B
	children, _ := store.ChildrenOfRun(context.Background(), h.pool, parent.ID)
	for _, started := range children {
		if started.JobID == "a" {
			h.finishChild(started.ID, "succeeded") // A succeeded: the re-run drops it and recomputes the approval
		} else {
			h.finishChild(started.ID, "failed") // B did not succeed: the re-run keeps it, and C below it
		}
	}
	h.setLeg(h.stepLeg(parent.ID, "deploy", "s1").ID, "failed")
	h.advance(parent.ID)
	h.advance(parent.ID)
	again, err := h.eng.CreateRerun(context.Background(), h.starter, parent.ID, "web", false)
	if err != nil {
		t.Fatalf("CreateRerun: %v", err)
	}
	if tree := h.treeOf(again.ID); len(tree) != 1 || len(tree[0].Children) != 1 {
		t.Fatalf("the re-run keeps B with C below it: %+v", tree)
	}
	if !again.ApprovalRequired {
		t.Error("the re-run keeps a grandchild that needs approval, so it needs approval")
	}
}

func TestRunJobServiceScopeNeedsOrderOnlyWhenTheyCoverEveryServiceOfTheEarlierStep(t *testing.T) {
	steps := []spec.Step{
		{Name: "deploy", Use: "ecs-deploy", Group: "g"},
		{Name: "mid", Use: "copy-config", Group: "g", When: `{service} == "s1"`, Needs: []spec.Need{{Step: "deploy", Scope: "service"}}},
		{Name: "go", Use: "run-job", Job: "child", Versions: "same", Needs: []spec.Need{{Step: "mid", Scope: "step"}}},
	}
	h := newHarness(t, harnessOptions{steps: steps})
	h.addJob(childJob("child", "s1", "s2"), h.folderID)
	ctx := context.Background()
	_, err := h.eng.Create(ctx, h.starter, h.sourceID, testEnvironment, selection("s1", "s2"), "web", false)
	if err == nil || !strings.Contains(err.Error(), `steps "deploy" and "go" both change service`) {
		t.Fatalf("mid covers only s1 of the two services deploy changes, so deploy is not ordered before go: %v", err)
	}
	if _, err := h.eng.Create(ctx, h.starter, h.sourceID, testEnvironment, selection("s1"), "web", false); err != nil {
		t.Errorf("mid covers every service deploy changes (only s1): %v", err)
	}
}

func TestRunJobAGrandchildsServiceCountsAgainstAStepOfTheParent(t *testing.T) {
	h := newHarness(t, harnessOptions{steps: []spec.Step{
		{Name: "deploy", Use: "ecs-deploy", Group: "g"},
		{Name: "go", Use: "run-job", Job: "b", Versions: "same"},
	}})
	b := childJob("b", "s5")
	b.Steps = append(b.Steps, spec.Step{Name: "go-c", Use: "run-job", Job: "c", Versions: "same", Needs: []spec.Need{{Step: "deploy", Scope: "step"}}})
	h.addJob(b, h.folderID)
	h.addJob(childJob("c", "s1"), h.folderID)
	ctx := context.Background()
	_, err := h.eng.Create(ctx, h.starter, h.sourceID, testEnvironment, selection("s1"), "web", false)
	if err == nil || !strings.Contains(err.Error(), `steps "deploy" and "go" both change service "s1"`) {
		t.Fatalf("a grandchild changes s1 while the parent's deploy does: %v", err)
	}
	h.job.Steps[1].Needs = []spec.Need{{Step: "deploy", Scope: "step"}}
	h.saveJobOf(h.sourceID, h.job, "jobcommit-ordered")
	if _, err := h.eng.Create(ctx, h.starter, h.sourceID, testEnvironment, selection("s1"), "web", false); err != nil {
		t.Errorf("ordered: %v", err)
	}
}
