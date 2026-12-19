package engine

import (
	"testing"

	"github.com/rcss-labs/yumdrake/internal/manifest"
	"github.com/rcss-labs/yumdrake/internal/store"
)

func aliasOperation(name, function, to string) store.TreeOperation {
	return store.TreeOperation{Name: name, Intent: []byte(`{"function":"` + function + `","region":"eu-west-1","alias":"live","from":"7","to":"` + to + `"}`)}
}

// A started job's plan of several functions expects each alias where the tree
// left it, function by function; the plan it was handed is not changed.
func TestARebaseFollowsEachFunctionOfSeveralAndTheStepsThatMoveAliases(t *testing.T) {
	state := newTargetState([]store.TreeOperation{
		aliasOperation("update-alias", "fn-a", "8"),
		aliasOperation("update-alias", "fn-b", "9"),
		aliasOperation("revert-alias", "fn-b", "7"), // fn-b was moved back by its leg
	})
	lambdas := func() []manifest.PlannedLambda {
		return []manifest.PlannedLambda{
			{Function: "fn-a", Region: "eu-west-1", Alias: "live", AliasVersion: "7", TargetVersion: "8", AliasWeights: map[string]float64{"9": 0.5}},
			{Function: "fn-b", Region: "eu-west-1", Alias: "live", AliasVersion: "7", TargetVersion: "8"},
			{Function: "fn-c", Region: "eu-west-1", Alias: "live", AliasVersion: "7", TargetVersion: "8"},
		}
	}
	steps := []manifest.StepPlan{
		{Use: "lambda-deploy", Lambdas: lambdas()},
		{Use: "lambda-alias", Lambdas: lambdas()},
		{Use: "lambda-shift", Lambda: &lambdas()[0]},
		{Use: "lambda-check", Lambdas: lambdas()},
	}
	got := state.rebase(steps)

	for _, i := range []int{0, 1} {
		fns := got[i].Lambdas
		if fns[0].AliasVersion != "8" || fns[0].AliasWeights != nil || fns[1].AliasVersion != "7" || fns[2].AliasVersion != "7" {
			t.Errorf("step %d lambdas = %+v", i, fns)
		}
	}
	// What the step is to do is recomputed: fn-a is now where lambda-alias points it.
	if !got[1].Lambdas[0].InPlace || got[1].Lambdas[1].InPlace || got[0].Lambdas[0].InPlace {
		t.Errorf("in place: alias %+v, deploy %+v", got[1].Lambdas, got[0].Lambdas)
	}
	if one := got[2].Lambda; one == nil || one.AliasVersion != "8" || !one.InPlace || one.AliasWeights != nil {
		t.Errorf("shift lambda = %+v", one)
	}
	if got[3].Lambdas[0].AliasVersion != "7" {
		t.Errorf("a check reads no alias state: %+v", got[3].Lambdas)
	}
	if steps[0].Lambdas[0].AliasVersion != "7" || steps[1].Lambdas[0].AliasWeights == nil || steps[2].Lambda.AliasVersion != "7" {
		t.Errorf("the plan passed in was changed: %+v", steps)
	}
}
