package digest

import (
	"time"

	"github.com/rcss-labs/yumdrake/internal/schedule"
	"github.com/rcss-labs/yumdrake/internal/store"
)

// DueAt returns the latest moment in (max(now-CatchUp, d.UpdatedAt), now] at
// which d's digest is due; false when there is none or d is disabled.
func DueAt(d store.TeamDigest, now time.Time) (time.Time, bool) {
	if !d.Enabled {
		return time.Time{}, false
	}
	timing := digestTiming(d)
	from := now.Add(-CatchUp)
	if d.UpdatedAt.After(from) {
		from = d.UpdatedAt
	}
	// Between takes [from, to); the nanosecond makes both ends open on the left, closed on the right.
	times := timing.Between(from.Add(time.Nanosecond), now.Add(time.Nanosecond), 4)
	if len(times) == 0 {
		return time.Time{}, false
	}
	return times[len(times)-1], true
}

// NextAt returns the first moment after now at which d's digest is due; false
// when d is disabled or its timing cannot fire.
func NextAt(d store.TeamDigest, now time.Time) (time.Time, bool) {
	if !d.Enabled {
		return time.Time{}, false
	}
	return digestTiming(d).Next(now)
}

// digestTiming is the weekly schedule a team digest fires on.
func digestTiming(d store.TeamDigest) schedule.Timing {
	return schedule.Timing{
		Kind:      schedule.Weekly,
		Weekdays:  []time.Weekday{d.Weekday},
		LocalTime: d.LocalTime,
		Timezone:  d.Timezone,
	}
}
