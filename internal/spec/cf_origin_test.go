package spec

import (
	"strings"
	"testing"
	"time"
)

const originDistribution = "arn:aws:cloudfront::111111111111:distribution/E1"

func originStep(extra string) string {
	return "  - {name: switch, use: cf-origin, group: site, distribution: \"" + originDistribution + "\", behaviour: \"/app/*\", origin: green" + extra + "}"
}

func TestCFOriginParsesItsFields(t *testing.T) {
	job, problems := ParseJob("jobs/frontend.yaml", []byte(jobYAML(siteGroup, originStep(", timeout: 30m")+"\n")))
	if len(problems) > 0 {
		t.Fatalf("parse: %v", problems)
	}
	step := job.Steps[0]
	if step.Distribution != originDistribution || step.Behaviour != "/app/*" || step.Origin != "green" || step.Timeout != 30*time.Minute {
		t.Errorf("step = %+v", step)
	}
	if got := (Step{Use: "cf-origin"}).EffectiveOriginTimeout(); got != 20*time.Minute {
		t.Errorf("default timeout = %v, want 20m", got)
	}
	if got := (Step{Use: "cf-origin", Timeout: time.Hour}).EffectiveOriginTimeout(); got != time.Hour {
		t.Errorf("timeout = %v", got)
	}
}

func TestCFOriginTakesTheDefaultBehaviourAndPlaceholders(t *testing.T) {
	steps := "  - {name: a, use: cf-origin, group: site, distribution: \"arn:aws:cloudfront::{account}:distribution/{dist_id}\", behaviour: default, origin: \"{bucket}\"}\n"
	job, problems := ParseJob("jobs/frontend.yaml", []byte(jobYAML(siteGroup, steps)))
	if len(problems) > 0 {
		t.Fatalf("parse: %v", problems)
	}
	if got := job.Steps[0].Behaviour; got != "default" {
		t.Errorf("behaviour = %q", got)
	}
	if !job.Steps[0].UsesPlaceholder("bucket") || !job.Steps[0].UsesPlaceholder("dist_id") {
		t.Error("origin and distribution must be template fields")
	}
	expanded, err := job.Steps[0].Expand(map[string]string{"account": "111111111111", "dist_id": "E1", "bucket": "site-green"})
	if err != nil {
		t.Fatal(err)
	}
	if expanded.Distribution != originDistribution || expanded.Origin != "site-green" {
		t.Errorf("expanded = %+v", expanded)
	}
}

func TestCFOriginRefusals(t *testing.T) {
	cases := []struct{ name, step, fragment string }{
		{"behaviour missing", "  - {name: a, use: cf-origin, group: site, distribution: \"" + originDistribution + "\", origin: green}", `missing required field "behaviour"`},
		{"origin missing", "  - {name: a, use: cf-origin, group: site, distribution: \"" + originDistribution + "\", behaviour: default}", `missing required field "origin"`},
		{"distribution missing", "  - {name: a, use: cf-origin, group: site, behaviour: default, origin: green}", `missing required field "distribution"`},
		{"distribution not an arn", "  - {name: a, use: cf-origin, group: site, distribution: E1, behaviour: default, origin: green}", "distribution"},
		{"behaviour with a space", "  - {name: a, use: cf-origin, group: site, distribution: \"" + originDistribution + "\", behaviour: \"/a b\", origin: green}", "behaviour"},
		{"origin with a space", "  - {name: a, use: cf-origin, group: site, distribution: \"" + originDistribution + "\", behaviour: default, origin: \"gre en\"}", "origin"},
		{"timeout over 1h", originStep(", timeout: 61m"), "more than 1h on a cf-origin step"},
		{"behaviour on cf-invalidation", "  - {name: a, use: cf-invalidation, group: site, distribution: \"" + originDistribution + "\", behaviour: default}", "behaviour is only allowed on cf-origin"},
		{"origin on verify", "  - {name: a, use: verify, group: site, url: \"https://x\", origin: green}", "origin is only allowed on cf-origin"},
		{"paths on cf-origin", originStep(", paths: [\"/\"]"), "paths is only allowed on cf-invalidation"},
		{"retry", originStep(", retry: {attempts: 3}"), "retry is not allowed on cf-origin steps: repeating them is not known to be safe"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			_, problems := ParseJob("jobs/frontend.yaml", []byte(jobYAML(siteGroup, tc.step+"\n")))
			expectProblem(t, problems, tc.fragment)
		})
	}
}

