//go:build integration

package api

import (
	"context"
	"net/http"
	"net/url"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/rcss-labs/yumdrake/internal/store"
)

func calendarPath(from, to time.Time, extra url.Values) string {
	q := url.Values{}
	if !from.IsZero() {
		q.Set("from", from.UTC().Format(time.RFC3339))
	}
	if !to.IsZero() {
		q.Set("to", to.UTC().Format(time.RFC3339))
	}
	for key, values := range extra {
		q[key] = values
	}
	return "/api/v1/calendar?" + q.Encode()
}

// calendarFreeze stores a freeze made at created that expires at expires and,
// when lifted is not zero, was lifted then.
func (f *runFixture) calendarFreeze(environment string, created, expires, lifted time.Time) store.Freeze {
	f.t.Helper()
	ctx := context.Background()
	freeze, err := store.CreateFreeze(ctx, f.pool, store.Freeze{
		Environment: environment, Reason: "hold", CreatedBy: f.admin.ID, CreatedAt: created, ExpiresAt: expires,
	})
	if err != nil {
		f.t.Fatalf("CreateFreeze: %v", err)
	}
	if !lifted.IsZero() {
		if err := store.LiftFreeze(ctx, f.pool, freeze.ID, f.admin.ID, lifted); err != nil {
			f.t.Fatalf("LiftFreeze: %v", err)
		}
	}
	return freeze
}

// calendarRun stores a run of the release job created at the given time.
func (f *runFixture) calendarRun(environment, label string, created time.Time) int64 {
	f.t.Helper()
	ctx := context.Background()
	snapshot, ok, err := store.ActiveSnapshot(ctx, f.pool)
	if err != nil || !ok {
		f.t.Fatalf("ActiveSnapshot: %v, %v", ok, err)
	}
	sources, err := store.ListJobSources(ctx, f.pool)
	if err != nil {
		f.t.Fatalf("ListJobSources: %v", err)
	}
	var job store.JobSource
	for _, source := range sources {
		if source.ID == f.jobID {
			job = source
		}
	}
	run, err := store.InsertRun(ctx, f.pool, store.Run{
		Kind: "deploy", JobSourceID: job.ID, JobID: job.JobID, JobSnapshot: []byte(`{}`), InventoryCommit: "c1", JobCommit: "j1",
		InventorySnapshotID: snapshot.ID, LockResources: []string{}, Environment: environment, Label: label, AWSAccount: "111122223333",
		FolderID: job.FolderID, Selection: []byte(`{}`), State: "succeeded", RequestedBy: f.admin.ID, Via: "web", CreatedAt: created,
	}, nil, nil)
	if err != nil {
		f.t.Fatalf("InsertRun: %v", err)
	}
	return run.ID
}

func (f *runFixture) calendar(from, to time.Time, extra url.Values) map[string]any {
	f.t.Helper()
	return f.getJSON(f.adminToken, calendarPath(from, to, extra), http.StatusOK)
}

func listOf(t *testing.T, body map[string]any, key string) []any {
	t.Helper()
	list, ok := body[key].([]any)
	if !ok {
		t.Fatalf("%s = %#v, want a JSON list (never null)", key, body[key])
	}
	return list
}

func idsOf(t *testing.T, list []any, key string) []int64 {
	t.Helper()
	var ids []int64
	for _, item := range list {
		ids = append(ids, int64(item.(map[string]any)[key].(float64)))
	}
	return ids
}

func timeOf(t *testing.T, value any) time.Time {
	t.Helper()
	parsed, err := time.Parse(time.RFC3339, value.(string))
	if err != nil {
		t.Fatalf("%v is not an RFC 3339 time: %v", value, err)
	}
	return parsed
}

func TestCalendarValidatesTheRange(t *testing.T) {
	f := newRunFixture(t)
	from := time.Now().UTC().Truncate(time.Second)
	cases := map[string]struct {
		path    string
		message string
	}{
		"missing from":   {calendarPath(time.Time{}, from.Add(time.Hour), nil), "from and to must be RFC 3339 times"},
		"missing to":     {calendarPath(from, time.Time{}, nil), "from and to must be RFC 3339 times"},
		"bad time":       {"/api/v1/calendar?from=yesterday&to=" + url.QueryEscape(from.Format(time.RFC3339)), "from and to must be RFC 3339 times"},
		"to equals from": {calendarPath(from, from, nil), "to must be after from"},
		"to before from": {calendarPath(from, from.Add(-time.Hour), nil), "to must be after from"},
		"63 days":        {calendarPath(from, from.Add(63*24*time.Hour), nil), "the range may span at most 62 days"},
		"bad label":      {calendarPath(from, from.Add(time.Hour), url.Values{"label": {"Not A Label"}}), `unknown label "Not A Label"`},
		"long environment": {
			calendarPath(from, from.Add(time.Hour), url.Values{"environment": {strings.Repeat("e", 201)}}), "environment must be at most 200 characters",
		},
	}
	for name, c := range cases {
		code, got := f.do("GET", c.path, nil)
		if code != http.StatusBadRequest || errorCode(t, got) != "invalid" || errorMessage(got) != c.message {
			t.Errorf("%s: got %d %v, want 400 invalid %q", name, code, got, c.message)
		}
	}
	// Exactly 62 days is accepted.
	f.getJSON(f.adminToken, calendarPath(from, from.Add(62*24*time.Hour), nil), http.StatusOK)
}

