//go:build integration

package api

import (
	"encoding/json"
	"fmt"
	"net/http"
	"testing"
	"time"
)

// sortFixture holds five runs that differ in every sortable column:
//
//	id  job      env      by     state             duration
//	r1  release  dev      admin  succeeded         60s
//	r2  release  prod     admin  failed            120s
//	r3  hotfix   dev      bea    cancelled         none (never started)
//	r4  hotfix   dev      bea    running           none (not finished)
//	r5  release  prod     cy     waiting_approval  none, started by a schedule
type sortFixture struct {
	*runFixture
	r       [5]int64
	bea, cy int64
}

func newSortFixture(t *testing.T) *sortFixture {
	f := &sortFixture{runFixture: newRunFixture(t)}
	_, f.bea = f.userWithID("bea")
	_, f.cy = f.userWithID("cy")
	f.r[0] = f.newRun(f.jobID, devEnvironment, "s1")
	f.r[1] = f.newRun(f.jobID, prodEnvironment, "s1")
	f.r[2] = f.newRun(f.otherJobID, devEnvironment, "s2")
	f.r[3] = f.newRun(f.otherJobID, devEnvironment, "s2")
	f.r[4] = f.newRun(f.jobID, prodEnvironment, "s3")
	start := time.Now().UTC().Add(-4 * time.Hour)
	f.exec(`UPDATE runs SET state = 'succeeded', started_at = $2, finished_at = $3 WHERE id = $1`, f.r[0], start, start.Add(60*time.Second))
	f.exec(`UPDATE runs SET state = 'failed', started_at = $2, finished_at = $3 WHERE id = $1`, f.r[1], start, start.Add(120*time.Second))
	f.exec(`UPDATE runs SET state = 'cancelled', requested_by = $2 WHERE id = $1`, f.r[2], f.bea)
	f.exec(`UPDATE runs SET state = 'running', started_at = $2, requested_by = $3 WHERE id = $1`, f.r[3], start, f.bea)
	f.exec(`UPDATE runs SET state = 'waiting_approval', via = 'schedule', requested_by = $2 WHERE id = $1`, f.r[4], f.cy)
	return f
}

func (f *sortFixture) list(query string) []int64 {
	f.t.Helper()
	code, got := f.get(f.adminToken, "/api/v1/runs"+query)
	if code != http.StatusOK {
		f.t.Fatalf("GET /runs%s = %d %v", query, code, got)
	}
	out := []int64{}
	for _, r := range got["runs"].([]any) {
		out = append(out, int64(r.(map[string]any)["id"].(float64)))
	}
	return out
}

func (f *sortFixture) want(query string, want ...int64) {
	f.t.Helper()
	if got := f.list(query); fmt.Sprint(got) != fmt.Sprint(want) {
		f.t.Errorf("GET /runs%s = %v, want %v", query, got, want)
	}
}

func TestListRunsAcceptsSeveralValuesPerFilter(t *testing.T) {
	f := newSortFixture(t)
	r := f.r
	f.want("?environment="+devEnvironment+"&environment="+prodEnvironment, r[4], r[3], r[2], r[1], r[0])
	f.want("?environment="+prodEnvironment, r[4], r[1])
	f.want("?label=dev&label=prod", r[4], r[3], r[2], r[1], r[0])
	f.want("?label=prod", r[4], r[1])
	f.want(fmt.Sprintf("?job=%d&job=%d", f.jobID, f.otherJobID), r[4], r[3], r[2], r[1], r[0])
	f.want(fmt.Sprintf("?job=%d", f.otherJobID), r[3], r[2])
	f.want("?state=failed&state=running", r[3], r[1])
	// "by" is the requester's user id, also for a run a schedule started.
	f.want(fmt.Sprintf("?by=%d", f.cy), r[4])
	f.want(fmt.Sprintf("?by=%d&by=%d", f.bea, f.cy), r[4], r[3], r[2])
	f.want(fmt.Sprintf("?by=%d&environment=%s", f.bea, prodEnvironment))
	for _, bad := range []string{"?by=x", "?by=0", "?job=1&job=x", "?state=failed&state=nonsense", "?label=prod&label=Nope"} {
		if code, _ := f.get(f.adminToken, "/api/v1/runs"+bad); code != http.StatusBadRequest {
			t.Errorf("GET /runs%s = %d, want 400", bad, code)
		}
	}
}

