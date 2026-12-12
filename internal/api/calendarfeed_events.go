package api

import (
	"fmt"
	"strings"
	"time"

	"github.com/rcss-labs/yumdrake/internal/ical"
)

// occurrenceEventLength is how long a scheduled run's event lasts in the feed:
// a short marker at the time the schedule fires.
const occurrenceEventLength = 15 * time.Minute

// feedEvents turns the calendar's freezes and schedule occurrences into feed
// events: freezes first, in the order given, then occurrences, in the order
// given. publicURL is Deps.PublicURL; each event links to its page there.
func feedEvents(freezes []calendarFreezeView, occurrences []calendarOccurrenceView, publicURL string) []ical.Event {
	base := strings.TrimSuffix(publicURL, "/")
	events := make([]ical.Event, 0, len(freezes)+len(occurrences))
	for _, freeze := range freezes {
		events = append(events, freezeEvent(freeze, base))
	}
	for _, occurrence := range occurrences {
		events = append(events, occurrenceEvent(occurrence, base))
	}
	return events
}

func freezeEvent(freeze calendarFreezeView, base string) ical.Event {
	summary := "Freeze: " + freeze.Environment
	jobs := "Jobs: all"
	if len(freeze.Jobs) > 0 {
		summary += " (" + strings.Join(freeze.Jobs, ", ") + ")"
		jobs = "Jobs: " + strings.Join(freeze.Jobs, ", ")
	}
	lines := []string{}
	if freeze.Reason != "" {
		lines = append(lines, "Reason: "+freeze.Reason)
	}
	lines = append(lines, jobs)
	if freeze.Label != "" {
		lines = append(lines, "Label: "+freeze.Label)
	}
	if freeze.CreatedByName != "" {
		lines = append(lines, "Created by: "+freeze.CreatedByName)
	}
	return ical.Event{
		UID:         fmt.Sprintf("freeze-%d@yumdrake", freeze.ID),
		Summary:     summary,
		Description: strings.Join(lines, "\n"),
		URL:         base + "/freezes",
		Start:       freeze.StartsAt,
		End:         freeze.EndsAt,
		AllDay:      isUTCMidnight(freeze.StartsAt) && isUTCMidnight(freeze.EndsAt),
	}
}

func occurrenceEvent(occurrence calendarOccurrenceView, base string) ical.Event {
	job := occurrence.JobTitle
	if job == "" {
		job = occurrence.JobID
	}
	lines := []string{}
	if occurrence.Name != "" {
		lines = append(lines, "Schedule: "+occurrence.Name)
	}
	if occurrence.When != "" {
		lines = append(lines, "When: "+occurrence.When)
	}
	if occurrence.Label != "" {
		lines = append(lines, "Label: "+occurrence.Label)
	}
	return ical.Event{
		UID:         fmt.Sprintf("schedule-%d-%d@yumdrake", occurrence.ScheduleID, occurrence.At.Unix()),
		Summary:     job + " in " + occurrence.Environment,
		Description: strings.Join(lines, "\n"),
		URL:         fmt.Sprintf("%s/schedules/%d", base, occurrence.ScheduleID),
		Start:       occurrence.At,
		End:         occurrence.At.Add(occurrenceEventLength),
	}
}

func isUTCMidnight(t time.Time) bool {
	utc := t.UTC()
	return utc.Hour() == 0 && utc.Minute() == 0 && utc.Second() == 0 && utc.Nanosecond() == 0
}
