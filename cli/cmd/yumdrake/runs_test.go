package main

import (
	"net/http"
	"net/url"
	"strings"
	"testing"
)

func TestRunsListTextAndFilters(t *testing.T) {
	h, api := apiHarness(t)
	code, stdout, stderr := h.run("runs", "list", "--job", "roll-backends", "--env", "dev-01", "--state", "failed", "--state", "cancelled", "--limit", "5")
	if code != 0 {
		t.Fatalf("exit %d: %s", code, stderr)
	}
	contains(t, "runs list", stdout, "12", "failed", "roll-backends", "dev-01", "11", "succeeded")
	got := api.requests("GET /api/v1/runs")
	if len(got) != 1 {
		t.Fatalf("requests = %+v", got)
	}
	q, _ := url.ParseQuery(got[0].Query)
	if q.Get("job") != "3" || q.Get("environment") != "dev-01" || q.Get("limit") != "5" || strings.Join(q["state"], ",") != "failed,cancelled" {
		t.Errorf("query = %v (the job id must become the server id, the state must repeat)", q)
	}
}

func TestRunsListFollowsPagesUpToTheLimit(t *testing.T) {
	h, api := apiHarness(t)
	api.set("GET /api/v1/runs", func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Query().Get("before") == "" {
			writeTestJSON(w, 200, map[string]any{"runs": []map[string]any{runFixture(12, "failed"), runFixture(11, "failed")}, "next_before": 11})
			return
		}
		writeTestJSON(w, 200, map[string]any{"runs": []map[string]any{runFixture(10, "failed")}, "next_before": nil})
	})
	_, stdout, _ := h.run("runs", "list", "--limit", "3", "-o", "json")
	var out struct {
		Runs []struct{ ID int } `json:"runs"`
	}
	decodeOne(t, stdout, &out)
	if len(out.Runs) != 3 {
		t.Errorf("runs = %+v, want 3", out.Runs)
	}
}

func TestRunsListRejectsAnUnknownState(t *testing.T) {
	h, api := apiHarness(t)
	code, _, stderr := h.run("runs", "list", "--state", "done")
	if code != 2 {
		t.Errorf("exit = %d, want 2", code)
	}
	contains(t, "stderr", stderr, `"done"`, "waiting_approval", "planned")
	if len(api.requests("GET /api/v1/runs")) != 0 {
		t.Error("the server was asked")
	}
}

func TestRunsShowTextHasFailuresInFull(t *testing.T) {
	h, api := apiHarness(t)
	detail := runDetailFixture(12, "partially_succeeded")
	detail["end_reason"] = "1 of 2 services failed"
	api.reply("GET /api/v1/runs/{id}", 200, detail)
	code, stdout, stderr := h.run("runs", "show", "12")
	if code != 0 {
		t.Fatalf("exit %d: %s", code, stderr)
	}
	contains(t, "runs show", stdout, "Run 12", "partially_succeeded", "1 of 2 services failed", "roll-backends", "billing", "orders",
		"health checks failed", "task billing-7 stopped: essential container exited with code 1", "dev-01")

	waiting := runDetailFixture(13, "waiting_approval")
	waiting["wait_reason"] = "waiting for approval"
	api.reply("GET /api/v1/runs/{id}", 200, waiting)
	_, stdout, _ = h.run("runs", "show", "13")
	contains(t, "waiting", stdout, "waiting for approval")
}