func TestCalendarListsAreNeverNull(t *testing.T) {
	f := newRunFixture(t)
	now := time.Now().UTC().Truncate(time.Second)
	body := f.calendar(now.Add(-24*time.Hour), now.Add(24*time.Hour), nil)
	for _, key := range []string{"freezes", "occurrences", "runs"} {
		if list := listOf(t, body, key); len(list) != 0 {
			t.Errorf("%s = %v, want empty", key, list)
		}
	}
	if body["runs_truncated"] != false || body["occurrences_truncated"] != false {
		t.Errorf("truncated flags = %v, %v, want false", body["runs_truncated"], body["occurrences_truncated"])
	}
	if got := timeOf(t, body["from"]); !got.Equal(now.Add(-24 * time.Hour)) {
		t.Errorf("from = %v", body["from"])
	}
}

func TestCalendarShowsFreezesOverlappingTheRange(t *testing.T) {
	f := newRunFixture(t)
	now := time.Now().UTC().Truncate(time.Second)
	lifted := f.calendarFreeze(devEnvironment, now.Add(-72*time.Hour), now.Add(72*time.Hour), now.Add(-24*time.Hour))
	running := f.calendarFreeze(prodEnvironment, now.Add(-24*time.Hour), now.Add(48*time.Hour), time.Time{})
	f.calendarFreeze(devEnvironment, now.Add(-20*24*time.Hour), now.Add(-10*24*time.Hour), time.Time{}) // over before the range

	body := f.calendar(now.Add(-7*24*time.Hour), now.Add(7*24*time.Hour), nil)
	freezes := listOf(t, body, "freezes")
	if got := idsOf(t, freezes, "id"); !slices.Equal(got, []int64{lifted.ID, running.ID}) {
		t.Fatalf("freeze ids = %v, want [%d %d] oldest first", got, lifted.ID, running.ID)
	}
	first, second := freezes[0].(map[string]any), freezes[1].(map[string]any)
	if got := timeOf(t, first["ends_at"]); !got.Equal(now.Add(-24 * time.Hour)) {
		t.Errorf("a lifted freeze ends_at = %v, want its lift time %v", got, now.Add(-24*time.Hour))
	}
	if got := timeOf(t, first["starts_at"]); !got.Equal(now.Add(-72 * time.Hour)) {
		t.Errorf("starts_at = %v, want its creation time", got)
	}
	if first["active"] != false || second["active"] != true {
		t.Errorf("active = %v, %v, want false, true", first["active"], second["active"])
	}
	if got := timeOf(t, second["ends_at"]); !got.Equal(now.Add(48 * time.Hour)) {
		t.Errorf("a running freeze ends_at = %v, want its expiry", got)
	}
	if first["environment"] != devEnvironment || first["label"] != "dev" || second["label"] != "prod" {
		t.Errorf("environment/label = %v/%v, %v", first["environment"], first["label"], second["label"])
	}
	if jobs, ok := first["jobs"].([]any); !ok || len(jobs) != 0 {
		t.Errorf("jobs = %#v, want []", first["jobs"])
	}
	if first["reason"] != "hold" || first["created_by_name"] != f.admin.Name {
		t.Errorf("reason/created_by_name = %v/%v", first["reason"], first["created_by_name"])
	}
}

