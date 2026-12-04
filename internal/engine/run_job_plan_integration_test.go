//go:build integration

package engine

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"testing"

	"github.com/rcss-labs/yumdrake/internal/auth"
	"github.com/rcss-labs/yumdrake/internal/spec"
	"github.com/rcss-labs/yumdrake/internal/store"
)

// runJobChildStep is the step of the parent that starts the job "child".
func runJobChildStep(job string) spec.Step {
	return spec.Step{Name: "child", Use: "run-job", Job: job, Versions: "same", Needs: []spec.Need{{Step: "deploy", Scope: "step"}}}
}

// runJobParentSteps are the steps of the harness job when it starts a child.
func runJobParentSteps() []spec.Step {
	return []spec.Step{{Name: "deploy", Use: "ecs-deploy", Group: "g"}, runJobChildStep("child")}
}

// childJob is a job that deploys the given services of the harness inventory.
func childJob(id string, services ...string) spec.Job {
	return spec.Job{
		ID: id, Title: id, Labels: []string{testLabel},
		Groups: []spec.Group{{ID: "g", Services: services}},
		Steps: []spec.Step{
			{Name: "config", Use: "copy-config", Group: "g"},
			{Name: "deploy", Use: "ecs-deploy", Group: "g", Needs: []spec.Need{{Step: "config", Scope: "service"}}},
		},
	}
}

// addJob registers another job of the repository, in the folder, as read and runnable.
func (h *harness) addJob(job spec.Job, folderID int64) int64 {
	h.t.Helper()
	ctx := context.Background()
	source, err := store.CreateJobSource(ctx, h.pool, store.JobSource{FolderID: folderID, Repo: "acme/jobs", Branch: "main", Path: job.ID + ".yaml"})
	if err != nil {
		h.t.Fatalf("CreateJobSource %s: %v", job.ID, err)
	}
	h.saveJobOf(source.ID, job, "jobcommit-"+job.ID)
	return source.ID
}

// saveJobOf stores a new good definition of the job source, as a sync would.
func (h *harness) saveJobOf(sourceID int64, job spec.Job, commit string) {
	h.t.Helper()
	ctx := context.Background()
	if err := store.SaveJobGood(ctx, h.pool, sourceID, mustJSON(h.t, job), "", job.ID, job.Title, commit, h.clock.Now()); err != nil {
		h.t.Fatalf("SaveJobGood %s: %v", job.ID, err)
	}
	if err := store.SaveJobProblems(ctx, h.pool, sourceID, nil, commit, true, h.clock.Now()); err != nil {
		h.t.Fatalf("SaveJobProblems %s: %v", job.ID, err)
	}
}

func (h *harness) treeOf(runID int64) []PlannedChild {
	h.t.Helper()
	tree, err := DecodeTree(h.run(runID).Tree)
	if err != nil {
		h.t.Fatalf("DecodeTree: %v", err)
	}
	return tree
}

func TestRunJobTreeIsPlannedWithTheRunAndItsLocksAreMerged(t *testing.T) {
	h := newHarness(t, harnessOptions{steps: runJobParentSteps()})
	h.addJob(childJob("child", "s5", "s6"), h.folderID)

	run := h.create(h.starter, false, "s1")

	tree := h.treeOf(run.ID)
	if len(tree) != 1 || tree[0].Step != "child" || tree[0].Job != "child" {
		t.Fatalf("tree = %+v", tree)
	}
	got := tree[0].Selection["g"]
	if got.Version != "1.0" || len(got.Services) != 2 {
		t.Errorf("the child's selection is every service of its group with the parent's version: %+v", got)
	}
	for _, want := range []string{"arn:aws:ecs:eu-west-1:" + testAWSAccount + ":service/cluster/s1-staging", "arn:aws:ecs:eu-west-1:" + testAWSAccount + ":service/cluster/s5-staging", "s3://cfg/staging/s6.toml"} {
		found := false
		for _, resource := range run.LockResources {
			found = found || resource == want
		}
		if !found {
			t.Errorf("the tree's locks are taken once, by the root run: %q missing from %v", want, run.LockResources)
		}
	}
	var legStep *store.Leg
	steps, _ := store.StepsOfRun(context.Background(), h.pool, run.ID)
	for _, l := range h.legs(run.ID) {
		for _, s := range steps {
			if l.StepID != nil && *l.StepID == s.ID && s.Use == "run-job" {
				legStep = &l
			}
		}
	}
	if legStep == nil || legStep.Service != "" || legStep.State != "pending" {
		t.Errorf("run-job makes one pending leg with no service: %+v", legStep)
	}
}

