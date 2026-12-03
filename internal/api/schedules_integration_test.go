//go:build integration

package api

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/rcss-labs/yumdrake/internal/store"
)

// weeklyBody is a valid save request for the "release" job in the dev
// environment, every weekday at 20:00 Berlin time.
func weeklyBody(name string) map[string]any {
	return map[string]any{
		"name": name, "job": "release", "environment": devEnvironment,
		"selection": map[string]any{"g": map[string]any{"version": "1.0", "services": map[string]string{"s1": ""}}},
		"kind":      "weekly", "weekdays": []int{1, 2, 3, 4, 5}, "time": "20:00", "timezone": "Europe/Berlin",
	}
}

func onceBody(name string, at time.Time) map[string]any {
	b := weeklyBody(name)
	b["kind"], b["once_at"], b["time"] = "once", at.UTC().Format(time.RFC3339), ""
	delete(b, "weekdays")
	return b
}

func (f *runFixture) schedulers(name string) (token string, id int64) {
	f.t.Helper()
	return f.userWithID(name, store.Grant{Action: "manage_schedules"}, store.Grant{Action: "run"})
}

func (f *runFixture) as(token, method, path string, body any) *httptest.ResponseRecorder {
	f.t.Helper()
	return f.send(sent{method: method, path: path, bearer: token, body: body})
}

func (f *runFixture) saved(token, name string) map[string]any {
	f.t.Helper()
	rec := f.as(token, "POST", "/api/v1/schedules", weeklyBody(name))
	f.expect(rec, http.StatusCreated, "")
	return decodeObject(f.t, rec)
}

func messageOf(rec *httptest.ResponseRecorder) string {
	var body map[string]any
	_ = json.Unmarshal(rec.Body.Bytes(), &body)
	return errorMessage(body)
}

func idOf(body map[string]any) int64 { return int64(body["id"].(float64)) }

func schedulePath(body map[string]any, suffix string) string {
	return fmt.Sprintf("/api/v1/schedules/%d%s", idOf(body), suffix)
}

func TestCreateScheduleMakesTheCallerTheOwnerAndAudits(t *testing.T) {
	f := newRunFixture(t)
	token, userID := f.schedulers("noa")

	created := f.saved(token, "Weekday evenings")

	want := map[string]any{
		"name": "Weekday evenings", "job_id": "release", "job_title": "release", "environment": devEnvironment, "label": "dev",
		"kind": "weekly", "time": "20:00", "timezone": "Europe/Berlin", "when": "Mon-Fri 20:00 Europe/Berlin",
		"state": "active", "pause_reason": "", "owner_name": "noa", "can_manage": true, "once_at": nil, "last_firing": nil,
	}
	for key, value := range want {
		if !reflect.DeepEqual(created[key], value) {
			t.Errorf("%s = %#v, want %#v", key, created[key], value)
		}
	}
	if int64(created["owner_id"].(float64)) != userID || !reflect.DeepEqual(created["weekdays"], []any{1.0, 2.0, 3.0, 4.0, 5.0}) {
		t.Errorf("owner_id %v weekdays %v", created["owner_id"], created["weekdays"])
	}
	selection, _ := created["selection"].(map[string]any)
	if g, _ := selection["g"].(map[string]any); g["version"] != "1.0" {
		t.Errorf("selection = %v", created["selection"])
	}
	next, err := time.Parse(time.RFC3339, created["next_fire_at"].(string))
	if err != nil || !next.After(time.Now()) {
		t.Errorf("next_fire_at = %v (%v), want a future time", created["next_fire_at"], err)
	}
	if got := f.auditActions(); !slices.Contains(got, "schedule.create") {
		t.Errorf("audit = %v, want schedule.create", got)
	}

	// It shows in the list and in the detail, with its (no) firings as [].
	list := decodeObject(t, f.as(token, "GET", "/api/v1/schedules", nil))
	if rows, _ := list["schedules"].([]any); len(rows) != 1 {
		t.Errorf("list = %v", list)
	}
	detail := decodeObject(t, f.as(token, "GET", schedulePath(created, ""), nil))
	if firings, ok := detail["firings"].([]any); !ok || len(firings) != 0 {
		t.Errorf("firings = %#v, want []", detail["firings"])
	}
}

