//go:build integration

package api

import (
	"context"
	"net/url"
	"testing"
	"time"

	"github.com/rcss-labs/yumdrake/internal/changewindow"
	"github.com/rcss-labs/yumdrake/internal/store"
)

func (f *runFixture) createChangeWindow(w changewindow.Window) {
	f.t.Helper()
	w.CreatedBy = f.admin.ID
	if _, err := store.CreateChangeWindow(context.Background(), f.pool, w); err != nil {
		f.t.Fatalf("CreateChangeWindow: %v", err)
	}
}

func TestCalendarShowsChangeWindowBands(t *testing.T) {
	f := newRunFixture(t)
	from := time.Date(2026, 12, 14, 0, 0, 0, 0, time.UTC)
	to := from.AddDate(0, 0, 7)
	// devEnvironment has label dev; prodEnvironment has label prod.
	f.createChangeWindow(changewindow.Window{
		Name: "Tue-Thu daytime", Environment: devEnvironment, Enabled: true,
		Weekdays: []time.Weekday{time.Tuesday, time.Wednesday, time.Thursday},
		Start:    "09:00", End: "16:00", Timezone: "Europe/Berlin",
	})
	bands := func(extra url.Values) []any {
		return listOf(t, f.calendar(from, to, extra), "change_windows")
	}

	all := bands(nil)
	wantStarts := []string{"2026-12-15T08:00:00Z", "2026-12-16T08:00:00Z", "2026-12-17T08:00:00Z"}
	if len(all) != len(wantStarts) {
		t.Fatalf("bands = %v, want %d", all, len(wantStarts))
	}
	for i, want := range wantStarts {
		band := all[i].(map[string]any)
		if band["starts_at"] != want || band["ends_at"] != want[:11]+"15:00:00Z" {
			t.Errorf("band %d = %v, want %s to 15:00Z", i, band, want)
		}
		if band["name"] != "Tue-Thu daytime" || band["environment"] != devEnvironment || band["description"] != "Tue-Thu 09:00-16:00 Europe/Berlin" {
			t.Errorf("band %d fields = %v", i, band)
		}
	}

	f.createChangeWindow(changewindow.Window{
		Name: "Paused", Environment: devEnvironment, Enabled: false,
		Weekdays: []time.Weekday{0, 1, 2, 3, 4, 5, 6}, Start: "00:00", End: "24:00", Timezone: "UTC",
	})
	if got := bands(nil); len(got) != len(wantStarts) {
		t.Errorf("a disabled window added bands: %v", got)
	}
	if got := bands(url.Values{"environment": {prodEnvironment}}); len(got) != 0 {
		t.Errorf("filtering by another environment = %v, want none", got)
	}
	if got := bands(url.Values{"label": {"dev"}}); len(got) != len(wantStarts) {
		t.Errorf("filtering by the environment's label = %v, want %d bands", got, len(wantStarts))
	}

	f.createChangeWindow(changewindow.Window{
		Name: "Prod Monday", Label: "prod", Enabled: true,
		Weekdays: []time.Weekday{time.Monday}, Start: "10:00", End: "11:00", Timezone: "UTC",
	})
	for _, extra := range []url.Values{{"environment": {prodEnvironment}}, {"label": {"prod"}}} {
		got := bands(extra)
		if len(got) != 1 {
			t.Fatalf("filter %v: bands = %v, want the label window", extra, got)
		}
		band := got[0].(map[string]any)
		if band["starts_at"] != "2026-12-14T10:00:00Z" || band["label"] != "prod" {
			t.Errorf("filter %v: band = %v", extra, band)
		}
	}
}
