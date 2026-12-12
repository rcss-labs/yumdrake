//go:build integration

package analytics

import (
	"context"
	"fmt"
	"testing"
	"time"

	"github.com/rcss-labs/yumdrake/internal/auth"
	"github.com/rcss-labs/yumdrake/internal/store"
)

// healthLeg describes one leg of a seeded run. dur is the leg's last try, from
// the run's start; 0 leaves the leg without times. step defaults to the use.
type healthLeg struct {
	step, use, service, version, state, phase, reason string
	try                                               int
	dur, failedTries, retryWait                       time.Duration
}

// healthRun describes a run with its legs. The run is a finished deploy that
// started at start.
type healthRun struct {
	job, env, label, jobCommit, inventoryCommit, inputs string
	channel                                             string // the job's notify.slack channel in the snapshot; "" for none
	state                                               string // default: failed when a leg failed, else succeeded
	start                                               time.Time
	legs                                                []healthLeg
}

// addHealth inserts the run and returns its id and its legs' ids in order.
func (f *fixture) addHealth(h healthRun) (int64, []int64) {
	f.t.Helper()
	ctx := context.Background()
	if h.job == "" {
		h.job = "deploy-api"
	}
	if h.env == "" {
		h.env = "prod-eu"
	}
	if h.label == "" {
		h.label = "prod"
	}
	if h.inputs == "" {
		h.inputs = "{}"
	}
	state := h.state
	if state == "" {
		state = "succeeded"
		for _, l := range h.legs {
			if l.state == "failed" {
				state = "failed"
			}
		}
	}
	snapshot := []byte(`{}`)
	if h.channel != "" {
		snapshot = []byte(fmt.Sprintf(`{"slack_channel":%q}`, h.channel))
	}
	run := store.Run{
		Kind: "deploy", JobSourceID: f.sourceID, JobID: h.job, JobSnapshot: snapshot, InventorySnapshotID: f.snapshotID,
		JobCommit: h.jobCommit, InventoryCommit: h.inventoryCommit, Inputs: []byte(h.inputs),
		Environment: h.env, Label: h.label, FolderID: f.folderID, Selection: []byte(`{}`),
		State: "planned", RequestedBy: f.userID, Via: "web", CreatedAt: h.start,
	}
	var steps []store.RunStep
	var legs []store.Leg
	for i, l := range h.legs {
		name := l.step
		if name == "" {
			name = l.use
		}
		steps = append(steps, store.RunStep{Name: name, Use: l.use, Position: i, Needs: []byte(`[]`), Phase: l.phase, RetryWait: l.retryWait})
		idx := int64(i)
		leg := store.Leg{Kind: "step", StepID: &idx, Service: l.service, Version: l.version, State: l.state, Try: l.try, FailureShort: l.reason}
		if l.dur > 0 {
			leg.StartedAt, leg.FinishedAt = at(h.start), at(h.start.Add(l.dur))
		}
		legs = append(legs, leg)
	}
	inserted, err := store.InsertRun(ctx, f.pool, run, steps, legs)
	if err != nil {
		f.t.Fatalf("InsertRun: %v", err)
	}
	if _, err := f.pool.Exec(ctx,
		`UPDATE runs SET state = $2, started_at = $3, finished_at = $4, state_changed_at = $4 WHERE id = $1`,
		inserted.ID, state, h.start, h.start.Add(10*time.Minute)); err != nil {
		f.t.Fatalf("set run state: %v", err)
	}
	stored, err := store.LegsOfRun(ctx, f.pool, inserted.ID)
	if err != nil {
		f.t.Fatalf("LegsOfRun: %v", err)
	}
	ids := make([]int64, len(stored))
	for i, l := range stored {
		ids[i] = l.ID
		if h.legs[i].failedTries > 0 {
			if _, err := f.pool.Exec(ctx, `UPDATE legs SET failed_tries_ns = $2 WHERE id = $1`, l.ID, int64(h.legs[i].failedTries)); err != nil {
				f.t.Fatalf("set failed_tries_ns: %v", err)
			}
		}
	}
	return inserted.ID, ids
}