func TestListRunsSortsByEveryKeyWithStableTies(t *testing.T) {
	f := newSortFixture(t)
	r := f.r
	f.want("?sort=started&dir=desc", r[4], r[3], r[2], r[1], r[0])
	f.want("?sort=started&dir=asc", r[0], r[1], r[2], r[3], r[4])
	f.want("?sort=run&dir=asc", r[0], r[1], r[2], r[3], r[4])
	// Problems first: failed, waiting, running, cancelled, succeeded.
	f.want("?sort=status&dir=asc", r[1], r[4], r[3], r[2], r[0])
	f.want("?sort=status&dir=desc", r[0], r[2], r[3], r[4], r[1])
	// hotfix before release; the runs of one job keep newest first.
	f.want("?sort=job&dir=asc", r[3], r[2], r[4], r[1], r[0])
	f.want("?sort=job&dir=desc", r[4], r[1], r[0], r[3], r[2])
	f.want("?sort=environment&dir=asc", r[4], r[1], r[3], r[2], r[0])
	f.want("?sort=environment&dir=desc", r[3], r[2], r[0], r[4], r[1])
	// Runs without a duration come last in both directions.
	f.want("?sort=duration&dir=asc", r[0], r[1], r[4], r[3], r[2])
	f.want("?sort=duration&dir=desc", r[1], r[0], r[4], r[3], r[2])
	// admin, bea, cy.
	f.want("?sort=by&dir=asc", r[1], r[0], r[3], r[2], r[4])
	f.want("?sort=by&dir=desc", r[4], r[3], r[2], r[1], r[0])
	// A sort composes with a filter.
	f.want("?sort=status&dir=asc&environment="+devEnvironment, r[3], r[2], r[0])
}

func TestListRunsPagesAnyOrderByOffset(t *testing.T) {
	f := newSortFixture(t)
	r := f.r
	page := func(query string) map[string]any {
		f.t.Helper()
		code, got := f.get(f.adminToken, "/api/v1/runs"+query)
		if code != http.StatusOK {
			f.t.Fatalf("GET /runs%s = %d %v", query, code, got)
		}
		return got
	}
	got := page("?sort=status&dir=asc&limit=2&total=1")
	if got["total"] != float64(5) || got["next_offset"] != float64(2) {
		t.Errorf("first page: total = %v next_offset = %v, want 5 and 2", got["total"], got["next_offset"])
	}
	f.want("?sort=status&dir=asc&limit=2&offset=2", r[3], r[2])
	got = page("?sort=status&dir=asc&limit=2&offset=4")
	if got["next_offset"] != nil || len(got["runs"].([]any)) != 1 {
		t.Errorf("last page: next_offset = %v runs = %v, want null and one run", got["next_offset"], got["runs"])
	}
	if got["next_before"] != nil {
		t.Errorf("next_before = %v in an order it cannot page, want null", got["next_before"])
	}
	// A page past the end (runs were filtered away meanwhile) still tells the real total.
	if got = page("?sort=status&dir=asc&limit=2&offset=40&total=1"); got["total"] != float64(5) || got["next_offset"] != nil {
		t.Errorf("past the end: total = %v next_offset = %v, want 5 and null", got["total"], got["next_offset"])
	}
	if got = page("?sort=status&dir=asc&limit=2"); got["next_before"] != nil {
		t.Errorf("next_before = %v in an order it cannot page, want null", got["next_before"])
	}
	// Total ignores paging but not filters.
	if got := page("?environment=" + prodEnvironment + "&limit=1&total=1"); got["total"] != float64(2) {
		t.Errorf("total with a filter = %v, want 2", got["total"])
	}
	// The default order still pages by before and reports total.
	got = page("?limit=2&total=1")
	if got["next_before"] != float64(r[3]) || got["total"] != float64(5) {
		t.Errorf("default order: next_before = %v total = %v, want %d and 5", got["next_before"], got["total"], r[3])
	}
	for _, bad := range []string{
		"?sort=nonsense", "?dir=sideways", "?sort=status&before=3", "?sort=started&dir=asc&before=3",
		"?offset=-1", "?offset=x", "?offset=100000000", "?total=2", "?total=yes",
	} {
		if code, body := f.get(f.adminToken, "/api/v1/runs"+bad); code != http.StatusBadRequest || errorCode(t, body) != "invalid" {
			t.Errorf("GET /runs%s = %d %v, want 400 invalid", bad, code, body)
		}
	}
}

