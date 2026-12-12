// Package changewindow does the time arithmetic for change windows: whether a
// window is open at an instant, when it opens next, and its open spans in a
// range. A window is wall-clock time in an IANA time zone, so it follows
// daylight saving: 09:00-16:00 Europe/Berlin is 08:00-15:00 UTC in winter and
// 07:00-14:00 UTC in summer. It has no database and no clock of its own.
package changewindow

import (
	"errors"
	"fmt"
	"regexp"
	"sort"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/rcss-labs/yumdrake/internal/schedule"
)

// ReasonPrefix starts the wait reason of a run held back by its change windows.
const ReasonPrefix = "outside change window"

// lookAhead is how far NextOpen and Evaluate search. A window open on at least
// one weekday opens within a week; a day more covers a start that daylight
// saving moves.
const lookAhead = 8 * 24 * time.Hour

var (
	startPattern = regexp.MustCompile(`^([01][0-9]|2[0-3]):([0-5][0-9])$`)
	endPattern   = regexp.MustCompile(`^(([01][0-9]|2[0-3]):([0-5][0-9])|24:00)$`)
)

// Window is one recurring change window. Exactly one of Environment and Label
// names what it applies to. Start and End are HH:MM in Timezone; End may be
// 24:00 (midnight at the end of the day) and is after Start, so a window never
// crosses midnight: use two windows for that.
type Window struct {
	ID          int64
	Name        string
	Environment string
	Label       string
	Weekdays    []time.Weekday
	Start, End  string
	Timezone    string
	Enabled     bool
	CreatedBy   int64
	CreatedAt   time.Time
	UpdatedAt   time.Time
}

// Interval is one open span, [Start, End), in UTC.
type Interval struct {
	Start, End time.Time
}

// Validate returns an error worded for the person who set the window when it
// cannot be saved. The caller checks that the environment exists and that the
// label is a valid label.
func (w Window) Validate() error {
	name := strings.TrimSpace(w.Name)
	if name == "" || utf8.RuneCountInString(name) > 100 {
		return errors.New("name must be 1 to 100 characters")
	}
	if (w.Environment == "") == (w.Label == "") {
		return errors.New("a change window names either an environment or a label")
	}
	if len(w.Weekdays) == 0 {
		return errors.New("pick at least one weekday")
	}
	seen := map[time.Weekday]bool{}
	for _, d := range w.Weekdays {
		if d < time.Sunday || d > time.Saturday {
			return fmt.Errorf("%d is not a weekday (0 is Sunday, 6 is Saturday)", d)
		}
		if seen[d] {
			return fmt.Errorf("%s is listed twice", d)
		}
		seen[d] = true
	}
	if !startPattern.MatchString(w.Start) {
		return fmt.Errorf("start %q must be HH:MM, 00:00 to 23:59", w.Start)
	}
	if !endPattern.MatchString(w.End) {
		return fmt.Errorf("end %q must be HH:MM, 00:01 to 24:00", w.End)
	}
	if w.End <= w.Start {
		return errors.New("end must be after start; for a window past midnight make two windows")
	}
	if _, err := w.location(); err != nil {
		return err
	}
	return nil
}

func (w Window) location() (*time.Location, error) {
	if w.Timezone == "" || w.Timezone == "Local" {
		return nil, fmt.Errorf("%q is not a known time zone; use a name such as Europe/Berlin", w.Timezone)
	}
	loc, err := time.LoadLocation(w.Timezone)
	if err != nil {
		return nil, fmt.Errorf("%q is not a known time zone; use a name such as Europe/Berlin", w.Timezone)
	}
	return loc, nil
}

// Applies reports whether the window is enabled and covers a run in the
// environment, whose label is label.
func (w Window) Applies(environment, label string) bool {
	if !w.Enabled {
		return false
	}
	if w.Environment != "" {
		return w.Environment == environment
	}
	return w.Label != "" && w.Label == label
}

func (w Window) hasWeekday(d time.Weekday) bool {
	for _, day := range w.Weekdays {
		if day == d {
			return true
		}
	}
	return false
}

// OpenAt reports whether the window is open at t: t's wall clock in the
// window's zone falls on a listed weekday, at or after Start and before End.
// An invalid window is never open. Enabled is not looked at; Applies does.
func (w Window) OpenAt(t time.Time) bool {
	loc, err := w.location()
	if err != nil {
		return false
	}
	local := t.In(loc)
	if !w.hasWeekday(local.Weekday()) {
		return false
	}
	clock := local.Format("15:04")
	return clock >= w.Start && clock < w.End
}