func (f *fixture) health(filter StepHealthFilter) StepHealth {
	f.t.Helper()
	if filter.Days == 0 {
		filter.Days = 7
	}
	got, err := LoadStepHealth(context.Background(), f.pool, auth.Principal{}, filter, now)
	if err != nil {
		f.t.Fatalf("LoadStepHealth: %v", err)
	}
	return got
}

func (f *fixture) failing(use, service string, limit int) []FailingRun {
	f.t.Helper()
	got, err := LoadFailingRuns(context.Background(), f.pool, auth.Principal{},
		FailingRunsFilter{StepHealthFilter: StepHealthFilter{Days: 7}, Use: use, Service: service, Limit: limit}, now)
	if err != nil {
		f.t.Fatalf("LoadFailingRuns: %v", err)
	}
	return got
}

// rowOf returns the row of use and service, failing the test when it is absent.
func rowOf(t *testing.T, h StepHealth, use, service string) StepHealthRow {
	t.Helper()
	for _, r := range h.Rows {
		if r.Use == use && r.Service == service {
			return r
		}
	}
	t.Fatalf("no row for %q/%q in %+v", use, service, h.Rows)
	return StepHealthRow{}
}

func leg(use, service, state string, dur time.Duration) healthLeg {
	return healthLeg{use: use, service: service, state: state, dur: dur}
}

func wantDuration(t *testing.T, name string, got *time.Duration, want time.Duration) {
	t.Helper()
	if got == nil || *got != want {
		t.Errorf("%s = %v, want %v", name, got, want)
	}
}

func TestStepHealthCountsAttemptsFailuresAndDurations(t *testing.T) {
	f := newFixture(t, prodAndStaging...)
	f.addHealth(healthRun{start: day(15, 9, 0), legs: []healthLeg{leg("verify", "api", "succeeded", 60*time.Second), leg("run-code", "", "succeeded", 5*time.Second)}})
	f.addHealth(healthRun{start: day(16, 9, 0), legs: []healthLeg{leg("verify", "api", "succeeded", 120*time.Second)}})
	f.addHealth(healthRun{start: day(17, 9, 0), legs: []healthLeg{leg("verify", "api", "succeeded", 180*time.Second)}})
	f.addHealth(healthRun{start: day(18, 9, 0), legs: []healthLeg{leg("verify", "api", "failed", 240*time.Second)}})

	got := f.health(StepHealthFilter{})
	if len(got.Rows) != 2 {
		t.Fatalf("rows = %+v, want 2", got.Rows)
	}
	if want := day(14, 0, 0); !got.From.Equal(want) || !got.To.Equal(now) {
		t.Errorf("From, To = %v, %v, want %v, %v", got.From, got.To, want, now)
	}
	r := rowOf(t, got, "verify", "api")
	if r.Attempts != 4 || r.FailedAttempts != 1 || r.FailureRate != 0.25 {
		t.Errorf("attempts, failed, rate = %d, %d, %v, want 4, 1, 0.25", r.Attempts, r.FailedAttempts, r.FailureRate)
	}
	wantDuration(t, "MedianDuration", r.MedianDuration, 150*time.Second)
	wantDuration(t, "P90Duration", r.P90Duration, 222*time.Second)
	if r.Retried != 0 || r.PassedOnRetry != 0 || r.PassOnRetryRate != nil || r.Flaky {
		t.Errorf("retried, passed, rate, flaky = %d, %d, %v, %v, want none", r.Retried, r.PassedOnRetry, r.PassOnRetryRate, r.Flaky)
	}
	if r.TimeLost != 240*time.Second {
		t.Errorf("TimeLost = %v, want 4m0s", r.TimeLost)
	}
	code := rowOf(t, got, "run-code", "")
	if code.Attempts != 1 || code.FailedAttempts != 0 || code.FailureRate != 0 {
		t.Errorf("run-code row = %+v", code)
	}
}