// Without total=1 the list does no count query and leaves total out, yet still pages correctly.
func TestListRunsCountsOnlyWhenAsked(t *testing.T) {
	f := newSortFixture(t)
	page := func(query string) map[string]any {
		f.t.Helper()
		code, got := f.get(f.adminToken, "/api/v1/runs"+query)
		if code != http.StatusOK {
			f.t.Fatalf("GET /runs%s = %d %v", query, code, got)
		}
		return got
	}
	for _, query := range []string{"?limit=2", "?limit=2&total=0", "?sort=status&limit=2", "?sort=status&limit=2&offset=40"} {
		if got := page(query); got["total"] != nil {
			t.Errorf("GET /runs%s: total = %v, want it left out", query, got["total"])
		}
	}
	if got := page("?sort=status&dir=asc&limit=2"); got["next_offset"] != float64(2) {
		t.Errorf("first page without total: next_offset = %v, want 2", got["next_offset"])
	}
	if got := page("?sort=status&dir=asc&limit=2&offset=4"); got["next_offset"] != nil {
		t.Errorf("last page without total: next_offset = %v, want null", got["next_offset"])
	}
	// A full page that is also the last one has nothing after it.
	if got := page("?sort=status&dir=asc&limit=5"); got["next_offset"] != nil {
		t.Errorf("exactly full last page without total: next_offset = %v, want null", got["next_offset"])
	}
	if got := page("?limit=2&total=1"); got["total"] != float64(5) {
		t.Errorf("with total=1: total = %v, want 5", got["total"])
	}
}

func TestRunFiltersListTheChoices(t *testing.T) {
	f := newSortFixture(t)
	code, got := f.get(f.adminToken, "/api/v1/runs/filters")
	if code != http.StatusOK {
		t.Fatalf("GET /runs/filters = %d %v", code, got)
	}
	strs := func(key string) string {
		var out []string
		for _, v := range got[key].([]any) {
			out = append(out, v.(string))
		}
		return fmt.Sprint(out)
	}
	if strs("environments") != fmt.Sprint([]string{prodEnvironment, devEnvironment}) {
		t.Errorf("environments = %v", got["environments"])
	}
	if strs("labels") != "[dev prod]" {
		t.Errorf("labels = %v", got["labels"])
	}
	var jobs []string
	for _, j := range got["jobs"].([]any) {
		m := j.(map[string]any)
		jobs = append(jobs, fmt.Sprintf("%d=%s", int64(m["id"].(float64)), m["name"]))
	}
	if want := fmt.Sprint([]string{fmt.Sprintf("%d=hotfix", f.otherJobID), fmt.Sprintf("%d=release", f.jobID)}); fmt.Sprint(jobs) != want {
		t.Errorf("jobs = %v, want %v", jobs, want)
	}
	var people []string
	for _, p := range got["people"].([]any) {
		m := p.(map[string]any)
		people = append(people, fmt.Sprintf("%s=%s", m["value"], m["label"]))
	}
	if want := fmt.Sprint([]string{fmt.Sprintf("%d=admin", f.admin.ID), fmt.Sprintf("%d=bea", f.bea), fmt.Sprintf("%d=cy", f.cy)}); fmt.Sprint(people) != want {
		t.Errorf("people = %v, want %v", people, want)
	}
	// Every signed-in user may read it, like the run list; an unknown token may not.
	if code, _ := f.get(f.userWith("viewer"), "/api/v1/runs/filters"); code != http.StatusOK {
		t.Errorf("a plain user reading /runs/filters = %d, want 200", code)
	}
	if code, _ := f.get("", "/api/v1/runs/filters"); code != http.StatusUnauthorized {
		t.Errorf("no token reading /runs/filters = %d, want 401", code)
	}
	// /runs/{id} still answers for a run.
	if code, _ := f.get(f.adminToken, fmt.Sprintf("/api/v1/runs/%d", f.r[0])); code != http.StatusOK {
		t.Errorf("GET /runs/{id} = %d, want 200", code)
	}
}