func TestRunsShowSaysWhichTryARetriedLegIsOn(t *testing.T) {
	h, api := apiHarness(t)
	detail := runDetailFixture(12, "running")
	detail["steps"] = []map[string]any{
		{"id": 1, "name": "copy-backends", "use": "copy-config", "group": "backends", "position": 0, "max_parallel": 0, "retry_attempts": 0},
		{"id": 2, "name": "roll-backends", "use": "verify", "group": "backends", "position": 1, "max_parallel": 0, "retry_attempts": 3},
	}
	detail["legs"] = []map[string]any{
		{"id": 101, "step_id": 2, "step": "roll-backends", "kind": "step", "service": "billing", "version": "1.4.2", "state": "pending", "attempt": 0, "try": 2},
		{"id": 102, "step_id": 2, "step": "roll-backends", "kind": "step", "service": "orders", "version": "1.4.2", "state": "succeeded", "attempt": 1, "try": 1},
	}
	detail["summary"] = map[string]any{"counts": map[string]int{}, "failures": []any{}}
	api.reply("GET /api/v1/runs/{id}", 200, detail)
	code, stdout, stderr := h.run("runs", "show", "12")
	if code != 0 {
		t.Fatalf("exit %d: %s", code, stderr)
	}
	contains(t, "runs show", stdout, "try 2 of 3", "try 1 of 3")
	// A step without retry has no tries to count: the claim attempts are not shown as tries.
	plain := runDetailFixture(13, "failed") // its legs have attempt 1 and no retry
	api.reply("GET /api/v1/runs/{id}", 200, plain)
	_, stdout, _ = h.run("runs", "show", "13")
	if strings.Contains(stdout, "try ") {
		t.Errorf("a run without retry shows tries:\n%s", stdout)
	}
	for _, line := range strings.Split(stdout, "\n") {
		if strings.Contains(line, "1.4.2") && !strings.HasSuffix(strings.TrimSpace(line), "-") {
			t.Errorf("the TRY column of a step without retry should be -, got %q", line)
		}
	}
}

func TestRunViewShowsBatches(t *testing.T) {
	waits := []struct {
		seconds int
		want    string
	}{
		{120, "in batches of 2, 2m between"},
		{90, "in batches of 2, 90s between"},
		{3600, "in batches of 2, 1h between"},
		{0, "in batches of 2"},
	}
	for _, w := range waits {
		h, api := apiHarness(t)
		detail := runDetailFixture(12, "running")
		detail["steps"] = []map[string]any{
			{"id": 2, "name": "roll-backends", "use": "ecs-deploy", "group": "backends", "position": 0, "max_parallel": 0,
				"retry_attempts": 0, "batch_size": 2, "batch_wait": w.seconds, "batches": 2},
		}
		detail["legs"] = []map[string]any{
			{"id": 101, "step_id": 2, "step": "roll-backends", "kind": "step", "service": "billing", "version": "1.4.2", "state": "succeeded", "attempt": 1, "try": 1, "batch": 1},
			{"id": 102, "step_id": 2, "step": "roll-backends", "kind": "step", "service": "orders", "version": "1.4.2", "state": "pending", "attempt": 0, "try": 0, "batch": 2},
		}
		detail["summary"] = map[string]any{"counts": map[string]int{}, "failures": []any{}}
		api.reply("GET /api/v1/runs/{id}", 200, detail)
		code, stdout, stderr := h.run("runs", "show", "12")
		if code != 0 {
			t.Fatalf("exit %d: %s", code, stderr)
		}
		contains(t, "runs show", stdout, w.want, "billing (batch 1)", "orders (batch 2)")
	}
}

func TestRunViewHidesOneBatch(t *testing.T) {
	h, api := apiHarness(t)
	detail := runDetailFixture(12, "running")
	detail["steps"] = []map[string]any{
		{"id": 1, "name": "one-wave", "use": "ecs-deploy", "group": "backends", "position": 0, "max_parallel": 0,
			"retry_attempts": 0, "batch_size": 2, "batch_wait": 120, "batches": 1},
		{"id": 2, "name": "unbatched", "use": "ecs-deploy", "group": "backends", "position": 1, "max_parallel": 0,
			"retry_attempts": 0, "batch_size": 0, "batch_wait": 0, "batches": 3},
	}
	detail["legs"] = []map[string]any{
		{"id": 101, "step_id": 1, "step": "one-wave", "kind": "step", "service": "billing", "version": "1.4.2", "state": "succeeded", "attempt": 1, "try": 1, "batch": 1},
		{"id": 102, "step_id": 2, "step": "unbatched", "kind": "step", "service": "orders", "version": "1.4.2", "state": "succeeded", "attempt": 1, "try": 1, "batch": 2},
	}
	detail["summary"] = map[string]any{"counts": map[string]int{}, "failures": []any{}}
	api.reply("GET /api/v1/runs/{id}", 200, detail)
	code, stdout, stderr := h.run("runs", "show", "12")
	if code != 0 {
		t.Fatalf("exit %d: %s", code, stderr)
	}
	for _, unwanted := range []string{"in batches", "(batch "} {
		if strings.Contains(stdout, unwanted) {
			t.Errorf("runs show printed %q for a step with one batch or no batch size:\n%s", unwanted, stdout)
		}
	}
}

