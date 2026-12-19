package manifest

import "testing"

func lambdaManifest(mutate func(*StepPlan)) Manifest {
	plan := StepPlan{Name: "deploy-fn", Use: "lambda-deploy", From: "s3://builds/orders.zip", Lambda: &PlannedLambda{
		Function: "orders-fn", Region: "eu-west-1", PackageType: "Zip", CodeSHA256: "old=", Alias: "live", AliasVersion: "7", Restorable: true,
	}, Source: &PinnedSource{Count: 1, Objects: []PinnedObject{{Key: "orders.zip", ETag: `"e"`, VersionID: "v1"}}}}
	mutate(&plan)
	m := Manifest{RunID: 1, Environment: "prod", Services: []Service{{Name: "orders", Group: "g", Steps: []StepPlan{plan}}}}
	return m
}

// What the function holds now is shown, not approved; what the run will send and
// what a restore goes back to are the approval.
func TestWhatAFunctionHoldsNowIsNotPartOfTheIdentityButTheSourceAndTheAliasAre(t *testing.T) {
	base := Identity(lambdaManifest(func(*StepPlan) {}))
	if got := Identity(lambdaManifest(func(s *StepPlan) { s.Lambda.CodeSHA256 = "someone-else=" })); got != base {
		t.Error("the code hash the function holds now changed the identity")
	}
	different := map[string]func(*StepPlan){
		"alias version": func(s *StepPlan) { s.Lambda.AliasVersion = "8" },
		"alias":         func(s *StepPlan) { s.Lambda.Alias = "stable" },
		"function":      func(s *StepPlan) { s.Lambda.Function = "other" },
		"source":        func(s *StepPlan) { s.Source.Objects[0].VersionID = "v2" },
		"image":         func(s *StepPlan) { s.Lambda.Image = "repo@sha256:abc" },
		"payload":       func(s *StepPlan) { s.Payload = "{}" },
	}
	for name, mutate := range different {
		if got := Identity(lambdaManifest(mutate)); got == base {
			t.Errorf("%s did not change the identity", name)
		}
	}
}

func TestWhereAliasPointsNowIsNotPartOfTheIdentityOfARestore(t *testing.T) {
	restore := func(now string) Manifest {
		return Manifest{RunID: 2, Environment: "prod", RestoreOf: 1, Services: []Service{{Name: "orders", Steps: []StepPlan{{
			Name: "restore-lambda-deploy-fn", Use: "restore-lambda",
			RestoreLambda: &RestoreLambda{SourceRun: 1, SourceStep: "deploy-fn", Function: "orders-fn", Region: "eu-west-1", Alias: "live", BackTo: "7", SetVersion: "8", AliasNow: now},
		}}}}}
	}
	first, again := restore("8"), restore("8")
	if Identity(first) != Identity(again) {
		t.Fatal("the identity is not stable")
	}
	if Identity(first) != Identity(restore("9")) {
		t.Error("where the alias points now changed the identity")
	}
	other := restore("8")
	other.Services[0].Steps[0].RestoreLambda.BackTo = "6"
	if Identity(other) == Identity(restore("8")) {
		t.Error("the version to go back to did not change the identity")
	}
}

// T5: with several functions, what each function holds now is shown, not
// approved; the alias of a function is.
func TestWhatEachOfSeveralFunctionsHoldsNowIsNotPartOfTheIdentity(t *testing.T) {
	several := func(mutate func(*StepPlan)) Manifest {
		return lambdaManifest(func(s *StepPlan) {
			s.Lambda = nil
			s.Lambdas = []PlannedLambda{
				{Function: "fn-a", Region: "eu-west-1", PackageType: "Zip", CodeSHA256: "a=", Alias: "live", AliasVersion: "7", Restorable: true},
				{Function: "fn-b", Region: "eu-west-1", PackageType: "Zip", CodeSHA256: "b=", Alias: "live", AliasVersion: "7", Restorable: true},
			}
			mutate(s)
		})
	}
	base := Identity(several(func(*StepPlan) {}))
	for i := range 2 {
		if got := Identity(several(func(s *StepPlan) { s.Lambdas[i].CodeSHA256 = "someone-else=" })); got != base {
			t.Errorf("the code hash function %d holds now changed the identity", i)
		}
		if got := Identity(several(func(s *StepPlan) { s.Lambdas[i].AliasVersion = "8" })); got == base {
			t.Errorf("the alias version of function %d did not change the identity", i)
		}
	}
}
