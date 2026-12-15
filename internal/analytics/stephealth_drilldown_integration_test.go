//go:build integration

package analytics

import (
	"context"
	"testing"
	"time"

	"github.com/rcss-labs/yumdrake/internal/auth"
)

func (f *fixture) types(filter StepHealthFilter) StepTypes {
	f.t.Helper()
	if filter.Days == 0 {
		filter.Days = 7
	}
	got, err := LoadStepTypes(context.Background(), f.pool, auth.Principal{}, filter, now)
	if err != nil {
		f.t.Fatalf("LoadStepTypes: %v", err)
	}
	return got
}

func (f *fixture) breakdown(use string, by BreakdownBy) StepBreakdown {
	f.t.Helper()
	got, err := LoadStepBreakdown(context.Background(), f.pool, auth.Principal{},
		StepBreakdownFilter{StepHealthFilter: StepHealthFilter{Days: 7}, Use: use, By: by}, now)
	if err != nil {
		f.t.Fatalf("LoadStepBreakdown: %v", err)
	}
	return got
}

func (f *fixture) runs(use string, by BreakdownBy, name string, limit int) StepRuns {
	f.t.Helper()
	got, err := LoadStepRuns(context.Background(), f.pool, auth.Principal{},
		StepRunsFilter{StepHealthFilter: StepHealthFilter{Days: 7}, Use: use, By: by, Name: name, Limit: limit}, now)
	if err != nil {
		f.t.Fatalf("LoadStepRuns: %v", err)
	}
	return got
}

func typeOf(t *testing.T, s StepTypes, use string) StepTypeRow {
	t.Helper()
	for _, r := range s.Types {
		if r.Use == use {
			return r
		}
	}
	t.Fatalf("no step type %q in %+v", use, s.Types)
	return StepTypeRow{}
}

func TestStepTypesAreOneRowPerTypeWithPooledFigures(t *testing.T) {
	f := newFixture(t, prodAndStaging...)
	f.addHealth(healthRun{job: "a", start: day(15, 9, 0), legs: []healthLeg{leg("verify", "api", "succeeded", 60*time.Second), leg("run-code", "", "succeeded", 5*time.Second)}})
	f.addHealth(healthRun{job: "a", start: day(16, 9, 0), legs: []healthLeg{leg("verify", "api", "succeeded", 120*time.Second)}})
	f.addHealth(healthRun{job: "b", start: day(17, 9, 0), legs: []healthLeg{leg("verify", "web", "succeeded", 180*time.Second)}})
	f.addHealth(healthRun{job: "c", start: day(18, 9, 0), legs: []healthLeg{leg("verify", "web", "failed", 240*time.Second)}})

	got := f.types(StepHealthFilter{})
	if len(got.Types) != 2 || got.Types[0].Use != "verify" || got.Types[1].Use != "run-code" {
		t.Fatalf("types = %+v, want verify (most time lost) then run-code", got.Types)
	}
	if want := day(14, 0, 0); !got.From.Equal(want) || !got.To.Equal(now) {
		t.Errorf("From, To = %v, %v, want %v, %v", got.From, got.To, want, now)
	}
	v := typeOf(t, got, "verify")
	if v.Services != 2 || v.Jobs != 3 {
		t.Errorf("services, jobs = %d, %d, want 2, 3", v.Services, v.Jobs)
	}
	if v.Attempts != 4 || v.FailedAttempts != 1 || v.FailureRate != 0.25 || v.TimeLost != 240*time.Second || v.Flaky {
		t.Errorf("verify = %+v", v)
	}
	// Pooled over all four legs, not combined from the per-service rows.
	wantDuration(t, "MedianDuration", v.MedianDuration, 150*time.Second)
	wantDuration(t, "P90Duration", v.P90Duration, 222*time.Second)
	rc := typeOf(t, got, "run-code")
	if rc.Services != 0 || rc.Jobs != 1 {
		t.Errorf("run-code services, jobs = %d, %d, want 0, 1", rc.Services, rc.Jobs)
	}
}

