//go:build integration

package api

import (
	"context"
	"fmt"
	"net/http"
	"testing"
	"time"

	"github.com/rcss-labs/yumdrake/internal/auth"
	"github.com/rcss-labs/yumdrake/internal/changewindow"
	"github.com/rcss-labs/yumdrake/internal/manifest"
	"github.com/rcss-labs/yumdrake/internal/store"
)

// windowDates are the instants the tests use, on the next Monday and Tuesday.
// The handler's clock is fixed, but tokens expire on the real clock, so the
// dates must sit near the present.
type windowDates struct {
	closed, open, nextOpens time.Time
}

// nextWeekDates returns a Monday 12:00 UTC (outside a Tue-Thu window), the
// Tuesday 10:00 UTC after it (inside), and the window's opening that morning
// at 09:00 Berlin wall-clock time.
func nextWeekDates() windowDates {
	berlin, err := time.LoadLocation("Europe/Berlin")
	if err != nil {
		panic(err)
	}
	today := time.Now().UTC()
	daysToMonday := (int(time.Monday) - int(today.Weekday()) + 7) % 7
	if daysToMonday == 0 {
		daysToMonday = 7
	}
	monday := time.Date(today.Year(), today.Month(), today.Day()+daysToMonday, 12, 0, 0, 0, time.UTC)
	tuesday := monday.AddDate(0, 0, 1)
	return windowDates{
		closed:    monday,
		open:      time.Date(tuesday.Year(), tuesday.Month(), tuesday.Day(), 10, 0, 0, 0, time.UTC),
		nextOpens: time.Date(tuesday.Year(), tuesday.Month(), tuesday.Day(), 9, 0, 0, 0, berlin).UTC(),
	}
}

// windowDescription is how the Tue-Thu window of addDevWindow reads.
const windowDescription = "Tue-Thu 09:00-16:00 Europe/Berlin"

// setNow makes the server's clock read at. The admin token is minted at that
// instant too: tokens expire on the server's clock, so one minted in real time
// would be expired already.
func (f *runFixture) setNow(at time.Time) {
	f.t.Helper()
	f.rebuild(func(d *Deps) { d.Now = func() time.Time { return at } })
	token, _, err := auth.NewToken(context.Background(), f.pool, f.admin.ID, "test", time.Hour, at, store.TokenPermissions{FullAccess: true})
	if err != nil {
		f.t.Fatalf("NewToken: %v", err)
	}
	f.adminToken = token
}

// addDevWindow stores a Tue-Thu window for the dev environment.
func (f *runFixture) addDevWindow() changewindow.Window {
	f.t.Helper()
	w, err := store.CreateChangeWindow(context.Background(), f.pool, changewindow.Window{
		Name: "Release days", Environment: devEnvironment,
		Weekdays: []time.Weekday{time.Tuesday, time.Wednesday, time.Thursday},
		Start:    "09:00", End: "16:00", Timezone: "Europe/Berlin", Enabled: true, CreatedBy: f.admin.ID,
	})
	if err != nil {
		f.t.Fatalf("CreateChangeWindow: %v", err)
	}
	return w
}

// windowOf returns the change_window object of a run detail or plan body.
func windowOf(t *testing.T, body map[string]any) map[string]any {
	t.Helper()
	w, ok := body["change_window"].(map[string]any)
	if !ok {
		t.Fatalf("change_window = %v, want an object", body["change_window"])
	}
	return w
}