func TestScheduleListsAreNeverNullAndEveryoneCanSee(t *testing.T) {
	f := newRunFixture(t)
	plain := f.userWith("plain")
	rec := f.as(plain, "GET", "/api/v1/schedules", nil)
	f.expect(rec, http.StatusOK, "")
	if strings.TrimSpace(rec.Body.String()) != `{"schedules":[]}` {
		t.Errorf("empty list = %s, want {\"schedules\":[]}", rec.Body.String())
	}
	token, _ := f.schedulers("noa")
	once := f.as(token, "POST", "/api/v1/schedules", onceBody("Later", time.Now().Add(48*time.Hour)))
	f.expect(once, http.StatusCreated, "")
	body := decodeObject(t, once)
	if found := nullSlices(reflect.TypeFor[scheduleView](), once.Body.Bytes(), ""); len(found) > 0 {
		t.Errorf("one-off response has null lists: %v", found)
	}
	if !reflect.DeepEqual(body["weekdays"], []any{}) {
		t.Errorf("weekdays of a one-off = %#v, want []", body["weekdays"])
	}
	for _, path := range []string{"/api/v1/schedules", schedulePath(body, "")} {
		rec := f.as(plain, "GET", path, nil)
		f.expect(rec, http.StatusOK, "")
		into := reflect.TypeFor[scheduleListResponse]()
		if strings.Contains(path, "/schedules/") {
			into = reflect.TypeFor[scheduleDetailResponse]()
		}
		if found := nullSlices(into, rec.Body.Bytes(), ""); len(found) > 0 {
			t.Errorf("GET %s has null lists: %v", path, found)
		}
	}
	// A viewer without the permission sees it but may not manage it.
	if got := decodeObject(t, f.as(plain, "GET", schedulePath(body, ""), nil)); got["can_manage"] != false {
		t.Errorf("can_manage for a viewer = %v, want false", got["can_manage"])
	}
}

func TestScheduleListFilters(t *testing.T) {
	f := newRunFixture(t)
	noa, _ := f.schedulers("noa")
	dana, danaID := f.schedulers("dana")
	a := f.saved(noa, "a")
	body := weeklyBody("b")
	body["job"], body["environment"] = "hotfix", prodEnvironment
	rec := f.as(dana, "POST", "/api/v1/schedules", body)
	f.expect(rec, http.StatusCreated, "")
	b := decodeObject(t, rec)
	f.expect(f.as(noa, "POST", schedulePath(a, "/pause"), nil), http.StatusOK, "")

	for name, c := range map[string]struct {
		query string
		want  int64
	}{
		"job":                 {"job=hotfix", idOf(b)},
		"job by number":       {fmt.Sprintf("job=%d", f.otherJobID), idOf(b)},
		"environment":         {"environment=" + prodEnvironment, idOf(b)},
		"owner":               {fmt.Sprintf("owner=%d", danaID), idOf(b)},
		"state paused":        {"state=paused", idOf(a)},
		"state and owner":     {fmt.Sprintf("state=active&owner=%d", danaID), idOf(b)},
		"job and environment": {"job=release&environment=" + devEnvironment, idOf(a)},
	} {
		got := decodeObject(t, f.as(noa, "GET", "/api/v1/schedules?"+c.query, nil))
		rows, _ := got["schedules"].([]any)
		if len(rows) != 1 || idOf(rows[0].(map[string]any)) != c.want {
			t.Errorf("%s (%s): %v, want only schedule %d", name, c.query, got, c.want)
		}
	}
	got := decodeObject(t, f.as(noa, "GET", "/api/v1/schedules?state=done", nil))
	if rows, _ := got["schedules"].([]any); rows == nil || len(rows) != 0 {
		t.Errorf("no match = %v, want []", got)
	}
	f.expect(f.as(noa, "GET", "/api/v1/schedules?state=bogus", nil), http.StatusBadRequest, "invalid")
}

