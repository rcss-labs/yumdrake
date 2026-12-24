package main

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/rcss-labs/yumdrake/cli/internal/apispec"
)

// ---- fixtures for the plan, run and watch flow ----

const flowRunID = 14

func manifestFixture(failedCheck bool) map[string]any {
	checks := []map[string]any{
		{"name": "service exists", "service": "billing", "status": "passed", "detail": ""},
		{"name": "image exists", "service": "billing", "status": "passed", "detail": ""},
		{"name": "write permission", "service": "billing", "status": "not_verified", "detail": "cannot be proven without writing"},
	}
	if failedCheck {
		checks = append(checks, map[string]any{"name": "image exists", "service": "orders", "status": "failed", "detail": "tag 1.4.2 not found in orders"})
	}
	return map[string]any{
		"id": "abc123", "run_id": flowRunID, "environment": "dev-01", "label": "dev", "aws_account": "111111111111",
		"inventory_commit": "i1", "job_commit": "j1",
		"services": []map[string]any{
			{"name": "billing", "group": "backends", "version": "1.4.2", "image_digest": "sha256:aaaa",
				"previous_task_definition": "arn:aws:ecs:eu-west-1:111111111111:task-definition/billing:30", "previous_version": "1.3.9",
				"config": []map[string]any{
					{"kind": "env", "name": "app.env", "branch": "dev", "fallback": true, "change": "changed",
						"keys": map[string]any{"added": []string{"NEW_FLAG"}, "removed": []string{"OLD_FLAG"}, "changed": []string{"DB_POOL"}}},
					{"kind": "toml", "name": "limits.toml", "change": "unchanged", "keys": nil},
				}},
		},
		"checks": checks,
	}
}

func stateBody(state, endReason string, legs ...map[string]any) map[string]any {
	failures := []map[string]any{}
	for _, l := range legs {
		if l["state"] == "failed" {
			failures = append(failures, map[string]any{"leg_id": l["id"], "service": l["service"], "step": l["step"], "state": "failed",
				"short": l["failure_short"], "detail": l["failure_detail"]})
		}
	}
	if legs == nil {
		legs = []map[string]any{}
	}
	return map[string]any{"id": flowRunID, "state": state, "wait_reason": "", "end_reason": endReason, "legs": legs,
		"summary": map[string]any{"counts": map[string]int{}, "failures": failures}}
}

func leg(id int, step, service, state, short string) map[string]any {
	return map[string]any{"id": id, "step": step, "kind": "step", "service": service, "version": "1.4.2", "state": state,
		"failure_short": short, "failure_detail": ""}
}

func frame(event, id string, body any) string {
	data, _ := json.Marshal(body)
	s := "event: " + event + "\n"
	if id != "" {
		s += "id: " + id + "\n"
	}
	return s + "data: " + string(data) + "\n\n"
}

// flow is the fake server for plan, run and watch.
type flow struct {
	*fakeAPI
	mu       sync.Mutex
	runState string // what GET /runs/14 answers
	polls    int
	// resolving is the number of GETs that answer "resolving" before runState.
	resolving int
	startedTo string // the state POST /start answers
}

// newFlow signs the harness in to a server that plans run 14 into planned.
func newFlow(t *testing.T) (*harness, *flow) {
	t.Helper()
	h, api := apiHarness(t)
	f := &flow{fakeAPI: api, runState: "planned", startedTo: "queued"}
	api.reply("GET /api/v1/jobs/{id}/versions", 200, versionsFixture())
	api.set("POST /api/v1/jobs/{id}/runs", func(w http.ResponseWriter, _ *http.Request) {
		writeTestJSON(w, 201, runDetailFixture(flowRunID, "resolving"))
	})
	api.set("GET /api/v1/runs/{id}", func(w http.ResponseWriter, _ *http.Request) {
		f.mu.Lock()
		f.polls++
		state := f.runState
		if f.polls <= f.resolving {
			state = "resolving"
		}
		f.mu.Unlock()
		writeTestJSON(w, 200, runDetailFixture(flowRunID, state))
	})
	api.reply("GET /api/v1/runs/{id}/plan", 200, manifestFixture(false))
	api.set("POST /api/v1/runs/{id}/start", func(w http.ResponseWriter, _ *http.Request) {
		writeTestJSON(w, 200, runDetailFixture(flowRunID, f.startedTo))
	})
	api.set("POST /api/v1/runs/{id}/cancel", func(w http.ResponseWriter, _ *http.Request) {
		writeTestJSON(w, 200, runDetailFixture(flowRunID, "cancelling"))
	})
	return h, f
}

// stream makes GET /runs/14/events send the frames and close.
func (f *flow) stream(frames ...string) {
	f.set("GET /api/v1/runs/{id}/events", func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "text/event-stream")
		for _, fr := range frames {
			_, _ = fmt.Fprint(w, fr)
		}
	})
}

func (f *flow) started() bool { return len(f.requests("POST /api/v1/runs/14/start")) > 0 }

var planSelection = []string{"--set", "backends=1.4.2", "--set", "workers=2.0.0"}

func planArgs(command string, extra ...string) []string {
	args := append([]string{command, "roll-backends", "--env", "dev-01"}, planSelection...)
	return append(args, extra...)
}

// ---- plan ----

func TestPlanCountsWarningsApartFromUnverifiedChecks(t *testing.T) {
	h, f := newFlow(t)
	manifest := manifestFixture(false)
	manifest["checks"] = []map[string]any{
		{"name": "service exists", "service": "billing", "status": "passed", "detail": ""},
		{"name": "secrets rotated", "service": "billing", "status": "warning", "detail": "DB_PASSWORD is past its rotate-by date"},
	}
	f.reply("GET /api/v1/runs/{id}/plan", 200, manifest)
	code, stdout, stderr := h.run(planArgs("plan")...)
	if code != 0 {
		t.Fatalf("exit %d: %s", code, stderr)
	}
	contains(t, "plan", stdout, "Checks: 1 passed, 0 failed, 0 not verified, 1 warnings", "WARNING", "secrets rotated (billing)")
	if strings.Contains(stdout, "not verified: secrets rotated") {
		t.Errorf("warning labelled as not verified:\n%s", stdout)
	}
}

func TestPlanCreatesAPlannedRunAndPrintsIt(t *testing.T) {
	h, f := newFlow(t)
	code, stdout, stderr := h.run(planArgs("plan")...)
	if code != 0 {
		t.Fatalf("exit %d: %s", code, stderr)
	}
	contains(t, "plan", stdout, "Run 14", "roll-backends", "dev-01", "billing", "1.3.9 -> 1.4.2", "app.env: changed",
		"added NEW_FLAG", "removed OLD_FLAG", "changed DB_POOL", `fallback branch "dev"`, "2 passed", "1 not verified", "0 failed", "yumdrake runs start 14")
	posts := f.requests("POST /api/v1/jobs/roll-backends/runs")
	if len(posts) != 1 {
		t.Fatalf("create requests = %d", len(posts))
	}
	var body struct {
		Environment string                    `json:"environment"`
		Selection   map[string]selectionGroup `json:"selection"`
		Start       bool                      `json:"start"`
	}
	if err := json.Unmarshal([]byte(posts[0].Body), &body); err != nil {
		t.Fatal(err)
	}
	if body.Environment != "dev-01" || body.Start || body.Selection["backends"].Version != "1.4.2" || body.Selection["workers"].Version != "2.0.0" ||
		len(body.Selection["backends"].Services) != 2 {
		t.Errorf("body = %+v", body)
	}
	if f.started() {
		t.Error("plan started the run")
	}
	assertNoToken(t, stdout, stderr)
}

func TestPlanWaitsForTheResolveToFinish(t *testing.T) {
	h, f := newFlow(t)
	f.resolving = 2
	code, _, stderr := h.run(planArgs("plan")...)
	if code != 0 {
		t.Fatalf("exit %d: %s", code, stderr)
	}
	if len(h.waits) < 2 {
		t.Errorf("waits = %v, want at least 2 polls apart", h.waits)
	}
}

func TestPlanExitsOneWhenACheckFailed(t *testing.T) {
	h, f := newFlow(t)
	f.runState = "failed"
	f.reply("GET /api/v1/runs/{id}/plan", 200, manifestFixture(true))
	code, stdout, _ := h.run(planArgs("plan")...)
	if code != 1 {
		t.Errorf("exit = %d, want 1", code)
	}
	contains(t, "plan", stdout, "FAILED", "image exists (orders): tag 1.4.2 not found in orders", "1 failed")
	if strings.Contains(stdout, "yumdrake runs start 14") {
		t.Error("offers to start a run that failed its checks")
	}
}

func TestPlanJSONIsOneDocument(t *testing.T) {
	h, _ := newFlow(t)
	code, stdout, _ := h.run(append(planArgs("plan"), "-o", "json")...)
	var out struct {
		Run  map[string]any `json:"run"`
		Plan map[string]any `json:"plan"`
	}
	decodeOne(t, stdout, &out)
	if code != 0 || out.Run["id"] == nil || out.Plan["id"] != "abc123" {
		t.Errorf("exit %d out %+v", code, out)
	}
}

// Review Focus 5: a typo is caught before anything is created.
func TestPlanCatchesATypoBeforeCreatingAnything(t *testing.T) {
	base := []string{"plan", "roll-backends", "--env", "dev-01"}
	tests := []struct {
		name  string
		args  []string
		wants []string
	}{
		{"group in --set", append(base, "--set", "backend=1.4.2", "--set", "workers=2.0.0"), []string{`"backend"`, "backends, workers"}},
		{"service in --set", append(base, "--set", "backends=1.4.2", "--set", "workers=2.0.0", "--set", "backends.biling=1.0.0"), []string{`"biling"`, "billing, orders"}},
		{"name in --only", append(base, "--set", "backends=1.4.2", "--only", "ordres"), []string{`"ordres"`, "backends, workers", "billing, mailer, orders"}},
		{"missing version", append(base, "--set", "backends=1.4.2"), []string{`"workers"`, "mailer", "--set workers=VERSION"}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			h, f := newFlow(t)
			code, _, stderr := h.run(tt.args...)
			if code != 2 {
				t.Errorf("exit = %d, want 2", code)
			}
			contains(t, "stderr", stderr, tt.wants...)
			if n := len(f.requests("POST /api/v1/jobs/roll-backends/runs")); n != 0 {
				t.Errorf("%d runs were created", n)
			}
		})
	}
}