func TestRunsShowListsTheOutputsALegWrote(t *testing.T) {
	h, api := apiHarness(t)
	detail := runDetailFixture(12, "running")
	detail["steps"] = []map[string]any{{"id": 1, "name": "build", "use": "run-code", "group": "backends", "position": 0, "max_parallel": 0, "retry_attempts": 0}}
	detail["legs"] = []map[string]any{
		{"id": 101, "step_id": 1, "step": "build", "kind": "step", "service": "billing", "version": "1.4.2", "state": "succeeded", "attempt": 1, "try": 1,
			"outputs": map[string]string{"number": "42", "bundle": "3fa9c1"}},
		{"id": 102, "step_id": 1, "step": "build", "kind": "step", "service": "orders", "version": "1.4.2", "state": "succeeded", "attempt": 1, "try": 1},
	}
	detail["summary"] = map[string]any{"counts": map[string]int{}, "failures": []any{}}
	api.reply("GET /api/v1/runs/{id}", 200, detail)
	code, stdout, stderr := h.run("runs", "show", "12")
	if code != 0 {
		t.Fatalf("exit %d: %s", code, stderr)
	}
	contains(t, "runs show", stdout, "Outputs:", "build / billing: bundle=3fa9c1, number=42")
	if strings.Contains(stdout, "build / orders") {
		t.Errorf("a leg that wrote nothing is listed:\n%s", stdout)
	}
}

func TestRunsShowJSONAndMissingRun(t *testing.T) {
	h, api := apiHarness(t)
	api.reply("GET /api/v1/runs/{id}", 200, runDetailFixture(12, "failed"))
	code, stdout, _ := h.run("runs", "show", "12", "-o", "json")
	var out map[string]any
	decodeOne(t, stdout, &out)
	if code != 0 || out["state"] != "failed" {
		t.Errorf("exit %d out %v", code, out)
	}
	api.reply("GET /api/v1/runs/{id}", 404, errBody("not_found", "run not found"))
	code, _, stderr := h.run("runs", "show", "99")
	if code != 2 || !strings.Contains(stderr, "run not found") {
		t.Errorf("exit %d stderr %q", code, stderr)
	}
	if code, _, _ := h.run("runs", "show", "abc"); code != 2 {
		t.Errorf("non-numeric run: exit %d", code)
	}
}

func TestRunsLogFollowsTheCursorToTheEndAndReportsGaps(t *testing.T) {
	h, api := apiHarness(t)
	api.reply("GET /api/v1/runs/{id}", 200, runDetailFixture(12, "failed"))
	line := func(leg, seq int, level, text string) map[string]any {
		return map[string]any{"leg_id": leg, "seq": seq, "at": "2026-11-27T10:01:02Z", "level": level, "text": text}
	}
	api.set("GET /api/v1/runs/{id}/log", func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Query().Get("after") {
		case "":
			writeTestJSON(w, 200, map[string]any{"lines": []any{line(101, 1, "info", "deploying billing"), line(102, 1, "ok", "orders healthy")},
				"next": "c1", "gaps": []any{}})
		case "c1":
			writeTestJSON(w, 200, map[string]any{"lines": []any{line(101, 5, "error", "health checks failed")},
				"next": "c2", "gaps": []any{map[string]any{"leg_id": 101, "from_seq": 2, "to_seq": 4}}})
		default:
			writeTestJSON(w, 200, map[string]any{"lines": []any{}, "next": "c2", "gaps": []any{}})
		}
	})
	code, stdout, stderr := h.run("runs", "log", "12")
	if code != 0 {
		t.Fatalf("exit %d: %s", code, stderr)
	}
	contains(t, "log", stdout, "deploying billing", "orders healthy", "health checks failed", "billing", "error")
	contains(t, "stderr", stderr, "billing", "lines 2 to 4")
	if strings.Contains(stdout, "lines 2 to 4") {
		t.Error("the gap notice is on stdout")
	}
	if got := api.requests("GET /api/v1/runs/12/log"); len(got) != 3 {
		t.Errorf("log requests = %d, want 3 (two pages and the empty one)", len(got))
	}
}