func TestScheduleRoutesCheckThePermissionAgainstTheTarget(t *testing.T) {
	f := newRunFixture(t)
	owner, _ := f.schedulers("owner")
	existing := f.saved(owner, "existing") // dev environment
	body := weeklyBody("prod one")
	body["environment"] = prodEnvironment
	prod := decodeObject(t, f.as(owner, "POST", "/api/v1/schedules", body))

	devManager, _ := f.userWithID("dev-manager",
		store.Grant{Action: "manage_schedules", Label: "dev"}, store.Grant{Action: "run", Label: "dev"})
	managerOnly, _ := f.userWithID("manager-only", store.Grant{Action: "manage_schedules", Label: "dev"})
	runnerOnly, _ := f.userWithID("runner-only", store.Grant{Action: "run", Label: "dev"})
	prodManager, _ := f.userWithID("prod-manager",
		store.Grant{Action: "manage_schedules", Label: "prod"}, store.Grant{Action: "run", Label: "prod"})

	cases := []struct {
		name, who, method, path string
		body                    any
		want                    int
	}{
		{"dev manager creates in dev", devManager, "POST", "/api/v1/schedules", weeklyBody("by dev manager"), http.StatusCreated},
		{"dev manager may not create in prod", devManager, "POST", "/api/v1/schedules", func() any { b := weeklyBody("x"); b["environment"] = prodEnvironment; return b }(), http.StatusForbidden},
		{"manage_schedules without run may not create", managerOnly, "POST", "/api/v1/schedules", weeklyBody("x"), http.StatusForbidden},
		{"run without manage_schedules may not create", runnerOnly, "POST", "/api/v1/schedules", weeklyBody("x"), http.StatusForbidden},
		{"dev manager may not edit a prod schedule", devManager, "PUT", schedulePath(prod, ""), func() any { b := weeklyBody("x"); b["environment"] = prodEnvironment; return b }(), http.StatusForbidden},
		{"dev manager may not take a prod schedule over by pointing it at dev", devManager, "PUT", schedulePath(prod, ""), weeklyBody("hijacked"), http.StatusForbidden},
		{"prod manager may not pause a dev schedule", prodManager, "POST", schedulePath(existing, "/pause"), nil, http.StatusForbidden},
		{"prod manager may not resume a dev schedule", prodManager, "POST", schedulePath(existing, "/resume"), nil, http.StatusForbidden},
		{"prod manager may not delete a dev schedule", prodManager, "DELETE", schedulePath(existing, ""), nil, http.StatusForbidden},
		{"run alone may not pause", runnerOnly, "POST", schedulePath(existing, "/pause"), nil, http.StatusForbidden},
		{"dev manager pauses a dev schedule", devManager, "POST", schedulePath(existing, "/pause"), nil, http.StatusOK},
		{"manage_schedules alone may resume (no run needed)", managerOnly, "POST", schedulePath(existing, "/resume"), nil, http.StatusOK},
		{"manage_schedules alone may pause (no run needed)", managerOnly, "POST", schedulePath(existing, "/pause"), nil, http.StatusOK},
		{"manage_schedules alone may delete", managerOnly, "DELETE", schedulePath(existing, ""), nil, http.StatusNoContent},
		{"unknown schedule", devManager, "POST", "/api/v1/schedules/999999/pause", nil, http.StatusNotFound},
	}
	for _, c := range cases {
		if rec := f.as(c.who, c.method, c.path, c.body); rec.Code != c.want {
			t.Errorf("%s: %s %s = %d (%s), want %d", c.name, c.method, c.path, rec.Code, failure(rec), c.want)
		}
	}
}

