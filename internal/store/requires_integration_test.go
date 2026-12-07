//go:build integration

package store

import (
	"context"
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"
)

// reqLeg is one leg of a seeded run, in a step of its own.
type reqLeg struct {
	service, version, state string
	phase                   string // "" is the ordinary phase
	allowFailure            bool
}

// reqRun describes a seeded run of the required job.
type reqRun struct {
	kind, env, state string
	ago              time.Duration // how long ago it finished
	legs             []reqLeg
	parent           int64
	started          bool
}

func (f runFixture) seed(t *testing.T, pool *pgxpool.Pool, r reqRun) Run {
	t.Helper()
	ctx := context.Background()
	run := f.run(r.state)
	if r.kind != "" {
		run.Kind = r.kind
	}
	if r.env != "" {
		run.Environment = r.env
	}
	if r.parent != 0 {
		run.ParentRunID = &r.parent
	}
	var steps []RunStep
	var legs []Leg
	for i, l := range r.legs {
		phase := l.phase
		steps = append(steps, RunStep{Name: fmt.Sprintf("step-%d", i), Use: "ecs-deploy", GroupID: "g", Position: i, Phase: phase, AllowFailure: l.allowFailure})
		index := int64(i)
		legs = append(legs, Leg{StepID: &index, Kind: "step", Service: l.service, Version: l.version, State: l.state})
	}
	created, err := InsertRun(ctx, pool, run, steps, legs)
	if err != nil {
		t.Fatalf("InsertRun: %v", err)
	}
	if _, err := pool.Exec(ctx, `UPDATE runs SET finished_at = CASE WHEN $2 IN ('succeeded', 'partially_succeeded', 'failed', 'cancelled', 'rejected', 'expired', 'invalidated') THEN now() - $3::interval ELSE NULL END,
		started_at = CASE WHEN $4 THEN now() - $3::interval ELSE NULL END WHERE id = $1`,
		created.ID, r.state, fmt.Sprintf("%d seconds", int(r.ago.Seconds())), r.started); err != nil {
		t.Fatalf("set times: %v", err)
	}
	return created
}

func ok(service string) reqLeg { return reqLeg{service: service, version: "1.4.2", state: "succeeded"} }

func attemptOf(t *testing.T, got []RequiredAttempt, env, service, version string) RequiredAttempt {
	t.Helper()
	for _, a := range got {
		if a.Environment == env && a.Service == service && a.Version == version {
			return a
		}
	}
	t.Fatalf("no attempt for %s %s %s in %+v", env, service, version, got)
	return RequiredAttempt{}
}

func attempts(t *testing.T, pool *pgxpool.Pool, f runFixture, envs []string, wanted ...ServiceVersion) []RequiredAttempt {
	t.Helper()
	got, err := RequiredAttempts(context.Background(), pool, f.sourceID, envs, wanted)
	if err != nil {
		t.Fatalf("RequiredAttempts: %v", err)
	}
	return got
}

var apiAt142 = ServiceVersion{"api", "1.4.2"}

func TestRequiredAttempts_SucceededRun(t *testing.T) {
	t.Parallel()
	pool := newPool(t)
	f := newRunFixture(t, pool)
	run := f.seed(t, pool, reqRun{env: "stg-01", state: "succeeded", ago: time.Hour, legs: []reqLeg{ok("api"), ok("worker")}})
	a := attemptOf(t, attempts(t, pool, f, []string{"stg-01"}, apiAt142), "stg-01", "api", "1.4.2")
	if a.RunID != run.ID || a.State != "succeeded" || !a.LegsSucceeded || a.RunJobFailed || a.RestoredBy != 0 {
		t.Errorf("attempt = %+v", a)
	}
	if age := time.Since(a.FinishedAt); age < 59*time.Minute || age > 61*time.Minute {
		t.Errorf("FinishedAt is %v ago, want about 1h", age)
	}
}

