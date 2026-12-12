// Package schedule does the time arithmetic for scheduled runs: when a
// schedule fires next, whether its timing is acceptable and how to say it in
// words. It has no database and no clock of its own.
package schedule

import (
	"errors"
	"fmt"
	"regexp"
	"sort"
	"strings"
	"time"
)

const (
	// MissedAfter is how late a due schedule may be started. Later than this the
	// firing is recorded as missed and nothing is created.
	MissedAfter = 10 * time.Minute
	// MaxAhead is how far in the future a one-off schedule may be.
	MaxAhead = 365 * 24 * time.Hour
	// MaxPerOwner is how many schedules one person may own.
	MaxPerOwner = 50
)

// Kinds of timing.
const (
	Once   = "once"
	Weekly = "weekly"
)

var localTimePattern = regexp.MustCompile(`^([01][0-9]|2[0-3]):([0-5][0-9])$`)

// Timing says when a schedule fires. A weekly timing uses Weekdays, LocalTime
// (HH:MM in Timezone) and Timezone; a one-off uses OnceAt (and Timezone, for
// showing it).
type Timing struct {
	Kind      string
	Weekdays  []time.Weekday
	LocalTime string
	OnceAt    time.Time
	Timezone  string
}

func (t Timing) location() (*time.Location, error) {
	if t.Timezone == "" || t.Timezone == "Local" {
		return nil, fmt.Errorf("%q is not a known time zone; use a name such as Europe/Berlin", t.Timezone)
	}
	loc, err := time.LoadLocation(t.Timezone)
	if err != nil {
		return nil, fmt.Errorf("%q is not a known time zone; use a name such as Europe/Berlin", t.Timezone)
	}
	return loc, nil
}

// Validate returns an error, worded for the person who set the timing, when it
// cannot be saved. now is the current instant.
func (t Timing) Validate(now time.Time) error {
	if t.Kind != Once && t.Kind != Weekly {
		return errors.New("a schedule runs once or weekly")
	}
	if _, err := t.location(); err != nil {
		return err
	}
	if t.Kind == Weekly {
		if len(t.Weekdays) == 0 {
			return errors.New("choose at least one weekday")
		}
		seen := map[time.Weekday]bool{}
		for _, d := range t.Weekdays {
			if d < time.Sunday || d > time.Saturday {
				return errors.New("a weekday must be Sunday to Saturday")
			}
			if seen[d] {
				return fmt.Errorf("the weekday %s is chosen twice", d)
			}
			seen[d] = true
		}
		if !localTimePattern.MatchString(t.LocalTime) {
			return errors.New("the time must be written HH:MM, for example 20:00")
		}
		return nil
	}
	if !t.OnceAt.After(now) {
		return errors.New("the time must be in the future")
	}
	if t.OnceAt.After(now.Add(MaxAhead)) {
		return errors.New("the time must be within 365 days from now")
	}
	return nil
}

// Next returns the first instant strictly after the given one at which the
// timing fires, in UTC. For a one-off that is OnceAt while it is still ahead,
// otherwise nothing.
//
// A weekly local time that does not exist on a day (the clocks jump over it)
// fires at the first instant after the gap. One that occurs twice (the clocks
// go back) fires at the first occurrence only.
func (t Timing) Next(after time.Time) (time.Time, bool) {
	if t.Kind == Once {
		if t.OnceAt.After(after) {
			return t.OnceAt.UTC(), true
		}
		return time.Time{}, false
	}
	loc, err := t.location()
	if err != nil || t.Kind != Weekly {
		return time.Time{}, false
	}
	m := localTimePattern.FindStringSubmatch(t.LocalTime)
	if m == nil || len(t.Weekdays) == 0 {
		return time.Time{}, false
	}
	var hour, minute int
	_, _ = fmt.Sscanf(m[1]+" "+m[2], "%d %d", &hour, &minute)
	wanted := map[time.Weekday]bool{}
	for _, d := range t.Weekdays {
		wanted[d] = true
	}
	// A local day can resolve to an instant on either side of the UTC day, so
	// start one day early; eight days cover every weekday after that.
	start := after.In(loc).AddDate(0, 0, -1)
	for i := 0; i < 10; i++ {
		day := start.AddDate(0, 0, i)
		y, mo, d := day.Date()
		if !wanted[time.Date(y, mo, d, 12, 0, 0, 0, time.UTC).Weekday()] {
			continue
		}
		if at := resolveLocal(loc, y, mo, d, hour, minute); at.After(after) {
			return at.UTC(), true
		}
	}
	return time.Time{}, false
}

// Between returns the times the timing fires in [from, to), soonest first,
// at most limit of them. It is empty when from is not before to, limit is
// below 1, or the timing cannot fire (a bad time zone, a one-off outside the
// range). Task B1 implements it.
func (t Timing) Between(from, to time.Time, limit int) []time.Time {
	if !from.Before(to) || limit < 1 {
		return nil
	}
	var times []time.Time
	after := from.Add(-time.Nanosecond)
	for len(times) < limit {
		next, ok := t.Next(after)
		if !ok || !next.Before(to) {
			break
		}
		times = append(times, next)
		after = next
	}
	return times
}

// resolveLocal turns a wall-clock time in loc into an instant: the earliest
// instant that shows that wall-clock time, or, when none does, the first
// instant after the gap.
func resolveLocal(loc *time.Location, y int, mo time.Month, d, hour, minute int) time.Time {
	wall := time.Date(y, mo, d, hour, minute, 0, 0, time.UTC)
	_, offBefore := wall.Add(-24 * time.Hour).In(loc).Zone()
	_, offAfter := wall.Add(24 * time.Hour).In(loc).Zone()
	var best time.Time
	for _, off := range []int{offBefore, offAfter} {
		candidate := wall.Add(-time.Duration(off) * time.Second)
		shown := candidate.In(loc)
		if shown.Hour() != hour || shown.Minute() != minute || shown.Day() != d {
			continue
		}
		if best.IsZero() || candidate.Before(best) {
			best = candidate
		}
	}
	if !best.IsZero() {
		return best
	}
	// In a gap: find the instant the offset changes.
	// Whole seconds, so the answer is the exact transition instant.
	lo, hi := wall.Unix()-86400, wall.Unix()+86400
	for hi-lo > 1 {
		mid := lo + (hi-lo)/2
		if _, off := time.Unix(mid, 0).In(loc).Zone(); off == offBefore {
			lo = mid
		} else {
			hi = mid
		}
	}
	return time.Unix(hi, 0).UTC()
}

// Describe says a timing in words, for example "Mon-Fri 20:00 Europe/Berlin".
func Describe(t Timing) string {
	if t.Kind == Once {
		at := t.OnceAt
		if loc, err := t.location(); err == nil {
			at = at.In(loc)
		}
		return fmt.Sprintf("Once, %s %s", at.Format("Mon 2 Jan 15:04"), t.Timezone)
	}
	return fmt.Sprintf("%s %s %s", describeDays(t.Weekdays), t.LocalTime, t.Timezone)
}

// describeDays orders the week Monday first, as people read it.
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
