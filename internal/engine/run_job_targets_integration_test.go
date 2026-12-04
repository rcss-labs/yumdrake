//go:build integration

package engine

import (
	"context"
	"fmt"
	"testing"

	"github.com/rcss-labs/yumdrake/internal/manifest"
	"github.com/rcss-labs/yumdrake/internal/spec"
)

const (
	targetFunction     = "orders"
	targetDistribution = "arn:aws:cloudfront::111122223333:distribution/E1ABC"
)

// childWith gives the plan of the job "child" one step plan for the service s1.
func (h *harness) childWith(plan manifest.StepPlan) {
	h.childShape = func(job string, m *manifest.Manifest) {
		if job != "child" {
			return
		}
		for i := range m.Services {
			if m.Services[i].Name == "s1" {
				m.Services[i].Steps = []manifest.StepPlan{plan}
			}
		}
	}
}

// startedAfter runs the parent's deploy leg, which records the operations the
// test gives (name, state, intent, result), and lets the run-job step start the
// child; it returns the plan the child was started with.
func (h *harness) startedAfter(ops ...recordedOp) manifest.Manifest {
	h.t.Helper()
	parent := h.parentWithChild(childJob("child", "s1"))
	deploy := h.stepLeg(parent.ID, "deploy", "s1")
	for _, op := range ops {
		h.recordFull(deploy.ID, op)
	}
	h.setLeg(deploy.ID, "succeeded")
	h.advance(parent.ID)
	return h.childManifest(h.onlyChild(parent.ID).ID)
}

type recordedOp struct{ name, state, intent, result string }

func (h *harness) recordFull(legID int64, op recordedOp) {
	h.t.Helper()
	if _, err := h.pool.Exec(context.Background(),
		`INSERT INTO operations (leg_id, seq, name, key, intent, result, state, at)
		 VALUES ($1, (SELECT coalesce(max(seq), 0) + 1 FROM operations WHERE leg_id = $1), $2, $2 || '-' || (SELECT coalesce(max(seq), 0) + 1 FROM operations WHERE leg_id = $1), $3::jsonb, NULLIF($4, '')::jsonb, $5, now())`,
		legID, op.name, op.intent, op.result, op.state); err != nil {
		h.t.Fatalf("record op: %v", err)
	}
}

func stepOf(m manifest.Manifest) manifest.StepPlan {
	return m.Services[0].Steps[0]
}

func aliasMove(alias, from, to string) recordedOp {
	return recordedOp{"update-alias", "done",
		fmt.Sprintf(`{"function":%q,"region":"eu-west-1","alias":%q,"from":%q,"to":%q}`, targetFunction, alias, from, to), fmt.Sprintf(`{"version":%q}`, to)}
}

func lambdaPlan() manifest.StepPlan {
	return manifest.StepPlan{Name: "fn", Use: "lambda-deploy", Lambda: &manifest.PlannedLambda{
		Function: targetFunction, Region: "eu-west-1", PackageType: "Zip", Alias: "live", AliasVersion: "3", Restorable: true}}
}

// A function the parent moved an alias of: the child replaces the version the
// parent set, so that is the version it records, and the one its restore goes back to.
func TestRunJobChildRecordsTheAliasVersionTheTreeLeft(t *testing.T) {
	h := newHarness(t, harnessOptions{steps: runJobParentSteps()})
	h.childWith(lambdaPlan())
	plan := stepOf(h.startedAfter(aliasMove("live", "3", "4")))
	if plan.Lambda.AliasVersion != "4" {
		t.Errorf("alias version = %q, want the version the parent set", plan.Lambda.AliasVersion)
	}
	if plan.Lambda.Function != targetFunction || plan.Lambda.Alias != "live" || !plan.Lambda.Restorable {
		t.Errorf("the rest of the plan changed: %+v", plan.Lambda)
	}
}

func TestRunJobChildKeepsThePlannedAliasVersionUnlessTheTreeMovedThatAlias(t *testing.T) {
	cases := map[string][]recordedOp{
		"another alias":    {aliasMove("beta", "3", "7")},
		"not done":         {{"update-alias", "intended", `{"function":"orders","region":"eu-west-1","alias":"live","from":"3","to":"4"}`, ""}},
		"another function": {{"update-alias", "done", `{"function":"billing","region":"eu-west-1","alias":"live","from":"3","to":"4"}`, `{"version":"4"}`}},
	}
	for name, ops := range cases {
		t.Run(name, func(t *testing.T) {
			h := newHarness(t, harnessOptions{steps: runJobParentSteps()})
			h.childWith(lambdaPlan())
			if got := stepOf(h.startedAfter(ops...)).Lambda.AliasVersion; got != "3" {
				t.Errorf("alias version = %q, want the planned 3", got)
			}
		})
	}
}

