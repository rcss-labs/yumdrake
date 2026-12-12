package api

import (
	"cmp"
	"context"
	"fmt"
	"net/http"
	"slices"
	"time"
	"unicode/utf8"

	"github.com/rcss-labs/yumdrake/internal/auth"
	"github.com/rcss-labs/yumdrake/internal/schedule"
	"github.com/rcss-labs/yumdrake/internal/spec"
	"github.com/rcss-labs/yumdrake/internal/store"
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
	// calendarRunLimit bounds the runs in one answer (the newest 500, as the docs
	// say); past it runs_truncated is set.
	calendarRunLimit = 500
	// calendarOccurrencesPerSchedule bounds the expanded occurrences of one schedule.
	calendarOccurrencesPerSchedule = 100
	// calendarOccurrenceLimit bounds all occurrences in one answer; past it
	// occurrences_truncated is set.
	calendarOccurrenceLimit = 1000
)

func (s *server) calendarRoutes() []routeDef {
	return append([]routeDef{
		{"GET /api/v1/calendar", auth.View, s.getCalendar},
	}, s.calendarFeedRoutes()...)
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
	// ChangeWindows are the open spans of enabled change windows that overlap
	// [from, to), clipped to it, earliest start first.
	ChangeWindows          []calendarChangeWindowView `json:"change_windows"`
	ChangeWindowsTruncated bool                       `json:"change_windows_truncated"`
}

// getCalendar serves GET /api/v1/calendar?from=&to=&environment=&label=.
func (s *server) getCalendar(w http.ResponseWriter, r *http.Request) {
	query := r.URL.Query()
	from, errFrom := time.Parse(time.RFC3339, query.Get("from"))
	to, errTo := time.Parse(time.RFC3339, query.Get("to"))
	if errFrom != nil || errTo != nil {
		invalid(w, "from and to must be RFC 3339 times")
		return
	}
	if !to.After(from) {
		invalid(w, "to must be after from")
		return
	}
	if to.Sub(from) > calendarMaxSpan {
		invalid(w, "the range may span at most 62 days")
		return
	}
	environment, label := query.Get("environment"), query.Get("label")
	if utf8.RuneCountInString(environment) > 200 {
		invalid(w, "environment must be at most 200 characters")
		return
	}
	if label != "" && !spec.ValidLabel(label) {
		invalid(w, fmt.Sprintf("unknown label %q", label))
		return
	}
	from, to = from.UTC(), to.UTC()
	ctx := r.Context()
	now := s.Now()

	world, err := s.loadScheduleWorld(ctx)
	if err != nil {
		s.internalError(w, r, err)
		return
	}
	out := calendarResponse{
		From: from, To: to,
		Freezes: []calendarFreezeView{}, Occurrences: []calendarOccurrenceView{}, Runs: []calendarRunView{},
		ChangeWindows: []calendarChangeWindowView{},
	}
	if out.Freezes, err = s.calendarFreezes(ctx, world, from, to, now, environment, label); err != nil {
		s.internalError(w, r, err)
		return
	}
	if out.Occurrences, out.OccurrencesTruncated, err = s.calendarOccurrences(ctx, world, from, to, now, environment, label); err != nil {
		s.internalError(w, r, err)
		return
	}
	if out.Runs, out.RunsTruncated, err = s.calendarRuns(ctx, world, from, to, environment, label); err != nil {
		s.internalError(w, r, err)
		return
	}
	if out.ChangeWindows, out.ChangeWindowsTruncated, err = s.calendarChangeWindows(ctx, world, from, to, environment, label); err != nil {
		s.internalError(w, r, err)
		return
	}
	writeJSON(w, http.StatusOK, out)
}

func (s *server) calendarFreezes(ctx context.Context, world scheduleWorld, from, to, now time.Time, environment, label string) ([]calendarFreezeView, error) {
	freezes, err := store.FreezesBetween(ctx, s.Pool, from, to, calendarFreezeLimit)
	if err != nil {
		return nil, err
	}
	names := map[int64]string{}
	views := []calendarFreezeView{}
	for _, f := range freezes {
		if environment != "" && f.Environment != environment {
			continue
		}
		if label != "" && world.labels[f.Environment] != label {
			continue
		}
		name, err := s.personName(ctx, names, f.CreatedBy)
		if err != nil {
			return nil, err
		}
		views = append(views, calendarFreezeView{
			ID: f.ID, Environment: f.Environment, Label: world.labels[f.Environment], Jobs: nonNilStrings(f.Jobs),
			Reason: f.Reason, CreatedByName: name, StartsAt: f.CreatedAt.UTC(), EndsAt: endedAt(f).UTC(),
			Active: f.LiftedAt == nil && f.ExpiresAt.After(now),
		})
	}
	return views, nil
}

// calendarOccurrences expands the active schedules from max(from, now) to to.
func (s *server) calendarOccurrences(ctx context.Context, world scheduleWorld, from, to, now time.Time, environment, label string) ([]calendarOccurrenceView, bool, error) {
	schedules, err := store.ListSchedules(ctx, s.Pool, store.ScheduleFilter{Environment: environment, State: "active"})
	if err != nil {
		return nil, false, err
	}
	lower := from
	if now.After(lower) {
		lower = now
	}
	views := []calendarOccurrenceView{}
	for _, sched := range schedules {
		if label != "" && world.labels[sched.Environment] != label {
			continue
		}
		timing := timingOf(sched)
		when := schedule.Describe(timing)
		for _, at := range timing.Between(lower, to, calendarOccurrencesPerSchedule) {
			views = append(views, calendarOccurrenceView{
				ScheduleID: sched.ID, Name: sched.Name, JobID: sched.JobID, JobTitle: sched.JobTitle, Environment: sched.Environment,
				Label: world.labels[sched.Environment], At: at.UTC(), When: when,
			})
		}
	}
	slices.SortFunc(views, func(a, b calendarOccurrenceView) int {
		if c := a.At.Compare(b.At); c != 0 {
			return c
		}
		return cmp.Compare(a.ScheduleID, b.ScheduleID)
	})
	truncated := len(views) > calendarOccurrenceLimit
	if truncated {
		views = views[:calendarOccurrenceLimit]
	}
	return views, truncated, nil
}

// calendarRuns lists the runs created in [from, to), oldest first. The store
// returns the newest first, so a full page keeps the newest and says so.
func (s *server) calendarRuns(ctx context.Context, world scheduleWorld, from, to time.Time, environment, label string) ([]calendarRunView, bool, error) {
	runs, err := store.ListRuns(ctx, s.Pool, store.RunFilter{
		Since: from, Until: to, Environment: environment, Label: label, Limit: calendarRunLimit,
	})
	if err != nil {
		return nil, false, err
	}
	views := make([]calendarRunView, 0, len(runs))
	for i := len(runs) - 1; i >= 0; i-- {
		run := runs[i]
		views = append(views, calendarRunView{
			ID: run.ID, Kind: run.Kind, JobID: run.JobID, JobTitle: world.sources[run.JobSourceID].Title,
			Environment: run.Environment, Label: run.Label, State: run.State, Via: run.Via, ScheduleID: run.ScheduleID,
			CreatedAt: run.CreatedAt.UTC(), StartedAt: utcPtr(run.StartedAt), FinishedAt: utcPtr(run.FinishedAt),
		})
	}
	return views, len(runs) == calendarRunLimit, nil
}
