package manifest

import "testing"

func originManifest(mutate func(*StepPlan)) Manifest {
	plan := StepPlan{Name: "switch", Use: "cf-origin", Distribution: "arn:aws:cloudfront::111111111111:distribution/E1", CFOrigin: &PlannedOrigin{
		Behaviour: "/app/*", Now: "blue", Target: "green", ETag: "E3V1", Origins: []string{"blue", "green"},
	}}
	mutate(&plan)
	return Manifest{RunID: 1, Environment: "prod", Services: []Service{{Name: "site", Group: "g", Steps: []StepPlan{plan}}}}
}

// The origins that exist are shown to the approver, not approved; what the run
// switches, from and to, and the version of the configuration it is based on are.
func TestTheListOfOriginsIsNotPartOfTheIdentityButTheSwitchAndItsVersionAre(t *testing.T) {
	base := Identity(originManifest(func(*StepPlan) {}))
	if got := Identity(originManifest(func(s *StepPlan) { s.CFOrigin.Origins = []string{"blue", "green", "extra"} })); got != base {
		t.Error("the list of origins that exist changed the identity")
	}
	different := map[string]func(*StepPlan){
		"behaviour":    func(s *StepPlan) { s.CFOrigin.Behaviour = "default" },
		"origin now":   func(s *StepPlan) { s.CFOrigin.Now = "other" },
		"target":       func(s *StepPlan) { s.CFOrigin.Target = "blue" },
		"version":      func(s *StepPlan) { s.CFOrigin.ETag = "E3V2" },
		"distribution": func(s *StepPlan) { s.Distribution = "arn:aws:cloudfront::111111111111:distribution/E2" },
	}
	for name, mutate := range different {
		if got := Identity(originManifest(mutate)); got == base {
			t.Errorf("%s did not change the identity", name)
		}
	}
}

func TestWhereTheBehaviourPointsNowIsNotPartOfTheIdentityOfARestore(t *testing.T) {
	restore := func(now string) Manifest {
		return Manifest{RunID: 2, Environment: "prod", RestoreOf: 1, Services: []Service{{Name: "site", Steps: []StepPlan{{
			Name: "restore-cf-origin-switch", Use: "restore-cf-origin", Distribution: "arn:aws:cloudfront::111111111111:distribution/E1",
			RestoreCFOrigin: &RestoreCFOrigin{SourceRun: 1, SourceStep: "switch", Behaviour: "default", BackTo: "blue", SetOrigin: "green", ETag: "E3V2", Now: now},
		}}}}}
	}
	if Identity(restore("green")) != Identity(restore("something-else")) {
		t.Error("where the behaviour points now changed the identity")
	}
	other := restore("green")
	other.Services[0].Steps[0].RestoreCFOrigin.BackTo = "yellow"
	if Identity(other) == Identity(restore("green")) {
		t.Error("the origin to go back to did not change the identity")
	}
}