func TestRequiredAttempts_PartialRunQualifiesTheServiceThatSucceeded(t *testing.T) {
	t.Parallel()
	pool := newPool(t)
	f := newRunFixture(t, pool)
	f.seed(t, pool, reqRun{env: "stg-01", state: "partially_succeeded", ago: time.Hour,
		legs: []reqLeg{ok("api"), {service: "worker", version: "1.4.2", state: "failed"}}})
	got := attempts(t, pool, f, []string{"stg-01"}, apiAt142, ServiceVersion{"worker", "1.4.2"})
	if a := attemptOf(t, got, "stg-01", "api", "1.4.2"); a.State != "partially_succeeded" || !a.LegsSucceeded {
		t.Errorf("api attempt = %+v, want legs succeeded in a partially succeeded run", a)
	}
	if a := attemptOf(t, got, "stg-01", "worker", "1.4.2"); a.LegsSucceeded {
		t.Errorf("worker attempt = %+v, want its failed leg to show", a)
	}
}

func TestRequiredAttempts_AnyLegOfTheServiceThatDidNotSucceedShows(t *testing.T) {
	t.Parallel()
	for _, state := range []string{"failed", "skipped", "cancelled", "unknown"} {
		t.Run(state, func(t *testing.T) {
			t.Parallel()
			pool := newPool(t)
			f := newRunFixture(t, pool)
			f.seed(t, pool, reqRun{env: "stg-01", state: "partially_succeeded", ago: time.Hour,
				legs: []reqLeg{ok("api"), {service: "api", version: "1.4.2", state: state}}})
			if a := attemptOf(t, attempts(t, pool, f, []string{"stg-01"}, apiAt142), "stg-01", "api", "1.4.2"); a.LegsSucceeded {
				t.Errorf("a %s leg of the service must show: %+v", state, a)
			}
		})
	}
}

func TestRequiredAttempts_AllowedFailureIsIgnored(t *testing.T) {
	t.Parallel()
	pool := newPool(t)
	f := newRunFixture(t, pool)
	f.seed(t, pool, reqRun{env: "stg-01", state: "succeeded", ago: time.Hour,
		legs: []reqLeg{ok("api"), {service: "api", version: "1.4.2", state: "failed", allowFailure: true}}})
	if a := attemptOf(t, attempts(t, pool, f, []string{"stg-01"}, apiAt142), "stg-01", "api", "1.4.2"); !a.LegsSucceeded {
		t.Errorf("a failed leg of an allow_failure step must be ignored: %+v", a)
	}
}

func TestRequiredAttempts_RunJobLegThatFailedShows(t *testing.T) {
	t.Parallel()
	pool := newPool(t)
	f := newRunFixture(t, pool)
	f.seed(t, pool, reqRun{env: "stg-01", state: "partially_succeeded", ago: time.Hour,
		legs: []reqLeg{ok("api"), {state: "failed"}}})
	if a := attemptOf(t, attempts(t, pool, f, []string{"stg-01"}, apiAt142), "stg-01", "api", "1.4.2"); !a.RunJobFailed || !a.LegsSucceeded {
		t.Errorf("attempt = %+v, want RunJobFailed with the service's legs succeeded", a)
	}
}

func TestRequiredAttempts_AllowedRunJobFailureIsIgnored(t *testing.T) {
	t.Parallel()
	pool := newPool(t)
	f := newRunFixture(t, pool)
	f.seed(t, pool, reqRun{env: "stg-01", state: "succeeded", ago: time.Hour,
		legs: []reqLeg{ok("api"), {state: "failed", allowFailure: true}}})
	if a := attemptOf(t, attempts(t, pool, f, []string{"stg-01"}, apiAt142), "stg-01", "api", "1.4.2"); a.RunJobFailed {
		t.Errorf("an allowed run-job failure must be ignored: %+v", a)
	}
}

