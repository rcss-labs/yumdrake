package api

import (
	"time"

	"github.com/rcss-labs/yumdrake/internal/ical"
)

// occurrenceEventLength is how long a scheduled run's event lasts in the feed:
// a short marker at the time the schedule fires.
const occurrenceEventLength = 15 * time.Minute //nolint:unused // used by feedEvents (task T2)

// feedEvents turns the calendar's freezes and schedule occurrences into feed
// events: freezes first, in the order given, then occurrences, in the order
// given. publicURL is Deps.PublicURL; each event links to its page there.
//
//nolint:unused // the feed handler (task T3) calls it
func feedEvents(freezes []calendarFreezeView, occurrences []calendarOccurrenceView, publicURL string) []ical.Event {
	_, _, _ = freezes, occurrences, publicURL
	return nil
}
