//go:build integration

package engine

import (
	"context"
	"encoding/json"
	"fmt"
	"testing"

	"github.com/rcss-labs/yumdrake/internal/manifest"
	"github.com/rcss-labs/yumdrake/internal/spec"
	"github.com/rcss-labs/yumdrake/internal/store"
)

func taskDefinitionOf(service string, revision int) string {
	return fmt.Sprintf("arn:aws:ecs:eu-west-1:1:task-definition/%s:%d", service, revision)
}

// recordDeploy records the operation an ecs-deploy leg writes when it has put
// the service on a revision.
func (h *harness) recordDeploy(legID int64, service string, revision int, state string) {
	h.t.Helper()
	intent := fmt.Sprintf(`{"cluster":"c","service":%q,"task_definition":%q}`, service, taskDefinitionOf(service, revision))
	h.recordOpWithIntent(legID, "update-service", state, intent)
}

// childManifest is the plan the run was made from, as stored on the child run.
func (h *harness) childManifest(runID int64) manifest.Manifest {
	h.t.Helper()
	var m manifest.Manifest
	if err := json.Unmarshal(h.run(runID).Manifest, &m); err != nil {
		h.t.Fatalf("manifest of run %d: %v", runID, err)
	}
	return m
}

func (h *harness) serviceOf(m manifest.Manifest, name string) manifest.Service {
	h.t.Helper()
	for _, s := range m.Services {
		if s.Name == name {
			return s
		}
	}
	h.t.Fatalf("manifest has no service %s", name)
	return manifest.Service{}
}

// A parent step ordered before a run-job step puts the service on a new
// revision: the child replaces that revision, so it is what the child records as
// the previous state (for its own restore), not the revision of planning time.
func TestRunJobChildRecordsTheStateTheParentLeftAsItsPreviousState(t *testing.T) {
	h := newHarness(t, harnessOptions{steps: runJobParentSteps()})
	parent := h.parentWithChild(childJob("child", "s1"))
	deploy := h.stepLeg(parent.ID, "deploy", "s1")
	h.recordDeploy(deploy.ID, "s1", 2, "done")
	h.setLeg(deploy.ID, "succeeded")
	h.advance(parent.ID)

	child := h.onlyChild(parent.ID)
	m := h.childManifest(child.ID)
	s1 := h.serviceOf(m, "s1")
	if s1.PreviousTaskDefinition != taskDefinitionOf("s1", 2) {
		t.Errorf("previous task definition = %q, want the revision the parent left", s1.PreviousTaskDefinition)
	}
	if s1.PreviousVersion != "1.0" {
		t.Errorf("previous version = %q, want the version the parent deployed", s1.PreviousVersion)
	}
	// What the child deploys is what was pinned.
	if s1.ImageDigest != "sha256:cccc" || s1.Version != "1.0" {
		t.Errorf("the child's pins changed: %+v", s1)
	}
	if m.ID != manifest.Identity(m) || child.ManifestID != m.ID {
		t.Errorf("the stored identity does not match the plan")
	}
}

// Only what the tree did counts: another run's change, an operation that did not
// end, and one that is no change of the revision leave the planning-time state.
func TestRunJobChildKeepsThePlanningStateUnlessTheTreeLeftAnother(t *testing.T) {
	h := newHarness(t, harnessOptions{steps: runJobParentSteps()})
	parent := h.parentWithChild(childJob("child", "s1"))
	outside := h.create(h.starter, false, "s1") // a run of the same job, outside the tree
	h.recordDeploy(h.stepLeg(outside.ID, "deploy", "s1").ID, "s1", 9, "done")

	deploy := h.stepLeg(parent.ID, "deploy", "s1")
	h.recordDeploy(deploy.ID, "s1", 2, "intended") // sent, not recorded as done
	h.recordOpWithIntent(deploy.ID, "set-desired-count", "done", `{"count":3}`)
	h.setLeg(deploy.ID, "succeeded")
	h.advance(parent.ID)

	s1 := h.serviceOf(h.childManifest(h.onlyChild(parent.ID).ID), "s1")
	if s1.PreviousTaskDefinition != taskDefinitionOf("s1", 1) || s1.PreviousVersion != "0.9" {
		t.Errorf("the child keeps what planning saw: %+v", s1)
	}
}

