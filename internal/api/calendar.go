package api

import (
	"net/http"
	"time"

	"github.com/rcss-labs/yumdrake/internal/auth"
)

// The calendar answers "is anything frozen, what is scheduled and when did we
// last ship" for one time range. It is open to every person who may view, like
// GET /api/v1/freezes, /schedules and /runs, and shows only fields those lists
// already show to such a person (never a run's failure detail).
const (
	// calendarMaxSpan is the longest range one request may ask for: a month
	// view shows six weeks, so 62 days leaves room.
	calendarMaxSpan = 62 * 24 * time.Hour
	// calendarFreezeLimit bounds the freezes in one answer.
	calendarFreezeLimit = 500
	// calendarRunLimit bounds the runs in one answer; past it runs_truncated is set.
	calendarRunLimit = maxRunListLimit
	// calendarOccurrencesPerSchedule bounds the expanded occurrences of one schedule.
	calendarOccurrencesPerSchedule = 100
	// calendarOccurrenceLimit bounds all occurrences in one answer; past it
	// occurrences_truncated is set.
	calendarOccurrenceLimit = 1000
)

func (s *server) calendarRoutes() []routeDef {
	return []routeDef{
		{"GET /api/v1/calendar", auth.View, s.getCalendar},
	}
}

// calendarFreezeView is a freeze as a band: from when it was made to when it
// stopped applying (lifted or expired) or will expire.
type calendarFreezeView struct {
	ID          int64  `json:"id"`
	Environment string `json:"environment"`
	// Label is the environment's label in the active inventory; "" when the
	// environment left it.
	Label string `json:"label"`
	// Jobs are the job ids the freeze covers; empty means every job.
	Jobs          []string  `json:"jobs"`
	Reason        string    `json:"reason"`
	CreatedByName string    `json:"created_by_name"`
	StartsAt      time.Time `json:"starts_at"`
	EndsAt        time.Time `json:"ends_at"`
	Active        bool      `json:"active"`
}

// calendarOccurrenceView is one future firing of an active schedule.
type calendarOccurrenceView struct {
	ScheduleID  int64     `json:"schedule_id"`
	Name        string    `json:"name"`
	JobID       string    `json:"job_id"`
	JobTitle    string    `json:"job_title"`
	Environment string    `json:"environment"`
	Label       string    `json:"label"`
	At          time.Time `json:"at"`
	// When is the schedule's timing in words, as GET /api/v1/schedules says it.
	When string `json:"when"`
}

// calendarRunView is one run created in the range.
type calendarRunView struct {
	ID          int64      `json:"id"`
	Kind        string     `json:"kind"`
	JobID       string     `json:"job_id"`
	JobTitle    string     `json:"job_title"`
	Environment string     `json:"environment"`
	Label       string     `json:"label"`
	State       string     `json:"state"`
	Via         string     `json:"via"`
	ScheduleID  *int64     `json:"schedule_id"`
	CreatedAt   time.Time  `json:"created_at"`
	StartedAt   *time.Time `json:"started_at"`
	FinishedAt  *time.Time `json:"finished_at"`
}

type calendarResponse struct {
	From time.Time `json:"from"`
	To   time.Time `json:"to"`
	// Freezes overlap [from, to), oldest start first.
	Freezes []calendarFreezeView `json:"freezes"`
	// Occurrences are in [max(from, now), to), soonest first.
	Occurrences []calendarOccurrenceView `json:"occurrences"`
	// Runs were created in [from, to), oldest first.
	Runs                 []calendarRunView `json:"runs"`
	RunsTruncated        bool              `json:"runs_truncated"`
	OccurrencesTruncated bool              `json:"occurrences_truncated"`
}

// getCalendar serves GET /api/v1/calendar?from=&to=&environment=&label=.
// Task B3 implements it; see docs/superpowers/plans/2026-12-12-calendar.md.
func (s *server) getCalendar(w http.ResponseWriter, _ *http.Request) {
	// Placeholder until B3: keeps the contract's names in use for the linter.
	_ = []any{calendarMaxSpan, calendarFreezeLimit, calendarRunLimit, calendarOccurrencesPerSchedule, calendarOccurrenceLimit,
		calendarFreezeView{}, calendarOccurrenceView{}, calendarRunView{}}
	writeJSON(w, http.StatusNotImplemented, calendarResponse{})
}