func TestRunJobChildKeepsThePlannedAliasVersionWhenAnotherRunMovedIt(t *testing.T) {
	h := newHarness(t, harnessOptions{steps: runJobParentSteps()})
	h.childWith(lambdaPlan())
	parent := h.parentWithChild(childJob("child", "s1"))
	outside := h.create(h.starter, false, "s1")
	h.recordFull(h.stepLeg(outside.ID, "deploy", "s1").ID, aliasMove("live", "3", "9"))
	deploy := h.stepLeg(parent.ID, "deploy", "s1")
	h.setLeg(deploy.ID, "succeeded")
	h.advance(parent.ID)
	if got := stepOf(h.childManifest(h.onlyChild(parent.ID).ID)).Lambda.AliasVersion; got != "3" {
		t.Errorf("alias version = %q, want the planned 3", got)
	}
}

func originSwitch(behaviour, from, to, etag string) recordedOp {
	return recordedOp{"update-origin", "done",
		fmt.Sprintf(`{"distribution":%q,"behaviour":%q,"from":%q,"to":%q,"if_match":"E-before"}`, targetDistribution, behaviour, from, to),
		fmt.Sprintf(`{"etag":%q}`, etag)}
}

func originPlan() manifest.StepPlan {
	return manifest.StepPlan{Name: "switch", Use: "cf-origin", Distribution: targetDistribution,
		CFOrigin: &manifest.PlannedOrigin{Behaviour: "default", Now: "blue", Target: "green", ETag: "E1"}}
}

// A distribution the parent switched: the child's update is sent under the
// version the parent's update left, and it replaces the origin the parent set.
func TestRunJobChildRecordsTheDistributionVersionAndOriginTheTreeLeft(t *testing.T) {
	h := newHarness(t, harnessOptions{steps: runJobParentSteps()})
	h.childWith(originPlan())
	plan := stepOf(h.startedAfter(originSwitch("default", "blue", "green", "E2"), originSwitch("/api", "x", "y", "E3")))
	got := plan.CFOrigin
	if got.ETag != "E3" || got.Now != "green" || got.Target != "green" || !got.Unchanged {
		t.Errorf("origin plan = %+v, want the last version of the distribution (E3), the origin the parent set as now", got)
	}
}

func TestRunJobChildKeepsThePlannedOriginUnlessTheTreeSwitchedThatDistribution(t *testing.T) {
	other := originSwitch("default", "blue", "green", "E2")
	other.intent = `{"distribution":"arn:aws:cloudfront::111122223333:distribution/EOTHER","behaviour":"default","from":"blue","to":"green"}`
	cases := map[string][]recordedOp{
		"another distribution": {other},
		"not done":             {{"update-origin", "intended", `{"distribution":"` + targetDistribution + `","behaviour":"default","from":"blue","to":"green"}`, ""}},
		"no version recorded":  {{"update-origin", "done", `{"distribution":"` + targetDistribution + `","behaviour":"default","from":"blue","to":"green"}`, `{}`}},
	}
	for name, ops := range cases {
		t.Run(name, func(t *testing.T) {
			h := newHarness(t, harnessOptions{steps: runJobParentSteps()})
			h.childWith(originPlan())
			got := stepOf(h.startedAfter(ops...)).CFOrigin
			if got.ETag != "E1" || got.Now != "blue" || got.Unchanged {
				t.Errorf("origin plan = %+v, want the planned one", got)
			}
		})
	}
}

