//go:build integration

package sync

import (
	"strings"
	"testing"
)

// gatedJob is the fixture job under another id, with a requires rule for prod
// on a run of deploy-backend in preprod and a trigger that starts prod runs.
func gatedJob(t *testing.T) []byte {
	t.Helper()
	text := strings.Replace(string(fixture(t, "jobs/deploy-backend.yaml")), "job: deploy-backend", "job: gated", 1)
	return []byte(strings.TrimRight(text, "\n") + `
requires:
  - job: deploy-backend
    label: preprod
    when: {labels: [prod]}
triggers:
  - name: new-backend
    on: new-version
    group: backends
    environment: prod-01
    allow_approval: true
`)
}

// A trigger that the requires rule will normally refuse is a warning, not a
// problem: the job stays runnable on the commit just read, and the warning
// survives the re-validation done when a new inventory is activated.
func TestSyncRequiresTriggerWarning(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	h.configureInventory()
	h.pushInventory("c1")
	required := h.addJob(jobPath)
	gated := h.addJob(jobPath2)
	h.src.put(jobsRepo, "j1", jobPath, fixture(t, "jobs/deploy-backend.yaml"))
	h.src.put(jobsRepo, "j1", jobPath2, gatedJob(t))
	h.src.setHead(jobsRepo, "main", "j1")
	for range 2 { // the job that names another one is read after it
		if err := h.syncAll(); err != nil {
			t.Fatal(err)
		}
	}

	const warning = "trigger new-backend will be refused until deploy-backend has run in preprod (requires)"
	check := func(when string) {
		t.Helper()
		got := h.job(gated)
		if !got.Runnable || got.LastGoodCommit != "j1" {
			t.Errorf("%s: gated must stay runnable on j1: runnable %v, commit %q, problems %s", when, got.Runnable, got.LastGoodCommit, got.Problems)
		}
		if got.Problems == nil {
			t.Fatalf("%s: no warning was stored, want %q", when, warning)
		}
		if text := problemsText(t, got.Problems); !strings.Contains(text, warning) {
			t.Errorf("%s: problems do not carry the warning %q: %s", when, warning, text)
		}
		for _, problem := range decodeProblems(t, got.Problems) {
			if !problem.Warning {
				t.Errorf("%s: %q is stored as a problem, not a warning", when, problem.Message)
			}
		}
		if clean := h.job(required); !clean.Runnable || clean.Problems != nil {
			t.Errorf("%s: the required job has nothing to warn about: runnable %v, problems %s", when, clean.Runnable, clean.Problems)
		}
	}
	check("after the first reads")

	// A new inventory is activated and every job is re-validated.
	h.pushInventory("c2")
	if err := h.syncAll(); err != nil {
		t.Fatal(err)
	}
	check("after the inventory changed")
}