func TestStepTypesAgreeWithTheRowsPerService(t *testing.T) {
	f := newFixture(t, prodAndStaging...)
	f.addHealth(healthRun{job: "a", start: day(15, 9, 0), legs: []healthLeg{
		{use: "verify", service: "api", state: "succeeded", try: 3, dur: 30 * time.Second, failedTries: 100 * time.Second, retryWait: 10 * time.Second}}})
	f.addHealth(healthRun{job: "b", start: day(16, 9, 0), legs: []healthLeg{leg("verify", "web", "failed", time.Minute)}})
	f.addHealth(healthRun{job: "b", start: day(16, 10, 0), legs: []healthLeg{leg("verify", "web", "succeeded", time.Minute)}})

	rows := f.health(StepHealthFilter{})
	api, web := rowOf(t, rows, "verify", "api"), rowOf(t, rows, "verify", "web")
	v := typeOf(t, f.types(StepHealthFilter{}), "verify")
	if v.Attempts != api.Attempts+web.Attempts || v.FailedAttempts != api.FailedAttempts+web.FailedAttempts ||
		v.Retried != api.Retried+web.Retried || v.PassedOnRetry != api.PassedOnRetry+web.PassedOnRetry ||
		v.TimeLost != api.TimeLost+web.TimeLost || !v.Flaky {
		t.Errorf("type %+v does not sum the service rows %+v, %+v", v.StepStats, api, web)
	}
	if v.PassOnRetryRate == nil || *v.PassOnRetryRate != 1 {
		t.Errorf("PassOnRetryRate = %v, want 1", v.PassOnRetryRate)
	}
}

func TestStepTypesCountFailedAttemptsPerDay(t *testing.T) {
	f := newFixture(t, prodAndStaging...)
	// Day 15: failed and never run again: failed.
	f.addHealth(healthRun{job: "j1", start: day(15, 9, 0), legs: []healthLeg{leg("verify", "api", "failed", time.Minute)}})
	// Day 16: passed on try 3: two attempts that passed on retry.
	f.addHealth(healthRun{job: "j2", start: day(16, 9, 0), legs: []healthLeg{
		{use: "verify", service: "api", state: "succeeded", try: 3, dur: 30 * time.Second}}})
	// Day 17: failed, then the next run with nothing changed passed: passed on retry.
	f.addHealth(healthRun{job: "j3", start: day(17, 10, 0), legs: []healthLeg{leg("verify", "api", "failed", time.Minute)}})
	f.addHealth(healthRun{job: "j3", start: day(17, 11, 0), legs: []healthLeg{leg("verify", "api", "succeeded", time.Minute)}})
	// Day 18: another step type fails.
	f.addHealth(healthRun{job: "j4", start: day(18, 9, 0), legs: []healthLeg{leg("run-code", "", "failed", time.Minute)}})

	got := f.types(StepHealthFilter{})
	type counts struct{ failed, passed int }
	check := func(name string, daily []DayCount, want map[int]counts) {
		t.Helper()
		if len(daily) != 7 {
			t.Fatalf("%s: %d days, want 7: %+v", name, len(daily), daily)
		}
		for i, d := range daily {
			if wantDate := day(14+i, 0, 0); !d.Date.Equal(wantDate) {
				t.Errorf("%s: day %d is %v, want %v", name, i, d.Date, wantDate)
			}
			w := want[14+i]
			if d.Failed != w.failed || d.PassedOnRetry != w.passed {
				t.Errorf("%s: day %d = %d failed, %d passed on retry, want %d, %d", name, 14+i, d.Failed, d.PassedOnRetry, w.failed, w.passed)
			}
		}
	}
	check("verify", typeOf(t, got, "verify").Daily, map[int]counts{15: {1, 0}, 16: {0, 2}, 17: {0, 1}})
	check("run-code", typeOf(t, got, "run-code").Daily, map[int]counts{18: {1, 0}})
	check("all", got.Daily, map[int]counts{15: {1, 0}, 16: {0, 2}, 17: {0, 1}, 18: {1, 0}})
}