func TestOverviewNarrowsEveryNumberByTheFilters(t *testing.T) {
	f := newSortFixture(t)
	type view struct {
		Runs            int `json:"runs"`
		PrevRuns        int `json:"prev_runs"`
		WaitingApproval int `json:"waiting_approval"`
		Days            []struct {
			Succeeded, Failed, Other int
		} `json:"days"`
		Attention []struct {
			RunID int64 `json:"run_id"`
		} `json:"attention"`
		Environments []struct{ Environment string } `json:"environments"`
	}
	read := func(query string) view {
		t.Helper()
		code, raw := f.doRaw("GET", "/api/v1/analytics/overview"+query, f.adminToken, nil)
		if code != http.StatusOK {
			t.Fatalf("overview%s = %d %s", query, code, raw)
		}
		var v view
		if err := json.Unmarshal(raw, &v); err != nil {
			t.Fatalf("decode: %v", err)
		}
		return v
	}
	daysTotal := func(v view) (n int) {
		for _, d := range v.Days {
			n += d.Succeeded + d.Failed + d.Other
		}
		return n
	}
	if v := read(""); v.Runs != 5 || v.WaitingApproval != 1 || len(v.Attention) != 2 || len(v.Environments) != 2 {
		t.Fatalf("unfiltered overview = %+v, want 5 runs, 1 waiting, 2 attention items, 2 environments", v)
	}
	v := read("?environment=" + devEnvironment)
	if v.Runs != 3 || v.WaitingApproval != 0 || daysTotal(v) != 2 || len(v.Environments) != 1 {
		t.Errorf("environment filter = %+v, want 3 runs (2 finished in the days), nothing waiting, one environment", v)
	}
	if v := read("?environment=" + prodEnvironment + "&environment=" + devEnvironment); v.Runs != 5 {
		t.Errorf("two environments = %d runs, want 5", v.Runs)
	}
	if v := read(fmt.Sprintf("?job=%d", f.otherJobID)); v.Runs != 2 {
		t.Errorf("job filter = %d runs, want 2", v.Runs)
	}
	if v := read(fmt.Sprintf("?by=%d", f.cy)); v.Runs != 1 || v.WaitingApproval != 1 || len(v.Attention) != 1 {
		t.Errorf("by filter = %+v, want the one waiting run", v)
	}
	if v := read(fmt.Sprintf("?by=%d&by=%d", f.bea, f.cy)); v.Runs != 3 {
		t.Errorf("two people = %d runs, want 3", v.Runs)
	}
	if v := read("?state=failed"); v.Runs != 1 || v.WaitingApproval != 0 || len(v.Attention) != 1 || v.Attention[0].RunID != f.r[1] {
		t.Errorf("state filter = %+v, want the failed run only", v)
	}
	if v := read("?state=succeeded&state=cancelled"); v.Runs != 2 || len(v.Attention) != 0 {
		t.Errorf("two states = %+v, want 2 runs and nothing needing attention", v)
	}
	if v := read("?label=dev&label=prod"); v.Runs != 5 {
		t.Errorf("two labels = %d runs, want 5", v.Runs)
	}
	for _, bad := range []string{"?by=x", "?by=0", "?job=x", "?state=nonsense", "?label=dev&label=nowhere"} {
		if code, body := f.get(f.adminToken, "/api/v1/analytics/overview"+bad); code != http.StatusBadRequest || errorCode(t, body) != "invalid" {
			t.Errorf("overview%s = %d %v, want 400 invalid", bad, code, body)
		}
	}
}