func TestRequiredAttempts_FailedRunIsReturnedAsFailed(t *testing.T) {
	t.Parallel()
	pool := newPool(t)
	f := newRunFixture(t, pool)
	// Failed afterwards: every ordinary leg succeeded, an always step did not.
	f.seed(t, pool, reqRun{env: "stg-01", state: "failed", ago: time.Hour,
		legs: []reqLeg{ok("api"), {service: "api", version: "1.4.2", state: "failed", phase: "always"}}})
	a := attemptOf(t, attempts(t, pool, f, []string{"stg-01"}, apiAt142), "stg-01", "api", "1.4.2")
	if a.State != "failed" || !a.LegsSucceeded {
		t.Errorf("attempt = %+v, want state failed with the ordinary legs succeeded (the engine refuses on the state)", a)
	}
}

func TestRequiredAttempts_LegsOfOtherPhasesAreNotOrdinary(t *testing.T) {
	t.Parallel()
	for _, phase := range []string{"on_failure", "on_success", "always"} {
		t.Run(phase, func(t *testing.T) {
			t.Parallel()
			pool := newPool(t)
			f := newRunFixture(t, pool)
			// A run whose only leg at the version is in another phase is no attempt at all.
			f.seed(t, pool, reqRun{env: "stg-01", state: "succeeded", ago: time.Hour,
				legs: []reqLeg{{service: "api", version: "1.4.2", state: "succeeded", phase: phase}}})
			if got := attempts(t, pool, f, []string{"stg-01"}, apiAt142); len(got) != 0 {
				t.Errorf("attempts = %+v, want none", got)
			}
		})
	}
}

func TestRequiredAttempts_ServiceWithLegsAtTwoVersions(t *testing.T) {
	t.Parallel()
	pool := newPool(t)
	f := newRunFixture(t, pool)
	f.seed(t, pool, reqRun{env: "stg-01", state: "partially_succeeded", ago: time.Hour,
		legs: []reqLeg{ok("api"), {service: "api", version: "1.5.0", state: "failed"}}})
	got := attempts(t, pool, f, []string{"stg-01"}, apiAt142, ServiceVersion{"api", "1.5.0"})
	if a := attemptOf(t, got, "stg-01", "api", "1.4.2"); a.LegsSucceeded {
		t.Errorf("every ordinary leg of the service counts, whatever its version: %+v", a)
	}
}

func TestRequiredAttempts_RestoreWithdraws(t *testing.T) {
	t.Parallel()
	restoreStates := []struct {
		name    string
		state   string
		started bool
		counts  bool
	}{
		{"started and succeeded", "succeeded", true, true},
		{"started and failed", "failed", true, true},
		{"started and cancelled", "cancelled", true, true},
		{"resolving", "resolving", false, true},
		{"planned", "planned", false, true},
		{"waiting approval", "waiting_approval", false, true},
		{"queued", "queued", false, true},
		{"running", "running", true, true},
		{"cancelled before it started", "cancelled", false, false},
		{"rejected", "rejected", false, false},
		{"expired", "expired", false, false},
		{"invalidated", "invalidated", false, false},
		{"failed before it started", "failed", false, false},
	}
	for _, tc := range restoreStates {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			pool := newPool(t)
			f := newRunFixture(t, pool)
			deploy := f.seed(t, pool, reqRun{env: "stg-01", state: "succeeded", ago: time.Hour, legs: []reqLeg{ok("api")}})
			restore := f.seed(t, pool, reqRun{kind: "restore", env: "stg-01", state: tc.state, started: tc.started, parent: deploy.ID,
				legs: []reqLeg{{service: "api", state: "succeeded"}}})
			a := attemptOf(t, attempts(t, pool, f, []string{"stg-01"}, apiAt142), "stg-01", "api", "1.4.2")
			want := int64(0)
			if tc.counts {
				want = restore.ID
			}
			if a.RestoredBy != want {
				t.Errorf("RestoredBy = %d, want %d", a.RestoredBy, want)
			}
		})
	}
}