// Intervals returns the window's open spans that overlap [from, to), clipped
// to it, oldest first. On a day daylight saving shortens or lengthens, the span
// follows the wall clock: a start in the skipped hour begins when the clock
// jumps.
func (w Window) Intervals(from, to time.Time) []Interval {
	loc, err := w.location()
	if err != nil || !to.After(from) {
		return nil
	}
	startH, startM, _ := parseClock(w.Start)
	endH, endM, _ := parseClock(w.End)
	var out []Interval
	// Start a day early as a margin only: a span never crosses local midnight
	// (an end of 24:00 is midnight itself), so the day before never overlaps
	// from and the loop skips it. The margin keeps the walk correct if spans ever do.
	day := from.In(loc).AddDate(0, 0, -1)
	day = time.Date(day.Year(), day.Month(), day.Day(), 12, 0, 0, 0, loc)
	for ; ; day = day.AddDate(0, 0, 1) {
		start := schedule.ResolveLocal(loc, day.Year(), day.Month(), day.Day(), startH, startM)
		if !start.Before(to) {
			break
		}
		if !w.hasWeekday(day.Weekday()) {
			continue
		}
		var end time.Time
		if endH == 24 {
			next := day.AddDate(0, 0, 1)
			end = schedule.ResolveLocal(loc, next.Year(), next.Month(), next.Day(), 0, 0)
		} else {
			end = schedule.ResolveLocal(loc, day.Year(), day.Month(), day.Day(), endH, endM)
		}
		if !end.After(from) || !end.After(start) {
			continue
		}
		if start.Before(from) {
			start = from
		}
		if end.After(to) {
			end = to
		}
		out = append(out, Interval{Start: start.UTC(), End: end.UTC()})
	}
	return out
}

// NextOpen is t when the window is open at t, else the start of its next open
// span within eight days; false when there is none (an invalid window).
func (w Window) NextOpen(t time.Time) (time.Time, bool) {
	if w.OpenAt(t) {
		return t, true
	}
	for _, span := range w.Intervals(t, t.Add(lookAhead)) {
		if span.Start.After(t) {
			return span.Start, true
		}
	}
	return time.Time{}, false
}

func parseClock(s string) (hour, minute int, ok bool) {
	if len(s) != 5 || s[2] != ':' {
		return 0, 0, false
	}
	_, err := fmt.Sscanf(s, "%02d:%02d", &hour, &minute)
	return hour, minute, err == nil
}

// Status is how the change windows stand for one environment at one instant.
type Status struct {
	// Governed is true when at least one enabled window applies.
	Governed bool
	// Open is true when no window applies, or one that applies is open.
	Open bool
	// NextOpensAt is the soonest opening of an applying window when Governed
	// and not Open; zero when Open or when none opens within eight days.
	NextOpensAt time.Time
	// Windows are the windows that apply, in the order given.
	Windows []Window
}

// Evaluate says how the windows stand for a run in environment, whose label is
// label, at now. The windows that apply are united: the run may start while any
// of them is open.
func Evaluate(windows []Window, environment, label string, now time.Time) Status {
	st := Status{Open: true}
	for _, w := range windows {
		if w.Applies(environment, label) {
			st.Windows = append(st.Windows, w)
		}
	}
	if len(st.Windows) == 0 {
		return st
	}
	st.Governed = true
	st.Open = false
	for _, w := range st.Windows {
		if w.OpenAt(now) {
			st.Open = true
			return st
		}
	}
	for _, w := range st.Windows {
		if next, ok := w.NextOpen(now); ok && (st.NextOpensAt.IsZero() || next.Before(st.NextOpensAt)) {
			st.NextOpensAt = next
		}
	}
	return st
}

// reasonTimeLayout is how the next opening is worded in a wait reason.
const reasonTimeLayout = "2006-01-02 15:04 UTC"

// Reason words why a run waits: "outside change window: <names>; next opens
// <time> UTC". "" when st is Open.
func Reason(st Status) string {
	if st.Open {
		return ""
	}
	names := make([]string, 0, len(st.Windows))
	for _, w := range st.Windows {
		names = append(names, w.Name)
	}
	reason := ReasonPrefix + ": " + strings.Join(names, ", ")
	if st.NextOpensAt.IsZero() {
		return reason + "; no window opens in the next 7 days"
	}
	return reason + "; next opens " + st.NextOpensAt.UTC().Format(reasonTimeLayout)
}

// Describe says a window's timing in words, for example
// "Tue-Thu 09:00-16:00 Europe/Berlin".
func Describe(w Window) string {
	return fmt.Sprintf("%s %s-%s %s", describeDays(w.Weekdays), w.Start, w.End, w.Timezone)
}

// describeDays orders the week Monday first, as schedule.Describe does.
func describeDays(days []time.Weekday) string {
	order := func(d time.Weekday) int { return (int(d) + 6) % 7 }
	sorted := append([]time.Weekday(nil), days...)
	sort.Slice(sorted, func(i, j int) bool { return order(sorted[i]) < order(sorted[j]) })
	if len(sorted) == 7 {
		return "Every day"
	}
	short := func(d time.Weekday) string { return d.String()[:3] }
	if n := len(sorted); n >= 3 && order(sorted[n-1])-order(sorted[0]) == n-1 {
		return short(sorted[0]) + "-" + short(sorted[n-1])
	}
	names := make([]string, len(sorted))
	for i, d := range sorted {
		names[i] = short(d)
	}
	return strings.Join(names, ", ")
}
