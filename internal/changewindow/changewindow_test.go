package changewindow

import (
	"strings"
	"testing"
	"time"
)

func at(t *testing.T, s string) time.Time {
	t.Helper()
	parsed, err := time.Parse(time.RFC3339, s)
	if err != nil {
		t.Fatal(err)
	}
	return parsed
}

// prodHours is Tuesday to Thursday 09:00-16:00 in Berlin.
func prodHours() Window {
	return Window{ID: 1, Name: "Prod hours", Environment: "prod", Weekdays: []time.Weekday{time.Tuesday, time.Wednesday, time.Thursday},
		Start: "09:00", End: "16:00", Timezone: "Europe/Berlin", Enabled: true}
}

func TestOpenAtFollowsTheWallClockInWinterAndSummer(t *testing.T) {
	w := prodHours()
	cases := []struct {
		at   string
		open bool
	}{
		{"2026-12-15T07:59:00Z", false}, // Tue 08:59 CET
		{"2026-12-15T08:00:00Z", true},  // Tue 09:00 CET
		{"2026-12-15T14:59:00Z", true},  // Tue 15:59 CET
		{"2026-12-15T15:00:00Z", false}, // Tue 16:00 CET: end is excluded
		{"2026-12-14T10:00:00Z", false}, // Monday
		{"2026-07-14T06:59:00Z", false}, // Tue 08:59 CEST
		{"2026-07-14T07:00:00Z", true},  // Tue 09:00 CEST
		{"2026-07-14T13:59:00Z", true},  // Tue 15:59 CEST
		{"2026-07-14T14:00:00Z", false}, // Tue 16:00 CEST
	}
	for _, c := range cases {
		if got := w.OpenAt(at(t, c.at)); got != c.open {
			t.Errorf("OpenAt(%s) = %v, want %v", c.at, got, c.open)
		}
	}
}

func TestNextOpen(t *testing.T) {
	w := prodHours()
	cases := []struct{ from, want string }{
		{"2026-12-15T10:00:00Z", "2026-12-15T10:00:00Z"}, // open now
		{"2026-12-17T15:30:00Z", "2026-12-22T08:00:00Z"}, // after Thursday's close: next Tuesday
		{"2026-12-15T05:00:00Z", "2026-12-15T08:00:00Z"}, // before Tuesday's open
		{"2026-03-27T12:00:00Z", "2026-03-31T07:00:00Z"}, // across the spring change on 29 March
		{"2026-10-23T12:00:00Z", "2026-10-27T08:00:00Z"}, // across the autumn change on 25 October
	}
	for _, c := range cases {
		got, ok := w.NextOpen(at(t, c.from))
		if !ok || !got.Equal(at(t, c.want)) {
			t.Errorf("NextOpen(%s) = %s, %v; want %s", c.from, got, ok, c.want)
		}
	}
}

func TestIntervalsStartWhenTheClockSkipsTheStart(t *testing.T) {
	// 29 March 2026: Berlin clocks jump from 02:00 to 03:00.
	w := Window{Name: "w", Label: "prod", Weekdays: []time.Weekday{time.Sunday}, Start: "02:30", End: "04:00", Timezone: "Europe/Berlin", Enabled: true}
	got := w.Intervals(at(t, "2026-03-28T00:00:00Z"), at(t, "2026-03-30T00:00:00Z"))
	if len(got) != 1 || !got[0].Start.Equal(at(t, "2026-03-29T01:00:00Z")) || !got[0].End.Equal(at(t, "2026-03-29T02:00:00Z")) {
		t.Fatalf("Intervals = %v; want one span 01:00Z-02:00Z", got)
	}
	if !w.OpenAt(at(t, "2026-03-29T01:30:00Z")) {
		t.Error("OpenAt(03:30 CEST) = false, want true")
	}
}

func TestIntervalsEndAtMidnightAndClipToTheRange(t *testing.T) {
	w := Window{Name: "late", Environment: "prod", Weekdays: []time.Weekday{time.Friday}, Start: "22:00", End: "24:00", Timezone: "UTC", Enabled: true}
	got := w.Intervals(at(t, "2026-12-18T23:00:00Z"), at(t, "2026-12-26T23:30:00Z"))
	want := []Interval{
		{at(t, "2026-12-18T23:00:00Z"), at(t, "2026-12-19T00:00:00Z")},
		{at(t, "2026-12-25T22:00:00Z"), at(t, "2026-12-26T00:00:00Z")},
	}
	if len(got) != len(want) {
		t.Fatalf("Intervals = %v; want %v", got, want)
	}
	for i := range want {
		if !got[i].Start.Equal(want[i].Start) || !got[i].End.Equal(want[i].End) {
			t.Errorf("span %d = %v; want %v", i, got[i], want[i])
		}
	}
	if !w.OpenAt(at(t, "2026-12-18T23:59:00Z")) || w.OpenAt(at(t, "2026-12-19T00:00:00Z")) {
		t.Error("a window ending 24:00 is open until midnight and closed at it")
	}
}