func TestPlanWithLatestUsesTheNewestCommonVersion(t *testing.T) {
	h, f := newFlow(t)
	f.reply("GET /api/v1/jobs/{id}/versions", 200, map[string]any{"groups": map[string]any{
		"backends": map[string]any{"common": []string{"1.4.2", "1.4.1"}, "services": map[string]any{}, "unavailable": map[string]string{}},
		"workers":  map[string]any{"common": []string{"2.0.1"}, "services": map[string]any{}, "unavailable": map[string]string{}},
	}})
	code, _, stderr := h.run("plan", "roll-backends", "--env", "dev-01", "--latest")
	if code != 0 {
		t.Fatalf("exit %d: %s", code, stderr)
	}
	posts := f.requests("POST /api/v1/jobs/roll-backends/runs")
	if len(posts) != 1 || !strings.Contains(posts[0].Body, `"1.4.2"`) || !strings.Contains(posts[0].Body, `"2.0.1"`) {
		t.Errorf("create requests = %+v", posts)
	}
	// A group with no tag in common cannot be resolved to a version.
	f.reply("GET /api/v1/jobs/{id}/versions", 200, map[string]any{"groups": map[string]any{
		"backends": map[string]any{"common": []string{}, "services": map[string]any{}, "unavailable": map[string]string{}},
		"workers":  map[string]any{"common": []string{"2.0.1"}, "services": map[string]any{}, "unavailable": map[string]string{}},
	}})
	code, _, stderr = h.run("plan", "roll-backends", "--env", "dev-01", "--latest")
	if code != 2 || !strings.Contains(stderr, "backends") {
		t.Errorf("no common tag: exit %d stderr %q", code, stderr)
	}
}

func TestPlanShowsTheServersProblemsFor422(t *testing.T) {
	h, f := newFlow(t)
	f.reply("POST /api/v1/jobs/{id}/runs", 422, map[string]any{"error": map[string]any{"code": "invalid", "message": "the selection cannot be planned",
		"problems": []map[string]any{{"file": "jobs/roll.yaml", "line": 0, "message": `environment "dev-9" does not exist`}}}})
	code, _, stderr := h.run("plan", "roll-backends", "--env", "dev-9", "--set", "backends=1", "--set", "workers=1")
	if code != 2 {
		t.Errorf("exit = %d, want 2", code)
	}
	contains(t, "stderr", stderr, `environment "dev-9" does not exist`)
}

func TestRunPrintsRequiresRefusal(t *testing.T) {
	h, f := newFlow(t)
	refusal := "This run needs deploy-backends to have succeeded in staging first (requires):"
	deployed := "api 1.4.2: no run of deploy-backends in staging has deployed it"
	f.reply("POST /api/v1/jobs/{id}/runs", 409, map[string]any{"error": map[string]any{"code": "conflict", "message": "the run is not allowed by requires",
		"problems": []map[string]any{
			{"file": "", "line": 0, "message": refusal},
			{"file": "", "line": 0, "message": deployed},
		}}})
	code, _, stderr := h.run(planArgs("run")...)
	if code != 2 {
		t.Errorf("exit = %d, want 2", code)
	}
	lines := map[string]bool{}
	for _, line := range strings.Split(stderr, "\n") {
		lines[strings.TrimSpace(line)] = true
	}
	contains(t, "stderr", stderr, "the run is not allowed by requires")
	for _, want := range []string{refusal, deployed} {
		if !lines[want] {
			t.Errorf("stderr has no line %q: %q", want, stderr)
		}
	}
	if f.started() {
		t.Error("a refused run was started")
	}
}

// ---- run ----

// Review Focus 1, first half: a pipeline without --yes does not hang.
func TestRunWithoutATerminalAndWithoutYesLeavesTheRunPlanned(t *testing.T) {
	h, f := newFlow(t)
	code, stdout, stderr := h.run(planArgs("run")...)
	if code != 5 {
		t.Errorf("exit = %d, want 5", code)
	}
	contains(t, "output", stdout+stderr, "Run 14", "planned", "yumdrake runs start 14", "/runs/14")
	if f.started() {
		t.Error("the run was started without --yes")
	}
}

func TestRunAsksOnATerminal(t *testing.T) {
	h, f := newFlow(t)
	h.stdinTerminal, h.stdin = true, "y\n"
	code, stdout, stderr := h.run(planArgs("run")...)
	if code != 0 || !f.started() {
		t.Errorf("answer y: exit %d started %v stderr %q", code, f.started(), stderr)
	}
	contains(t, "prompt", stderr, "Start this run? [y/N]")
	contains(t, "stdout", stdout, "Run 14 started")

	h2, f2 := newFlow(t)
	h2.stdinTerminal, h2.stdin = true, "\n"
	code, _, _ = h2.run(planArgs("run")...)
	if code != 5 || f2.started() {
		t.Errorf("default answer: exit %d started %v, want 5 and not started", code, f2.started())
	}
}

func TestRunDoesNotStartARunThatFailedItsChecks(t *testing.T) {
	h, f := newFlow(t)
	f.runState = "failed"
	f.reply("GET /api/v1/runs/{id}/plan", 200, manifestFixture(true))
	code, _, _ := h.run(planArgs("run", "--yes")...)
	if code != 1 || f.started() {
		t.Errorf("exit %d started %v, want 1 and not started", code, f.started())
	}
}

// The final state decides the exit code of run --yes --watch.
func TestRunYesWatchExitCodePerFinalState(t *testing.T) {
	tests := []struct {
		state string
		want  int
	}{
		{"succeeded", 0}, {"failed", 1}, {"partially_succeeded", 3},
		{"cancelled", 4}, {"rejected", 4}, {"expired", 4}, {"invalidated", 4},
	}
	for _, tt := range tests {
		t.Run(tt.state, func(t *testing.T) {
			h, f := newFlow(t)
			f.stream(frame("state", "", stateBody("running", "")), frame("end", "", stateBody(tt.state, "because")))
			code, stdout, stderr := h.run(planArgs("run", "--yes", "--watch")...)
			if code != tt.want {
				t.Errorf("exit = %d, want %d (stderr %q)", code, tt.want, stderr)
			}
			contains(t, "stdout", stdout, "Run 14 finished: "+tt.state)
		})
	}
}

// Review Focus 1: approval needed.
func TestRunNeedingApprovalExitsFiveAndSaysSo(t *testing.T) {
	cases := []struct {
		name  string
		watch bool
	}{
		{"with --watch", true},
		{"without --watch stops at approval", false},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			h, f := newFlow(t)
			f.startedTo = "waiting_approval"
			args := []string{"run", "--yes"}
			if tc.watch {
				waiting := stateBody("waiting_approval", "")
				waiting["wait_reason"] = "waiting for approval"
				f.stream(frame("state", "", waiting)) // the stream stays open in reality; here it closes
				args = append(args, "--watch")
			}
			code, stdout, stderr := h.run(planArgs(args[0], args[1:]...)...)
			if code != 5 {
				t.Errorf("exit = %d, want 5", code)
			}
			if !tc.watch {
				contains(t, "output", stdout+stderr, "waiting for approval", "/runs/14")
				return
			}
			contains(t, "output", stdout+stderr, "waiting for approval", "/runs/14", "yumdrake approvals approve 14", "approve permission")
			if len(f.requests("POST /api/v1/runs/14/cancel")) != 0 {
				t.Error("the run was cancelled")
			}
		})
	}
}

func TestWaitForApprovalKeepsWatchingUntilTheRunEnds(t *testing.T) {
	h, f := newFlow(t)
	waiting := stateBody("waiting_approval", "")
	waiting["wait_reason"] = "waiting for approval"
	f.stream(frame("state", "", waiting), frame("state", "", stateBody("queued", "")), frame("state", "", stateBody("running", "")),
		frame("end", "", stateBody("succeeded", "")))
	code, stdout, _ := h.run("runs", "watch", "14", "--wait-for-approval")
	if code != 0 {
		t.Errorf("exit = %d, want 0", code)
	}
	contains(t, "stdout", stdout, "waiting for approval", "Run 14: queued", "Run 14: running", "Run 14 finished: succeeded")
}

func TestWatchOfARunNeedingReconciliationExitsFive(t *testing.T) {
	h, f := newFlow(t)
	f.stream(frame("state", "", stateBody("needs_reconciliation", "", leg(101, "roll-backends", "billing", "unknown", "outcome not known"))))
	code, stdout, stderr := h.run("runs", "watch", "14")
	if code != 5 {
		t.Errorf("exit = %d, want 5", code)
	}
	contains(t, "output", stdout+stderr, "billing", "outcome not known", "/runs/14", "yumdrake runs reconcile 14")
}

func TestWatchOfAPlannedRunExitsFive(t *testing.T) {
	h, f := newFlow(t)
	f.stream(frame("state", "", stateBody("planned", "")))
	code, _, stderr := h.run("runs", "watch", "14")
	if code != 5 || !strings.Contains(stderr, "yumdrake runs start 14") {
		t.Errorf("exit %d stderr %q", code, stderr)
	}
}