func TestSaveRefusalsExplainThemselves(t *testing.T) {
	f := newRunFixture(t)
	token, userID := f.schedulers("noa")
	mutate := func(change func(map[string]any)) map[string]any {
		b := weeklyBody("x")
		change(b)
		return b
	}
	cases := []struct {
		name    string
		body    map[string]any
		status  int
		message string
	}{
		{"unknown job", mutate(func(b map[string]any) { b["job"] = "nope" }), http.StatusUnprocessableEntity, "nope"},
		{"unknown environment", mutate(func(b map[string]any) { b["environment"] = "mars-01" }), http.StatusUnprocessableEntity, "mars-01"},
		{"selection with an unknown service", mutate(func(b map[string]any) {
			b["selection"] = map[string]any{"g": map[string]any{"version": "1.0", "services": map[string]string{"gone": ""}}}
		}), http.StatusUnprocessableEntity, "gone"},
		{"unknown time zone", mutate(func(b map[string]any) { b["timezone"] = "Mars/Olympus" }), http.StatusUnprocessableEntity, "time zone"},
		{"weekly without a weekday", mutate(func(b map[string]any) { b["weekdays"] = []int{} }), http.StatusUnprocessableEntity, "weekday"},
		{"bad time", mutate(func(b map[string]any) { b["time"] = "8pm" }), http.StatusUnprocessableEntity, "HH:MM"},
		{"one-off in the past", onceBody("x", time.Now().Add(-time.Hour)), http.StatusUnprocessableEntity, "future"},
		{"one-off too far ahead", onceBody("x", time.Now().Add(366*24*time.Hour)), http.StatusUnprocessableEntity, "365 days"},
		{"one-off without a time", mutate(func(b map[string]any) { b["kind"], b["once_at"] = "once", nil }), http.StatusUnprocessableEntity, "future"},
		{"empty name", mutate(func(b map[string]any) { b["name"] = "  " }), http.StatusBadRequest, "name"},
		{"name too long", mutate(func(b map[string]any) { b["name"] = strings.Repeat("n", 101) }), http.StatusBadRequest, "name"},
		{"unknown kind", mutate(func(b map[string]any) { b["kind"] = "monthly" }), http.StatusUnprocessableEntity, "once or weekly"},
	}
	for _, c := range cases {
		rec := f.as(token, "POST", "/api/v1/schedules", c.body)
		if rec.Code != c.status || !strings.Contains(messageOf(rec), c.message) {
			t.Errorf("%s: %d %q, want %d containing %q", c.name, rec.Code, messageOf(rec), c.status, c.message)
		}
	}
	if got := f.rowCount(`SELECT count(*) FROM schedules`); got != 0 {
		t.Errorf("%d schedules saved by refused requests", got)
	}

	// 50 per owner.
	for i := 0; i < 50; i++ {
		due := time.Now().Add(time.Hour)
		if _, err := store.CreateSchedule(context.Background(), f.pool, store.Schedule{
			Name: fmt.Sprintf("s%d", i), JobSourceID: f.jobID, Environment: devEnvironment, Selection: []byte(`{}`), Kind: "weekly",
			Weekdays: []int{1}, LocalTime: "10:00", Timezone: "UTC", State: "active", OwnerID: userID, NextFireAt: &due,
		}); err != nil {
			t.Fatalf("seed schedule: %v", err)
		}
	}
	rec := f.as(token, "POST", "/api/v1/schedules", weeklyBody("one too many"))
	if rec.Code != http.StatusUnprocessableEntity || messageOf(rec) != "you already own 50 schedules" {
		t.Errorf("51st schedule: %d %q", rec.Code, messageOf(rec))
	}
}

func TestAJobThatNeedsApprovalCannotBeScheduled(t *testing.T) {
	f := newRunFixture(t)
	token, _ := f.schedulers("noa")
	f.exec(`UPDATE job_sources SET last_good = jsonb_set(last_good, '{approval}', '{"labels":["dev"],"expires":0,"slack":"","line":0}') WHERE id = $1`, f.jobID)
	rec := f.as(token, "POST", "/api/v1/schedules", weeklyBody("x"))
	if rec.Code != http.StatusUnprocessableEntity || messageOf(rec) != "This job needs approval in "+devEnvironment+", so it cannot be scheduled." {
		t.Errorf("%d %q", rec.Code, messageOf(rec))
	}
	// The other label of the same job is fine.
	b := weeklyBody("prod")
	b["environment"] = prodEnvironment
	f.expect(f.as(token, "POST", "/api/v1/schedules", b), http.StatusCreated, "")
}