func TestStepHealthInRunRetryPassIsFlaky(t *testing.T) {
	f := newFixture(t, prodAndStaging...)
	f.addHealth(healthRun{start: day(15, 9, 0), legs: []healthLeg{
		{use: "verify", service: "api", state: "succeeded", try: 3, dur: 30 * time.Second, failedTries: 100 * time.Second, retryWait: 10 * time.Second},
	}})

	r := rowOf(t, f.health(StepHealthFilter{}), "verify", "api")
	if r.Attempts != 3 || r.FailedAttempts != 2 || r.Retried != 1 || r.PassedOnRetry != 1 {
		t.Errorf("attempts, failed, retried, passed = %d, %d, %d, %d, want 3, 2, 1, 1", r.Attempts, r.FailedAttempts, r.Retried, r.PassedOnRetry)
	}
	if r.PassOnRetryRate == nil || *r.PassOnRetryRate != 1 || !r.Flaky {
		t.Errorf("PassOnRetryRate, Flaky = %v, %v, want 1, true", r.PassOnRetryRate, r.Flaky)
	}
	if r.TimeLost != 150*time.Second {
		t.Errorf("TimeLost = %v, want 2m30s (100s failed tries + 2 x 10s waits + 30s passing try)", r.TimeLost)
	}
}

func TestStepHealthRerunWithNoChangeThatPassesIsFlaky(t *testing.T) {
	f := newFixture(t, prodAndStaging...)
	same := healthRun{jobCommit: "j1", inventoryCommit: "i1", inputs: `{"a":"1"}`}
	a, b := same, same
	a.start, a.legs = day(15, 9, 0), []healthLeg{{use: "verify", service: "api", version: "v1", state: "failed", dur: 60 * time.Second}}
	b.start, b.legs = day(15, 10, 0), []healthLeg{{use: "verify", service: "api", version: "v1", state: "succeeded", dur: 40 * time.Second}}
	f.addHealth(a)
	f.addHealth(b)

	r := rowOf(t, f.health(StepHealthFilter{}), "verify", "api")
	if r.Attempts != 2 || r.FailedAttempts != 1 || r.Retried != 1 || r.PassedOnRetry != 1 {
		t.Errorf("attempts, failed, retried, passed = %d, %d, %d, %d, want 2, 1, 1, 1", r.Attempts, r.FailedAttempts, r.Retried, r.PassedOnRetry)
	}
	if r.PassOnRetryRate == nil || *r.PassOnRetryRate != 1 || !r.Flaky {
		t.Errorf("PassOnRetryRate, Flaky = %v, %v, want 1, true", r.PassOnRetryRate, r.Flaky)
	}
	if r.TimeLost != 100*time.Second {
		t.Errorf("TimeLost = %v, want 1m40s", r.TimeLost)
	}
}

func TestStepHealthRetryAfterAChangeIsNotFlaky(t *testing.T) {
	cases := map[string]func(*healthRun, *healthLeg){
		"job commit":       func(r *healthRun, _ *healthLeg) { r.jobCommit = "j2" },
		"inventory commit": func(r *healthRun, _ *healthLeg) { r.inventoryCommit = "i2" },
		"inputs":           func(r *healthRun, _ *healthLeg) { r.inputs = `{"a":"2"}` },
		"version":          func(_ *healthRun, l *healthLeg) { l.version = "v2" },
	}
	for name, change := range cases {
		t.Run(name, func(t *testing.T) {
			f := newFixture(t, prodAndStaging...)
			a := healthRun{jobCommit: "j1", inventoryCommit: "i1", inputs: `{"a":"1"}`, start: day(15, 9, 0),
				legs: []healthLeg{{use: "verify", service: "api", version: "v1", state: "failed", dur: 60 * time.Second}}}
			b := healthRun{jobCommit: "j1", inventoryCommit: "i1", inputs: `{"a":"1"}`, start: day(15, 10, 0),
				legs: []healthLeg{{use: "verify", service: "api", version: "v1", state: "succeeded", dur: 40 * time.Second}}}
			change(&b, &b.legs[0])
			f.addHealth(a)
			f.addHealth(b)

			r := rowOf(t, f.health(StepHealthFilter{}), "verify", "api")
			if r.Retried != 0 || r.PassedOnRetry != 0 || r.PassOnRetryRate != nil || r.Flaky {
				t.Errorf("retried, passed, rate, flaky = %d, %d, %v, %v, want 0, 0, nil, false", r.Retried, r.PassedOnRetry, r.PassOnRetryRate, r.Flaky)
			}
			if r.TimeLost != 60*time.Second {
				t.Errorf("TimeLost = %v, want 1m0s", r.TimeLost)
			}
		})
	}
}