// What a started job uses or removes is what the approver approved: whatever the
// tree wrote to S3, the child's pins stay as planned.
func TestRunJobChildKeepsItsPinnedS3ContentWhateverTheTreeWrote(t *testing.T) {
	wrote := recordedOp{"put-objects", "done", `{"to":"s3://data/k/"}`,
		`{"written_complete":true,"written":[{"bucket":"data","key":"k/file","etag":"\"e2\"","version_id":"v2","size":5}]}`}
	objectPin := manifest.PinnedObject{Key: "k/file", ETag: `"e1"`, VersionID: "v1", Size: 3}
	t.Run("get of one object", func(t *testing.T) {
		h := newHarness(t, harnessOptions{steps: runJobParentSteps()})
		h.childWith(manifest.StepPlan{Name: "fetch", Use: "s3-action", Do: "get", From: "s3://data/k/file", FromAccount: testAWSAccount, To: "in/file",
			Source: &manifest.PinnedSource{Count: 1, Objects: []manifest.PinnedObject{objectPin}}})
		got := stepOf(h.startedAfter(wrote)).Source
		if got.Count != 1 || len(got.Objects) != 1 || got.Objects[0] != objectPin {
			t.Errorf("source = %+v, want the planned object", got)
		}
	})
	t.Run("get of a prefix", func(t *testing.T) {
		h := newHarness(t, harnessOptions{steps: runJobParentSteps()})
		h.childWith(manifest.StepPlan{Name: "fetch", Use: "s3-action", Do: "get", From: "s3://data/k/", FromAccount: testAWSAccount, To: "in/",
			Source: &manifest.PinnedSource{Prefix: true, Count: 1, TotalSize: 3, ListHash: "planned", Objects: []manifest.PinnedObject{objectPin}}})
		got := stepOf(h.startedAfter(wrote)).Source
		if got.Count != 1 || got.ListHash != "planned" || got.TotalSize != 3 || got.Objects[0] != objectPin {
			t.Errorf("source = %+v, want the planned listing", got)
		}
	})
	t.Run("delete", func(t *testing.T) {
		h := newHarness(t, harnessOptions{steps: runJobParentSteps()})
		h.childWith(manifest.StepPlan{Name: "clean", Use: "s3-action", Do: "delete", Target: "s3://data/k/", Account: testAWSAccount,
			Matched: &manifest.Matched{Count: 1, TotalSize: 2, KeysHash: "planned", Keys: []string{"k/a"}}})
		got := stepOf(h.startedAfter(wrote)).Matched
		if got.Count != 1 || got.TotalSize != 2 || got.KeysHash != "planned" || len(got.Keys) != 1 || got.Keys[0] != "k/a" {
			t.Errorf("matched = %+v, want exactly the planned keys", got)
		}
	})
	t.Run("lambda package", func(t *testing.T) {
		h := newHarness(t, harnessOptions{steps: runJobParentSteps()})
		plan := lambdaPlan()
		plan.From, plan.FromAccount = "s3://data/k/file", testAWSAccount
		plan.Source = &manifest.PinnedSource{Count: 1, Objects: []manifest.PinnedObject{objectPin}}
		h.childWith(plan)
		got := stepOf(h.startedAfter(wrote)).Source
		if got == nil || len(got.Objects) != 1 || got.Objects[0] != objectPin {
			t.Errorf("package = %+v, want the planned one", got)
		}
	})
}

// The child's job is two levels below the step of the root run that changed the
// service: the whole tree counts, not only the run that starts the child.
func TestRunJobGrandchildFollowsItsGrandparentsStepOnTheSameService(t *testing.T) {
	h := newHarness(t, harnessOptions{steps: runJobParentSteps()})
	middle := spec.Job{
		ID: "child", Title: "child", Labels: []string{testLabel},
		Groups: []spec.Group{{ID: "g", Services: []string{"s5"}}},
		Steps: []spec.Step{
			{Name: "deploy", Use: "ecs-deploy", Group: "g"},
			{Name: "leaf", Use: "run-job", Job: "leaf", Versions: "same", Needs: []spec.Need{{Step: "deploy", Scope: "step"}}},
		},
	}
	h.addJob(childJob("leaf", "s1"), h.folderID)
	root := h.parentWithChild(middle)
	deploy := h.stepLeg(root.ID, "deploy", "s1")
	h.recordDeploy(deploy.ID, "s1", 2, "done")
	h.setLeg(deploy.ID, "succeeded")
	h.advance(root.ID)

	mid := h.onlyChild(root.ID)
	h.pastRevalidation(mid.ID)
	h.setLeg(h.stepLeg(mid.ID, "deploy", "s5").ID, "succeeded")
	h.advance(mid.ID)

	leaf := h.onlyChild(mid.ID)
	if got := h.serviceOf(h.childManifest(leaf.ID), "s1").PreviousTaskDefinition; got != taskDefinitionOf("s1", 2) {
		t.Errorf("the grandchild replaces what the root's step left: %q", got)
	}
}

// An update-alias operation that did not record the version it moved to leaves
// the planning-time alias version.
func TestRunJobChildKeepsThePlannedAliasVersionWhenTheUpdateRecordedNoVersion(t *testing.T) {
	h := newHarness(t, harnessOptions{steps: runJobParentSteps()})
	h.childWith(lambdaPlan())
	op := recordedOp{"update-alias", "done",
		fmt.Sprintf(`{"function":%q,"region":"eu-west-1","alias":"live","from":"3"}`, targetFunction), ""}
	if got := stepOf(h.startedAfter(op)).Lambda.AliasVersion; got != "3" {
		t.Errorf("alias version = %q, want the planned 3", got)
	}
}