func TestEvaluateUnitesTheWindowsThatApply(t *testing.T) {
	tue := prodHours()
	weekend := Window{ID: 2, Name: "Weekend", Label: "production", Weekdays: []time.Weekday{time.Saturday}, Start: "10:00", End: "12:00", Timezone: "UTC", Enabled: true}
	off := Window{ID: 3, Name: "Off", Environment: "prod", Weekdays: []time.Weekday{time.Monday}, Start: "00:00", End: "24:00", Timezone: "UTC", Enabled: false}
	other := Window{ID: 4, Name: "Staging", Environment: "staging", Weekdays: []time.Weekday{time.Monday}, Start: "00:00", End: "24:00", Timezone: "UTC", Enabled: true}
	all := []Window{tue, weekend, off, other}

	if st := Evaluate(all, "dev", "development", at(t, "2026-12-14T10:00:00Z")); st.Governed || !st.Open || Reason(st) != "" {
		t.Errorf("no window applies: %+v, reason %q; want open and not governed", st, Reason(st))
	}
	st := Evaluate(all, "prod", "production", at(t, "2026-12-14T10:00:00Z")) // Monday: the disabled window does not count
	if !st.Governed || st.Open || len(st.Windows) != 2 {
		t.Fatalf("Monday: %+v; want governed, closed, two windows", st)
	}
	if !st.NextOpensAt.Equal(at(t, "2026-12-15T08:00:00Z")) {
		t.Errorf("NextOpensAt = %s; want Tuesday 08:00Z", st.NextOpensAt)
	}
	if got, want := Reason(st), "outside change window: Prod hours, Weekend; next opens 2026-12-15 08:00 UTC"; got != want {
		t.Errorf("Reason = %q; want %q", got, want)
	}
	if st := Evaluate(all, "prod", "production", at(t, "2026-12-19T11:00:00Z")); !st.Open || !st.NextOpensAt.IsZero() {
		t.Errorf("Saturday 11:00: %+v; want open through the label window", st)
	}
}

func TestReasonWithoutAnOpening(t *testing.T) {
	st := Status{Governed: true, Windows: []Window{{Name: "Broken"}}}
	if got := Reason(st); !strings.HasPrefix(got, ReasonPrefix+": Broken") || !strings.HasSuffix(got, "no window opens in the next 7 days") {
		t.Errorf("Reason = %q", got)
	}
}

func TestValidate(t *testing.T) {
	ok := prodHours()
	if err := ok.Validate(); err != nil {
		t.Fatalf("a good window: %v", err)
	}
	cases := map[string]func(w *Window){
		"empty name":          func(w *Window) { w.Name = " " },
		"long name":           func(w *Window) { w.Name = strings.Repeat("x", 101) },
		"no scope":            func(w *Window) { w.Environment = "" },
		"both scopes":         func(w *Window) { w.Label = "production" },
		"no weekday":          func(w *Window) { w.Weekdays = nil },
		"weekday out of week": func(w *Window) { w.Weekdays = []time.Weekday{7} },
		"weekday twice":       func(w *Window) { w.Weekdays = []time.Weekday{time.Monday, time.Monday} },
		"bad start":           func(w *Window) { w.Start = "9:00" },
		"start 24:00":         func(w *Window) { w.Start = "24:00" },
		"bad end":             func(w *Window) { w.End = "24:30" },
		"end before start":    func(w *Window) { w.Start, w.End = "16:00", "09:00" },
		"end equals start":    func(w *Window) { w.End = "09:00" },
		"unknown zone":        func(w *Window) { w.Timezone = "Mars/Olympus" },
		"local zone":          func(w *Window) { w.Timezone = "Local" },
	}
	for name, mutate := range cases {
		w := prodHours()
		mutate(&w)
		if err := w.Validate(); err == nil {
			t.Errorf("%s: Validate passed", name)
		}
	}
}

func TestDescribe(t *testing.T) {
	if got := Describe(prodHours()); got != "Tue-Thu 09:00-16:00 Europe/Berlin" {
		t.Errorf("Describe = %q", got)
	}
}