func TestStepHealthRerunThatFailsAgainIsRetriedNotPassed(t *testing.T) {
	f := newFixture(t, prodAndStaging...)
	f.addHealth(healthRun{start: day(15, 9, 0), legs: []healthLeg{leg("verify", "api", "failed", 60*time.Second)}})
	f.addHealth(healthRun{start: day(15, 10, 0), legs: []healthLeg{leg("verify", "api", "failed", 60*time.Second)}})

	r := rowOf(t, f.health(StepHealthFilter{}), "verify", "api")
	if r.Attempts != 2 || r.FailedAttempts != 2 || r.Retried != 1 || r.PassedOnRetry != 0 {
		t.Errorf("attempts, failed, retried, passed = %d, %d, %d, %d, want 2, 2, 1, 0", r.Attempts, r.FailedAttempts, r.Retried, r.PassedOnRetry)
	}
	if r.PassOnRetryRate == nil || *r.PassOnRetryRate != 0 || r.Flaky {
		t.Errorf("PassOnRetryRate, Flaky = %v, %v, want 0, false", r.PassOnRetryRate, r.Flaky)
	}
	if r.TimeLost != 120*time.Second {
		t.Errorf("TimeLost = %v, want 2m0s", r.TimeLost)
	}
}

func TestStepHealthInRunRetryThatStillFailsIsRetriedNotPassed(t *testing.T) {
	f := newFixture(t, prodAndStaging...)
	runID, _ := f.addHealth(healthRun{start: day(15, 9, 0), legs: []healthLeg{
		{use: "verify", service: "api", state: "failed", try: 3, dur: 30 * time.Second},
	}})

	r := rowOf(t, f.health(StepHealthFilter{}), "verify", "api")
	if r.Attempts != 3 || r.FailedAttempts != 3 || r.Retried != 1 || r.PassedOnRetry != 0 {
		t.Errorf("attempts, failed, retried, passed = %d, %d, %d, %d, want 3, 3, 1, 0", r.Attempts, r.FailedAttempts, r.Retried, r.PassedOnRetry)
	}
	if r.PassOnRetryRate == nil || *r.PassOnRetryRate != 0 || r.Flaky {
		t.Errorf("PassOnRetryRate, Flaky = %v, %v, want 0, false", r.PassOnRetryRate, r.Flaky)
	}

	runs := f.failing("verify", "api", 20)
	if len(runs) != 1 || runs[0].RunID != runID || runs[0].Try != 3 || runs[0].Retry != RetryNone {
		t.Errorf("failing runs = %+v, want the one run %d at try 3 with no retry outcome", runs, runID)
	}
}

func TestStepHealthRerunPassedOnALaterTryCountsItsTimeOnce(t *testing.T) {
	f := newFixture(t, prodAndStaging...)
	f.addHealth(healthRun{start: day(15, 9, 0), legs: []healthLeg{leg("verify", "api", "failed", 60*time.Second)}})
	f.addHealth(healthRun{start: day(16, 9, 0), legs: []healthLeg{
		{use: "verify", service: "api", state: "succeeded", try: 2, dur: 40 * time.Second, failedTries: 20 * time.Second},
	}})

	r := rowOf(t, f.health(StepHealthFilter{}), "verify", "api")
	if r.Retried != 2 || r.PassedOnRetry != 2 {
		t.Errorf("retried, passed = %d, %d, want 2, 2", r.Retried, r.PassedOnRetry)
	}
	if r.TimeLost != 120*time.Second {
		t.Errorf("TimeLost = %v, want 2m0s: the failed run, the failed try of the passing run and its passing try once", r.TimeLost)
	}
}

func TestStepHealthNextAttemptIsPerJobEnvironmentStepAndService(t *testing.T) {
	cases := map[string]func(*healthRun, *healthLeg){
		"environment": func(r *healthRun, _ *healthLeg) { r.env = "prod-us" },
		"job":         func(r *healthRun, _ *healthLeg) { r.job = "deploy-web" },
		"step name":   func(_ *healthRun, l *healthLeg) { l.step = "check" },
		"service":     func(_ *healthRun, l *healthLeg) { l.service = "web" },
	}
	for name, change := range cases {
		t.Run(name, func(t *testing.T) {
			f := newFixture(t, prodAndStaging...)
			f.addHealth(healthRun{start: day(15, 9, 0), legs: []healthLeg{leg("verify", "api", "failed", 60*time.Second)}})
			b := healthRun{start: day(15, 10, 0), legs: []healthLeg{leg("verify", "api", "succeeded", 40*time.Second)}}
			change(&b, &b.legs[0])
			f.addHealth(b)

			got := f.health(StepHealthFilter{})
			r := rowOf(t, got, "verify", "api")
			if r.Retried != 0 || r.PassedOnRetry != 0 || r.Flaky {
				t.Errorf("retried, passed, flaky = %d, %d, %v, want 0, 0, false: the failure has no next attempt", r.Retried, r.PassedOnRetry, r.Flaky)
			}
		})
	}
}

