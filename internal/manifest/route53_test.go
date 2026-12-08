package manifest

import "testing"

func int64p(v int64) *int64 { return &v }

func recordManifest(mutate func(*StepPlan)) Manifest {
	plan := StepPlan{Name: "shift-dns", Use: "route53-record", Route53: &PlannedRecord{
		Zone: "Z123", ZoneName: "example.com.", Private: false, Account: "111111111111", Name: "www.example.com", Type: "A", Mode: "weights",
		Changes: []RecordChange{{
			Before: Route53Record{SetIdentifier: "blue", Weight: int64p(100), TTL: int64p(60), Values: []string{"192.0.2.1"}},
			After:  Route53Record{SetIdentifier: "blue", Weight: int64p(0), TTL: int64p(60), Values: []string{"192.0.2.1"}},
		}},
		SetIdentifiers: []string{"blue", "green"},
		Others:         []RecordWeight{{SetIdentifier: "green", Weight: 0}},
	}}
	mutate(&plan)
	return Manifest{RunID: 1, Environment: "prod", Services: []Service{{Name: "site", Group: "g", Steps: []StepPlan{plan}}}}
}

func TestPlannedRecordIdentityDropsInformationalFields(t *testing.T) {
	base := Identity(recordManifest(func(*StepPlan) {}))
	same := map[string]func(*StepPlan){
		"zone name": func(s *StepPlan) { s.Route53.ZoneName = "renamed.example." },
		"private":   func(s *StepPlan) { s.Route53.Private = true },
		"others":    func(s *StepPlan) { s.Route53.Others = []RecordWeight{{SetIdentifier: "green", Weight: 5}} },
	}
	for name, mutate := range same {
		if got := Identity(recordManifest(mutate)); got != base {
			t.Errorf("%s changed the identity", name)
		}
	}
	different := map[string]func(*StepPlan){
		"zone":            func(s *StepPlan) { s.Route53.Zone = "Z999" },
		"account":         func(s *StepPlan) { s.Route53.Account = "222222222222" },
		"name":            func(s *StepPlan) { s.Route53.Name = "api.example.com" },
		"type":            func(s *StepPlan) { s.Route53.Type = "AAAA" },
		"mode":            func(s *StepPlan) { s.Route53.Mode = "alias" },
		"before":          func(s *StepPlan) { s.Route53.Changes[0].Before.Weight = int64p(90) },
		"after":           func(s *StepPlan) { s.Route53.Changes[0].After.Weight = int64p(10) },
		"set identifiers": func(s *StepPlan) { s.Route53.SetIdentifiers = []string{"blue", "green", "red"} },
		"unchanged":       func(s *StepPlan) { s.Route53.Unchanged = true },
	}
	for name, mutate := range different {
		if got := Identity(recordManifest(mutate)); got == base {
			t.Errorf("%s did not change the identity", name)
		}
	}
}
