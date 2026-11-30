package store

import (
	"slices"
	"strings"
	"testing"
	"time"
)

func TestFreezesInputKeepsWhatResolveNeedsAndNoUserIds(t *testing.T) {
	t.Parallel()
	until := time.Date(2026, 12, 1, 9, 0, 0, 0, time.UTC)
	input := FreezesInput([]Freeze{{ID: 7, Environment: "prod-1", Jobs: []string{"deploy-backend"}, Reason: "release freeze", CreatedBy: 424242, ExpiresAt: until}})

	if strings.Contains(string(input), "424242") {
		t.Errorf("the input holds a user id: %s", input)
	}
	got, err := FreezesFromInput(input)
	if err != nil || len(got) != 1 {
		t.Fatalf("FreezesFromInput = %+v, %v; want one freeze", got, err)
	}
	if got[0].Environment != "prod-1" || !slices.Equal(got[0].Jobs, []string{"deploy-backend"}) || got[0].Reason != "release freeze" || !got[0].ExpiresAt.Equal(until) {
		t.Errorf("freeze = %+v, want environment, jobs, reason and end kept", got[0])
	}
	run := Run{Environment: "prod-1", JobID: "deploy-backend"}
	if reason := FrozenReason(run, got); reason != "release freeze (deploy-backend), until 2026-12-01 09:00 UTC" {
		t.Errorf("FrozenReason = %q", reason)
	}
}

func TestFrozenReasonMatchesEnvironmentAndJobs(t *testing.T) {
	t.Parallel()
	until := time.Date(2026, 12, 1, 9, 0, 0, 0, time.UTC)
	allJobs := Freeze{ID: 1, Environment: "prod-1", Reason: "release", ExpiresAt: until}
	someJobs := Freeze{ID: 2, Environment: "prod-1", Jobs: []string{"a", "b"}, Reason: "release", ExpiresAt: until}
	cases := []struct {
		name    string
		freeze  Freeze
		run     Run
		blocked bool
	}{
		{"all-jobs freeze blocks any job in the environment", allJobs, Run{Environment: "prod-1", JobID: "z"}, true},
		{"all-jobs freeze blocks a restore too", allJobs, Run{Kind: "restore", Environment: "prod-1", JobID: "z"}, true},
		{"job-specific freeze blocks a listed job", someJobs, Run{Environment: "prod-1", JobID: "b"}, true},
		{"job-specific freeze lets another job through", someJobs, Run{Environment: "prod-1", JobID: "z"}, false},
		{"another environment is never frozen", allJobs, Run{Environment: "prod-2", JobID: "a"}, false},
		{"another environment is not frozen by a job-specific freeze", someJobs, Run{Environment: "prod-2", JobID: "a"}, false},
		{"a label does not matter", allJobs, Run{Environment: "prod-2", Label: "prod", JobID: "a"}, false},
	}
	for _, c := range cases {
		if got := FrozenReason(c.run, []Freeze{c.freeze}) != ""; got != c.blocked {
			t.Errorf("%s: blocked = %v, want %v", c.name, got, c.blocked)
		}
	}
	if reason := FrozenReason(Run{Environment: "prod-1", JobID: "a"}, []Freeze{allJobs}); reason != "release, until 2026-12-01 09:00 UTC" {
		t.Errorf("an all-jobs freeze is worded %q", reason)
	}
}

// Runner leg inputs written before job freezes carry a label and may lack an
// environment; they must decode and never block a run.
func TestFreezesFromInputToleratesOldLabelEntries(t *testing.T) {
	t.Parallel()
	old := `{"freezes":[{"label":"prod","reason":"release freeze","expires_at":"2026-12-01T09:00:00Z"},` +
		`{"label":"dev","environment":"","reason":"x","expires_at":"2026-12-01T09:00:00Z"}]}`
	got, err := FreezesFromInput([]byte(old))
	if err != nil {
		t.Fatalf("FreezesFromInput: %v", err)
	}
	if reason := FrozenReason(Run{Label: "prod", Environment: "prod-1", JobID: "a"}, got); reason != "" {
		t.Errorf("an old label freeze blocked a run: %q", reason)
	}
}

func TestFreezesFromInputWithoutTheFieldMeansNone(t *testing.T) {
	t.Parallel()
	for _, input := range []string{"", "null", "{}"} {
		got, err := FreezesFromInput([]byte(input))
		if err != nil || len(got) != 0 {
			t.Errorf("FreezesFromInput(%q) = %+v, %v; want none", input, got, err)
		}
	}
	if _, err := FreezesFromInput([]byte("{bad")); err == nil {
		t.Error("a malformed input was accepted")
	}
}