func TestRunDetailShowsChangeWindowStatus(t *testing.T) {
	f := newRunFixture(t)
	dates := nextWeekDates()
	f.setNow(dates.closed)
	id := f.newRun(f.jobID, devEnvironment, "s1")

	_, detail := f.get(f.adminToken, runPath(id, ""))
	w := windowOf(t, detail)
	if w["governed"] != false || w["open"] != true || w["next_opens_at"] != nil {
		t.Errorf("ungoverned status = %v, want governed false, open true, next_opens_at null", w)
	}
	if list, ok := w["windows"].([]any); !ok || len(list) != 0 {
		t.Errorf("ungoverned windows = %v, want an empty list", w["windows"])
	}
	if detail["emergency_start"] != nil {
		t.Errorf("emergency_start = %v, want null", detail["emergency_start"])
	}

	window := f.addDevWindow()
	_, detail = f.get(f.adminToken, runPath(id, ""))
	w = windowOf(t, detail)
	if w["governed"] != true || w["open"] != false || w["next_opens_at"] != dates.nextOpens.Format(time.RFC3339) {
		t.Errorf("closed status = %v, want governed, closed, next opens %s", w, dates.nextOpens.Format(time.RFC3339))
	}
	refs, ok := w["windows"].([]any)
	if !ok || len(refs) != 1 {
		t.Fatalf("windows = %v, want one window", w["windows"])
	}
	ref := refs[0].(map[string]any)
	if ref["id"] != float64(window.ID) || ref["name"] != "Release days" || ref["description"] != windowDescription {
		t.Errorf("window ref = %v, want id %d, name, and description %q", ref, window.ID, windowDescription)
	}

	f.setNow(dates.open)
	_, detail = f.get(f.adminToken, runPath(id, ""))
	if w = windowOf(t, detail); w["governed"] != true || w["open"] != true || w["open_by_emergency_start"] != false || w["next_opens_at"] != nil {
		t.Errorf("open status = %v, want governed and open (not by an emergency start) with no next opening", w)
	}
}

func TestPlanShowsWhenTheNextWindowOpens(t *testing.T) {
	f := newRunFixture(t)
	dates := nextWeekDates()
	f.setNow(dates.closed)
	id := f.newRun(f.jobID, devEnvironment, "s1")
	f.storePlan(id, manifest.Manifest{
		RunID: id, Environment: devEnvironment, Label: "dev", AWSAccount: "111122223333",
		Services: []manifest.Service{{Name: "s1", Group: "g", Version: "1.0"}}, Checks: []manifest.Check{},
	})
	f.addDevWindow()

	_, detail := f.get(f.adminToken, runPath(id, ""))
	code, plan := f.get(f.adminToken, runPath(id, "/plan"))
	if code != http.StatusOK {
		t.Fatalf("GET plan = %d", code)
	}
	planWindow := windowOf(t, plan)
	if planWindow["next_opens_at"] != dates.nextOpens.Format(time.RFC3339) || planWindow["next_opens_at"] != windowOf(t, detail)["next_opens_at"] {
		t.Errorf("plan next_opens_at = %v, run detail = %v, want both %s", planWindow["next_opens_at"], windowOf(t, detail)["next_opens_at"], dates.nextOpens.Format(time.RFC3339))
	}
	if planWindow["governed"] != true || planWindow["open"] != false {
		t.Errorf("plan change_window = %v, want governed and closed", planWindow)
	}
}