func TestRunsLogPassesFiltersAndJSONIsOneDocument(t *testing.T) {
	h, api := apiHarness(t)
	api.reply("GET /api/v1/runs/{id}", 200, runDetailFixture(12, "failed"))
	api.reply("GET /api/v1/runs/{id}/log", 200, map[string]any{"lines": []any{}, "next": "", "gaps": []any{}})
	code, stdout, _ := h.run("runs", "log", "12", "--step", "roll-backends", "--service", "billing", "--level", "error", "--grep", "health", "-o", "json")
	var out map[string]any
	decodeOne(t, stdout, &out)
	if code != 0 {
		t.Fatalf("exit %d", code)
	}
	got := api.requests("GET /api/v1/runs/12/log")
	if len(got) == 0 {
		t.Fatal("no log request")
	}
	q, _ := url.ParseQuery(got[0].Query)
	if q.Get("step") != "roll-backends" || q.Get("service") != "billing" || q.Get("level") != "error" || q.Get("q") != "health" {
		t.Errorf("query = %v", q)
	}
}

func TestApprovalsListShowsWhatCanBeApproved(t *testing.T) {
	h, api := apiHarness(t)
	api.reply("GET /api/v1/approvals", 200, map[string]any{"approvals": []map[string]any{
		{"run_id": 20, "job_id": "roll-backends", "environment": "prod-01", "requested_by_name": "Ada", "requested_at": "2026-11-27T09:00:00Z",
			"expires_at": "2026-11-28T09:00:00Z", "can_approve": true, "reason": ""},
		{"run_id": 21, "job_id": "roll-frontends", "environment": "prod-01", "requested_by_name": "You", "requested_at": "2026-11-27T09:30:00Z",
			"expires_at": "2026-11-28T09:30:00Z", "can_approve": false, "reason": "you started this run"},
	}})
	code, stdout, stderr := h.run("approvals", "list")
	if code != 0 {
		t.Fatalf("exit %d: %s", code, stderr)
	}
	contains(t, "approvals", stdout, "20", "roll-backends", "prod-01", "Ada", "yes", "21", "you started this run")
	_, stdout, _ = h.run("approvals", "list", "-o", "json")
	var out map[string]any
	decodeOne(t, stdout, &out)

	api.reply("GET /api/v1/approvals", 200, map[string]any{"approvals": []any{}})
	_, stdout, _ = h.run("approvals", "list")
	contains(t, "empty", stdout, "No runs are waiting for approval")
}