func TestStepHealthLeavesOutOtherPhasesRunJobUnfinishedAndOldLegs(t *testing.T) {
	f := newFixture(t, prodAndStaging...)
	f.addHealth(healthRun{start: day(15, 9, 0), legs: []healthLeg{
		{use: "notify", service: "api", state: "failed", phase: store.PhaseOnFailure, dur: time.Second},
		leg("run-job", "api", "failed", time.Second),
		leg("verify", "api", "skipped", 0),
		leg("verify", "web", "cancelled", 0),
		leg("verify", "db", "running", 0),
	}, state: "failed"})
	f.addHealth(healthRun{start: day(13, 23, 59), legs: []healthLeg{leg("verify", "api", "failed", time.Second)}})
	f.addHealth(healthRun{start: day(15, 11, 0), state: "planned", legs: []healthLeg{leg("verify", "api", "pending", 0)}})
	f.addHealth(healthRun{start: day(15, 12, 0), state: "resolving", legs: []healthLeg{leg("verify", "api", "pending", 0)}})

	if got := f.health(StepHealthFilter{}); len(got.Rows) != 0 {
		t.Errorf("rows = %+v, want none", got.Rows)
	}
	if got := f.failing("verify", "api", 20); len(got) != 0 {
		t.Errorf("failing runs = %+v, want none", got)
	}
}

func TestStepHealthFiltersByLabelAndEnvironment(t *testing.T) {
	f := newFixture(t, prodAndStaging...)
	f.addHealth(healthRun{env: "prod-eu", label: "prod", start: day(15, 9, 0), legs: []healthLeg{leg("deploy-eu", "api", "failed", time.Second)}})
	f.addHealth(healthRun{env: "prod-us", label: "prod", start: day(15, 9, 0), legs: []healthLeg{leg("deploy-us", "api", "failed", time.Second)}})
	f.addHealth(healthRun{env: "stg", label: "staging", start: day(15, 9, 0), legs: []healthLeg{leg("deploy-stg", "api", "failed", time.Second)}})

	uses := func(h StepHealth) map[string]bool {
		m := map[string]bool{}
		for _, r := range h.Rows {
			m[r.Use] = true
		}
		return m
	}
	check := func(name string, filter StepHealthFilter, want ...string) {
		t.Helper()
		got := uses(f.health(filter))
		if len(got) != len(want) {
			t.Errorf("%s: uses = %v, want %v", name, got, want)
			return
		}
		for _, w := range want {
			if !got[w] {
				t.Errorf("%s: uses = %v, want %v", name, got, want)
			}
		}
	}
	check("any", StepHealthFilter{}, "deploy-eu", "deploy-us", "deploy-stg")
	check("label", StepHealthFilter{Label: "staging"}, "deploy-stg")
	check("environment", StepHealthFilter{Environment: "prod-us"}, "deploy-us")
	check("both", StepHealthFilter{Label: "prod", Environment: "prod-us"}, "deploy-us")
	check("label and a foreign environment", StepHealthFilter{Label: "staging", Environment: "prod-us"})
}

func TestStepHealthSortsByTimeLost(t *testing.T) {
	f := newFixture(t, prodAndStaging...)
	f.addHealth(healthRun{start: day(15, 9, 0), legs: []healthLeg{
		leg("deploy", "b", "failed", 100*time.Second),
		leg("deploy", "a", "failed", 100*time.Second),
		leg("bbb", "", "failed", 100*time.Second),
		leg("aaa", "", "failed", 400*time.Second),
		{use: "verify", service: "z", state: "succeeded", try: 3, dur: 40 * time.Second, failedTries: 60 * time.Second},
	}})

	got := f.health(StepHealthFilter{})
	var order []string
	for _, r := range got.Rows {
		order = append(order, r.Use+"/"+r.Service)
	}
	want := []string{"aaa/", "verify/z", "bbb/", "deploy/a", "deploy/b"}
	if len(order) != len(want) {
		t.Fatalf("order = %v, want %v", order, want)
	}
	for i := range want {
		if order[i] != want[i] {
			t.Fatalf("order = %v, want %v (time lost desc, failed attempts desc, use, service)", order, want)
		}
	}
}

