package spec

import "testing"

func TestRequiresTriggerWarnings(t *testing.T) {
	inv := Inventory{Environments: []Environment{
		{Name: "dev-1", Label: "dev"},
		{Name: "prod-01", Label: "prod"},
	}}
	sameVersionInProd := Requirement{Job: "deploy-backends", Label: "staging", WhenLabels: []string{"prod"}, SameVersion: true}
	cases := []struct {
		name     string
		requires []Requirement
		triggers []Trigger
		want     []string
	}{
		{
			name:     "new-version trigger into an environment the rule applies to",
			requires: []Requirement{sameVersionInProd},
			triggers: []Trigger{{Name: "new-backend", On: TriggerNewVersion, Environment: "prod-01", Line: 12}},
			want:     []string{"trigger new-backend will be refused until deploy-backends has run in staging (requires)"},
		},
		{
			name:     "the target may be an environment",
			requires: []Requirement{{Job: "deploy-backends", Environment: "stg-01", WhenLabels: []string{"prod"}, SameVersion: true}},
			triggers: []Trigger{{Name: "new-backend", On: TriggerNewVersion, Environment: "prod-01"}},
			want:     []string{"trigger new-backend will be refused until deploy-backends has run in stg-01 (requires)"},
		},
		{
			name:     "a rule for other labels does not apply",
			requires: []Requirement{sameVersionInProd},
			triggers: []Trigger{{Name: "new-backend", On: TriggerNewVersion, Environment: "dev-1"}},
		},
		{
			name:     "a webhook names the version itself, so it may well have run already",
			requires: []Requirement{sameVersionInProd},
			triggers: []Trigger{{Name: "from-pipeline", On: TriggerWebhook, Environment: "prod-01"}},
		},
		{
			name:     "without same_version a recent run of any version is enough",
			requires: []Requirement{{Job: "backup-db", Environment: "prod-01", WhenLabels: []string{"prod"}, Within: 3600e9}},
			triggers: []Trigger{{Name: "new-backend", On: TriggerNewVersion, Environment: "prod-01"}},
		},
		{
			name:     "an environment the inventory lacks is the validator's to report",
			requires: []Requirement{sameVersionInProd},
			triggers: []Trigger{{Name: "new-backend", On: TriggerNewVersion, Environment: "nowhere"}},
		},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			job := Job{ID: "deploy-frontends", File: "jobs/frontends.yaml", Requires: c.requires, Triggers: c.triggers}
			got := RequiresTriggerWarnings(job, inv)
			if len(got) != len(c.want) {
				t.Fatalf("warnings = %v; want %v", got, c.want)
			}
			for i, want := range c.want {
				if got[i].Message != want || !got[i].Warning || got[i].File != job.File {
					t.Errorf("warning %d = %+v; want warning %q in %s", i, got[i], want, job.File)
				}
			}
		})
	}
}