func TestConfirmedEmergencyStartOpensTheStatus(t *testing.T) {
	f := newRunFixture(t)
	dates := nextWeekDates()
	f.setNow(dates.closed)
	id := f.newRun(f.jobID, devEnvironment, "s1")
	f.addDevWindow()
	ctx := context.Background()
	if _, err := store.RequestEmergencyStart(ctx, f.pool, store.EmergencyStart{
		RunID: id, RequestedBy: f.admin.ID, Reason: "customer outage", RequestedAt: dates.closed,
	}); err != nil {
		t.Fatalf("RequestEmergencyStart: %v", err)
	}

	_, detail := f.get(f.adminToken, runPath(id, ""))
	if w := windowOf(t, detail); w["open"] != false || w["open_by_emergency_start"] != false || w["next_opens_at"] != dates.nextOpens.Format(time.RFC3339) {
		t.Errorf("requested status = %v, want still closed", w)
	}
	emergency, ok := detail["emergency_start"].(map[string]any)
	if !ok {
		t.Fatalf("emergency_start = %v, want an object", detail["emergency_start"])
	}
	wantRequested := map[string]any{
		"reason": "customer outage", "requested_by_name": f.admin.Name,
		"requested_at": dates.closed.Format(time.RFC3339), "confirmed_by_name": "", "confirmed_at": nil,
	}
	for key, want := range wantRequested {
		if emergency[key] != want {
			t.Errorf("emergency_start %s = %v, want %v", key, emergency[key], want)
		}
	}

	second := f.newUser("second approver")
	if _, err := store.ConfirmEmergencyStart(ctx, f.pool, id, second.ID, dates.closed.Add(time.Minute)); err != nil {
		t.Fatalf("ConfirmEmergencyStart: %v", err)
	}
	_, detail = f.get(f.adminToken, runPath(id, ""))
	if w := windowOf(t, detail); w["open"] != true || w["open_by_emergency_start"] != true || w["next_opens_at"] != nil {
		t.Errorf("confirmed status = %v, want open by the emergency start with no next opening", w)
	}
	emergency = detail["emergency_start"].(map[string]any)
	if emergency["confirmed_by_name"] != second.Name || emergency["confirmed_at"] == nil {
		t.Errorf("confirmed emergency_start = %v, want confirmed by %q", emergency, second.Name)
	}
}

func TestRestoreHasNoChangeWindowStatus(t *testing.T) {
	f := newRunFixture(t)
	f.setNow(nextWeekDates().closed)
	f.addDevWindow()
	source := f.finishedRun("failed")
	body := f.mustDo("POST", runPath(source, "/restore"), map[string]any{"services": []string{}}, http.StatusCreated)
	restore := int64(body["id"].(float64))
	if restore == source {
		t.Fatalf("restore run %d is the source run", restore)
	}

	_, detail := f.get(f.adminToken, runPath(restore, ""))
	if detail["kind"] != "restore" {
		t.Fatalf("kind = %v, want restore", detail["kind"])
	}
	if detail["change_window"] != nil {
		t.Errorf("restore change_window = %v, want null", detail["change_window"])
	}
}

// A run whose own environment has no window is governed by the window of the
// foreign account it changes, as the gate holds it.
func TestRunHeldOnlyByAForeignAccountWindowShowsGovernedAndClosed(t *testing.T) {
	f := newRunFixture(t)
	dates := nextWeekDates()
	f.setNow(dates.closed)
	jobID := f.addForeignJob()
	if _, err := store.CreateChangeWindow(context.Background(), f.pool, changewindow.Window{
		Name: "Prod release", Environment: prodEnvironment,
		Weekdays: []time.Weekday{time.Tuesday, time.Wednesday, time.Thursday},
		Start:    "09:00", End: "16:00", Timezone: "Europe/Berlin", Enabled: true, CreatedBy: f.admin.ID,
	}); err != nil {
		t.Fatalf("CreateChangeWindow: %v", err)
	}
	code, created := f.post(f.adminToken, fmt.Sprintf("/api/v1/jobs/%d/runs", jobID), selectionBody(devEnvironment, false, "s1"))
	if code != http.StatusCreated {
		t.Fatalf("create run = %d %v", code, created)
	}
	id := int64(created["id"].(float64))

	_, detail := f.get(f.adminToken, runPath(id, ""))
	w := windowOf(t, detail)
	if w["governed"] != true || w["open"] != false || w["next_opens_at"] != dates.nextOpens.Format(time.RFC3339) {
		t.Errorf("status = %v, want governed, closed, next opening %s", w, dates.nextOpens.Format(time.RFC3339))
	}
	if refs, _ := w["windows"].([]any); len(refs) != 1 {
		t.Errorf("windows = %v, want the foreign account's window", w["windows"])
	}
}