func TestCFOriginTakesWhen(t *testing.T) {
	job, problems := ParseJob("jobs/frontend.yaml", []byte(jobYAML(siteGroup, originStep(", when: '{label} == \"prod\"'")+"\n")))
	if len(problems) > 0 {
		t.Fatalf("parse: %v", problems)
	}
	if job.Steps[0].When == "" {
		t.Error("when was dropped")
	}
}

func TestCFOriginCheckExpanded(t *testing.T) {
	good := Step{Use: "cf-origin", Distribution: originDistribution, Behaviour: "/app/*", Origin: "green"}
	if problems := good.CheckExpanded(); len(problems) > 0 {
		t.Fatalf("problems: %v", problems)
	}
	for name, bad := range map[string]Step{
		"distribution": {Use: "cf-origin", Distribution: "E1", Behaviour: "default", Origin: "green"},
		"behaviour":    {Use: "cf-origin", Distribution: originDistribution, Behaviour: "", Origin: "green"},
		"origin":       {Use: "cf-origin", Distribution: originDistribution, Behaviour: "default", Origin: "a b"},
	} {
		if problems := bad.CheckExpanded(); !strings.Contains(strings.Join(problems, ";"), name) {
			t.Errorf("%s: problems = %v", name, problems)
		}
	}
}

func TestCFOriginChangesTheAccountOfItsDistribution(t *testing.T) {
	for _, use := range []string{"cf-origin", "restore-cf-origin"} {
		step := Step{Use: use, Distribution: originDistribution}
		if class, err := step.ChangeClass(); err != nil || class != MayChangeNamedAccount {
			t.Errorf("%s: class %q, err %v", use, class, err)
		}
		if got := step.ChangedAccounts(); len(got) != 1 || got[0] != "111111111111" {
			t.Errorf("%s: changed accounts = %v", use, got)
		}
	}
	if got := (Step{Use: "cf-origin", Distribution: originDistribution}).AccountFields(); got["distribution"] != "111111111111" {
		t.Errorf("account fields = %v", got)
	}
}

func TestCFOriginLocksTheDistribution(t *testing.T) {
	step := Step{Use: "cf-origin", Distribution: originDistribution}
	if got := step.DistributionLock(); got != "cloudfront:111111111111:E1" {
		t.Errorf("lock = %q", got)
	}
	if got := (Step{Use: "cf-invalidation", Distribution: originDistribution}).DistributionLock(); got != "" {
		t.Errorf("cf-invalidation takes no lock, got %q", got)
	}
}

func TestCFOriginIsAnActionThatNeedsNoVersion(t *testing.T) {
	if !contains(Actions, "cf-origin") || contains(InternalActions, "cf-origin") {
		t.Error("cf-origin is a job action")
	}
	if !contains(InternalActions, "restore-cf-origin") || contains(Actions, "restore-cf-origin") {
		t.Error("restore-cf-origin is an internal action")
	}
	if ActionNeedsVersion("cf-origin") || (Step{Use: "cf-origin", Distribution: originDistribution}).NeedsVersion() {
		t.Error("cf-origin does not need a version by itself")
	}
}

func TestCFOriginFieldsTakeParamsInAStepsFile(t *testing.T) {
	file := includeStepsHeader + "params: [pattern, target]\nsteps:\n  - name: switch\n    use: cf-origin\n    group: backends\n    distribution: \"arn:aws:cloudfront::{account}:distribution/{dist_id}\"\n    behaviour: \"{param.pattern}\"\n    origin: \"{param.target}\"\n"
	job, problems, _ := includeRun(t, "  - include: s.yaml\n    as: s\n    with: { pattern: '/app/*', target: green }\n", map[string]string{"jobs/s.yaml": file})
	if len(problems) > 0 {
		t.Fatalf("problems: %v", problems)
	}
	if got := job.Steps[0]; got.Behaviour != "/app/*" || got.Origin != "green" {
		t.Errorf("step = %+v", got)
	}
}

func TestCFOriginDistributionAccountMustBeConnected(t *testing.T) {
	inv := genericInventory(t, apiService, siteService)
	steps := "  - {name: c, use: cf-origin, group: site, distribution: \"arn:aws:cloudfront::999999999999:distribution/E1\", behaviour: default, origin: green}\n"
	job, problems := ParseJob("jobs/frontend.yaml", []byte(jobYAML(siteGroup, steps)))
	if len(problems) > 0 {
		t.Fatalf("parse: %v", problems)
	}
	expectProblem(t, ValidateJob(job, inv), "999999999999")
}
