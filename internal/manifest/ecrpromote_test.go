package manifest

import "testing"

func promoteManifest(mutate func(*StepPlan)) Manifest {
	plan := StepPlan{Name: "promote", Use: "ecr-promote", From: "apps/api", FromAccount: "555566667777", FromRegion: "eu-central-1",
		To: "111122223333.dkr.ecr.eu-west-1.amazonaws.com/api", Digest: "sha256:aa", Bytes: 10, Outcome: "copy",
		Regions: []PromoteRegion{{Region: "us-east-1", To: "111122223333.dkr.ecr.us-east-1.amazonaws.com/api", Outcome: "copy"}},
		Scan: &ScanPlan{
			Gate:   ScanGate{FailOn: "critical", ApproveOn: "high", Approve: &ScanApprover{Groups: []string{"security"}}, Wait: 600e9},
			Status: ScanComplete, Verdict: ScanPass, Reason: "no finding at or above high", Counts: map[string]int{"low": 1},
			Findings: []ScanFinding{{CVE: "CVE-1", Severity: "low", Package: "zlib"}},
		},
		Signing: &SigningPlan{Profile: "arn:aws:signer:eu-central-1:555566667777:/signing-profiles/release", Wait: 600e9, Status: SigningComplete, Reason: "COMPLETE"},
	}
	mutate(&plan)
	return Manifest{RunID: 1, Environment: "prod", Services: []Service{{Name: "api", Group: "g", Steps: []StepPlan{plan}}}}
}

// What a promote plan saw of the scan and of each region is shown, not
// approved: the leg reads the findings again. The gate and the regions are.
func TestWhatAPromoteSawOfItsScanAndRegionsIsNotPartOfTheIdentity(t *testing.T) {
	base := Identity(promoteManifest(func(*StepPlan) {}))
	same := map[string]func(*StepPlan){
		"findings":       func(s *StepPlan) { s.Scan.Findings = nil; s.Scan.Counts = map[string]int{"critical": 3} },
		"verdict":        func(s *StepPlan) { s.Scan.Verdict, s.Scan.Status, s.Scan.Reason = ScanWait, ScanPending, "" },
		"signing status": func(s *StepPlan) { s.Signing.Status, s.Signing.Reason = SigningPending, "IN_PROGRESS" },
		"region outcome": func(s *StepPlan) { s.Regions[0].Outcome, s.Regions[0].TagWas = "already there", "sha256:bb" },
	}
	for name, mutate := range same {
		if got := Identity(promoteManifest(mutate)); got != base {
			t.Errorf("%s changed the identity", name)
		}
	}
	different := map[string]func(*StepPlan){
		"fail_on":         func(s *StepPlan) { s.Scan.Gate.FailOn = "high"; s.Scan.Gate.ApproveOn = "medium" },
		"approvers":       func(s *StepPlan) { s.Scan.Gate.Approve.Groups = []string{"anyone"} },
		"allow_unscanned": func(s *StepPlan) { s.Scan.Gate.AllowUnscanned = true },
		"no gate":         func(s *StepPlan) { s.Scan = nil },
		"region": func(s *StepPlan) {
			s.Regions[0].Region, s.Regions[0].To = "eu-north-1", "111122223333.dkr.ecr.eu-north-1.amazonaws.com/api"
		},
		"no region": func(s *StepPlan) { s.Regions = nil },
		"signing profile": func(s *StepPlan) {
			s.Signing.Profile = "arn:aws:signer:eu-central-1:555566667777:/signing-profiles/other"
		},
		"no signing": func(s *StepPlan) { s.Signing = nil },
		"digest":     func(s *StepPlan) { s.Digest = "sha256:cc" },
	}
	for name, mutate := range different {
		if got := Identity(promoteManifest(mutate)); got == base {
			t.Errorf("%s did not change the identity", name)
		}
	}
}