func TestWatchPrintsEachChangeOnceAndLogsOnRequest(t *testing.T) {
	h, f := newFlow(t)
	logs := func(text string) map[string]any {
		return map[string]any{"lines": []any{map[string]any{"leg_id": 101, "seq": 1, "at": "2026-11-27T10:01:02Z", "level": "info", "text": text}},
			"next": "c1", "gaps": []any{}}
	}
	running := leg(101, "roll-backends", "billing", "running", "")
	failed := leg(101, "roll-backends", "billing", "failed", "health checks failed")
	f.stream(
		frame("state", "", stateBody("running", "", leg(100, "roll-backends", "orders", "pending", ""), running)),
		frame("log", "c1", logs("deploying billing")),
		frame("ping", "", map[string]any{}),                                                                       // the server's keep-alive: printed as nothing
		frame("state", "", stateBody("running", "", leg(100, "roll-backends", "orders", "pending", ""), running)), // nothing changed
		frame("state", "", stateBody("running", "", leg(100, "roll-backends", "orders", "running", ""), failed)),
		frame("end", "", stateBody("failed", "1 service failed", failed)),
	)
	code, stdout, _ := h.run("runs", "watch", "14", "--logs")
	if code != 1 {
		t.Errorf("exit = %d, want 1", code)
	}
	contains(t, "stdout", stdout, "roll-backends / billing: running", "roll-backends / billing: failed: health checks failed",
		"roll-backends / orders: running", "deploying billing", "Run 14 finished: failed", "1 service failed")
	if n := strings.Count(stdout, "roll-backends / billing: running"); n != 1 {
		t.Errorf("a repeated state was printed %d times:\n%s", n, stdout)
	}
	if strings.Contains(stdout, "orders: pending") {
		t.Errorf("a leg that never started is reported:\n%s", stdout)
	}

	// Without --logs no log line is printed.
	_, stdout, _ = h.run("runs", "watch", "14")
	if strings.Contains(stdout, "deploying billing") {
		t.Errorf("log shown without --logs:\n%s", stdout)
	}
}

// Review Focus 2: the connection drops; resume without repeating lines.
func TestWatchReconnectsAndDoesNotRepeatLines(t *testing.T) {
	h, f := newFlow(t)
	var mu sync.Mutex
	var connections int
	var lastIDs []string
	line := func(seq int, text string) map[string]any {
		return map[string]any{"lines": []any{map[string]any{"leg_id": 101, "seq": seq, "at": "2026-11-27T10:01:02Z", "level": "info", "text": text}},
			"next": fmt.Sprintf("c%d", seq), "gaps": []any{}}
	}
	running := leg(101, "roll-backends", "billing", "running", "")
	f.set("GET /api/v1/runs/{id}/events", func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		connections++
		n := connections
		lastIDs = append(lastIDs, r.Header.Get("Last-Event-ID"))
		mu.Unlock()
		w.Header().Set("Content-Type", "text/event-stream")
		switch n {
		case 1:
			_, _ = fmt.Fprint(w, frame("state", "", stateBody("running", "", running)), frame("log", "c1", line(1, "first line")))
		default:
			// The server sends the state again, then only what is after c1.
			_, _ = fmt.Fprint(w, frame("state", "", stateBody("running", "", running)), frame("log", "c2", line(2, "second line")),
				frame("end", "", stateBody("succeeded", "")))
		}
	})
	code, stdout, stderr := h.run("runs", "watch", "14", "--logs")
	if code != 0 {
		t.Fatalf("exit %d: %s", code, stderr)
	}
	if connections != 2 || lastIDs[1] != "c1" {
		t.Errorf("connections %d, Last-Event-ID %v", connections, lastIDs)
	}
	for _, text := range []string{"first line", "second line", "roll-backends / billing: running"} {
		if n := strings.Count(stdout, text); n != 1 {
			t.Errorf("%q appears %d times:\n%s", text, n, stdout)
		}
	}
}

// Review Focus 2: after two minutes without a connection, exit 7.
func TestWatchGivesUpAfterTwoMinutesAndSaysTheRunContinues(t *testing.T) {
	h, f := newFlow(t)
	f.set("GET /api/v1/runs/{id}/events", func(w http.ResponseWriter, _ *http.Request) {
		hj, _ := w.(http.Hijacker)
		conn, _, _ := hj.Hijack()
		_ = conn.Close()
	})
	code, _, stderr := h.run("runs", "watch", "14")
	if code != 7 {
		t.Errorf("exit = %d, want 7", code)
	}
	contains(t, "stderr", stderr, "still going", "yumdrake runs watch 14")
}

// Review Focus 4: Ctrl-C stops watching and never cancels.
func TestInterruptStopsWatchingAndNeverCancels(t *testing.T) {
	h, f := newFlow(t)
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	h.ctx = ctx
	f.set("GET /api/v1/runs/{id}/events", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/event-stream")
		_, _ = fmt.Fprint(w, frame("state", "", stateBody("running", "")))
		w.(http.Flusher).Flush()
		cancel() // the person presses Ctrl-C
		<-r.Context().Done()
	})
	code, _, stderr := h.run("runs", "watch", "14")
	if code != 130 {
		t.Errorf("exit = %d, want 130", code)
	}
	contains(t, "stderr", stderr, "Stopped watching. The run continues: yumdrake runs watch 14. To cancel it: yumdrake runs cancel 14")
	if strings.Contains(stderr, "Sign-in") {
		t.Errorf("stderr = %q", stderr)
	}
	if n := len(f.requests("POST /api/v1/runs/14/cancel")); n != 0 {
		t.Errorf("the run was cancelled %d times", n)
	}
}

func TestWatchJSONPrintsOneDocumentAtTheEnd(t *testing.T) {
	h, f := newFlow(t)
	f.runState = "succeeded"
	f.stream(frame("state", "", stateBody("running", "")), frame("end", "", stateBody("succeeded", "")))
	code, stdout, stderr := h.run("runs", "watch", "14", "-o", "json")
	var out map[string]any
	decodeOne(t, stdout, &out)
	if code != 0 || out["state"] != "succeeded" {
		t.Errorf("exit %d out %v", code, out)
	}
	contains(t, "progress goes to stderr", stderr, "Run 14")
}

func TestWatchWithoutAccessSaysSo(t *testing.T) {
	h, f := newFlow(t)
	f.reply("GET /api/v1/runs/{id}/events", 403, errBody("forbidden", "no"))
	code, _, stderr := h.run("runs", "watch", "14")
	if code != 6 || !strings.Contains(stderr, "Not permitted") {
		t.Errorf("exit %d stderr %q", code, stderr)
	}
	assertNoToken(t, stderr)
}

// ---- start and cancel ----

func TestRunsStartStartsAPlannedRun(t *testing.T) {
	h, f := newFlow(t)
	code, stdout, stderr := h.run("runs", "start", "14")
	if code != 0 || !f.started() {
		t.Errorf("exit %d started %v: %s", code, f.started(), stderr)
	}
	contains(t, "stdout", stdout, "Run 14 started", "queued", "yumdrake runs watch 14")

	f.startedTo = "waiting_approval"
	code, stdout, stderr = h.run("runs", "start", "14")
	if code != 5 {
		t.Errorf("approval: exit %d", code)
	}
	contains(t, "output", stdout+stderr, "waiting for approval")

	f.reply("POST /api/v1/runs/{id}/start", 409, errBody("conflict", "run 14 is succeeded, not planned"))
	code, _, stderr = h.run("runs", "start", "14")
	if code != 2 || !strings.Contains(stderr, "not planned") {
		t.Errorf("conflict: exit %d stderr %q", code, stderr)
	}
}

func TestRunsStartWithWatchFollowsTheRun(t *testing.T) {
	h, f := newFlow(t)
	f.stream(frame("end", "", stateBody("failed", "")))
	code, _, _ := h.run("runs", "start", "14", "--watch")
	if code != 1 {
		t.Errorf("exit = %d, want 1", code)
	}
}

func TestCancelAsksUnlessYes(t *testing.T) {
	cancelled := func(f *flow) bool { return len(f.requests("POST /api/v1/runs/14/cancel")) > 0 }

	h, f := newFlow(t)
	h.stdinTerminal, h.stdin = true, "n\n"
	code, _, stderr := h.run("runs", "cancel", "14")
	if cancelled(f) || code != 1 {
		t.Errorf("answer n: cancelled %v exit %d", cancelled(f), code)
	}
	contains(t, "prompt", stderr, "Cancel run 14? [y/N]")

	h, f = newFlow(t)
	h.stdinTerminal, h.stdin = true, "yes\n"
	if code, _, _ := h.run("runs", "cancel", "14"); code != 0 || !cancelled(f) {
		t.Errorf("answer yes: cancelled %v exit %d", cancelled(f), code)
	}

	h, f = newFlow(t)
	if code, _, _ := h.run("runs", "cancel", "14", "--yes"); code != 0 || !cancelled(f) {
		t.Errorf("--yes: cancelled %v exit %d", cancelled(f), code)
	}

	h, f = newFlow(t)
	code, _, stderr = h.run("runs", "cancel", "14")
	if code != 2 || cancelled(f) || !strings.Contains(stderr, "--yes") {
		t.Errorf("no terminal: exit %d cancelled %v stderr %q", code, cancelled(f), stderr)
	}
}

// blockingReader never returns: a terminal where nobody has typed yet.
type blockingReader struct{ release chan struct{} }

func (b blockingReader) Read([]byte) (int, error) {
	<-b.release
	return 0, io.EOF
}

// lockedBuffer is a buffer another goroutine can poll while the command writes.
type lockedBuffer struct {
	mu sync.Mutex
	b  bytes.Buffer
}

func (l *lockedBuffer) Write(p []byte) (int, error) {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.b.Write(p)
}

func (l *lockedBuffer) String() string {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.b.String()
}

func TestRunInterruptedAtThePromptExits130WithOnlyANewline(t *testing.T) {
	h, f := newFlow(t)
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	h.ctx, h.stdinTerminal = ctx, true
	release := make(chan struct{})
	defer close(release)
	var out bytes.Buffer
	errOut := &lockedBuffer{}
	e := env{Getenv: func(string) string { return "" }, Stdin: blockingReader{release}, StdinIsTerminal: true,
		ConfigPath: h.configPath, Ctx: ctx,
		Wait: func(context.Context, time.Duration) error { return nil }, Now: func() time.Time { return h.clock }}
	go func() {
		for !strings.Contains(errOut.String(), "[y/N]") {
			time.Sleep(5 * time.Millisecond)
		}
		cancel()
	}()
	code := runEnv(planArgs("run"), &out, errOut, e)
	if code != 130 || f.started() {
		t.Errorf("exit %d started %v, want 130 and not started", code, f.started())
	}
	if !strings.HasSuffix(errOut.String(), "[y/N] \n") || strings.Contains(errOut.String(), "Stopped") {
		t.Errorf("stderr ends %q", errOut.String())
	}
}

