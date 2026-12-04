package resolve_test

import (
	"context"
	"encoding/json"
	"strings"
	"testing"
	"time"

	"github.com/rcss-labs/yumdrake/internal/engine"
	"github.com/rcss-labs/yumdrake/internal/queue"
	"github.com/rcss-labs/yumdrake/internal/spec"
	"github.com/rcss-labs/yumdrake/internal/store"
)

// childSetup carries the claimed task.
type childSetup struct{ Task queue.Claimed }

// startingTree makes the claimed run a parent whose one run-job step starts the
// job "kid", whose steps are the given ones.
func startingTree(t *testing.T, steps []spec.Step) (*frontendHarness, childSetup) {
	t.Helper()
	h, task := newFrontendHarness(t, []spec.Step{{Name: "go", Use: "run-job", Job: "kid", Versions: "same"}})
	kid := spec.Job{ID: "kid", Labels: []string{"prod"}, Groups: []spec.Group{{ID: "site", Services: []string{"site"}}}, Steps: steps}
	snapshot, err := json.Marshal(kid)
	if err != nil {
		t.Fatal(err)
	}
	tree, err := json.Marshal([]engine.PlannedChild{{
		Step: "go", Job: "kid", JobSnapshot: snapshot, JobCommit: "kid-commit",
		Selection: engine.Selection{"site": {Version: "1.2.3", Services: map[string]string{"site": ""}}},
	}})
	if err != nil {
		t.Fatal(err)
	}
	task.Run.Tree = tree
	return h, childSetup{Task: task}
}

func TestStartedJobsPlanKeepsRunUnexpandedAndTheParentsLogHoldsNoDetail(t *testing.T) {
	h, setup := startingTree(t, []spec.Step{slackStep("run {run} of {service}")})
	out, m := h.run(t, setup.Task)
	if out.State != "succeeded" {
		t.Fatalf("State = %q (%s: %s)", out.State, out.FailureShort, out.FailureDetail)
	}
	if len(m.Children) != 1 {
		t.Fatalf("children = %+v", m.Children)
	}
	text := serviceOf(t, m.Children[0].Manifest, "site").Steps[0].Text
	if want := "run " + engine.ChildRunToken + " of site"; text != want {
		t.Errorf("the child's text = %q, want {run} kept as the token the child's own number replaces: %q", text, want)
	}
	logged := h.env.text()
	if !strings.Contains(logged, "Planned job kid for step go") {
		t.Errorf("the parent's log names the job and step:\n%s", logged)
	}
	for _, leaked := range []string{"site-bucket", "ECS service", "#support"} {
		if strings.Contains(logged, leaked) {
			t.Errorf("the parent's log holds detail of the started job (%q):\n%s", leaked, logged)
		}
	}
}

func TestStartedJobsForeignEnvironmentFreezeHoldsThePlan(t *testing.T) {
	const foreign = "999900001111"
	h, setup := startingTree(t, []spec.Step{{Name: "wipe", Use: "s3-action", Do: "delete", Group: "site", Target: "s3://old-bucket/x/", Account: foreign, MaxObjects: 5}})
	inv := inventory()
	inv.Environments = append(inv.Environments, spec.Environment{Name: "prod-2", Label: "prod", AWSAccount: foreign})
	inv.Services["site"] = spec.Service{Name: "site", Environments: map[string]spec.ServiceEnv{
		"prod-1": {Vars: map[string]string{"bucket": "b"}}, "prod-2": {Vars: map[string]string{"bucket": "b"}},
	}}
	h.deps.Inventory = func(context.Context, int64) (spec.Inventory, error) { return inv, nil }
	setup.Task.Leg.Input = store.FreezesInput([]store.Freeze{{Environment: "prod-2", Reason: "foreign freeze", ExpiresAt: time.Now().Add(time.Hour)}})
	_, m := h.run(t, setup.Task)
	if len(m.Children) != 1 {
		t.Fatalf("children = %+v", m.Children)
	}
	found := false
	for _, c := range m.Children[0].Manifest.Checks {
		if c.Name == "Frozen" && c.Status == "failed" && strings.Contains(c.Detail, "foreign freeze") && strings.Contains(c.Detail, "prod-2") {
			found = true
		}
	}
	logged := h.env.text()
	if !strings.Contains(logged, "job kid for step go could not be planned: ") || strings.Contains(logged, "sign-in failed") || strings.Contains(logged, "999900001111") {
		t.Errorf("the parent's log holds a count of problems and no detail of the started job:\n%s", logged)
	}
	if !found {
		t.Errorf("the child's plan has no failed Frozen check for the foreign environment: %+v", m.Children[0].Manifest.Checks)
	}
}