func TestRequiredAttempts_RestoreOfAnotherServiceDoesNotWithdraw(t *testing.T) {
	t.Parallel()
	pool := newPool(t)
	f := newRunFixture(t, pool)
	deploy := f.seed(t, pool, reqRun{env: "stg-01", state: "succeeded", ago: time.Hour, legs: []reqLeg{ok("api"), ok("worker")}})
	restore := f.seed(t, pool, reqRun{kind: "restore", env: "stg-01", state: "succeeded", started: true, parent: deploy.ID,
		legs: []reqLeg{{service: "worker", state: "succeeded"}}})
	got := attempts(t, pool, f, []string{"stg-01"}, apiAt142, ServiceVersion{"worker", "1.4.2"})
	if a := attemptOf(t, got, "stg-01", "api", "1.4.2"); a.RestoredBy != 0 {
		t.Errorf("api was not restored: %+v", a)
	}
	if a := attemptOf(t, got, "stg-01", "worker", "1.4.2"); a.RestoredBy != restore.ID {
		t.Errorf("worker RestoredBy = %d, want %d", a.RestoredBy, restore.ID)
	}
}

func TestRequiredAttempts_NewestAttemptDecidesPerEnvironment(t *testing.T) {
	t.Parallel()
	pool := newPool(t)
	f := newRunFixture(t, pool)
	f.seed(t, pool, reqRun{env: "stg-01", state: "succeeded", ago: 3 * time.Hour, legs: []reqLeg{ok("api")}})
	later := f.seed(t, pool, reqRun{env: "stg-01", state: "failed", ago: time.Hour, legs: []reqLeg{{service: "api", version: "1.4.2", state: "failed"}}})
	other := f.seed(t, pool, reqRun{env: "stg-02", state: "succeeded", ago: 2 * time.Hour, legs: []reqLeg{ok("api")}})
	got := attempts(t, pool, f, []string{"stg-01", "stg-02"}, apiAt142)
	if len(got) != 2 {
		t.Fatalf("attempts = %+v, want one per environment", got)
	}
	if a := attemptOf(t, got, "stg-01", "api", "1.4.2"); a.RunID != later.ID || a.State != "failed" {
		t.Errorf("stg-01 attempt = %+v, want the later failed run %d", a, later.ID)
	}
	if a := attemptOf(t, got, "stg-02", "api", "1.4.2"); a.RunID != other.ID || a.State != "succeeded" {
		t.Errorf("stg-02 attempt = %+v, want run %d", a, other.ID)
	}
}

func TestRequiredAttempts_NewestIsByFinishTimeNotByCreation(t *testing.T) {
	t.Parallel()
	pool := newPool(t)
	f := newRunFixture(t, pool)
	// Created first, finished last.
	slow := f.seed(t, pool, reqRun{env: "stg-01", state: "failed", ago: time.Minute, legs: []reqLeg{{service: "api", version: "1.4.2", state: "failed"}}})
	f.seed(t, pool, reqRun{env: "stg-01", state: "succeeded", ago: time.Hour, legs: []reqLeg{ok("api")}})
	if a := attemptOf(t, attempts(t, pool, f, []string{"stg-01"}, apiAt142), "stg-01", "api", "1.4.2"); a.RunID != slow.ID {
		t.Errorf("attempt = %+v, want the run that finished last (%d)", a, slow.ID)
	}
}

func TestRequiredAttempts_UnfinishedAndAbandonedRunsAreIgnored(t *testing.T) {
	t.Parallel()
	pool := newPool(t)
	f := newRunFixture(t, pool)
	good := f.seed(t, pool, reqRun{env: "stg-01", state: "succeeded", ago: 5 * time.Hour, legs: []reqLeg{ok("api")}})
	for _, state := range []string{"cancelled", "rejected", "expired", "invalidated", "running", "queued", "planned"} {
		f.seed(t, pool, reqRun{env: "stg-01", state: state, ago: time.Minute, legs: []reqLeg{{service: "api", version: "1.4.2", state: "failed"}}})
	}
	if a := attemptOf(t, attempts(t, pool, f, []string{"stg-01"}, apiAt142), "stg-01", "api", "1.4.2"); a.RunID != good.ID {
		t.Errorf("attempt = %+v, want the older finished run %d", a, good.ID)
	}
}