func TestStepHealthRejectsABadFilter(t *testing.T) {
	f := newFixture(t, prodAndStaging...)
	ctx := context.Background()
	if _, err := LoadStepHealth(ctx, f.pool, auth.Principal{}, StepHealthFilter{Days: 0}, now); err == nil {
		t.Error("LoadStepHealth with 0 days: no error")
	}
	for _, limit := range []int{0, 51} {
		_, err := LoadFailingRuns(ctx, f.pool, auth.Principal{}, FailingRunsFilter{StepHealthFilter: StepHealthFilter{Days: 7}, Use: "verify", Limit: limit}, now)
		if err == nil {
			t.Errorf("LoadFailingRuns with limit %d: no error", limit)
		}
	}
}

func TestFailingRunsListsFailuresNewestFirstWithRetryOutcome(t *testing.T) {
	f := newFixture(t, prodAndStaging...)
	failed := func(job string, start time.Time, mod func(*healthRun)) int64 {
		h := healthRun{job: job, env: "prod-us", label: "prod", start: start,
			legs: []healthLeg{{step: "check", use: "verify", service: "api", state: "failed", dur: 60 * time.Second, reason: "boom " + job}}}
		if mod != nil {
			mod(&h)
		}
		id, _ := f.addHealth(h)
		return id
	}
	succeeded := func(job string, start time.Time, mod func(*healthRun)) int64 {
		h := healthRun{job: job, env: "prod-us", label: "prod", start: start,
			legs: []healthLeg{{step: "check", use: "verify", service: "api", state: "succeeded", dur: 30 * time.Second}}}
		if mod != nil {
			mod(&h)
		}
		id, _ := f.addHealth(h)
		return id
	}
	// passed in the run: try 2 passed.
	passedInRun, _ := f.addHealth(healthRun{job: "j1", env: "prod-us", label: "prod", start: day(19, 10, 0),
		legs: []healthLeg{{step: "check", use: "verify", service: "api", state: "succeeded", try: 2, dur: 30 * time.Second}}})
	// passed: the same thing run again passed.
	passedA := failed("j2", day(18, 10, 0), nil)
	passedB := succeeded("j2", day(18, 11, 0), nil)
	// failed again.
	againA := failed("j3", day(17, 10, 0), nil)
	againB := failed("j3", day(17, 11, 0), nil)
	// changed: the job commit differs.
	changedA := failed("j4", day(16, 10, 0), nil)
	changedB := succeeded("j4", day(16, 11, 0), func(h *healthRun) { h.jobCommit = "new" })
	// none.
	none := failed("j5", day(15, 10, 0), nil)
	// Not listed: another use and another service.
	f.addHealth(healthRun{job: "j6", start: day(19, 12, 0), legs: []healthLeg{leg("other", "api", "failed", time.Second)}})
	f.addHealth(healthRun{job: "j7", start: day(19, 12, 0), legs: []healthLeg{leg("verify", "web", "failed", time.Second)}})

	got := f.failing("verify", "api", 20)
	type want struct {
		runID   int64
		state   string
		try     int
		reason  string
		finish  time.Time
		retry   RetryOutcome
		retryID *int64
	}
	wants := []want{
		{passedInRun, "succeeded", 2, "", day(19, 10, 0).Add(30 * time.Second), RetryPassedInRun, nil},
		{passedA, "failed", 1, "boom j2", day(18, 10, 0).Add(time.Minute), RetryPassed, &passedB},
		{againB, "failed", 1, "boom j3", day(17, 11, 0).Add(time.Minute), RetryNone, nil},
		{againA, "failed", 1, "boom j3", day(17, 10, 0).Add(time.Minute), RetryFailedAgain, &againB},
		{changedA, "failed", 1, "boom j4", day(16, 10, 0).Add(time.Minute), RetryChanged, &changedB},
		{none, "failed", 1, "boom j5", day(15, 10, 0).Add(time.Minute), RetryNone, nil},
	}
	if len(got) != len(wants) {
		t.Fatalf("got %d failing runs, want %d: %+v", len(got), len(wants), got)
	}
	for i, w := range wants {
		g := got[i]
		if g.RunID != w.runID || g.State != w.state || g.Try != w.try || g.FailureShort != w.reason || !g.At.Equal(w.finish) || g.At.Location() != time.UTC || g.Retry != w.retry {
			t.Errorf("failing run %d = %+v, want %+v", i, g, w)
		}
		if g.Step != "check" || g.Environment != "prod-us" || g.Label != "prod" || g.Job == "" {
			t.Errorf("failing run %d: step, environment, label, job = %q, %q, %q, %q", i, g.Step, g.Environment, g.Label, g.Job)
		}
		switch {
		case w.retryID == nil && g.RetryRunID != nil:
			t.Errorf("failing run %d: RetryRunID = %d, want nil", i, *g.RetryRunID)
		case w.retryID != nil && (g.RetryRunID == nil || *g.RetryRunID != *w.retryID):
			t.Errorf("failing run %d: RetryRunID = %v, want %d", i, g.RetryRunID, *w.retryID)
		}
	}
	if got[1].Job != "j2" {
		t.Errorf("Job = %q, want j2", got[1].Job)
	}
}

