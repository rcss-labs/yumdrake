//go:build e2e

package e2e

import (
	"fmt"
	"net/http"
	"testing"
)

// A job on a service that has no ECS service, using one step of each of the
// five new kinds of work, runs to success with the fake runner. The fakes stand
// in for the executors, so this proves the whole chain around them: parsing and
// validation, the run form's selection, planning, the legs and their order, and
// a version that comes from the {version} placeholder only.
func TestFrontendJobOnAServiceWithoutECSRunsToSuccess(t *testing.T) {
	s := startEngine(t, engineOpts{})
	var job jobView
	s.api.call(http.MethodPost, "/api/v1/jobs", map[string]any{"repo": repo, "branch": branch, "path": "jobs/deploy-site.yaml"}, &job)
	if !s.api.job(job.ID).Runnable {
		t.Fatal("the frontend job is not runnable")
	}
	var created struct {
		ID int64 `json:"id"`
	}
	s.api.call(http.MethodPost, fmt.Sprintf("/api/v1/jobs/%d/runs", job.ID), map[string]any{
		"environment": "env-a",
		"selection":   map[string]any{"site": map[string]any{"version": "1.4.0", "services": map[string]string{"site": ""}}},
		"start":       true,
	}, &created)
	done := s.waitRun(created.ID, "succeeded")

	for _, step := range []string{"pull", "build", "publish", "invalidate", "check"} {
		leg := done.leg(t, step, "site")
		if leg.State != "succeeded" || leg.Version != "1.4.0" {
			t.Errorf("leg %s = %s at version %q, want succeeded at 1.4.0", step, leg.State, leg.Version)
		}
	}
	if len(done.Legs) != 2+5 { // resolve, revalidate and one leg per step
		t.Errorf("run has %d legs, want 7", len(done.Legs))
	}
	if len(done.Locks) != 0 {
		t.Errorf("a finished run still holds locks %v", done.Locks)
	}
}
