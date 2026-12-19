//go:build integration

package engine

import (
	"context"
	"fmt"
	"reflect"
	"slices"
	"testing"

	"github.com/rcss-labs/yumdrake/internal/manifest"
	"github.com/rcss-labs/yumdrake/internal/store"
)

// lambdaMove is one operation a lambda leg recorded as done.
type lambdaMove struct {
	op, function, to string
	fromWeights      string // JSON object, or ""
}

// finishedAliasRun is a succeeded run whose step "copy" (the use given) of the
// service misc recorded the moves given, in order.
func (h *harness) finishedAliasRun(use string, moves ...lambdaMove) store.Run {
	h.t.Helper()
	service := manifest.Service{Name: "misc", Group: "r", Steps: []manifest.StepPlan{{Name: "copy", Use: use}}}
	run := h.plannedSite(h.starter, Selection{"r": {Services: map[string]string{"misc": ""}}}, []manifest.Service{service})
	h.endRun(run.ID, "succeeded")
	if _, err := h.pool.Exec(context.Background(), `UPDATE run_steps SET use = $2 WHERE run_id = $1 AND name = 'copy'`, run.ID, use); err != nil {
		h.t.Fatal(err)
	}
	leg := h.stepLeg(run.ID, "copy", "misc")
	for i, move := range moves {
		weights := ""
		if move.fromWeights != "" {
			weights = `,"from_weights":` + move.fromWeights
		}
		intent := fmt.Sprintf(`{"function":%q,"region":"eu-west-1","alias":"live","from":"7","to":%q%s}`, move.function, move.to, weights)
		if _, err := h.pool.Exec(context.Background(),
			`INSERT INTO operations (leg_id, seq, name, key, intent, state, at) VALUES ($1, $2::int, $3, $4, $5::jsonb, 'done', now())`,
			leg.ID, i+1, move.op, fmt.Sprintf("%s-%d", move.op, i+1), intent); err != nil {
			h.t.Fatalf("record op: %v", err)
		}
	}
	return h.run(run.ID)
}

func lambdasOf(scopes RestoreScopes) []LambdaSource {
	if scope := scopes["misc"]; scope != nil {
		return scope.Lambdas
	}
	return nil
}

func TestRestoreScopeListsEveryFunctionAStepMovedWithTheWeightsItReset(t *testing.T) {
	h := newSiteHarness(t, harnessOptions{})
	source := h.finishedAliasRun("lambda-alias",
		lambdaMove{"update-alias", "fn-a", "8", `{"9":0.1}`}, lambdaMove{"update-alias", "fn-b", "8", ""})
	scopes, err := LoadRestoreScopes(context.Background(), h.pool, source.ID)
	if err != nil {
		t.Fatal(err)
	}
	want := []LambdaSource{
		{Step: "copy", Use: "lambda-alias", Function: "fn-a", Region: "eu-west-1", Alias: "live", From: "7", To: "8", FromWeights: map[string]float64{"9": 0.1}},
		{Step: "copy", Use: "lambda-alias", Function: "fn-b", Region: "eu-west-1", Alias: "live", From: "7", To: "8"},
	}
	if got := lambdasOf(scopes); !reflect.DeepEqual(got, want) {
		t.Errorf("Lambdas = %+v, want %+v", got, want)
	}
}

func TestRestoreScopeAcceptsALambdaShiftAndSkipsAMoveTheLegUndid(t *testing.T) {
	h := newSiteHarness(t, harnessOptions{})
	shift := h.finishedAliasRun("lambda-shift",
		lambdaMove{op: "shift-alias", function: "fn-a", to: "8"}, lambdaMove{op: "update-alias", function: "fn-a", to: "8"})
	scopes, err := LoadRestoreScopes(context.Background(), h.pool, shift.ID)
	if got := lambdasOf(scopes); err != nil || len(got) != 1 || got[0].Use != "lambda-shift" {
		t.Fatalf("shift scope = %+v (%v)", got, err)
	}

	// fn-a was moved and moved back by the same leg; fn-b stays moved.
	undone := h.finishedAliasRun("lambda-deploy",
		lambdaMove{op: "update-alias", function: "fn-a", to: "8"}, lambdaMove{op: "update-alias", function: "fn-b", to: "8"}, lambdaMove{op: "revert-alias", function: "fn-a", to: "7"})
	scopes, err = LoadRestoreScopes(context.Background(), h.pool, undone.ID)
	if err != nil {
		t.Fatal(err)
	}
	var functions []string
	for _, fn := range lambdasOf(scopes) {
		functions = append(functions, fn.Function)
	}
	if !slices.Equal(functions, []string{"fn-b"}) {
		t.Errorf("functions = %v, want only fn-b", functions)
	}

	// Every move undone: nothing to restore.
	allUndone := h.finishedAliasRun("lambda-alias",
		lambdaMove{op: "update-alias", function: "fn-a", to: "8"}, lambdaMove{op: "revert-alias", function: "fn-a", to: "7"})
	scopes, err = LoadRestoreScopes(context.Background(), h.pool, allUndone.ID)
	if got := lambdasOf(scopes); err != nil || len(got) != 0 {
		t.Errorf("scope = %+v (%v), want no lambdas", got, err)
	}
}

func TestAStepThatMovedSeveralFunctionsIsRestoredByOneStepLockingEachFunction(t *testing.T) {
	h := newSiteHarness(t, harnessOptions{})
	source := h.finishedAliasRun("lambda-alias",
		lambdaMove{op: "update-alias", function: "fn-a", to: "8"}, lambdaMove{op: "update-alias", function: "fn-b", to: "8"})
	restore, err := h.eng.CreateRestore(context.Background(), h.starter, source.ID, nil, "cli", false)
	if err != nil {
		t.Fatalf("CreateRestore: %v", err)
	}
	if got := stepNames(h.stepsOf(restore.ID)); !slices.Equal(got, []string{"restore-lambda-copy"}) {
		t.Errorf("steps = %v", got)
	}
	want := []string{"lambda:" + testAWSAccount + ":eu-west-1:fn-a", "lambda:" + testAWSAccount + ":eu-west-1:fn-b"}
	if got := h.run(restore.ID).LockResources; !slices.Equal(got, want) {
		t.Errorf("lock resources = %v, want %v", got, want)
	}
}