// Review Focus 5: a second person edits.
func TestEditingTakesOwnershipAndKeepsTheState(t *testing.T) {
	f := newRunFixture(t)
	noa, noaID := f.schedulers("noa")
	dana, danaID := f.schedulers("dana")
	created := f.saved(noa, "Nightly")
	f.expect(f.as(noa, "POST", schedulePath(created, "/pause"), nil), http.StatusOK, "")
	f.exec(`UPDATE schedules SET pause_reason = 'owner disabled' WHERE id = $1`, idOf(created))

	body := weeklyBody("Nightly, moved")
	body["time"] = "21:30"
	rec := f.as(dana, "PUT", schedulePath(created, ""), body)
	f.expect(rec, http.StatusOK, "")
	got := decodeObject(t, rec)
	if int64(got["owner_id"].(float64)) != danaID || got["owner_name"] != "dana" {
		t.Errorf("owner after the edit = %v %v, want dana (%d), not noa (%d)", got["owner_id"], got["owner_name"], danaID, noaID)
	}
	if got["state"] != "paused" || got["pause_reason"] != "" {
		t.Errorf("state %q pause_reason %q, want paused with the owner-disabled reason cleared", got["state"], got["pause_reason"])
	}
	if got["time"] != "21:30" || got["name"] != "Nightly, moved" {
		t.Errorf("edit not applied: %v", got)
	}
	var found bool
	for _, e := range f.auditEntries() {
		if e.Action != "schedule.update" {
			continue
		}
		found = true
		var detail map[string]any
		_ = json.Unmarshal(e.Detail, &detail)
		if detail["old_owner"] != "noa" || detail["new_owner"] != "dana" {
			t.Errorf("schedule.update detail = %v, want old_owner noa and new_owner dana", detail)
		}
		if e.ActorID == nil || *e.ActorID != danaID {
			t.Errorf("schedule.update actor = %v, want dana", e.ActorID)
		}
	}
	if !found {
		t.Errorf("no schedule.update audit entry: %v", f.auditActions())
	}
	// An active schedule stays active when edited.
	active := f.saved(noa, "Active")
	if got := decodeObject(t, f.as(dana, "PUT", schedulePath(active, ""), weeklyBody("Active"))); got["state"] != "active" {
		t.Errorf("an active schedule became %v after an edit", got["state"])
	}
}

func TestEditingAFinishedOneOffWithAFutureTimeMakesItActiveAgain(t *testing.T) {
	f := newRunFixture(t)
	token, _ := f.schedulers("noa")
	rec := f.as(token, "POST", "/api/v1/schedules", onceBody("Once", time.Now().Add(time.Hour)))
	f.expect(rec, http.StatusCreated, "")
	created := decodeObject(t, rec)
	f.exec(`UPDATE schedules SET state = 'done', next_fire_at = NULL WHERE id = $1`, idOf(created))

	later := time.Now().Add(72 * time.Hour).UTC().Truncate(time.Second)
	got := decodeObject(t, f.as(token, "PUT", schedulePath(created, ""), onceBody("Once", later)))
	if got["state"] != "active" || got["next_fire_at"] != later.Format(time.RFC3339) {
		t.Errorf("after editing a done one-off: state %v next %v, want active at %s", got["state"], got["next_fire_at"], later.Format(time.RFC3339))
	}
	// A past time is refused and leaves it done.
	f.exec(`UPDATE schedules SET state = 'done', next_fire_at = NULL WHERE id = $1`, idOf(created))
	f.expect(f.as(token, "PUT", schedulePath(created, ""), onceBody("Once", time.Now().Add(-time.Hour))), http.StatusUnprocessableEntity, "")
	if state := decodeObject(t, f.as(token, "GET", schedulePath(created, ""), nil))["state"]; state != "done" {
		t.Errorf("state after a refused edit = %v, want done", state)
	}
}