func TestRunsShowSaysWhenAFailureWasAllowed(t *testing.T) {
	h, api := apiHarness(t)
	detail := runDetailFixture(12, "succeeded")
	detail["end_reason"] = "Succeeded with warnings: warm failed for billing"
	detail["steps"] = []map[string]any{
		{"id": 2, "name": "warm", "use": "verify", "group": "backends", "position": 0, "max_parallel": 0, "retry_attempts": 0, "allow_failure": true},
	}
	detail["legs"] = []map[string]any{
		{"id": 101, "step_id": 2, "step": "warm", "kind": "step", "service": "billing", "version": "1.4.2", "state": "failed", "allowed": true,
			"attempt": 1, "failure_short": "no such alias"},
		{"id": 102, "step_id": 2, "step": "warm", "kind": "step", "service": "orders", "version": "1.4.2", "state": "succeeded", "attempt": 1},
	}
	allowed := map[string]any{"leg_id": 101, "service": "billing", "step": "warm", "kind": "step", "state": "failed", "short": "no such alias", "detail": ""}
	detail["summary"] = map[string]any{"counts": map[string]int{"succeeded": 1, "failed": 1}, "failures": []any{}, "allowed_failures": []any{allowed}}
	api.reply("GET /api/v1/runs/{id}", 200, detail)
	code, stdout, stderr := h.run("runs", "show", "12")
	if code != 0 {
		t.Fatalf("exit %d: %s", code, stderr)
	}
	contains(t, "runs show", stdout, "Run 12  succeeded (with warnings)", "failed (allowed)", "Allowed to fail:", "warm / billing: no such alias")
	if strings.Contains(stdout, "Failures:") {
		t.Errorf("an allowed failure is listed as a failure:\n%s", stdout)
	}

	list := runFixture(12, "succeeded")
	list["summary"] = map[string]any{"counts": map[string]int{}, "failures": []any{}, "allowed_failures": []any{allowed}}
	api.set("GET /api/v1/runs", func(w http.ResponseWriter, r *http.Request) {
		writeTestJSON(w, 200, map[string]any{"runs": []map[string]any{list, runFixture(11, "succeeded")}, "next_before": nil})
	})
	_, stdout, _ = h.run("runs", "list")
	lines := strings.Split(stdout, "\n")
	warned := 0
	for _, line := range lines {
		if strings.Contains(line, "with warnings") {
			warned++
		}
	}
	if warned != 1 {
		t.Errorf("%d rows say with warnings, want only run 12:\n%s", warned, stdout)
	}
}

func TestRunsShowMarksTheStepsThatRunAfterTheRun(t *testing.T) {
	h, api := apiHarness(t)
	detail := runDetailFixture(12, "running")
	step := func(id int, name, phase string) map[string]any {
		return map[string]any{"id": id, "name": name, "use": "ecs-restart", "group": "backends", "position": id, "max_parallel": 0, "retry_attempts": 0, "phase": phase, "on_failure": phase == "on_failure"}
	}
	detail["steps"] = []map[string]any{step(1, "deploy", "run"), step(2, "undo", "on_failure"), step(3, "tell-team", "on_success"), step(4, "cron-on", "always")}
	leg := func(id, stepID int, name string) map[string]any {
		return map[string]any{"id": id, "step_id": stepID, "step": name, "kind": "step", "service": "billing", "version": "1.4.2", "state": "pending", "attempt": 0, "try": 1}
	}
	detail["legs"] = []map[string]any{leg(101, 1, "deploy"), leg(102, 2, "undo"), leg(103, 3, "tell-team"), leg(104, 4, "cron-on")}
	detail["summary"] = map[string]any{"counts": map[string]int{}, "failures": []any{}}
	api.reply("GET /api/v1/runs/{id}", 200, detail)
	code, stdout, stderr := h.run("runs", "show", "12")
	if code != 0 {
		t.Fatalf("exit %d: %s", code, stderr)
	}
	contains(t, "runs show", stdout, "undo (if the run fails)", "tell-team (when the run succeeds)", "cron-on (in every case)")
	if strings.Contains(stdout, "deploy (") {
		t.Errorf("an ordinary step is marked:\n%s", stdout)
	}
}

func TestRunsShowNamesTheRunsARunJobStepStarted(t *testing.T) {
	h, api := apiHarness(t)
	detail := runDetailFixture(12, "running")
	detail["started_runs"] = []map[string]any{
		{"step": "frontends", "visible": true, "run": 13, "job_id": "deploy-frontends", "state": "running"},
		{"step": "cache", "visible": false},
	}
	api.reply("GET /api/v1/runs/{id}", 200, detail)
	code, stdout, stderr := h.run("runs", "show", "12")
	if code != 0 {
		t.Fatalf("exit %d: %s", code, stderr)
	}
	contains(t, "runs show", stdout, "Started run 13 of job deploy-frontends from step frontends: running", "Step cache started a run you may not look into")
	if strings.Contains(stdout, "cache: running") {
		t.Errorf("the hidden run's content is shown: %s", stdout)
	}

	child := runDetailFixture(13, "running")
	child["started_by_run"] = 12
	api.reply("GET /api/v1/runs/{id}", 200, child)
	_, stdout, _ = h.run("runs", "show", "13")
	contains(t, "child", stdout, "Started by run 12")
}