func TestRunDeclinedJSONPrintsOneDocument(t *testing.T) {
	h, f := newFlow(t)
	h.stdinTerminal, h.stdin = true, "n\n"
	code, stdout, _ := h.run(append(planArgs("run"), "-o", "json")...)
	var out struct {
		Run     map[string]any `json:"run"`
		Plan    map[string]any `json:"plan"`
		Started *bool          `json:"started"`
	}
	decodeOne(t, stdout, &out)
	if code != 5 || f.started() || out.Run["id"] == nil || out.Plan["id"] != "abc123" || out.Started == nil || *out.Started {
		t.Errorf("exit %d started %v out %+v", code, f.started(), out)
	}
}

func TestDescribeChangeOfAVersionlessServiceHasNoArrow(t *testing.T) {
	ecs := manifestService{Name: "api", Version: "1.4.2", PreviousTaskDefinition: "arn:aws:ecs:us-east-1:111111111111:task-definition/api:7"}
	cases := []struct {
		name    string
		service manifestService
		want    string
	}{
		{"a versionless service has no arrow", manifestService{Name: "billing", PreviousVersion: "1.3.9"}, "no version change"},
		// A service that is not an ECS service has nothing running to compare with, so
		// its plan line names the version alone and does not call the previous one unknown.
		{"a service without ECS names the version alone", manifestService{Name: "site", Version: "2.1.0"}, "version 2.1.0"},
		{"an ECS service with no known version keeps the arrow", ecs, "unknown -> 1.4.2"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if got := describeChange(tc.service); got != tc.want {
				t.Errorf("describeChange = %q, want %q", got, tc.want)
			}
		})
	}
}