func TestFailingRunsKeepsTheNewestUpToLimit(t *testing.T) {
	f := newFixture(t, prodAndStaging...)
	var ids []int64
	for i, d := range []int{15, 16, 17} {
		id, _ := f.addHealth(healthRun{job: "j" + string(rune('a'+i)), start: day(d, 9, 0), legs: []healthLeg{leg("verify", "api", "failed", time.Minute)}})
		ids = append(ids, id)
	}
	got := f.failing("verify", "api", 2)
	if len(got) != 2 || got[0].RunID != ids[2] || got[1].RunID != ids[1] {
		t.Errorf("failing runs = %+v, want runs %d then %d", got, ids[2], ids[1])
	}
}

func TestStepHealthFiltersByChannel(t *testing.T) {
	f := newFixture(t, prodAndStaging...)
	f.addHealth(healthRun{channel: "#a", start: day(15, 9, 0), legs: []healthLeg{leg("verify", "api", "failed", 60*time.Second)}})
	f.addHealth(healthRun{channel: "#a", start: day(16, 9, 0), legs: []healthLeg{leg("verify", "api", "succeeded", 60*time.Second)}})
	f.addHealth(healthRun{channel: "#b", start: day(17, 9, 0), legs: []healthLeg{leg("verify", "api", "succeeded", 60*time.Second), leg("deploy", "api", "succeeded", 60*time.Second)}})

	if r := rowOf(t, f.health(StepHealthFilter{Channel: "#a"}), "verify", "api"); r.Attempts != 2 {
		t.Errorf("#a attempts = %d, want 2", r.Attempts)
	}
	onlyA := f.health(StepHealthFilter{Channel: "#a"})
	if len(onlyA.Rows) != 1 {
		t.Errorf("#a rows = %+v, want only verify", onlyA.Rows)
	}
	if r := rowOf(t, f.health(StepHealthFilter{}), "verify", "api"); r.Attempts != 3 {
		t.Errorf("any-channel attempts = %d, want 3", r.Attempts)
	}

	failing := func(channel string) []FailingRun {
		got, err := LoadFailingRuns(context.Background(), f.pool, auth.Principal{},
			FailingRunsFilter{StepHealthFilter: StepHealthFilter{Days: 7, Channel: channel}, Use: "verify", Service: "api", Limit: 10}, now)
		if err != nil {
			t.Fatalf("LoadFailingRuns: %v", err)
		}
		return got
	}
	if got := failing("#a"); len(got) != 1 {
		t.Errorf("#a failing runs = %+v, want 1", got)
	}
	if got := failing("#b"); len(got) != 0 {
		t.Errorf("#b failing runs = %+v, want none", got)
	}
	if got := failing(""); len(got) != 1 {
		t.Errorf("any-channel failing runs = %+v, want 1", got)
	}
}