func TestRunJobPlanRefusalsNameTheJob(t *testing.T) {
	h := newHarness(t, harnessOptions{steps: runJobParentSteps()})
	ctx := context.Background()
	other, err := store.CreateFolder(ctx, h.pool, "restricted")
	if err != nil {
		t.Fatalf("CreateFolder: %v", err)
	}
	h.addJob(childJob("child", "s5"), other.ID)
	inFolderOnly := auth.Principal{UserID: h.starter.UserID, Email: h.starter.Email, Grants: []store.Grant{{Action: "run", FolderID: h.folderID}}}

	_, err = h.eng.Create(ctx, inFolderOnly, h.sourceID, testEnvironment, selection("s1"), "web", false)
	var authority *TreeAuthorityError
	if !errors.Is(err, ErrForbidden) || !errors.As(err, &authority) || !strings.Contains(err.Error(), `job "child"`) || !strings.Contains(err.Error(), `step "child"`) {
		t.Fatalf("a requester who may not run the child is refused naming it: %v", err)
	}
	if runs, _ := store.ListRuns(ctx, h.pool, store.RunFilter{}); len(runs) != 0 {
		t.Errorf("nothing was created: %d runs", len(runs))
	}
	if _, err := h.eng.Create(ctx, h.starter, h.sourceID, testEnvironment, selection("s1"), "web", false); err != nil {
		t.Errorf("a requester who may run both: %v", err)
	}
}

func TestRunJobPlanProblemsOfTheChildAreTheParents(t *testing.T) {
	h := newHarness(t, harnessOptions{steps: runJobParentSteps()})
	wrongLabel := childJob("child", "s5")
	wrongLabel.Labels = []string{"prod"}
	sourceID := h.addJob(wrongLabel, h.folderID)
	_, err := h.eng.Create(context.Background(), h.starter, h.sourceID, testEnvironment, selection("s1"), "web", false)
	if !errors.Is(err, ErrNotRunnable) || !strings.Contains(err.Error(), `does not offer label "dev"`) {
		t.Fatalf("the child must offer the environment's label: %v", err)
	}

	h.saveJobOf(sourceID, childJob("child", "s5"), "jobcommit-child-2")
	h.job.Steps[1].Versions = ""
	h.job.Steps[1].GroupVersions = map[string]string{"g": "not a version"}
	h.saveJobOf(h.sourceID, h.job, "jobcommit2")
	_, err = h.eng.Create(context.Background(), h.starter, h.sourceID, testEnvironment, selection("s1"), "web", false)
	var selectionErr *SelectionError
	if !errors.As(err, &selectionErr) || !strings.Contains(err.Error(), `job "child", started by step "child"`) {
		t.Fatalf("the child's plan problems are the parent's, naming the job: %v", err)
	}
}

func TestRunJobApprovalCoversTheTreeAndTheApproverMayApproveEachJob(t *testing.T) {
	h := newHarness(t, harnessOptions{steps: runJobParentSteps()})
	ctx := context.Background()
	other, err := store.CreateFolder(ctx, h.pool, "restricted")
	if err != nil {
		t.Fatalf("CreateFolder: %v", err)
	}
	needsApproval := childJob("child", "s5")
	needsApproval.Approval = &spec.Approval{Labels: []string{testLabel}}
	h.addJob(needsApproval, other.ID)

	run := h.create(h.starter, false, "s1")
	if !run.ApprovalRequired {
		t.Fatal("the parent needs approval because a job it starts does")
	}
	h.advance(run.ID)
	h.resolved(run.ID)
	h.advance(run.ID)
	if err := h.eng.Start(ctx, h.starter, run.ID); err != nil {
		t.Fatalf("Start: %v", err)
	}
	h.expectState(run.ID, "waiting_approval")

	inParentFolder := auth.Principal{UserID: h.approver.UserID, Email: h.approver.Email, Grants: []store.Grant{{Action: "approve", FolderID: h.folderID}}}
	err = h.eng.Approve(ctx, inParentFolder, run.ID, h.run(run.ID).ManifestID, "")
	if !errors.Is(err, ErrForbidden) || !strings.Contains(err.Error(), `job "child"`) {
		t.Fatalf("an approver who may not approve the child is refused naming it: %v", err)
	}
	h.expectState(run.ID, "waiting_approval")
	if err := h.eng.Approve(ctx, h.approver, run.ID, h.run(run.ID).ManifestID, ""); err != nil {
		t.Fatalf("an approver of every job: %v", err)
	}
}

func TestRunJobStartIsRefusedWhenTheRequesterLostTheChild(t *testing.T) {
	h := newHarness(t, harnessOptions{steps: runJobParentSteps()})
	h.addJob(childJob("child", "s5"), h.folderID)
	run := h.planned(h.starter, "s1")
	var tree []PlannedChild
	if err := json.Unmarshal(h.run(run.ID).Tree, &tree); err != nil || len(tree) != 1 {
		t.Fatalf("tree: %v %v", tree, err)
	}
	narrow := auth.Principal{UserID: h.starter.UserID, Email: h.starter.Email, Grants: []store.Grant{{Action: "run", Environment: testEnvironment, FolderID: h.folderID + 1000}}}
	narrow.Grants = append(narrow.Grants, store.Grant{Action: "run", FolderID: h.folderID})
	// Pinned at creation: the child's folder is what was approved, not what the job source says now.
	if err := checkTreeAuthority(narrow, auth.Run, h.run(run.ID)); err != nil {
		t.Errorf("a person who may run the pinned folder: %v", err)
	}
	none := auth.Principal{UserID: h.starter.UserID, Email: h.starter.Email}
	if err := checkTreeAuthority(none, auth.Run, h.run(run.ID)); !errors.Is(err, ErrForbidden) || !strings.Contains(err.Error(), `job "child"`) {
		t.Errorf("a person who may not: %v", err)
	}
}