func TestDescribeStepSaysWhatEachGenericStepWillDoInPlainWords(t *testing.T) {
	cases := []struct {
		name string
		step apispec.StepPlan
		want []string
	}{
		{"get an object", apispec.StepPlan{Name: "pull", Use: "s3-action", Do: "get", From: "s3://builds/1.2.3/site.zip", FromAccount: "555566667777", To: "in",
			Source: &apispec.PinnedSource{Count: 1, TotalSize: 2048, Objects: []apispec.PinnedObject{{Key: "1.2.3/site.zip", ETag: `"abc"`, Size: 2048}}}},
			[]string{"copy s3://builds/1.2.3/site.zip", "account 555566667777", `workspace as "in"`, "1 object, 2.0 KiB"}},
		{"get a prefix", apispec.StepPlan{Name: "pull", Use: "s3-action", Do: "get", From: "s3://builds/1.2.3/", FromAccount: "555566667777", To: "in",
			Source: &apispec.PinnedSource{Prefix: true, Count: 42, TotalSize: 3 << 20}},
			[]string{"42 objects, 3.0 MiB", "under s3://builds/1.2.3/"}},
		{"put", apispec.StepPlan{Name: "save", Use: "s3-action", Do: "put", From: "dist", To: "s3://site/live/", ToAccount: "666677778888"},
			[]string{`workspace "dist"`, "s3://site/live/", "account 666677778888"}},
		{"delete shows the count", apispec.StepPlan{Name: "clean", Use: "s3-action", Do: "delete", Target: "s3://site/old/", Account: "111122223333", MaxObjects: 10,
			Matched: &apispec.Matched{Count: 4, TotalSize: 40}},
			[]string{"delete s3://site/old/", "4 objects, 40 B", "at most 10", "account 111122223333"}},
		{"check out a branch", apispec.StepPlan{Name: "checkout", Use: "git-checkout", Repo: "example-org/example-app", Ref: "release/1.2", Commit: "0123456789abcdef0123456789abcdef01234567", To: "app"},
			[]string{"check out example-org/example-app@release/1.2", "commit 0123456789ab", `workspace as "app"`}},
		{"promote", apispec.StepPlan{Name: "promote", Use: "ecr-promote", From: "apps/api", FromAccount: "555566667777", FromRegion: "eu-central-1", To: "111122223333.dkr.ecr.eu-west-1.amazonaws.com/api",
			Digest: "sha256:0123456789abcdef0123456789abcdef0123456789abcdef0123456789abcdef", Bytes: 3 << 20, Outcome: "copy", Tag: "stable"},
			[]string{"copy apps/api", "account 555566667777", "eu-central-1", "sha256:0123456789ab", "3.0 MiB", "111122223333.dkr.ecr.eu-west-1.amazonaws.com/api", "stable"}},
		{"run-code", apispec.StepPlan{Name: "build", Use: "run-code", Image: "node:20.11-alpine", Path: "in", Keep: []string{"in/dist"}, Env: map[string]string{"API_URL": "https://api.prod.example.com"},
			CPU: 2048, Memory: 4096, Cache: true, CodeSHA256: "0123456789abcdef0123456789abcdef"},
			[]string{"node:20.11-alpine", `in "in"`, "keep in/dist", "API_URL=https://api.prod.example.com", "2048 cpu units", "4096 MiB", "cache on", "code sha256 0123456789ab"}},
		{"publish", apispec.StepPlan{Name: "publish", Use: "s3-publish", From: "in/dist", To: "s3://site/live/", ToAccount: "666677778888", Last: []string{"*.html"}},
			[]string{`workspace "in/dist"`, "s3://site/live/", "known after the build"}},
		{"restore of a site", apispec.StepPlan{Name: "restore-publish-publish", Use: "restore-publish", To: "s3://site/live/", ToAccount: "666677778888",
			Restore: &apispec.RestorePublish{SourceRun: 7, PutBack: 4, Remove: 2, LeftAlone: 1}},
			[]string{"put the site at s3://site/live/ back as run #7 found it", "account 666677778888", "4 files put back, 2 removed, 1 left alone because they changed since"}},
		{"invalidation", apispec.StepPlan{Name: "inv", Use: "cf-invalidation", Distribution: "arn:aws:cloudfront::666677778888:distribution/E1", Paths: []string{"/*"}},
			[]string{"invalidate /*", "arn:aws:cloudfront::666677778888:distribution/E1"}},
		{"invalidation of several distributions", apispec.StepPlan{Name: "inv", Use: "cf-invalidation", Paths: []string{"/*", "/a"},
			Distributions: []string{"arn:aws:cloudfront::666677778888:distribution/E1", "arn:aws:cloudfront::666677778888:distribution/E2"}},
			[]string{"invalidate /*, /a on arn:aws:cloudfront::666677778888:distribution/E1, arn:aws:cloudfront::666677778888:distribution/E2"}},
		{"url check", apispec.StepPlan{Name: "check", Use: "verify", URL: "https://x.example.com/", ExpectStatus: 200, ExpectText: "Welcome"},
			[]string{"https://x.example.com/", "200", `"Welcome"`}},
		{"health check", apispec.StepPlan{Name: "check", Use: "verify", URL: "https://api.dev-02.example.com/health", Health: true, ExpectStatus: 204, ExpectText: "ok"},
			[]string{"check the health address https://api.dev-02.example.com/health", "answers 204", `"ok"`}},
		{"slack message", apispec.StepPlan{Name: "tell", Use: "slack-message", Channel: "#support", Text: "site 1.2.3 is going to prod"},
			[]string{`post to #support: "site 1.2.3 is going to prod"`}},
		{"slack message with a value that Slack would have escaped", apispec.StepPlan{Name: "tell", Use: "slack-message", Channel: "#support",
			Text: "hi &lt;!channel&gt;", TextShown: "hi <!channel>"},
			[]string{`post to #support: "hi <!channel>"`}},
		{"fields filled in during the run", apispec.StepPlan{Name: "tell", Use: "slack-message", Channel: "#d", Text: "built {steps.build.bundle} {{kept}}", FillIn: []string{"text"}},
			[]string{`post to #d: "built {steps.build.bundle} {kept}"`, "text is filled in during the run"}},
		{"retry", apispec.StepPlan{Name: "check", Use: "verify", URL: "https://x.example.com/", ExpectStatus: 200, Retry: &apispec.PlannedRetry{Attempts: 3, Wait: 30 * time.Second}},
			[]string{"https://x.example.com/", "tried up to 3 times in all", "waiting 30s before each new try"}},
		{"retry without a wait", apispec.StepPlan{Name: "check", Use: "verify", URL: "https://x.example.com/", ExpectStatus: 200, Retry: &apispec.PlannedRetry{Attempts: 2}},
			[]string{"tried up to 2 times in all", "without waiting"}},
		{"allowed to fail", apispec.StepPlan{Name: "warm", Use: "verify", URL: "https://x.example.com/", ExpectStatus: 200, AllowFailure: true},
			[]string{"https://x.example.com/", "if it fails the run goes on, and the steps that need it run anyway"}},
		{"unreadable", apispec.StepPlan{Name: "pull", Use: "s3-action", Do: "get", Unreadable: true}, []string{"could not read"}},
		{"stop instances", apispec.StepPlan{Name: "night", Use: "ec2-action", Do: "stop", Instances: []apispec.PinnedInstance{
			{ID: "i-0abc", Name: "jumphost-1", State: "running"}, {ID: "i-0abd", Name: "jumphost-2", State: "running"}, {ID: "i-0abe", State: "stopped"}}},
			[]string{"Stop 3 EC2 instances", "i-0abc jumphost-1, running", "i-0abe, stopped", "Not covered by Restore."}},
		{"reboot one instance", apispec.StepPlan{Name: "r", Use: "ec2-action", Do: "reboot", Instances: []apispec.PinnedInstance{{ID: "i-0abc", Name: "jumphost-1", State: "running"}}},
			[]string{"Reboot 1 EC2 instance", "Not covered by Restore."}},
		{"stop a group", apispec.StepPlan{Name: "n", Use: "asg-action", Do: "stop", Groups: []apispec.PinnedGroup{{Name: "workers-dev", Min: 1, Max: 4, Desired: 2}}},
			[]string{"Stop Auto Scaling group workers-dev (now min 1, max 4, desired 2)", "Not covered by Restore."}},
		{"set a group", apispec.StepPlan{Name: "n", Use: "asg-action", Do: "set", Set: &apispec.GroupSizes{Min: i32(2), Max: i32(6), Desired: i32(4)},
			Groups: []apispec.PinnedGroup{{Name: "workers-dev", Min: 1, Max: 4, Desired: 2}}},
			[]string{"Set workers-dev to min 2, max 6, desired 4 (now min 1, max 4, desired 2)", "Not covered by Restore."}},
		{"start a group at the recorded sizes", apispec.StepPlan{Name: "n", Use: "asg-action", Do: "start",
			Groups: []apispec.PinnedGroup{{Name: "workers-dev", Recorded: &apispec.GroupSizes{Min: i32(1), Max: i32(4), Desired: i32(2)}}}},
			[]string{"Start workers-dev at the recorded sizes (min 1, max 4, desired 2)", "Not covered by Restore."}},
		{"start a group that already runs is left alone", apispec.StepPlan{Name: "n", Use: "asg-action", Do: "start", Count: 3,
			Groups: []apispec.PinnedGroup{{Name: "workers-dev", Min: 1, Max: 4, Desired: 2}}},
			[]string{"Leave workers-dev alone: nothing was recorded and it already wants 2 instances"}},
		{"scale a service", apispec.StepPlan{Name: "size", Use: "ecs-scale", Set: &apispec.GroupSizes{Min: i32(2), Desired: i32(6)}},
			[]string{"set the service to min 2, desired 6", "Not covered by Restore."}},
		{"run a task as it is", apispec.StepPlan{Name: "migrate", Use: "ecs-run-task", Command: []string{"./manage", "migrate", "a b"}, Container: "app",
			TaskDefinition: "arn:aws:ecs:eu-west-1:111122223333:task-definition/web:5"},
			[]string{`run ["./manage","migrate","a b"] in container "app"`, "task definition web:5 as it is now", "Not covered by Restore."}},
		{"run a task from a new revision", apispec.StepPlan{Name: "migrate", Use: "ecs-run-task", Command: []string{"./manage"}, Container: "app", NewRevision: true,
			Image: "111122223333.dkr.ecr.eu-west-1.amazonaws.com/web@sha256:abc", TaskDefinition: "arn:aws:ecs:eu-west-1:111122223333:task-definition/web:5"},
			[]string{"a new revision of web:5 with image 111122223333.dkr.ecr.eu-west-1.amazonaws.com/web@sha256:abc"}},
		{"run a task with another entrypoint", apispec.StepPlan{Name: "migrate", Use: "ecs-run-task", Command: []string{"run", "migrations"}, Entrypoint: []string{"poetry"}, Container: "app",
			TaskDefinition: "arn:aws:ecs:eu-west-1:111122223333:task-definition/web:5"},
			[]string{`run ["run","migrations"] in container "app"`, `Entrypoint: ["poetry"]`, "a one-off task definition revision is registered for this task", "a copy of web:5"}},
		{"run a task with another entrypoint from a new revision", apispec.StepPlan{Name: "migrate", Use: "ecs-run-task", Command: []string{"run"}, Entrypoint: []string{"poetry"}, Container: "app", NewRevision: true,
			Image: "111122223333.dkr.ecr.eu-west-1.amazonaws.com/web@sha256:abc", TaskDefinition: "arn:aws:ecs:eu-west-1:111122223333:task-definition/web:5"},
			[]string{`Entrypoint: ["poetry"]`, "a one-off task definition revision is registered for this task", "a new revision of web:5 with image 111122223333.dkr.ecr.eu-west-1.amazonaws.com/web@sha256:abc"}},
		{"watch a log for any match", apispec.StepPlan{Name: "w", Use: "log-check", Pattern: "?ERROR ?panic", Watch: 5 * time.Minute,
			LogGroups: []apispec.LogGroup{{Group: "/yumdrake/web", Region: "eu-central-1"}}},
			[]string{`watch the log for 5m0s and fail if any line matches "?ERROR ?panic"`, "Log group: /yumdrake/web (eu-central-1)", "first 5 matching lines are copied into the run log"}},
		{"watch a log with a limit and groups from the task definition", apispec.StepPlan{Name: "w", Use: "log-check", Pattern: "ERROR", MaxMatches: 5, Watch: time.Minute,
			LogsFromTaskDefinition: true, LogGroups: []apispec.LogGroup{{Group: "/ecs/web", Region: "eu-west-1"}}},
			[]string{"fail if more than 5 lines match", "read from the service's task definition when the step starts", "found there now: /ecs/web (eu-west-1)"}},
		{"watch a log whose task definition shows no group yet", apispec.StepPlan{Name: "w", Use: "log-check", Pattern: "ERROR", Watch: time.Minute, LogsFromTaskDefinition: true},
			[]string{"none found there now; the step fails if there is still none when it starts"}},
		{"refresh a group", apispec.StepPlan{Name: "n", Use: "asg-action", Do: "refresh", Groups: []apispec.PinnedGroup{{Name: "workers-dev"}}},
			[]string{"Refresh the instances of workers-dev", "Not covered by Restore."}},
		{"update a node group to a Kubernetes version", apispec.StepPlan{Name: "up", Use: "eks-nodegroup", EKS: &apispec.PlannedEKS{Cluster: "prod-1", Nodegroup: "workers", Do: "update-version",
			KubernetesVersion: "1.30", Current: &apispec.EKSNodegroupState{Status: "ACTIVE", Version: "1.29", ReleaseVersion: "1.29.8-20240917"}}},
			[]string{"update node group workers of cluster prod-1 to Kubernetes 1.30 (now 1.29, release 1.29.8-20240917)", "Not covered by Restore."}},
		{"update a node group to a Kubernetes version and release", apispec.StepPlan{Name: "up", Use: "eks-nodegroup", EKS: &apispec.PlannedEKS{Cluster: "prod-1", Nodegroup: "workers", Do: "update-version",
			KubernetesVersion: "1.30", ReleaseVersion: "1.30.4-20241109"}},
			[]string{"update node group workers of cluster prod-1 to Kubernetes 1.30, release 1.30.4-20241109", "Not covered by Restore."}},
		{"update a node group to a release only", apispec.StepPlan{Name: "up", Use: "eks-nodegroup", EKS: &apispec.PlannedEKS{Cluster: "prod-1", Nodegroup: "workers", Do: "update-version",
			ReleaseVersion: "1.30.4-20241109"}},
			[]string{"update node group workers of cluster prod-1 to release 1.30.4-20241109", "Not covered by Restore."}},
		{"scale a node group", apispec.StepPlan{Name: "size", Use: "eks-nodegroup", EKS: &apispec.PlannedEKS{Cluster: "prod-1", Nodegroup: "workers", Do: "scale",
			Min: i32(2), Max: i32(10), Desired: i32(4), Current: &apispec.EKSNodegroupState{Status: "ACTIVE", Version: "1.29", Min: 1, Max: 5, Desired: 3}}},
			[]string{"scale node group workers of cluster prod-1 to min 2, max 10, desired 4 (now min 1, max 5, desired 3)", "Not covered by Restore."}},
		{"scale a node group by the desired size only", apispec.StepPlan{Name: "size", Use: "eks-nodegroup", EKS: &apispec.PlannedEKS{Cluster: "prod-1", Nodegroup: "workers", Do: "scale",
			Desired: i32(4), Current: &apispec.EKSNodegroupState{Status: "ACTIVE", Version: "1.29", Min: 1, Max: 5, Desired: 3}}},
			[]string{"scale node group workers of cluster prod-1 to desired 4 (now min 1, max 5, desired 3)", "Not covered by Restore."}},
		{"update an add-on", apispec.StepPlan{Name: "cni", Use: "eks-addon", EKS: &apispec.PlannedEKS{Cluster: "prod-1", Addon: "vpc-cni", Version: "v1.18.3-eksbuild.1",
			CurrentVersion: "v1.17.1-eksbuild.1", ResolveConflicts: "preserve"}},
			[]string{"update add-on vpc-cni of cluster prod-1 to v1.18.3-eksbuild.1 (now v1.17.1-eksbuild.1; conflicts: preserve)", "Not covered by Restore."}},
		{"update a node group already in place", apispec.StepPlan{Name: "size", Use: "eks-nodegroup", EKS: &apispec.PlannedEKS{Cluster: "prod-1", Nodegroup: "workers", Do: "scale",
			Desired: i32(4), InPlace: true, Current: &apispec.EKSNodegroupState{Status: "ACTIVE", Version: "1.29", Min: 1, Max: 5, Desired: 4}}},
			[]string{"; already in place, nothing will change", "Not covered by Restore."}},
		{"update an add-on already in place", apispec.StepPlan{Name: "cni", Use: "eks-addon", EKS: &apispec.PlannedEKS{Cluster: "prod-1", Addon: "vpc-cni", Version: "v1.18.3-eksbuild.1",
			CurrentVersion: "v1.18.3-eksbuild.1", ResolveConflicts: "none", InPlace: true}},
			[]string{"; already in place, nothing will change", "Not covered by Restore."}},
		{"update a node group without its plan details", apispec.StepPlan{Name: "up", Use: "eks-nodegroup"}, []string{"update the node group", "Not covered by Restore."}},
		{"update an add-on without its plan details", apispec.StepPlan{Name: "cni", Use: "eks-addon"}, []string{"update the add-on", "Not covered by Restore."}},
		{"stop RDS databases", apispec.StepPlan{Name: "night", Use: "rds-action", Do: "stop", Databases: []apispec.PinnedDatabase{
			{ID: "orders", Kind: apispec.DatabaseCluster, Engine: "aurora-postgresql", State: "available"},
			{ID: "billing", Kind: apispec.DatabaseInstance, State: "stopped"}},
			LeftOut: []apispec.LeftOutMember{{ID: "orders-1", Cluster: "orders"}}},
			[]string{"Stop 2 RDS databases", "\n      orders (cluster, aurora-postgresql), available: will be stopped",
				"\n      billing (instance), stopped: already stopped; left alone",
				"\n      orders-1 is part of cluster orders; handled through the cluster",
				"\n      RDS starts a stopped database again by itself after 7 days; run this job at least weekly to keep it stopped.",
				"\n      Not covered by Restore; a job with do: start starts the databases again."}},
		{"stop RDS databases that are stopping or not yet available", apispec.StepPlan{Name: "night", Use: "rds-action", Do: "stop", Databases: []apispec.PinnedDatabase{
			{ID: "a", Kind: apispec.DatabaseInstance, State: "stopping"},
			{ID: "b", Kind: apispec.DatabaseInstance, State: "backing-up"}}},
			[]string{"\n      a (instance), stopping: already stopping; left alone",
				"\n      b (instance), backing-up: will be stopped once it is available"}},
		{"start RDS databases", apispec.StepPlan{Name: "morning", Use: "rds-action", Do: "start", Databases: []apispec.PinnedDatabase{
			{ID: "a", Kind: apispec.DatabaseInstance, Engine: "postgres", State: "stopped"},
			{ID: "b", Kind: apispec.DatabaseCluster, Engine: "aurora-mysql", State: "stopping"},
			{ID: "c", Kind: apispec.DatabaseInstance, State: "available"}}},
			[]string{"Start 3 RDS databases", "\n      a (instance, postgres), stopped: will be started",
				"\n      b (cluster, aurora-mysql), stopping: will be started once it is stopped",
				"\n      c (instance), available: already running; left alone",
				"\n      Not covered by Restore; a job with do: start starts the databases again."}},
		{"start one RDS database", apispec.StepPlan{Name: "morning", Use: "rds-action", Do: "start", Databases: []apispec.PinnedDatabase{
			{ID: "d", Kind: apispec.DatabaseInstance, State: "stopped"}}},
			[]string{"Start 1 RDS database"}},
		{"reboot an RDS database", apispec.StepPlan{Name: "r", Use: "rds-action", Do: "reboot", Databases: []apispec.PinnedDatabase{
			{ID: "orders", Kind: apispec.DatabaseCluster, Engine: "aurora-postgresql", State: "available"}}},
			[]string{"Reboot 1 RDS database", "\n      orders (cluster, aurora-postgresql), available: will be rebooted", "Not covered by Restore."}},
		{"snapshot RDS databases", apispec.StepPlan{Name: "snap", Use: "rds-action", Do: "snapshot", Databases: []apispec.PinnedDatabase{
			{ID: "orders", Kind: apispec.DatabaseCluster, Engine: "aurora-postgresql", State: "available", Snapshot: "yumdrake-7-orders", Snapshots: 1},
			{ID: "billing", Kind: apispec.DatabaseInstance, State: "available", Snapshot: "yumdrake-7-billing", Snapshots: 3}},
			LeftOut: []apispec.LeftOutMember{{ID: "orders-1", Cluster: "orders"}}},
			[]string{"Take a snapshot of 2 RDS databases",
				"\n      orders (cluster, aurora-postgresql), available: snapshot yumdrake-7-orders",
				"\n      1 snapshot taken by Yumdrake exists for orders",
				"\n      billing (instance), available: snapshot yumdrake-7-billing",
				"\n      3 snapshots taken by Yumdrake exist for billing",
				"\n      orders-1 is part of cluster orders; handled through the cluster",
				"Not covered by Restore."}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got := describeStep(tc.step)
			for _, fragment := range tc.want {
				if !strings.Contains(got, fragment) {
					t.Errorf("describeStep = %q, want it to contain %q", got, fragment)
				}
			}
		})
	}
}