func TestCalendarExpandsActiveSchedulesOnly(t *testing.T) {
	f := newRunFixture(t)
	token, _ := f.schedulers("noa")
	active := f.saved(token, "Weekday evenings")
	paused := f.saved(token, "Paused evenings")
	f.expect(f.as(token, "POST", schedulePath(paused, "/pause"), nil), http.StatusOK, "")

	now := time.Now().UTC()
	from, to := now.Add(-48*time.Hour).Truncate(time.Second), now.Add(14*24*time.Hour).Truncate(time.Second)
	body := f.calendar(from, to, nil)
	occurrences := listOf(t, body, "occurrences")

	berlin, err := time.LoadLocation("Europe/Berlin")
	if err != nil {
		t.Fatal(err)
	}
	var want []time.Time
	for day := -2; day <= 15; day++ {
		local := now.In(berlin).AddDate(0, 0, day)
		fire := time.Date(local.Year(), local.Month(), local.Day(), 20, 0, 0, 0, berlin).UTC()
		if wd := fire.In(berlin).Weekday(); wd == time.Saturday || wd == time.Sunday {
			continue
		}
		if fire.After(now.Add(5*time.Second)) && fire.Before(to) {
			want = append(want, fire)
		}
	}
	var got []time.Time
	for _, item := range occurrences {
		o := item.(map[string]any)
		if int64(o["schedule_id"].(float64)) != idOf(active) {
			t.Errorf("occurrence of schedule %v, only the active schedule %d may be expanded", o["schedule_id"], idOf(active))
		}
		got = append(got, timeOf(t, o["at"]))
		if o["name"] != "Weekday evenings" || o["job_id"] != "release" || o["job_title"] != "release" || o["environment"] != devEnvironment ||
			o["label"] != "dev" || o["when"] != "Mon-Fri 20:00 Europe/Berlin" {
			t.Errorf("unexpected occurrence %v", o)
		}
	}
	if !reflect.DeepEqual(got, want) {
		t.Errorf("occurrences at %v, want %v (none before now, soonest first)", got, want)
	}
	if body["occurrences_truncated"] != false {
		t.Errorf("occurrences_truncated = %v", body["occurrences_truncated"])
	}
}

func TestCalendarListsRunsCreatedInTheRange(t *testing.T) {
	f := newRunFixture(t)
	now := time.Now().UTC().Truncate(time.Second)
	older := f.calendarRun(devEnvironment, "dev", now.Add(-3*24*time.Hour))
	newer := f.calendarRun(prodEnvironment, "prod", now.Add(-2*24*time.Hour))
	f.calendarRun(devEnvironment, "dev", now.Add(-40*24*time.Hour)) // before the range
	f.calendarRun(devEnvironment, "dev", now.Add(2*24*time.Hour))   // after the range

	body := f.calendar(now.Add(-7*24*time.Hour), now.Add(24*time.Hour), nil)
	runs := listOf(t, body, "runs")
	if got := idsOf(t, runs, "id"); !slices.Equal(got, []int64{older, newer}) {
		t.Fatalf("run ids = %v, want [%d %d] oldest first", got, older, newer)
	}
	run := runs[0].(map[string]any)
	if run["job_id"] != "release" || run["job_title"] != "release" || run["environment"] != devEnvironment || run["label"] != "dev" ||
		run["kind"] != "deploy" || run["state"] != "succeeded" || run["via"] != "web" || run["schedule_id"] != nil {
		t.Errorf("unexpected run %v", run)
	}
	if got := timeOf(t, run["created_at"]); !got.Equal(now.Add(-3 * 24 * time.Hour)) {
		t.Errorf("created_at = %v", run["created_at"])
	}
	// The calendar shows no failure detail, selection or inputs.
	wantKeys := []string{"created_at", "environment", "finished_at", "id", "job_id", "job_title", "kind", "label", "schedule_id", "started_at", "state", "via"}
	var keys []string
	for key := range run {
		keys = append(keys, key)
	}
	slices.Sort(keys)
	if !slices.Equal(keys, wantKeys) {
		t.Errorf("run keys = %v, want %v", keys, wantKeys)
	}
	if body["runs_truncated"] != false {
		t.Errorf("runs_truncated = %v", body["runs_truncated"])
	}
}

func TestCalendarMarksRunsTruncatedAndKeepsTheNewest(t *testing.T) {
	f := newRunFixture(t)
	base := time.Now().UTC().Truncate(time.Second).Add(-24 * time.Hour)
	const seeded = 501
	ids := make([]int64, 0, seeded)
	for i := range seeded {
		ids = append(ids, f.calendarRun(devEnvironment, "dev", base.Add(time.Duration(i)*time.Minute)))
	}

	body := f.calendar(base.Add(-time.Hour), base.Add(24*time.Hour), nil)
	if body["runs_truncated"] != true {
		t.Errorf("runs_truncated = %v, want true", body["runs_truncated"])
	}
	got := idsOf(t, listOf(t, body, "runs"), "id")
	if len(got) != 500 {
		t.Fatalf("got %d runs, want 500", len(got))
	}
	if slices.Contains(got, ids[0]) {
		t.Errorf("the oldest run %d is in the answer, want it dropped", ids[0])
	}
	if !slices.Equal(got, ids[1:]) {
		t.Errorf("run ids = %v, want the newest 500 oldest first %v", got, ids[1:])
	}
}