func TestStepTypesFollowTheLabelAndEnvironmentFilters(t *testing.T) {
	f := newFixture(t, prodAndStaging...)
	f.addHealth(healthRun{job: "a", env: "prod-us", label: "prod", start: day(15, 9, 0), legs: []healthLeg{leg("verify", "api", "succeeded", time.Minute)}})
	f.addHealth(healthRun{job: "b", env: "staging", label: "dev", start: day(16, 9, 0), legs: []healthLeg{leg("deploy", "api", "succeeded", time.Minute)}})

	if got := f.types(StepHealthFilter{Label: "prod"}); len(got.Types) != 1 || got.Types[0].Use != "verify" {
		t.Errorf("label prod types = %+v, want only verify", got.Types)
	}
	if got := f.types(StepHealthFilter{Environment: "staging"}); len(got.Types) != 1 || got.Types[0].Use != "deploy" {
		t.Errorf("environment staging types = %+v, want only deploy", got.Types)
	}
	empty := f.types(StepHealthFilter{Label: "nothing"})
	if empty.Types == nil || len(empty.Types) != 0 || len(empty.Daily) != 7 {
		t.Errorf("empty = %+v, want no types and 7 empty days", empty)
	}
}

func TestStepTypesRejectABadPeriod(t *testing.T) {
	f := newFixture(t, prodAndStaging...)
	if _, err := LoadStepTypes(context.Background(), f.pool, auth.Principal{}, StepHealthFilter{Days: 0}, now); err == nil {
		t.Error("LoadStepTypes with 0 days: want an error")
	}
	if _, err := LoadStepBreakdown(context.Background(), f.pool, auth.Principal{}, StepBreakdownFilter{StepHealthFilter: StepHealthFilter{Days: 7}, Use: "verify", By: "x"}, now); err == nil {
		t.Error("LoadStepBreakdown by x: want an error")
	}
	if _, err := LoadStepRuns(context.Background(), f.pool, auth.Principal{}, StepRunsFilter{StepHealthFilter: StepHealthFilter{Days: 7}, Use: "verify", By: ByJob, Name: "a", Limit: MaxStepRuns + 1}, now); err == nil {
		t.Error("LoadStepRuns over the limit: want an error")
	}
}

func TestStepBreakdownByServiceAndByJob(t *testing.T) {
	f := newFixture(t, prodAndStaging...)
	f.addHealth(healthRun{job: "a", start: day(15, 9, 0), legs: []healthLeg{leg("verify", "api", "failed", 60*time.Second)}})
	f.addHealth(healthRun{job: "b", start: day(16, 9, 0), legs: []healthLeg{leg("verify", "api", "succeeded", 120*time.Second)}})
	f.addHealth(healthRun{job: "b", start: day(17, 9, 0), legs: []healthLeg{leg("verify", "web", "succeeded", 180*time.Second), leg("run-code", "", "succeeded", time.Second)}})

	byService := f.breakdown("verify", ByService)
	if byService.Use != "verify" || byService.By != ByService || len(byService.Groups) != 2 {
		t.Fatalf("by service = %+v", byService)
	}
	if byService.Summary.Attempts != 3 || byService.Summary.Jobs != 2 || byService.Summary.Services != 2 || len(byService.Summary.Daily) != 7 {
		t.Errorf("summary = %+v", byService.Summary)
	}
	api := byService.Groups[0]
	if api.Name != "api" || api.Attempts != 2 || api.FailedAttempts != 1 || api.FailureRate != 0.5 {
		t.Errorf("api group = %+v, want api first (most time lost)", api)
	}
	wantDuration(t, "api median", api.MedianDuration, 90*time.Second)
	if api.LastFailure == nil || !api.LastFailure.Equal(day(15, 9, 1)) || api.LastFailure.Location() != time.UTC {
		t.Errorf("api LastFailure = %v, want %v", api.LastFailure, day(15, 9, 1))
	}
	if web := byService.Groups[1]; web.Name != "web" || web.LastFailure != nil {
		t.Errorf("web group = %+v, want no last failure", web)
	}

	byJob := f.breakdown("verify", ByJob)
	if len(byJob.Groups) != 2 || byJob.Groups[0].Name != "a" || byJob.Groups[1].Name != "b" || byJob.Groups[1].Attempts != 2 {
		t.Errorf("by job = %+v, want jobs a then b", byJob.Groups)
	}

	none := f.breakdown("run-code", ByService)
	if len(none.Groups) != 1 || none.Groups[0].Name != "" {
		t.Errorf("run-code by service = %+v, want one group named \"\" (no service)", none.Groups)
	}
	missing := f.breakdown("nothing", ByService)
	if missing.Groups == nil || len(missing.Groups) != 0 || missing.Summary.Attempts != 0 || len(missing.Summary.Daily) != 7 {
		t.Errorf("unknown step type = %+v, want no groups and an empty summary", missing)
	}
}