func TestDescribeStepSaysWhatTheTerragruntStepsWillDo(t *testing.T) {
	cases := []struct {
		name   string
		step   apispec.StepPlan
		want   []string
		absent []string
	}{
		{"minimal plan has no repository or parallelism", apispec.StepPlan{Name: "plan", Use: "terragrunt-plan", Terragrunt: &apispec.Terragrunt{
			From: "app", Path: "prod/net", RunIn: "fargate", Image: "registry.example.com/tg@sha256:0123", CPU: 1024, Memory: 2048,
			PlanTimeout: 10 * time.Minute, Retention: "run"}},
			[]string{`plan unit "prod/net" in folder "app"`, "run in fargate", "image registry.example.com/tg@sha256:0123", "1024 cpu units, 2048 MiB", "plan timeout 10m0s", "plan files deleted at the end of the run"},
			[]string{"repository", "parallelism", "destroy", "expect"}},
		{"apply of every unit with repository, parallelism, destroy and outputs", apispec.StepPlan{Name: "apply", Use: "terragrunt-apply", Terragrunt: &apispec.Terragrunt{
			From: "infra", Repo: "rcss-labs/infra", Commit: "0123456789abcdef0123", Path: "prod", All: true, RunIn: "fargate", Region: "eu-west-1",
			Image: "registry.example.com/tg@sha256:0123", CPU: 2048, Memory: 4096, Parallelism: 4, PlanTimeout: 10 * time.Minute, ApplyTimeout: 30 * time.Minute,
			AllowDestroy: true, Outputs: []string{"vpc_id", "subnet_ids"}, Retention: "leg"}},
			[]string{`apply every unit under "prod" in folder "infra"`, "repository rcss-labs/infra at 0123456789ab", "run in fargate, region eu-west-1",
				"parallelism 4 at a time", "plan timeout 10m0s, apply timeout 30m0s", "destroy allowed", "outputs vpc_id, subnet_ids", "plan files deleted at the end of the step"}, nil},
		{"apply that refuses a destroy", apispec.StepPlan{Name: "apply", Use: "terragrunt-apply", Terragrunt: &apispec.Terragrunt{
			From: "infra", Path: ".", RunIn: "fargate", Image: "x", Retention: "leg"}},
			[]string{"destroy refused"}, nil},
		{"plan expecting no changes", apispec.StepPlan{Name: "plan", Use: "terragrunt-plan", Terragrunt: &apispec.Terragrunt{
			From: "infra", Path: ".", RunIn: "fargate", Image: "x", Expect: "no-changes", Retention: "leg"}},
			[]string{"expect no changes"}, nil},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got := describeStep(tc.step)
			for _, fragment := range tc.want {
				if !strings.Contains(got, fragment) {
					t.Errorf("describeStep = %q, want it to contain %q", got, fragment)
				}
			}
			for _, fragment := range tc.absent {
				if strings.Contains(got, fragment) {
					t.Errorf("describeStep = %q, want it not to contain %q", got, fragment)
				}
			}
		})
	}
}

func i32(n int32) *int32 { return &n }

func TestDescribeStepSaysWhatTheLambdaStepsWillDo(t *testing.T) {
	deployed := &apispec.PlannedLambda{Function: "orders-fn", Region: "eu-west-1", PackageType: "Zip", CodeSHA256: "abc=", Alias: "live", AliasVersion: "7", Restorable: true}
	cases := []struct {
		name string
		step apispec.StepPlan
		want []string
	}{
		{"zip in S3", apispec.StepPlan{Name: "d", Use: "lambda-deploy", From: "s3://builds/orders/1.zip", Lambda: deployed,
			Source: &apispec.PinnedSource{Count: 1, Objects: []apispec.PinnedObject{{Key: "orders/1.zip", ETag: `"e"`, VersionID: "v9"}}}},
			[]string{"Deploy s3://builds/orders/1.zip (version v9) to function orders-fn in eu-west-1", "alias live is moved from version 7", "Restore points the alias back"}},
		{"workspace folder", apispec.StepPlan{Name: "d", Use: "lambda-deploy", From: "src/dist", Lambda: deployed},
			[]string{`workspace "src/dist" (zipped when the step runs, at most 50 MB)`}},
		{"image without alias", apispec.StepPlan{Name: "d", Use: "lambda-deploy", Lambda: &apispec.PlannedLambda{Function: "orders-fn", Region: "eu-west-1", PackageType: "Image", Image: "1.dkr.ecr.eu-west-1.amazonaws.com/orders@sha256:abc"}},
			[]string{"container image 1.dkr.ecr.eu-west-1.amazonaws.com/orders@sha256:abc", "a version is published, but no alias is moved", "Not covered by Restore."}},
		{"invoke", apispec.StepPlan{Name: "i", Use: "lambda-invoke", Payload: `{"a":1}`, Qualifier: "live", ExpectText: "ok", Lambda: &apispec.PlannedLambda{Function: "orders-fn", Region: "eu-west-1"}},
			[]string{"Call function orders-fn:live in eu-west-1 with {\"a\":1}", `must contain "ok"`, "never repeated", "Not covered by Restore."}},
		{"invoke without payload", apispec.StepPlan{Name: "i", Use: "lambda-invoke", Lambda: &apispec.PlannedLambda{Function: "orders-fn", Region: "eu-west-1"}},
			[]string{"Call function orders-fn in eu-west-1 with {};"}},
		{"origin switch", apispec.StepPlan{Name: "switch", Use: "cf-origin", Distribution: "arn:aws:cloudfront::666677778888:distribution/E1", CFOrigin: &apispec.PlannedOrigin{Behaviour: "/app/*", Now: "blue", Target: "green", ETag: "E2"}},
			[]string{"switch behaviour /app/* of arn:aws:cloudfront::666677778888:distribution/E1 from origin blue to origin green", "wait until the distribution is deployed", "Restore points it back"}},
		{"origin already used", apispec.StepPlan{Name: "switch", Use: "cf-origin", Distribution: "arn:aws:cloudfront::666677778888:distribution/E1", CFOrigin: &apispec.PlannedOrigin{Behaviour: "default", Now: "green", Target: "green", Unchanged: true}},
			[]string{`the behaviour already uses origin "green"`, "the step changes nothing", "Not covered by Restore."}},
		{"origin restore", apispec.StepPlan{Name: "restore-cf-origin-switch", Use: "restore-cf-origin", Distribution: "arn:aws:cloudfront::666677778888:distribution/E1", RestoreCFOrigin: &apispec.RestoreCFOrigin{SourceRun: 7, SourceStep: "switch", Behaviour: "/app/*", BackTo: "blue", SetOrigin: "green"}},
			[]string{"point behaviour /app/* of arn:aws:cloudfront::666677778888:distribution/E1 back at origin blue (run #7 switched it to origin green)", "left as it is"}},
		{"workflow", apispec.StepPlan{Name: "e2e", Use: "github-workflow", Repo: "example-org/e2e", Workflow: "smoke.yml", Ref: "release/1.2", Inputs: map[string]string{"version": "1.2.3", "env": "prod"}},
			[]string{"Start workflow smoke.yml of example-org/e2e at release/1.2", "env=prod, version=1.2.3", "never started twice", "Not covered by Restore."}},
		{"workflow without inputs", apispec.StepPlan{Name: "e2e", Use: "github-workflow", Repo: "example-org/e2e", Workflow: "smoke.yml", Ref: "main"},
			[]string{"at main with no inputs"}},
		{"restore", apispec.StepPlan{Name: "restore-lambda-d", Use: "restore-lambda", RestoreLambda: &apispec.RestoreLambda{SourceRun: 7, Function: "orders-fn", Region: "eu-west-1", Alias: "live", BackTo: "7", SetVersion: "8"}},
			[]string{"point alias live of function orders-fn in eu-west-1 back at version 7 (run #7 moved it to version 8)", "left as it is"}},
		{"restore puts the split back", apispec.StepPlan{Name: "restore-lambda-s", Use: "restore-lambda", RestoreLambda: &apispec.RestoreLambda{SourceRun: 7, Function: "orders-fn", Region: "eu-west-1", Alias: "live", BackTo: "41", SetVersion: "42", BackToWeights: map[string]float64{"40": 0.1}}},
			[]string{"back at version 41 with the split 40: 10% (run #7 moved it to version 42)"}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got := describeStep(tc.step)
			for _, fragment := range tc.want {
				if !strings.Contains(got, fragment) {
					t.Errorf("describeStep = %q, want it to contain %q", got, fragment)
				}
			}
		})
	}
}

