//go:build integration

package sync

import (
	"strings"
	"testing"
)

// jobStarting is the fixture job with one more step, a run-job step that starts the job named child (versions taken from the same groups).
func jobStarting(t *testing.T, id, child string) []byte {
	t.Helper()
	text := string(fixture(t, "jobs/deploy-backend.yaml"))
	text = strings.Replace(text, "job: deploy-backend", "job: "+id, 1)
	return []byte(strings.TrimRight(text, "\n") + "\n  - name: start\n    use: run-job\n    job: " + child + "\n    versions: same\n    needs: [roll-microservices]\n")
}

// A cycle made by changing one job in a later sync is refused for the job that
// would close it, and the jobs that were good before keep their last good
// definition.
func TestACycleMadeByALaterSyncIsRefusedForTheJobThatClosesIt(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	h.configureInventory()
	h.pushInventory("c1")
	first := h.addJob(jobPath)
	second := h.addJob(jobPath2)
	h.src.put(jobsRepo, "j1", jobPath, jobStarting(t, "first", "second"))
	h.src.put(jobsRepo, "j1", jobPath2, fixture(t, "jobs/deploy-backend.yaml"))
	h.src.setHead(jobsRepo, "main", "j1")
	// The second job is the plain fixture under another id.
	h.src.put(jobsRepo, "j1", jobPath2, []byte(strings.Replace(string(fixture(t, "jobs/deploy-backend.yaml")), "job: deploy-backend", "job: second", 1)))
	for range 2 { // the first sync of a job that starts one read after it finds no such job yet
		if err := h.syncAll(); err != nil {
			t.Fatal(err)
		}
	}
	if !h.job(first).Runnable || !h.job(second).Runnable {
		t.Fatalf("no cycle yet, both are good: %q / %q", h.job(first).Problems, h.job(second).Problems)
	}

	h.src.put(jobsRepo, "j2", jobPath, jobStarting(t, "first", "second"))
	h.src.put(jobsRepo, "j2", jobPath2, jobStarting(t, "second", "first"))
	h.src.setHead(jobsRepo, "main", "j2")
	if err := h.syncAll(); err != nil {
		t.Fatal(err)
	}
	// The job that would close the cycle is refused, with the cycle named, and
	// keeps its last good definition; no cycle is ever stored, so the other job
	// goes on working.
	closing := h.job(second)
	if !closing.Runnable || closing.LastGoodCommit != "j1" {
		t.Errorf("second keeps its last good definition: runnable %v, commit %q", closing.Runnable, closing.LastGoodCommit)
	}
	if text := problemsText(t, closing.Problems); !strings.Contains(text, "leads back to this job") {
		t.Errorf("second's problems do not name the cycle: %s", text)
	}
	if got := h.job(first); !got.Runnable || got.LastGoodCommit != "j2" {
		t.Errorf("first stays good: runnable %v, commit %q", got.Runnable, got.LastGoodCommit)
	}
}
