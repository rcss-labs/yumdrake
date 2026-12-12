package api

import (
	"fmt"
	"reflect"
	"testing"
	"time"

	"github.com/rcss-labs/yumdrake/internal/ical"
)

func TestFeedEvents(t *testing.T) {
	t.Run("empty", func(t *testing.T) {
		events := feedEvents(nil, nil, "https://y.example")
		if events == nil {
			t.Fatal("feedEvents returned nil, want a non-nil empty slice")
		}
		if len(events) != 0 {
			t.Fatalf("got %d events, want 0", len(events))
		}
	})

	t.Run("timed freeze", func(t *testing.T) {
		freeze := calendarFreezeView{
			ID:            7,
			Environment:   "prod",
			Reason:        "release",
			Label:         "production",
			CreatedByName: "Ana",
			StartsAt:      mustTime(t, "2026-12-12T09:30:00Z"),
			EndsAt:        mustTime(t, "2026-12-13T09:30:00Z"),
		}
		events := feedEvents([]calendarFreezeView{freeze}, nil, "https://y.example/")
		want := []ical.Event{{
			UID:         "freeze-7@yumdrake",
			Summary:     "Freeze: prod",
			Description: "Reason: release\nJobs: all\nLabel: production\nCreated by: Ana",
			URL:         "https://y.example/freezes",
			Start:       freeze.StartsAt,
			End:         freeze.EndsAt,
			AllDay:      false,
		}}
		if !reflect.DeepEqual(events, want) {
			t.Fatalf("got %+v\nwant %+v", events, want)
		}
	})

	t.Run("freeze naming jobs", func(t *testing.T) {
		freeze := calendarFreezeView{
			ID:          8,
			Environment: "prod",
			Jobs:        []string{"api", "web"},
			StartsAt:    mustTime(t, "2026-12-12T09:30:00Z"),
			EndsAt:      mustTime(t, "2026-12-13T09:30:00Z"),
		}
		events := feedEvents([]calendarFreezeView{freeze}, nil, "https://y.example")
		if len(events) != 1 {
			t.Fatalf("got %d events, want 1", len(events))
		}
		if events[0].Summary != "Freeze: prod (api, web)" {
			t.Errorf("Summary = %q, want %q", events[0].Summary, "Freeze: prod (api, web)")
		}
		if events[0].Description != "Jobs: api, web" {
			t.Errorf("Description = %q, want %q", events[0].Description, "Jobs: api, web")
		}
	})

	t.Run("all-day freeze", func(t *testing.T) {
		cases := []struct {
			name   string
			starts string
			ends   string
			allDay bool
		}{
			{"midnight UTC both ends", "2026-12-14T00:00:00Z", "2026-12-16T00:00:00Z", true},
			{"end has a second", "2026-12-14T00:00:00Z", "2026-12-16T00:00:01Z", false},
			{"start is midnight in another zone", "2026-12-14T00:00:00+02:00", "2026-12-16T00:00:00Z", false},
		}
		for _, tc := range cases {
			t.Run(tc.name, func(t *testing.T) {
				freeze := calendarFreezeView{
					ID:          9,
					Environment: "prod",
					StartsAt:    mustTime(t, tc.starts),
					EndsAt:      mustTime(t, tc.ends),
				}
				events := feedEvents([]calendarFreezeView{freeze}, nil, "https://y.example")
				if len(events) != 1 {
					t.Fatalf("got %d events, want 1", len(events))
				}
				if events[0].AllDay != tc.allDay {
					t.Errorf("AllDay = %v, want %v", events[0].AllDay, tc.allDay)
				}
			})
		}
	})

	t.Run("occurrence", func(t *testing.T) {
		at := mustTime(t, "2026-12-15T19:00:00Z")
		occurrence := calendarOccurrenceView{
			ScheduleID:  3,
			Name:        "Nightly",
			JobID:       "backend",
			JobTitle:    "Backend",
			Environment: "staging",
			Label:       "staging",
			At:          at,
			When:        "Mondays at 20:00 Europe/Berlin",
		}
		events := feedEvents(nil, []calendarOccurrenceView{occurrence}, "https://y.example")
		want := []ical.Event{{
			UID:         fmt.Sprintf("schedule-3-%d@yumdrake", at.Unix()),
			Summary:     "Backend in staging",
			Description: "Schedule: Nightly\nWhen: Mondays at 20:00 Europe/Berlin\nLabel: staging",
			URL:         "https://y.example/schedules/3",
			Start:       at,
			End:         at.Add(15 * time.Minute),
			AllDay:      false,
		}}
		if !reflect.DeepEqual(events, want) {
			t.Fatalf("got %+v\nwant %+v", events, want)
		}
	})

	t.Run("occurrence without a title", func(t *testing.T) {
		occurrence := calendarOccurrenceView{
			ScheduleID:  4,
			JobID:       "backend",
			JobTitle:    "",
			Environment: "staging",
			At:          mustTime(t, "2026-12-15T19:00:00Z"),
		}
		events := feedEvents(nil, []calendarOccurrenceView{occurrence}, "https://y.example")
		if len(events) != 1 {
			t.Fatalf("got %d events, want 1", len(events))
		}
		if events[0].Summary != "backend in staging" {
			t.Errorf("Summary = %q, want %q", events[0].Summary, "backend in staging")
		}
	})

	t.Run("order", func(t *testing.T) {
		freezes := []calendarFreezeView{
			{ID: 1, Environment: "prod", StartsAt: mustTime(t, "2026-12-12T09:30:00Z"), EndsAt: mustTime(t, "2026-12-13T09:30:00Z")},
			{ID: 2, Environment: "prod", StartsAt: mustTime(t, "2026-12-12T09:30:00Z"), EndsAt: mustTime(t, "2026-12-13T09:30:00Z")},
		}
		occurrences := []calendarOccurrenceView{
			{ScheduleID: 5, Environment: "staging", At: mustTime(t, "2026-12-15T19:00:00Z")},
			{ScheduleID: 6, Environment: "staging", At: mustTime(t, "2026-12-16T19:00:00Z")},
		}
		events := feedEvents(freezes, occurrences, "https://y.example")
		got := make([]string, 0, len(events))
		for _, event := range events {
			got = append(got, event.UID)
		}
		want := []string{
			"freeze-1@yumdrake",
			"freeze-2@yumdrake",
			fmt.Sprintf("schedule-5-%d@yumdrake", occurrences[0].At.Unix()),
			fmt.Sprintf("schedule-6-%d@yumdrake", occurrences[1].At.Unix()),
		}
		if !reflect.DeepEqual(got, want) {
			t.Fatalf("UIDs = %v, want %v", got, want)
		}
	})
}