func TestRequiredAttempts_RestoreRunsAreNotAttempts(t *testing.T) {
	t.Parallel()
	pool := newPool(t)
	f := newRunFixture(t, pool)
	deploy := f.seed(t, pool, reqRun{env: "stg-01", state: "failed", ago: 5 * time.Hour, legs: []reqLeg{{service: "api", version: "1.4.2", state: "failed"}}})
	f.seed(t, pool, reqRun{kind: "restore", env: "stg-01", state: "succeeded", ago: time.Hour, started: true, parent: deploy.ID,
		legs: []reqLeg{{service: "api", version: "1.4.2", state: "succeeded"}}})
	if a := attemptOf(t, attempts(t, pool, f, []string{"stg-01"}, apiAt142), "stg-01", "api", "1.4.2"); a.RunID != deploy.ID || a.State != "failed" {
		t.Errorf("attempt = %+v, want the deploy run: a restore never counts", a)
	}
}

func TestRequiredAttempts_AreBoundedByJobEnvironmentAndWantedVersions(t *testing.T) {
	t.Parallel()
	pool := newPool(t)
	f := newRunFixture(t, pool)
	f.seed(t, pool, reqRun{env: "stg-01", state: "succeeded", ago: time.Hour, legs: []reqLeg{ok("api")}})
	f.seed(t, pool, reqRun{env: "stg-09", state: "succeeded", ago: time.Hour, legs: []reqLeg{ok("api")}})
	otherSource, err := CreateJobSource(context.Background(), pool, JobSource{FolderID: f.folderID, Repo: "acme/jobs", Branch: "main", Path: "other.yaml"})
	if err != nil {
		t.Fatalf("CreateJobSource: %v", err)
	}
	other := f
	other.sourceID = otherSource.ID
	other.seed(t, pool, reqRun{env: "stg-01", state: "succeeded", ago: time.Hour, legs: []reqLeg{ok("api")}})
	got := attempts(t, pool, f, []string{"stg-01"}, apiAt142, ServiceVersion{"api", "9.9.9"}, ServiceVersion{"worker", "1.4.2"})
	if len(got) != 1 {
		t.Errorf("attempts = %+v, want only api 1.4.2 in stg-01 of this job", got)
	}
}

func TestRequiredAttempts_NothingAskedReturnsNothing(t *testing.T) {
	t.Parallel()
	pool := newPool(t)
	f := newRunFixture(t, pool)
	if got := attempts(t, pool, f, []string{"stg-01"}); len(got) != 0 {
		t.Errorf("attempts = %+v", got)
	}
}

func requiredRuns(t *testing.T, pool *pgxpool.Pool, f runFixture, envs ...string) map[string]RequiredRun {
	t.Helper()
	got, err := RequiredRuns(context.Background(), pool, f.sourceID, envs)
	if err != nil {
		t.Fatalf("RequiredRuns: %v", err)
	}
	byEnv := map[string]RequiredRun{}
	for _, r := range got {
		byEnv[r.Environment] = r
	}
	return byEnv
}