func TestStepRunsListsEveryRunWithItsOutcome(t *testing.T) {
	f := newFixture(t, prodAndStaging...)
	passed, _ := f.addHealth(healthRun{job: "p", env: "prod-us", start: day(15, 9, 0), legs: []healthLeg{
		{step: "check", use: "verify", service: "api", state: "succeeded", dur: 30 * time.Second}}})
	retried, _ := f.addHealth(healthRun{job: "p", env: "prod-us", start: day(16, 9, 0), legs: []healthLeg{
		{step: "check", use: "verify", service: "api", state: "succeeded", try: 2, dur: 40 * time.Second}}})
	failedA, _ := f.addHealth(healthRun{job: "q", env: "prod-eu", start: day(17, 10, 0), legs: []healthLeg{
		{step: "check", use: "verify", service: "api", state: "failed", dur: 50 * time.Second, reason: "boom"}}})
	failedB, _ := f.addHealth(healthRun{job: "q", env: "prod-eu", start: day(17, 11, 0), legs: []healthLeg{
		{step: "check", use: "verify", service: "api", state: "succeeded", dur: 20 * time.Second}}})
	// Not listed: another service, another use, outside the period.
	f.addHealth(healthRun{job: "p", start: day(18, 9, 0), legs: []healthLeg{leg("verify", "web", "succeeded", time.Second), leg("other", "api", "succeeded", time.Second)}})
	f.addHealth(healthRun{job: "p", start: time.Date(2026, 11, 1, 9, 0, 0, 0, time.UTC), legs: []healthLeg{leg("verify", "api", "succeeded", time.Second)}})

	got := f.runs("verify", ByService, "api", 100)
	type want struct {
		id      int64
		outcome RunOutcome
		try     int
		dur     time.Duration
		retry   RetryOutcome
		retryID *int64
		reason  string
	}
	wants := []want{
		{failedB, OutcomePassed, 1, 20 * time.Second, RetryNone, nil, ""},
		{failedA, OutcomeFailed, 1, 50 * time.Second, RetryPassed, &failedB, "boom"},
		{retried, OutcomePassedOnRetry, 2, 40 * time.Second, RetryPassedInRun, nil, ""},
		{passed, OutcomePassed, 1, 30 * time.Second, RetryNone, nil, ""},
	}
	if len(got.Runs) != len(wants) {
		t.Fatalf("got %d runs, want %d: %+v", len(got.Runs), len(wants), got.Runs)
	}
	for i, w := range wants {
		g := got.Runs[i]
		if g.RunID != w.id || g.Outcome != w.outcome || g.Try != w.try || g.Retry != w.retry || g.FailureShort != w.reason {
			t.Errorf("run %d = %+v, want %+v", i, g, w)
		}
		wantDuration(t, "Duration", g.Duration, w.dur)
		if (w.retryID == nil) != (g.RetryRunID == nil) || (w.retryID != nil && *w.retryID != *g.RetryRunID) {
			t.Errorf("run %d RetryRunID = %v, want %v", i, g.RetryRunID, w.retryID)
		}
		if g.Step != "check" || g.Service != "api" || g.At.Location() != time.UTC {
			t.Errorf("run %d step, service, at = %q, %q, %v", i, g.Step, g.Service, g.At)
		}
	}
	if got.Runs[1].Job != "q" || got.Runs[1].Environment != "prod-eu" || got.Runs[1].Label != "prod" {
		t.Errorf("failed run job, environment, label = %q, %q, %q", got.Runs[1].Job, got.Runs[1].Environment, got.Runs[1].Label)
	}
	s := got.Summary
	if s.Runs != 4 || s.Failed != 1 || s.PassedOnRetry != 1 {
		t.Errorf("summary = %+v, want 4 runs, 1 failed, 1 passed on retry", s)
	}
	wantDuration(t, "summary median", s.MedianDuration, 35*time.Second)
}

