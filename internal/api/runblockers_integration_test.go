//go:build integration

package api

import (
	"context"
	"reflect"
	"testing"
	"time"

	"github.com/rcss-labs/yumdrake/internal/store"
)

func TestRunBlockersEndpoint(t *testing.T) {
	f := newRunFixture(t)

	holder := f.newRun(f.jobID, devEnvironment, "s1")
	waiting := f.newRun(f.jobID, devEnvironment, "s1")
	f.exec(`INSERT INTO run_locks (resource, run_id, acquired_at) VALUES ('arn:service/s1', $1, now())`, holder)
	f.exec(`UPDATE runs SET state = 'queued', wait_reason = $2, lock_resources = ARRAY['arn:service/s1'] WHERE id = $1`,
		waiting, "waiting for run #"+itoa(holder))

	body := f.getJSON(f.adminToken, "/api/v1/runs/"+itoa(waiting)+"/blockers", 200)
	if body["state"] != "queued" || body["wait_reason"] != "waiting for run #"+itoa(holder) {
		t.Fatalf("state/wait_reason = %v / %v", body["state"], body["wait_reason"])
	}
	blockers := asList(t, body["blockers"], "blockers")
	var lock map[string]any
	for _, blocker := range blockers {
		if m := blocker.(map[string]any); m["kind"] == "lock" {
			lock = m
		}
	}
	// The fixture's run also has a queued leg and no runner is registered, so no_runner is true as well.
	if lock == nil || int64(lock["blocking_run_id"].(float64)) != holder {
		t.Fatalf("blockers = %v, want a lock held by run %d", blockers, holder)
	}
	for _, key := range []string{"runners", "legs_ahead", "free_slots", "queued_legs", "runner_gone_after_seconds", "in_state_seconds"} {
		if _, ok := body[key]; !ok {
			t.Errorf("answer has no %q", key)
		}
	}
	asList(t, body["runners"], "runners")
	_, raw := f.doRaw("GET", "/api/v1/runs/"+itoa(waiting)+"/blockers", f.adminToken, nil)
	if found := nullSlices(reflect.TypeFor[runBlockersView](), raw, ""); len(found) > 0 {
		t.Errorf("null lists in the answer: %v", found)
	}

	approving, _ := f.waitingRun(f.admin.ID, devEnvironment)
	body = f.getJSON(f.adminToken, "/api/v1/runs/"+itoa(approving)+"/blockers", 200)
	approval := asList(t, body["blockers"], "blockers")[0].(map[string]any)
	if approval["kind"] != "approval" || approval["rule"] == "" || approval["expires_at"] == nil {
		t.Errorf("approval blocker = %v", approval)
	}

	// A running leg that last wrote a line 100 seconds ago is a silent step of about that long.
	running := f.newRun(f.jobID, devEnvironment, "s1")
	f.exec(`UPDATE runs SET state = 'running' WHERE id = $1`, running)
	started := time.Now().UTC().Add(-10 * time.Minute)
	leg, err := store.InsertLeg(context.Background(), f.pool, store.Leg{RunID: running, Kind: "step", Service: "s1", State: "running", RunnerID: "r-gone", StartedAt: &started})
	if err != nil {
		t.Fatalf("InsertLeg: %v", err)
	}
	if err := store.InsertLogLines(context.Background(), f.pool, []store.LogLine{{RunID: running, LegID: leg.ID, Seq: 1, At: time.Now().UTC().Add(-100 * time.Second), Level: "info", Text: "hello"}}); err != nil {
		t.Fatalf("InsertLogLines: %v", err)
	}
	body = f.getJSON(f.adminToken, "/api/v1/runs/"+itoa(running)+"/blockers", 200)
	var silent map[string]any
	for _, blocker := range asList(t, body["blockers"], "blockers") {
		if m := blocker.(map[string]any); m["kind"] == "silent_step" {
			silent = m
		}
	}
	if silent == nil {
		t.Fatalf("no silent_step blocker: %v", body["blockers"])
	}
	if seconds := silent["silent_seconds"].(float64); seconds < 100 || seconds > 130 || silent["last_log_at"] == nil {
		t.Errorf("silent_step = %v, want about 100 seconds since the last log line", silent)
	}

	f.exec(`UPDATE runs SET state = 'succeeded', finished_at = $2 WHERE id = $1`, waiting, time.Now())
	body = f.getJSON(f.adminToken, "/api/v1/runs/"+itoa(waiting)+"/blockers", 200)
	if got := asList(t, body["blockers"], "blockers"); len(got) != 0 {
		t.Errorf("a finished run has blockers: %v", got)
	}
	f.getJSON(f.adminToken, "/api/v1/runs/999999/blockers", 404)
}