func TestRequiredRuns_NewestFinishedRunPerEnvironment(t *testing.T) {
	t.Parallel()
	pool := newPool(t)
	f := newRunFixture(t, pool)
	f.seed(t, pool, reqRun{env: "prod-eu", state: "succeeded", ago: 5 * time.Hour})
	newest := f.seed(t, pool, reqRun{env: "prod-eu", state: "failed", ago: time.Hour})
	f.seed(t, pool, reqRun{env: "prod-eu", state: "cancelled", ago: time.Minute})
	f.seed(t, pool, reqRun{env: "prod-eu", state: "running"})
	elsewhere := f.seed(t, pool, reqRun{env: "prod-us", state: "succeeded", ago: 2 * time.Hour})
	f.seed(t, pool, reqRun{env: "prod-ap", state: "succeeded", ago: time.Minute})
	got := requiredRuns(t, pool, f, "prod-eu", "prod-us")
	if len(got) != 2 || got["prod-eu"].RunID != newest.ID || got["prod-eu"].State != "failed" || got["prod-us"].RunID != elsewhere.ID {
		t.Errorf("runs = %+v", got)
	}
}

func TestRequiredRuns_AnyRestoreOfTheRunShows(t *testing.T) {
	t.Parallel()
	pool := newPool(t)
	f := newRunFixture(t, pool)
	deploy := f.seed(t, pool, reqRun{env: "prod-eu", state: "succeeded", ago: time.Hour, legs: []reqLeg{ok("api"), ok("worker")}})
	f.seed(t, pool, reqRun{kind: "restore", env: "prod-eu", state: "cancelled", parent: deploy.ID, legs: []reqLeg{{service: "api", state: "succeeded"}}})
	if got := requiredRuns(t, pool, f, "prod-eu"); got["prod-eu"].RestoredBy != 0 {
		t.Errorf("a restore cancelled before it started does not count: %+v", got)
	}
	restore := f.seed(t, pool, reqRun{kind: "restore", env: "prod-eu", state: "running", started: true, parent: deploy.ID, legs: []reqLeg{{service: "worker", state: "running"}}})
	if got := requiredRuns(t, pool, f, "prod-eu"); got["prod-eu"].RestoredBy != restore.ID {
		t.Errorf("RestoredBy = %d, want %d", got["prod-eu"].RestoredBy, restore.ID)
	}
}

func TestRequiredRuns_RestoreRunsAreNotRuns(t *testing.T) {
	t.Parallel()
	pool := newPool(t)
	f := newRunFixture(t, pool)
	deploy := f.seed(t, pool, reqRun{env: "prod-eu", state: "succeeded", ago: 2 * time.Hour})
	f.seed(t, pool, reqRun{kind: "restore", env: "prod-eu", state: "succeeded", ago: time.Hour, started: true, parent: deploy.ID})
	if got := requiredRuns(t, pool, f, "prod-eu"); got["prod-eu"].RunID != deploy.ID {
		t.Errorf("runs = %+v, want the deploy run", got)
	}
}

// The wanted-version read must be able to use the index on legs (service,
// version); with sequential scans off the planner shows whether it can.
func TestRequiredAttempts_UsesTheLegServiceVersionIndex(t *testing.T) {
	t.Parallel()
	pool := newPool(t)
	f := newRunFixture(t, pool)
	f.seed(t, pool, reqRun{env: "stg-01", state: "succeeded", ago: time.Hour, legs: []reqLeg{ok("api")}})
	ctx := context.Background()
	tx, err := pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = tx.Rollback(ctx) }()
	if _, err := tx.Exec(ctx, "SET LOCAL enable_seqscan = off"); err != nil {
		t.Fatal(err)
	}
	rows, err := tx.Query(ctx, "EXPLAIN "+requiredAttemptsSQL, f.sourceID, []string{"stg-01"}, []string{"api"}, []string{"1.4.2"})
	if err != nil {
		t.Fatalf("EXPLAIN: %v", err)
	}
	defer rows.Close()
	plan := ""
	for rows.Next() {
		var line string
		if err := rows.Scan(&line); err != nil {
			t.Fatal(err)
		}
		plan += line + "\n"
	}
	if !strings.Contains(plan, "legs_service_version_idx") {
		t.Errorf("the plan does not use legs_service_version_idx:\n%s", plan)
	}
}