func TestDescribeStepSaysWhatTheLambdaAliasShiftAndCheckStepsWillDo(t *testing.T) {
	moving := &apispec.PlannedLambda{Function: "orders-fn", Region: "eu-west-1", Alias: "live", AliasVersion: "41", TargetVersion: "42", Restorable: true}
	cases := []struct {
		name string
		step apispec.StepPlan
		want []string
	}{
		{"alias moves", apispec.StepPlan{Name: "a", Use: "lambda-alias", Lambda: moving},
			[]string{"alias live of orders-fn: 41 -> 42", "Restore points it back"}},
		{"alias already in place", apispec.StepPlan{Name: "a", Use: "lambda-alias", Lambda: &apispec.PlannedLambda{Function: "orders-fn", Region: "eu-west-1", Alias: "live", AliasVersion: "42", TargetVersion: "42", InPlace: true}},
			[]string{"alias live of orders-fn already on 42; nothing to change", "no approval is asked"}},
		{"alias moves and resets a split", apispec.StepPlan{Name: "a", Use: "lambda-alias", Lambda: &apispec.PlannedLambda{Function: "orders-fn", Region: "eu-west-1", Alias: "live", AliasVersion: "41", TargetVersion: "42", AliasWeights: map[string]float64{"8": 0.1}, Restorable: true}},
			[]string{"alias live of orders-fn: 41 -> 42 and resets the split (8: 10%)", "Restore points it back"}},
		{"shift moves", apispec.StepPlan{Name: "s", Use: "lambda-shift", Lambda: moving},
			[]string{"alias live of orders-fn: 41 -> 42 in steps", "Restore points it back"}},
		{"shift already in place", apispec.StepPlan{Name: "s", Use: "lambda-shift", Lambda: &apispec.PlannedLambda{Function: "orders-fn", Region: "eu-west-1", Alias: "live", AliasVersion: "42", TargetVersion: "42", InPlace: true}},
			[]string{"alias live of orders-fn already on 42; nothing to change"}},
		{"shift to a step's version", apispec.StepPlan{Name: "s", Use: "lambda-shift", Lambda: &apispec.PlannedLambda{Function: "orders-fn", Region: "eu-west-1", Alias: "live", AliasVersion: "41", TargetStep: "deploy-v2"}},
			[]string{"alias live of orders-fn: 41 -> the version of step deploy-v2"}},
		{"check of an alias", apispec.StepPlan{Name: "c", Use: "lambda-check", Lambda: &apispec.PlannedLambda{Function: "orders-fn", Region: "eu-west-1", Qualifier: "live"}},
			[]string{"checks orders-fn:live", "changes nothing"}},
		{"check of the whole function", apispec.StepPlan{Name: "c", Use: "lambda-check", Lambda: &apispec.PlannedLambda{Function: "orders-fn", Region: "eu-west-1"}},
			[]string{"checks orders-fn (the whole function)"}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got := describeStep(tc.step)
			for _, fragment := range tc.want {
				if !strings.Contains(got, fragment) {
					t.Errorf("describeStep = %q, want it to contain %q", got, fragment)
				}
			}
		})
	}
}

func TestDescribeStepSaysOneLineForEachFunctionOfASeveralFunctionStep(t *testing.T) {
	deploy := apispec.StepPlan{Name: "d", Use: "lambda-deploy", From: "s3://builds/orders/1.zip", Lambdas: []apispec.PlannedLambda{
		{Function: "orders-fn", Region: "eu-west-1", PackageType: "Zip", Alias: "live", AliasVersion: "7", Restorable: true},
		{Function: "billing-fn", Region: "eu-west-1", PackageType: "Zip", Alias: "live", AliasVersion: "3", Restorable: true},
	}}
	got := describeStep(deploy)
	for _, fragment := range []string{"to function orders-fn in eu-west-1", "to function billing-fn in eu-west-1", "\n      Deploy s3://builds/orders/1.zip"} {
		if !strings.Contains(got, fragment) {
			t.Errorf("describeStep = %q, want it to contain %q", got, fragment)
		}
	}

	restore := apispec.StepPlan{Name: "restore-lambda-d", Use: "restore-lambda", RestoreLambdas: []apispec.RestoreLambda{
		{SourceRun: 7, Function: "orders-fn", Region: "eu-west-1", Alias: "live", BackTo: "7", SetVersion: "8"},
		{SourceRun: 7, Function: "billing-fn", Region: "eu-west-1", Alias: "live", BackTo: "3", SetVersion: "4"},
	}}
	got = describeStep(restore)
	for _, fragment := range []string{"alias live of function orders-fn in eu-west-1 back at version 7", "alias live of function billing-fn in eu-west-1 back at version 3"} {
		if !strings.Contains(got, fragment) {
			t.Errorf("describeStep = %q, want it to contain %q", got, fragment)
		}
	}
}

func TestDescribeStepSaysWhatAnHTTPRequestSendsAndThatItIsSentOnce(t *testing.T) {
	step := apispec.StepPlan{
		Name: "status-page", Use: "http-request", Method: "POST", URL: "https://status.example.com/api/maintenance",
		Headers: map[string]string{"X-Source": "yumdrake-prod", "X-Alpha": "1"},
		Secrets: []apispec.PlannedSecret{
			{Env: "X-Api-Key", Name: "partner_key", ARN: "arn:aws:secretsmanager:eu-west-1:111111111111:secret:y"},
			{Env: "Authorization", Name: "status_page_token", ARN: "arn:aws:secretsmanager:eu-west-1:111111111111:secret:x"},
		},
		Body:         `{"state":"started"}`,
		ExpectStatus: 201, ExpectText: "ok",
	}
	want := "POST https://status.example.com/api/maintenance\n" +
		"      X-Alpha: 1\n" +
		"      X-Source: yumdrake-prod\n" +
		"      Authorization ← secret status_page_token\n" +
		"      X-Api-Key ← secret partner_key\n" +
		"      Body: {\"state\":\"started\"}\n" +
		"      Expected: status 201 and the answer contains \"ok\".\n" +
		"      Sent once; an unanswered request is never repeated.\n" +
		"      It cannot be restored: to undo it, write the opposite request in on_failure."
	if got := describeStep(step); got != want {
		t.Errorf("describeStep = %q, want %q", got, want)
	}

	bare := apispec.StepPlan{Name: "close", Use: "http-request", Method: "DELETE", URL: "https://status.example.com/w", ExpectStatus: 200}
	got := describeStep(bare)
	for _, fragment := range []string{"DELETE https://status.example.com/w", "No body is sent.", "Expected: status 200.", "Sent once; an unanswered request is never repeated."} {
		if !strings.Contains(got, fragment) {
			t.Errorf("describeStep = %q, want it to contain %q", got, fragment)
		}
	}

	later := apispec.StepPlan{Name: "close", Use: "http-request", Method: "PUT", URL: "https://x.example.com/w", Body: `{"id":"{steps.build.id}"}`, FillIn: []string{"body"}, ExpectStatus: 200}
	if got := describeStep(later); !strings.Contains(got, `Body: {"id":"{steps.build.id}"}`) {
		t.Errorf("describeStep = %q, want the output shown as written", got)
	}

	nested := apispec.StepPlan{Name: "close", Use: "http-request", Method: "POST", URL: "https://x.example.com/w", Body: `{"a":{"id":"{steps.b.id}"}}`, FillIn: []string{"body"}, ExpectStatus: 200}
	if got := describeStep(nested); !strings.Contains(got, `Body: {"a":{"id":"{steps.b.id}"}}`) {
		t.Errorf("describeStep = %q, want every brace of the nested body kept", got)
	}
}

func TestDescribeRunTaskWithoutEntrypointIsUnchanged(t *testing.T) {
	got := describeStep(apispec.StepPlan{Name: "migrate", Use: "ecs-run-task", Command: []string{"./manage"}, Container: "app",
		TaskDefinition: "arn:aws:ecs:eu-west-1:111122223333:task-definition/web:5"})
	want := "run [\"./manage\"] in container \"app\"\n      Runs task definition web:5 as it is now\n      " + notRestored
	if got != want {
		t.Errorf("describeStep = %q, want %q", got, want)
	}
}

// route53Weight returns a pointer to a weight, as the plan's records hold it.
func route53Weight(weight int64) *int64 { return &weight }