func TestCalendarFiltersByEnvironmentAndLabel(t *testing.T) {
	f := newRunFixture(t)
	token, _ := f.schedulers("noa")
	f.saved(token, "Dev evenings")
	prodBody := weeklyBody("Prod evenings")
	prodBody["environment"] = prodEnvironment
	f.expect(f.as(token, "POST", "/api/v1/schedules", prodBody), http.StatusCreated, "")
	now := time.Now().UTC().Truncate(time.Second)
	f.calendarFreeze(devEnvironment, now.Add(-time.Hour), now.Add(time.Hour), time.Time{})
	f.calendarFreeze(prodEnvironment, now.Add(-time.Hour), now.Add(time.Hour), time.Time{})
	f.calendarRun(devEnvironment, "dev", now.Add(-time.Hour))
	f.calendarRun(prodEnvironment, "prod", now.Add(-time.Hour))
	from, to := now.Add(-24*time.Hour), now.Add(8*24*time.Hour)

	environments := func(body map[string]any) map[string][]string {
		out := map[string][]string{}
		for _, key := range []string{"freezes", "occurrences", "runs"} {
			for _, item := range listOf(t, body, key) {
				out[key] = append(out[key], item.(map[string]any)["environment"].(string))
			}
		}
		return out
	}
	all := environments(f.calendar(from, to, nil))
	for _, key := range []string{"freezes", "runs"} {
		if len(all[key]) != 2 {
			t.Fatalf("unfiltered %s = %v, want both environments", key, all[key])
		}
	}
	if !slices.Contains(all["occurrences"], devEnvironment) || !slices.Contains(all["occurrences"], prodEnvironment) {
		t.Fatalf("unfiltered occurrences = %v, want both environments", all["occurrences"])
	}
	for name, c := range map[string]struct {
		extra url.Values
		want  string
	}{
		"environment": {url.Values{"environment": {prodEnvironment}}, prodEnvironment},
		"label":       {url.Values{"label": {"dev"}}, devEnvironment},
		"both":        {url.Values{"environment": {devEnvironment}, "label": {"dev"}}, devEnvironment},
	} {
		got := environments(f.calendar(from, to, c.extra))
		for _, key := range []string{"freezes", "occurrences", "runs"} {
			if len(got[key]) == 0 {
				t.Errorf("%s: %s is empty", name, key)
			}
			for _, environment := range got[key] {
				if environment != c.want {
					t.Errorf("%s: %s lists %q, want only %q", name, key, environment, c.want)
				}
			}
		}
	}
	// A label and an environment of different labels match nothing.
	none := f.calendar(from, to, url.Values{"environment": {prodEnvironment}, "label": {"dev"}})
	for _, key := range []string{"freezes", "occurrences", "runs"} {
		if list := listOf(t, none, key); len(list) != 0 {
			t.Errorf("mismatched filter: %s = %v, want empty", key, list)
		}
	}
}

// The calendar needs only view, like /freezes, /schedules and /runs: a person
// with no grants gets the same items as an admin, and so does a token limited
// to no grants at all (view is never refused to a token).
func TestCalendarIsOpenToEveryViewer(t *testing.T) {
	f := newRunFixture(t)
	token, _ := f.schedulers("noa")
	f.saved(token, "Weekday evenings")
	now := time.Now().UTC().Truncate(time.Second)
	f.calendarFreeze(prodEnvironment, now.Add(-time.Hour), now.Add(time.Hour), time.Time{})
	f.calendarRun(devEnvironment, "dev", now.Add(-time.Hour))
	path := calendarPath(now.Add(-24*time.Hour), now.Add(8*24*time.Hour), nil)

	_, adminRaw := f.doRaw("GET", path, f.adminToken, nil)
	viewerToken, viewerID := f.userWithID("viewer")
	limitedToken, _ := f.limitedToken(viewerID, true)
	for name, bearer := range map[string]string{"a viewer without grants": viewerToken, "a limited read-only token": limitedToken} {
		code, raw := f.doRaw("GET", path, bearer, nil)
		if code != http.StatusOK || string(raw) != string(adminRaw) {
			t.Errorf("%s: got %d %s, want 200 and the admin's answer %s", name, code, raw, adminRaw)
		}
		// The existing list endpoints let the same caller in.
		if code, _ := f.doRaw("GET", "/api/v1/freezes", bearer, nil); code != http.StatusOK {
			t.Errorf("%s: GET /freezes = %d, the calendar must not be more open than it", name, code)
		}
	}
	f.expect(f.send(sent{method: "GET", path: path}), http.StatusUnauthorized, "unauthorized")
}