func TestPauseResumeAndDeleteDoNotChangeTheOwner(t *testing.T) {
	f := newRunFixture(t)
	noa, noaID := f.schedulers("noa")
	dana, _ := f.schedulers("dana")
	created := f.saved(noa, "Nightly")

	paused := decodeObject(t, f.as(dana, "POST", schedulePath(created, "/pause"), nil))
	if paused["state"] != "paused" || int64(paused["owner_id"].(float64)) != noaID {
		t.Errorf("after pause: %v %v", paused["state"], paused["owner_id"])
	}
	resumed := decodeObject(t, f.as(dana, "POST", schedulePath(created, "/resume"), nil))
	if resumed["state"] != "active" || int64(resumed["owner_id"].(float64)) != noaID || resumed["pause_reason"] != "" {
		t.Errorf("after resume: %v %v %v", resumed["state"], resumed["owner_id"], resumed["pause_reason"])
	}
	if next, err := time.Parse(time.RFC3339, resumed["next_fire_at"].(string)); err != nil || !next.After(time.Now()) {
		t.Errorf("next_fire_at after resume = %v, want a future time", resumed["next_fire_at"])
	}
	f.expect(f.as(dana, "DELETE", schedulePath(created, ""), nil), http.StatusNoContent, "")
	f.expect(f.as(dana, "GET", schedulePath(created, ""), nil), http.StatusNotFound, "not_found")
	for _, action := range []string{"schedule.pause", "schedule.resume", "schedule.delete"} {
		if !slices.Contains(f.auditActions(), action) {
			t.Errorf("audit lacks %s: %v", action, f.auditActions())
		}
	}
}

func TestResumingASchedulesWhoseOwnerIsDisabledIsRefused(t *testing.T) {
	f := newRunFixture(t)
	noa, noaID := f.schedulers("noa")
	dana, _ := f.schedulers("dana")
	created := f.saved(noa, "Nightly")
	f.expect(f.asAdmin("PATCH", fmt.Sprintf("/api/v1/admin/users/%d", noaID), map[string]any{"disabled": true}), http.StatusOK, "")

	rec := f.as(dana, "POST", schedulePath(created, "/resume"), nil)
	if rec.Code != http.StatusConflict || messageOf(rec) != "the owner is disabled; edit the schedule to take it over" {
		t.Errorf("resume = %d %q", rec.Code, messageOf(rec))
	}
	// Editing takes it over; Resume then works.
	f.expect(f.as(dana, "PUT", schedulePath(created, ""), weeklyBody("Nightly")), http.StatusOK, "")
	f.expect(f.as(dana, "POST", schedulePath(created, "/resume"), nil), http.StatusOK, "")
}

func TestDisablingAUserPausesOnlyTheirSchedulesAndEnablingDoesNotResume(t *testing.T) {
	f := newRunFixture(t)
	noa, noaID := f.schedulers("noa")
	dana, _ := f.schedulers("dana")
	mine1, mine2, theirs := f.saved(noa, "one"), f.saved(noa, "two"), f.saved(dana, "dana's")
	f.expect(f.as(noa, "POST", schedulePath(mine2, "/pause"), nil), http.StatusOK, "") // already paused by hand

	f.expect(f.asAdmin("PATCH", fmt.Sprintf("/api/v1/admin/users/%d", noaID), map[string]any{"disabled": true}), http.StatusOK, "")

	state := func(s map[string]any) (string, string) {
		got := decodeObject(t, f.as(dana, "GET", schedulePath(s, ""), nil))
		return got["state"].(string), got["pause_reason"].(string)
	}
	if st, reason := state(mine1); st != "paused" || reason != "owner disabled" {
		t.Errorf("owner's active schedule: %s %q, want paused with reason owner disabled", st, reason)
	}
	if st, reason := state(mine2); st != "paused" || reason != "" {
		t.Errorf("owner's schedule that was already paused: %s %q, want it left alone", st, reason)
	}
	if st, _ := state(theirs); st != "active" {
		t.Errorf("someone else's schedule is %s", st)
	}
	var pauses int
	for _, e := range f.auditEntries() {
		if e.Action != "schedule.pause" || e.ActorID != nil { // noa's own pause by hand has an actor
			continue
		}
		pauses++
		var detail map[string]any
		_ = json.Unmarshal(e.Detail, &detail)
		if detail["reason"] != "owner disabled" || e.TargetID != fmt.Sprint(idOf(mine1)) {
			t.Errorf("schedule.pause entry %+v detail %v, want a system entry for the one that was active, with reason owner disabled", e, detail)
		}
	}
	if pauses != 1 {
		t.Errorf("%d schedule.pause entries after disabling, want 1 (one per schedule paused by it)", pauses)
	}

	f.expect(f.asAdmin("PATCH", fmt.Sprintf("/api/v1/admin/users/%d", noaID), map[string]any{"disabled": false}), http.StatusOK, "")
	if st, _ := state(mine1); st != "paused" {
		t.Errorf("enabling the user resumed the schedule: %s", st)
	}
}