// Two jobs started one after the other: the second replaces what the first left.
func TestRunJobSecondChildOnTheSameServiceStartsFromWhatTheFirstLeft(t *testing.T) {
	h := newHarness(t, harnessOptions{steps: []spec.Step{
		{Name: "deploy", Use: "ecs-deploy", Group: "g"},
		{Name: "one", Use: "run-job", Job: "first", Versions: "same", Needs: []spec.Need{{Step: "deploy", Scope: "step"}}},
		{Name: "two", Use: "run-job", Job: "second", Versions: "same", Needs: []spec.Need{{Step: "one", Scope: "step"}}},
	}})
	h.addJob(childJob("first", "s1"), h.folderID)
	h.addJob(childJob("second", "s1"), h.folderID)
	parent := h.parentWithChild(spec.Job{}, true)
	deploy := h.stepLeg(parent.ID, "deploy", "s1")
	h.recordDeploy(deploy.ID, "s1", 2, "done")
	h.setLeg(deploy.ID, "succeeded")
	h.advance(parent.ID)

	children, _ := store.ChildrenOfRun(context.Background(), h.pool, parent.ID)
	if len(children) != 1 {
		t.Fatalf("the first job only is started: %d children", len(children))
	}
	first := children[0]
	if got := h.serviceOf(h.childManifest(first.ID), "s1").PreviousTaskDefinition; got != taskDefinitionOf("s1", 2) {
		t.Errorf("the first child replaces the parent's revision: %q", got)
	}
	h.recordDeploy(h.stepLeg(first.ID, "deploy", "s1").ID, "s1", 3, "done")
	h.finishChild(first.ID, "succeeded")
	h.advance(parent.ID)

	children, _ = store.ChildrenOfRun(context.Background(), h.pool, parent.ID)
	if len(children) != 2 {
		t.Fatalf("the second job starts once the first ended: %d children", len(children))
	}
	if got := h.serviceOf(h.childManifest(children[1].ID), "s1").PreviousTaskDefinition; got != taskDefinitionOf("s1", 3) {
		t.Errorf("the second child replaces what the first left, not the parent's: %q", got)
	}
}

// A config file the tree wrote is what the child replaces: its stored copy is the
// parent's, found in the parent's plan.
func TestRunJobChildRecordsTheConfigTheParentWroteAsItsPreviousFile(t *testing.T) {
	h := newHarness(t, harnessOptions{steps: runJobParentSteps()})
	h.addJob(childJob("child", "s1"), h.folderID)
	run := h.create(h.starter, false, "s1")
	h.advance(run.ID)
	h.resolvedWithTree(run.ID, func(m *manifest.Manifest) {
		m.Services[0].Config = []manifest.ConfigItem{{Kind: "toml", Name: "app", Destination: "s3://cfg/staging/s1.toml", SHA256: "parent-new", ArtifactKey: "parent-s1-new"}}
	})
	h.advance(run.ID)
	if err := h.eng.Start(context.Background(), h.starter, run.ID); err != nil {
		t.Fatal(err)
	}
	h.pastRevalidation(run.ID)
	deploy := h.stepLeg(run.ID, "deploy", "s1")
	h.recordOpWithIntent(deploy.ID, "put-config", "done", `{"destination":"s3://cfg/staging/s1.toml","sha256":"parent-new","size":4}`)
	h.setLeg(deploy.ID, "succeeded")
	h.advance(run.ID)

	item := h.serviceOf(h.childManifest(h.onlyChild(run.ID).ID), "s1").Config[0]
	if !item.PreviousExists || item.PreviousSHA256 != "parent-new" || item.PreviousArtifactKey != "parent-s1-new" || item.SHA256 != "child-new" || item.Change != "changed" {
		t.Errorf("config item = %+v", item)
	}
}
