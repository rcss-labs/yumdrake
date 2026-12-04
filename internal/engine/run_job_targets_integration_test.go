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

func written(op, intentTo string, objects ...string) recordedOp {
	list := ""
	for i, o := range objects {
		if i > 0 {
			list += ","
		}
		list += o
	}
	return recordedOp{op, "done", fmt.Sprintf(`{"to":%q}`, intentTo), `{"written_complete":true,"written":[` + list + `]}`}
}

func object(key, etag, version string, size int) string {
	return fmt.Sprintf(`{"bucket":"data","key":%q,"etag":%q,"version_id":%q,"size":%d}`, key, etag, version, size)
}

func getPlan(from string, prefix bool, objects ...manifest.PinnedObject) manifest.StepPlan {
	source := &manifest.PinnedSource{Prefix: prefix, Count: len(objects), Objects: objects}
	if prefix {
		source = manifest.PinPrefix(objects)
	}
	return manifest.StepPlan{Name: "fetch", Use: "s3-action", Do: "get", From: from, FromAccount: testAWSAccount, To: "in/file", Source: source}
}

// An object the parent wrote: the child reads that object, not the one the plan saw.
func TestRunJobChildReadsTheObjectTheTreeWrote(t *testing.T) {
	h := newHarness(t, harnessOptions{steps: runJobParentSteps()})
	h.childWith(getPlan("s3://data/k/file", false, manifest.PinnedObject{Key: "k/file", ETag: `"e1"`, VersionID: "v1", Size: 3}))
	plan := stepOf(h.startedAfter(written("put-objects", "s3://data/k/", object("k/file", `"e2"`, "v2", 5))))
	if got := plan.Source.Objects[0]; got.ETag != `"e2"` || got.VersionID != "v2" || got.Size != 5 || got.Key != "k/file" {
		t.Errorf("pinned object = %+v", got)
	}
}

func TestRunJobChildReadsAPrefixAsTheTreeLeftIt(t *testing.T) {
	h := newHarness(t, harnessOptions{steps: runJobParentSteps()})
	h.childWith(getPlan("s3://data/k/", true,
		manifest.PinnedObject{Key: "k/a", ETag: `"a1"`, Size: 1}, manifest.PinnedObject{Key: "k/b", ETag: `"b1"`, Size: 2}))
	plan := stepOf(h.startedAfter(written("put-objects", "s3://data/k/", object("k/b", `"b2"`, "v9", 4), object("k/c", `"c1"`, "", 6))))
	want := manifest.PinPrefix([]manifest.PinnedObject{
		{Key: "k/a", ETag: `"a1"`, Size: 1}, {Key: "k/b", ETag: `"b2"`, Size: 4}, {Key: "k/c", ETag: `"c1"`, Size: 6}})
	if plan.Source.Count != 3 || plan.Source.ListHash != want.ListHash || plan.Source.TotalSize != 11 {
		t.Errorf("source = %+v, want %+v", plan.Source, want)
	}
}

// A config file the parent wrote is an object too.
func TestRunJobChildReadsTheConfigFileTheTreeWrote(t *testing.T) {
	h := newHarness(t, harnessOptions{steps: runJobParentSteps()})
	h.childWith(getPlan("s3://data/cfg/app.toml", false, manifest.PinnedObject{Key: "cfg/app.toml", ETag: `"e1"`, Size: 3}))
	op := recordedOp{"put-config", "done", `{"destination":"s3://data/cfg/app.toml","sha256":"abc","size":9}`,
		`{"sha256":"abc","written_complete":true,"written":[` + object("cfg/app.toml", `"e7"`, "", 9) + `]}`}
	if got := stepOf(h.startedAfter(op)).Source.Objects[0]; got.ETag != `"e7"` || got.Size != 9 {
		t.Errorf("pinned object = %+v", got)
	}
}

// What the tree left is not known (a delete, a publish, a put that recorded no
// objects, an operation that did not end, a run outside the tree): the plan keeps
// the state it saw and the child is refused as before.
func TestRunJobChildKeepsThePlannedObjectWhenTheTreeLeftNoKnownState(t *testing.T) {
	cases := map[string][]recordedOp{
		"not done":          {{"put-objects", "intended", `{"to":"s3://data/k/"}`, ""}},
		"nothing recorded":  {{"put-objects", "done", `{"to":"s3://data/k/"}`, `{"objects":3}`}},
		"deleted after":     {written("put-objects", "s3://data/k/", object("k/file", `"e2"`, "v2", 5)), {"delete-objects", "done", `{"target":"s3://data/k/"}`, `{"objects":1}`}},
		"published over it": {{"publish-objects", "done", `{"to":"s3://data/k/"}`, ""}},
		"another bucket":    {{"put-objects", "done", `{"to":"s3://elsewhere/k/"}`, `{"written_complete":true,"written":[{"bucket":"elsewhere","key":"k/file","etag":"\"z\"","size":1}]}`}},
	}
	for name, ops := range cases {
		t.Run(name, func(t *testing.T) {
			h := newHarness(t, harnessOptions{steps: runJobParentSteps()})
			h.childWith(getPlan("s3://data/k/file", false, manifest.PinnedObject{Key: "k/file", ETag: `"e1"`, VersionID: "v1", Size: 3}))
			if got := stepOf(h.startedAfter(ops...)).Source.Objects[0]; got.ETag != `"e1"` || got.VersionID != "v1" {
				t.Errorf("pinned object = %+v, want the planned one", got)
			}
		})
	}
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

// A delete refuses an object under its target that the plan did not see: the
// objects the tree wrote there are known, so the child may remove them.
func TestRunJobChildMayDeleteTheObjectsTheTreeWrote(t *testing.T) {
	h := newHarness(t, harnessOptions{steps: runJobParentSteps()})
	h.childWith(manifest.StepPlan{Name: "clean", Use: "s3-action", Do: "delete", Target: "s3://data/k/", Account: testAWSAccount,
		Matched: &manifest.Matched{Count: 1, TotalSize: 2, KeysHash: manifest.HashKeys([]string{"k/a"}), Keys: []string{"k/a"}}})
	plan := stepOf(h.startedAfter(written("put-objects", "s3://data/k/", object("k/b", `"b1"`, "", 5))))
	want := []string{"k/a", "k/b"}
	if got := plan.Matched; got.Count != 2 || got.TotalSize != 7 || got.KeysHash != manifest.HashKeys(want) || len(got.Keys) != 2 || got.Keys[1] != "k/b" {
		t.Errorf("matched = %+v", got)
	}
}

func TestRunJobChildKeepsThePlannedDeleteWhenTheTreePublishedUnderItsTarget(t *testing.T) {
	h := newHarness(t, harnessOptions{steps: runJobParentSteps()})
	h.childWith(manifest.StepPlan{Name: "clean", Use: "s3-action", Do: "delete", Target: "s3://data/k/", Account: testAWSAccount,
		Matched: &manifest.Matched{Count: 1, TotalSize: 2, KeysHash: manifest.HashKeys([]string{"k/a"}), Keys: []string{"k/a"}}})
	plan := stepOf(h.startedAfter(recordedOp{"publish-objects", "done", `{"to":"s3://data/k/"}`, ""}))
	if got := plan.Matched; got.Count != 1 || got.KeysHash != manifest.HashKeys([]string{"k/a"}) {
		t.Errorf("matched = %+v", got)
	}
}