func TestARunStartedBySchedulePointsAtItAndNamesWhoItRanAs(t *testing.T) {
	f := newRunFixture(t)
	noa, noaID := f.schedulers("noa")
	dana, _ := f.schedulers("dana")
	created := f.saved(noa, "Nightly")
	runID := f.insertRun(seededRun{state: "queued", requestedBy: noaID})
	f.exec(`UPDATE runs SET via = 'schedule', schedule_id = $2 WHERE id = $1`, runID, idOf(created))

	// Dana edits the schedule and so owns it now; the old run still ran as noa.
	f.expect(f.as(dana, "PUT", schedulePath(created, ""), weeklyBody("Nightly")), http.StatusOK, "")

	run := decodeObject(t, f.as(noa, "GET", fmt.Sprintf("/api/v1/runs/%d", runID), nil))
	if run["via"] != "schedule" || run["schedule_name"] != "Nightly" || run["schedule_id"] != created["id"] {
		t.Errorf("run = via %v schedule %v/%v", run["via"], run["schedule_id"], run["schedule_name"])
	}
	if run["requested_by_name"] != "noa" {
		t.Errorf("requested_by_name = %v, want noa, who the run ran as, not the schedule's current owner", run["requested_by_name"])
	}
	if _, present := run["schedule_owner_name"]; present {
		t.Errorf("the run still carries schedule_owner_name, which names whoever owns the schedule now")
	}
	other := f.insertRun(seededRun{state: "queued"})
	plain := decodeObject(t, f.as(noa, "GET", fmt.Sprintf("/api/v1/runs/%d", other), nil))
	if plain["schedule_id"] != nil || plain["schedule_name"] != "" {
		t.Errorf("an ordinary run carries schedule fields: %v %v", plain["schedule_id"], plain["schedule_name"])
	}
}

func TestScheduleDetailShowsTheLastFiringsNewestFirst(t *testing.T) {
	f := newRunFixture(t)
	token, _ := f.schedulers("noa")
	created := f.saved(token, "Nightly")
	for i := 0; i < 55; i++ {
		at := time.Now().Add(time.Duration(i-100) * time.Minute)
		if err := store.RecordFiring(context.Background(), f.pool, store.ScheduleFiring{
			ScheduleID: idOf(created), DueAt: at, FiredAt: at, Outcome: "missed", Reason: fmt.Sprintf("r%d", i),
		}); err != nil {
			t.Fatalf("RecordFiring: %v", err)
		}
	}
	detail := decodeObject(t, f.as(token, "GET", schedulePath(created, ""), nil))
	firings, _ := detail["firings"].([]any)
	if len(firings) != 50 {
		t.Fatalf("%d firings, want the last 50", len(firings))
	}
	if first := firings[0].(map[string]any); first["reason"] != "r54" || first["outcome"] != "missed" {
		t.Errorf("first firing = %v, want the newest", first)
	}
	last, _ := detail["last_firing"].(map[string]any)
	if last["reason"] != "r54" {
		t.Errorf("last_firing = %v", last)
	}
	for _, key := range []string{"outcome", "reason", "fired_at", "run_id"} {
		if _, ok := last[key]; !ok {
			t.Errorf("last_firing lacks %q: %v", key, last)
		}
	}
}