func TestStepRunsByJobAndNoServiceAndLimit(t *testing.T) {
	f := newFixture(t, prodAndStaging...)
	for i, d := range []int{15, 16, 17} {
		f.addHealth(healthRun{job: "p", start: day(d, 9, 0), legs: []healthLeg{leg("run-code", "", "succeeded", time.Duration(i+1)*time.Second)}})
	}
	f.addHealth(healthRun{job: "other", start: day(18, 9, 0), legs: []healthLeg{leg("run-code", "", "succeeded", time.Second), leg("verify", "api", "succeeded", time.Second)}})

	byJob := f.runs("run-code", ByJob, "p", 2)
	if len(byJob.Runs) != 2 || byJob.Summary.Runs != 3 {
		t.Errorf("by job = %d runs listed, %d in the summary, want 2 and 3", len(byJob.Runs), byJob.Summary.Runs)
	}
	if byJob.Runs[0].Job != "p" || byJob.Runs[0].At.Before(byJob.Runs[1].At) {
		t.Errorf("by job runs = %+v, want newest first", byJob.Runs)
	}
	// The step with no service is the service "" of its type.
	if got := f.runs("run-code", ByService, "", 10); len(got.Runs) != 4 {
		t.Errorf("no service runs = %d, want 4", len(got.Runs))
	}
	if got := f.runs("verify", ByService, "", 10); got.Runs == nil || len(got.Runs) != 0 || got.Summary.Runs != 0 {
		t.Errorf("verify without service = %+v, want an empty list", got)
	}
}

func TestStepRunsSummaryIsFlakyWhenARerunWithNoChangePassed(t *testing.T) {
	f := newFixture(t, prodAndStaging...)
	f.addHealth(healthRun{job: "a", start: day(15, 9, 0), legs: []healthLeg{leg("verify", "api", "failed", time.Minute)}})
	f.addHealth(healthRun{job: "a", start: day(15, 10, 0), legs: []healthLeg{leg("verify", "api", "succeeded", time.Minute)}})
	f.addHealth(healthRun{job: "b", start: day(16, 9, 0), legs: []healthLeg{leg("verify", "web", "failed", time.Minute)}})

	if got := f.runs("verify", ByService, "api", 10); got.Summary.PassedOnRetry != 0 || !got.Summary.Flaky {
		t.Errorf("api summary = %+v, want flaky through the re-run although no run passed on a later try", got.Summary)
	}
	if got := f.runs("verify", ByService, "web", 10); got.Summary.Flaky {
		t.Errorf("web summary = %+v, want not flaky: it failed and was not run again", got.Summary)
	}
}

func TestStepRunsRejectsAnEmptyJobName(t *testing.T) {
	f := newFixture(t, prodAndStaging...)
	f.addHealth(healthRun{job: "a", start: day(15, 9, 0), legs: []healthLeg{leg("verify", "api", "succeeded", time.Minute)}})
	_, err := LoadStepRuns(context.Background(), f.pool, auth.Principal{},
		StepRunsFilter{StepHealthFilter: StepHealthFilter{Days: 7}, Use: "verify", By: ByJob, Name: "", Limit: 10}, now)
	if err == nil {
		t.Error("LoadStepRuns by job with no name: want an error, not every job")
	}
}