func TestDescribeRecordWeights(t *testing.T) {
	const publicZone = "zone example.com (Z0123456789ABCDEFGHIJ, public, account 111122223333)"
	cases := []struct {
		name string
		step apispec.StepPlan
		want string
	}{
		{"public zone, changed and unchanged sets in set identifier order",
			apispec.StepPlan{Name: "shift", Use: "route53-record", Route53: &apispec.PlannedRecord{Zone: "Z0123456789ABCDEFGHIJ", ZoneName: "example.com", Account: "111122223333", Name: "app.example.com", Type: "A", Mode: "weights",
				Changes: []apispec.RecordChange{
					{Before: apispec.Route53Record{SetIdentifier: "blue", Weight: route53Weight(100)}, After: apispec.Route53Record{SetIdentifier: "blue", Weight: route53Weight(0)}},
					{Before: apispec.Route53Record{SetIdentifier: "green", Weight: route53Weight(0)}, After: apispec.Route53Record{SetIdentifier: "green", Weight: route53Weight(100)}},
				},
				SetIdentifiers: []string{"blue", "canary", "green"},
				Others:         []apispec.RecordWeight{{SetIdentifier: "canary", Weight: 5}}}},
			publicZone + "\n      blue 100 -> 0\n      canary 5 unchanged\n      green 0 -> 100"},
		{"private zone says so",
			apispec.StepPlan{Name: "shift", Use: "route53-record", Route53: &apispec.PlannedRecord{Zone: "Z9", ZoneName: "corp.internal", Private: true, Account: "111122223333", Name: "api.corp.internal", Type: "A", Mode: "weights",
				Changes:        []apispec.RecordChange{{Before: apispec.Route53Record{SetIdentifier: "a", Weight: route53Weight(50)}, After: apispec.Route53Record{SetIdentifier: "a", Weight: route53Weight(50)}}},
				SetIdentifiers: []string{"a"}}},
			"zone corp.internal (Z9, private, account 111122223333)\n      a 50 -> 50"},
		{"alias record moves to another target",
			apispec.StepPlan{Name: "point", Use: "route53-record", Route53: &apispec.PlannedRecord{
				Zone: "Z0123456789ABCDEFGHIJ", ZoneName: "example.com", Account: "111122223333", Name: "app.example.com", Type: "A", Mode: "alias",
				Changes: []apispec.RecordChange{{
					Before: apispec.Route53Record{AliasTarget: &apispec.Route53Alias{DNSName: "blue-lb.eu-west-1.elb.amazonaws.com."}},
					After:  apispec.Route53Record{AliasTarget: &apispec.Route53Alias{DNSName: "green-lb.eu-west-1.elb.amazonaws.com."}},
				}},
			}},
			publicZone + "\n      alias blue-lb.eu-west-1.elb.amazonaws.com. -> green-lb.eu-west-1.elb.amazonaws.com."},
		{"weights that are already in place",
			apispec.StepPlan{Name: "shift", Use: "route53-record", Route53: &apispec.PlannedRecord{
				Zone: "Z0123456789ABCDEFGHIJ", ZoneName: "example.com", Account: "111122223333", Name: "app.example.com", Type: "A", Mode: "weights", Unchanged: true,
				SetIdentifiers: []string{"blue", "green"}, Others: []apispec.RecordWeight{{SetIdentifier: "blue", Weight: 100}, {SetIdentifier: "green", Weight: 0}},
			}},
			publicZone + "\n      the record already has these weights"},
		{"alias that already points at the target",
			apispec.StepPlan{Name: "point", Use: "route53-record", Route53: &apispec.PlannedRecord{
				Zone: "Z0123456789ABCDEFGHIJ", ZoneName: "example.com", Account: "111122223333", Name: "app.example.com", Type: "A", Mode: "alias", Unchanged: true,
				Changes: []apispec.RecordChange{{
					Before: apispec.Route53Record{AliasTarget: &apispec.Route53Alias{DNSName: "green-lb.eu-west-1.elb.amazonaws.com."}},
					After:  apispec.Route53Record{AliasTarget: &apispec.Route53Alias{DNSName: "green-lb.eu-west-1.elb.amazonaws.com."}},
				}},
			}},
			publicZone + "\n      the record already points at \"green-lb.eu-west-1.elb.amazonaws.com.\""},
		{"restore puts the record back",
			apispec.StepPlan{Name: "back", Use: "restore-route53-record",
				Route53: &apispec.PlannedRecord{Name: "app.example.com", Type: "A", Mode: "weights", SetIdentifiers: []string{"blue", "green"},
					Changes: []apispec.RecordChange{
						{Before: apispec.Route53Record{SetIdentifier: "blue", Weight: route53Weight(0)}, After: apispec.Route53Record{SetIdentifier: "blue", Weight: route53Weight(100)}},
						{Before: apispec.Route53Record{SetIdentifier: "green", Weight: route53Weight(100)}, After: apispec.Route53Record{SetIdentifier: "green", Weight: route53Weight(0)}},
					}},
				RestoreRoute53: &apispec.RestoreRoute53Source{SourceRun: 12, SourceStep: "shift"}},
			"puts record app.example.com back as before run #12 step shift\n      blue 0 -> 100\n      green 100 -> 0"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if got := describeStep(tc.step); got != tc.want {
				t.Errorf("describeStep = %q, want %q", got, tc.want)
			}
		})
	}
}

func TestDescribeStepSSMCommand(t *testing.T) {
	instances := []apispec.PinnedInstance{
		{ID: "i-0abc", Name: "jump-1", State: "running", Platform: "Linux", PingStatus: "Online"},
		{ID: "i-0abd", Name: "jump-2", State: "running", Platform: "Linux", PingStatus: "ConnectionLost"},
		{ID: "i-0abe", State: "running", Platform: "Linux", PingStatus: "Online"},
	}
	cases := []struct {
		name string
		step apispec.StepPlan
		want []string
	}{
		{"plural headline", apispec.StepPlan{Name: "run", Use: "ssm-command", Instances: instances,
			Shell: "uptime", MaxConcurrency: 1, CommandTimeout: 10 * time.Minute},
			[]string{"Run a command on 3 EC2 instances (1 at a time, timeout 10m0s)", "i-0abc jump-1, running, Linux, ping Online", "uptime", "Runs as root on each instance. Not restorable."}},
		{"singular headline", apispec.StepPlan{Name: "run", Use: "ssm-command", Instances: instances[:1],
			Shell: "uptime", MaxConcurrency: 1, CommandTimeout: 10 * time.Minute},
			[]string{"Run a command on 1 EC2 instance (1 at a time, timeout 10m0s)"}},
		{"multi-line command and env", apispec.StepPlan{Name: "run", Use: "ssm-command", Instances: instances[:1],
			Shell: "echo $HOME\nprintf '%s' \"$NAME\"\n", Env: map[string]string{"NAME": "it's `x`", "ENV": "prod"},
			MaxConcurrency: 2, CommandTimeout: 30 * time.Minute},
			[]string{"(2 at a time, timeout 30m0s)", "\n      echo $HOME\n      printf '%s' \"$NAME\"\n", "\n      ENV=prod\n      NAME=it's `x`\n", "Runs as root on each instance. Not restorable."}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got := describeStep(tc.step)
			for _, fragment := range tc.want {
				if !strings.Contains(got, fragment) {
					t.Errorf("describeStep = %q, want it to contain %q", got, fragment)
				}
			}
		})
	}
}

func TestPlanSendsTheConfigBranchesAndShowsTheBranchOfEachEnvFile(t *testing.T) {
	h, f := newFlow(t)
	manifest := manifestFixture(false)
	manifest["services"].([]map[string]any)[0]["config"] = []map[string]any{
		{"kind": "env", "name": "app.env", "branch": "hotfix", "commit": "0123456789abcdef", "branch_chosen": true, "change": "changed"},
		{"kind": "env", "name": "other.env", "branch": "1.4.2", "commit": "fedcba9876543210", "change": "unchanged"},
		{"kind": "toml", "name": "limits.toml", "change": "unchanged"},
	}
	f.reply("GET /api/v1/runs/{id}/plan", 200, manifest)

	code, stdout, stderr := h.run(planArgs("plan", "--config-branch", "hotfix", "--config-branch", "workers=release/2.1")...)
	if code != 0 {
		t.Fatalf("exit %d: %s", code, stderr)
	}
	contains(t, "plan", stdout, "app.env: changed", "branch hotfix (chosen) at 0123456", "other.env: unchanged", "branch 1.4.2 at fedcba9")
	if strings.Contains(stdout, "limits.toml: unchanged (branch") {
		t.Errorf("a toml file has no branch:\n%s", stdout)
	}
	posts := f.requests("POST /api/v1/jobs/roll-backends/runs")
	if len(posts) != 1 {
		t.Fatalf("create requests = %d", len(posts))
	}
	var body struct {
		Selection map[string]selectionGroup `json:"selection"`
	}
	if err := json.Unmarshal([]byte(posts[0].Body), &body); err != nil {
		t.Fatal(err)
	}
	if body.Selection["backends"].ConfigBranch != "hotfix" || body.Selection["workers"].ConfigBranch != "release/2.1" {
		t.Errorf("selection = %+v, want hotfix for backends and release/2.1 for workers", body.Selection)
	}
}

func TestPlanRefusesABadConfigBranchBeforeCreatingAnything(t *testing.T) {
	h, f := newFlow(t)
	code, _, stderr := h.run(planArgs("plan", "--config-branch", "workers=")...)
	if code == 0 || !strings.Contains(stderr, "needs a branch") {
		t.Errorf("exit %d, stderr %q, want a refusal that asks for a branch", code, stderr)
	}
	if n := len(f.requests("POST /api/v1/jobs/roll-backends/runs")); n != 0 {
		t.Errorf("create requests = %d, want none", n)
	}
}

func TestPlanRefusesAnInvalidConfigBranchBeforeCreatingAnything(t *testing.T) {
	h, f := newFlow(t)
	code, _, stderr := h.run(planArgs("plan", "--config-branch", "workers=bad..name")...)
	if code == 0 || !strings.Contains(stderr, `--config-branch workers=bad..name: "bad..name" is not a valid branch name`) {
		t.Errorf("exit %d, stderr %q, want a refusal naming the value", code, stderr)
	}
	if n := len(f.requests("POST /api/v1/jobs/roll-backends/runs")); n != 0 {
		t.Errorf("create requests = %d, want none", n)
	}
}