// An edit decides the new state from the schedule as it is when the edit
// commits, so a pause made after the handler first read it is not undone.
func TestAnEditDoesNotUndoAPauseMadeWhileItWaited(t *testing.T) {
	f := newRunFixture(t)
	token, _ := f.schedulers("noa")
	created := f.saved(token, "Nightly")
	id := idOf(created)
	ctx := context.Background()

	// Another request holds the schedule's row, as a pause does while it writes.
	tx, err := f.pool.Begin(ctx)
	if err != nil {
		t.Fatalf("begin: %v", err)
	}
	defer func() { _ = tx.Rollback(ctx) }()
	if _, err := store.LockScheduleForUpdate(ctx, tx, id); err != nil {
		t.Fatalf("LockScheduleForUpdate: %v", err)
	}

	done := make(chan *httptest.ResponseRecorder, 1)
	go func() { done <- f.as(token, "PUT", schedulePath(created, ""), weeklyBody("Nightly, edited")) }()

	waiting := false
	for deadline := time.Now().Add(5 * time.Second); time.Now().Before(deadline) && !waiting; time.Sleep(20 * time.Millisecond) {
		if err := f.pool.QueryRow(ctx, `SELECT EXISTS (SELECT 1 FROM pg_stat_activity WHERE wait_event_type = 'Lock' AND query LIKE '%FROM schedules s%FOR UPDATE%')`).Scan(&waiting); err != nil {
			t.Fatalf("pg_locks: %v", err)
		}
	}
	if !waiting {
		t.Fatalf("the edit did not wait for the schedule's row, so it decides its state from a stale read")
	}
	if err := store.SetScheduleState(ctx, tx, id, "paused", ""); err != nil {
		t.Fatalf("pause: %v", err)
	}
	if err := tx.Commit(ctx); err != nil {
		t.Fatalf("commit: %v", err)
	}

	rec := <-done
	f.expect(rec, http.StatusOK, "")
	if got := decodeObject(t, rec); got["state"] != "paused" {
		t.Errorf("state after an edit that raced a pause = %v, want paused", got["state"])
	}
}

// A resume decides from the schedule and its owner as they are when it
// commits: an owner disabled while it waited still keeps the schedule paused.
func TestAResumeDoesNotActivateAScheduleWhoseOwnerWasDisabledWhileItWaited(t *testing.T) {
	f := newRunFixture(t)
	owner, ownerID := f.schedulers("noa")
	manager, _ := f.schedulers("dana")
	created := f.saved(owner, "Nightly")
	id := idOf(created)
	f.expect(f.as(owner, "POST", schedulePath(created, "/pause"), nil), http.StatusOK, "")
	ctx := context.Background()

	tx, err := f.pool.Begin(ctx)
	if err != nil {
		t.Fatalf("begin: %v", err)
	}
	defer func() { _ = tx.Rollback(ctx) }()
	if _, err := store.LockScheduleForUpdate(ctx, tx, id); err != nil {
		t.Fatalf("LockScheduleForUpdate: %v", err)
	}
	done := make(chan *httptest.ResponseRecorder, 1)
	go func() { done <- f.as(manager, "POST", schedulePath(created, "/resume"), nil) }()

	waiting := false
	for deadline := time.Now().Add(5 * time.Second); time.Now().Before(deadline) && !waiting; time.Sleep(20 * time.Millisecond) {
		if err := f.pool.QueryRow(ctx, `SELECT EXISTS (SELECT 1 FROM pg_stat_activity WHERE wait_event_type = 'Lock' AND query LIKE '%FROM schedules s%FOR UPDATE%')`).Scan(&waiting); err != nil {
			t.Fatalf("pg_stat_activity: %v", err)
		}
	}
	if !waiting {
		t.Fatalf("the resume did not wait for the schedule's row, so it decides from a stale read")
	}
	if err := store.SetDisabled(ctx, tx, ownerID, true); err != nil {
		t.Fatalf("SetDisabled: %v", err)
	}
	if err := tx.Commit(ctx); err != nil {
		t.Fatalf("commit: %v", err)
	}

	rec := <-done
	f.expect(rec, http.StatusConflict, "")
	var state string
	if err := f.pool.QueryRow(ctx, "SELECT state FROM schedules WHERE id = $1", id).Scan(&state); err != nil || state != "paused" {
		t.Errorf("state = %q (%v), want paused", state, err)
	}
}
