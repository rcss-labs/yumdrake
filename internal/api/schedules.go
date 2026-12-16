package api

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/jackc/pgx/v5"

	"github.com/rcss-labs/yumdrake/internal/audit"
	"github.com/rcss-labs/yumdrake/internal/auth"
	"github.com/rcss-labs/yumdrake/internal/engine"
	"github.com/rcss-labs/yumdrake/internal/schedule"
	"github.com/rcss-labs/yumdrake/internal/spec"
	"github.com/rcss-labs/yumdrake/internal/store"
)

const (
	maxScheduleNameRunes = 100
	// scheduleFiringsShown is how many firings a schedule's page lists.
	scheduleFiringsShown = 50
	// pauseReasonOwnerDisabled is the reason of a schedule paused because its owner was disabled.
	pauseReasonOwnerDisabled = "owner disabled"
)

// scheduleRoutes: everyone who can sign in sees every schedule. Changing one
// needs manage_schedules for its target; the route only asks for the action
// anywhere (see somewhereActions) and the handler checks the target.
func (s *server) scheduleRoutes() []routeDef {
	return []routeDef{
		{"GET /api/v1/schedules", auth.View, s.listSchedules},
		{"GET /api/v1/schedules/{id}", auth.View, s.getSchedule},
		{"POST /api/v1/schedules", auth.ManageSchedules, s.createSchedule},
		{"PUT /api/v1/schedules/{id}", auth.ManageSchedules, s.updateSchedule},
		{"POST /api/v1/schedules/{id}/pause", auth.ManageSchedules, s.pauseSchedule},
		{"POST /api/v1/schedules/{id}/resume", auth.ManageSchedules, s.resumeSchedule},
		{"DELETE /api/v1/schedules/{id}", auth.ManageSchedules, s.deleteSchedule},
	}
}

type firingView struct {
	Outcome string    `json:"outcome"`
	Reason  string    `json:"reason"`
	FiredAt time.Time `json:"fired_at"`
	RunID   *int64    `json:"run_id"`
}

type scheduleView struct {
	ID          int64           `json:"id"`
	Name        string          `json:"name"`
	JobID       string          `json:"job_id"`
	JobTitle    string          `json:"job_title"`
	Environment string          `json:"environment"`
	Label       string          `json:"label"`
	Selection   json.RawMessage `json:"selection"`
	// Inputs are the answers kept with the schedule, by input name, as text.
	Inputs   json.RawMessage `json:"inputs"`
	Kind     string          `json:"kind"`
	Weekdays []int           `json:"weekdays"`
	Time     string          `json:"time"`
	OnceAt   *time.Time      `json:"once_at"`
	Timezone string          `json:"timezone"`
	// When is the timing in words, for example "Mon-Fri 20:00 Europe/Berlin".
	When        string      `json:"when"`
	State       string      `json:"state"`
	PauseReason string      `json:"pause_reason"`
	OwnerID     int64       `json:"owner_id"`
	OwnerName   string      `json:"owner_name"`
	NextFireAt  *time.Time  `json:"next_fire_at"`
	LastFiring  *firingView `json:"last_firing"`
	// CanManage says whether the caller may pause, resume, edit and delete it.
	CanManage bool `json:"can_manage"`
}

type scheduleListResponse struct {
	Schedules []scheduleView `json:"schedules"`
}

type scheduleDetailResponse struct {
	scheduleView
	Firings []firingView `json:"firings"`
}

// scheduleWorld is what a schedule's target is judged against: the active
// inventory's labels and the job sources, read once for a response.
type scheduleWorld struct {
	labels  map[string]string
	sources map[int64]store.JobSource
}

func (s *server) loadScheduleWorld(ctx context.Context) (scheduleWorld, error) {
	world := scheduleWorld{labels: map[string]string{}, sources: map[int64]store.JobSource{}}
	snapshot, active, err := store.ActiveSnapshot(ctx, s.Pool)
	if err != nil {
		return world, err
	}
	if active {
		var inventory spec.Inventory
		if err := json.Unmarshal(snapshot.Inventory, &inventory); err != nil {
			return world, fmt.Errorf("decode active inventory: %w", err)
		}
		for _, environment := range inventory.Environments {
			world.labels[environment.Name] = environment.Label
		}
	}
	sources, err := store.ListJobSources(ctx, s.Pool)
	if err != nil {
		return world, err
	}
	for _, source := range sources {
		world.sources[source.ID] = source
	}
	return world, nil
}

// target is what manage_schedules is checked against for a schedule: the
// environment's label, the environment and the job's folder.
func (w scheduleWorld) target(sched store.Schedule) auth.Target {
	return auth.Target{Label: w.labels[sched.Environment], Environment: sched.Environment, FolderID: w.sources[sched.JobSourceID].FolderID}
}

func (w scheduleWorld) view(p auth.Principal, sched store.Schedule) scheduleView {
	weekdays := sched.Weekdays
	if weekdays == nil {
		weekdays = []int{}
	}
	view := scheduleView{
		ID: sched.ID, Name: sched.Name, JobID: sched.JobID, JobTitle: sched.JobTitle, Environment: sched.Environment,
		Label: w.labels[sched.Environment], Selection: json.RawMessage(sched.Selection), Inputs: inputsJSON(sched.Inputs), Kind: sched.Kind, Weekdays: weekdays,
		Time: sched.LocalTime, OnceAt: utcPtr(sched.OnceAt), Timezone: sched.Timezone, When: schedule.Describe(timingOf(sched)),
		State: sched.State, PauseReason: sched.PauseReason, OwnerID: sched.OwnerID, OwnerName: sched.OwnerName,
		NextFireAt: utcPtr(sched.NextFireAt), CanManage: p.Can(auth.ManageSchedules, w.target(sched)),
	}
	if sched.LastFiring != nil {
		f := firingOf(*sched.LastFiring)
		view.LastFiring = &f
	}
	return view
}

func firingOf(f store.ScheduleFiring) firingView {
	return firingView{Outcome: f.Outcome, Reason: f.Reason, FiredAt: f.FiredAt.UTC(), RunID: f.RunID}
}

func utcPtr(t *time.Time) *time.Time {
	if t == nil {
		return nil
	}
	u := t.UTC()
	return &u
}

func timingOf(sched store.Schedule) schedule.Timing {
	t := schedule.Timing{Kind: sched.Kind, LocalTime: sched.LocalTime, Timezone: sched.Timezone}
	for _, d := range sched.Weekdays {
		t.Weekdays = append(t.Weekdays, time.Weekday(d))
	}
	if sched.OnceAt != nil {
		t.OnceAt = *sched.OnceAt
	}
	return t
}

// jobByRef finds a job by the id a route accepts: the job's text id first and,
// only when no job has that id and it is all digits, the row number.
func (s *server) jobByRef(ctx context.Context, ref string) (store.JobSource, error) {
	job, err := store.GetJobSourceByJobID(ctx, s.Pool, ref)
	if errors.Is(err, store.ErrNotFound) && isDigits(ref) {
		if number, convErr := strconv.ParseInt(ref, 10, 64); convErr == nil && number > 0 {
			job, err = store.GetJobSource(ctx, s.Pool, number)
		}
	}
	return job, err
}

func unprocessable(w http.ResponseWriter, message string) {
	writeError(w, http.StatusUnprocessableEntity, codeInvalid, message)
}

// unprocessableWithProblems is unprocessable that also lists the named problems,
// so a form can mark each input or field.
func unprocessableWithProblems(w http.ResponseWriter, message string, problems spec.Problems) {
	var body problemsBody
	body.Error.Code, body.Error.Message = codeInvalid, message
	body.Error.Problems = problems
	if body.Error.Problems == nil {
		body.Error.Problems = spec.Problems{}
	}
	writeJSON(w, http.StatusUnprocessableEntity, body)
}

func (s *server) listSchedules(w http.ResponseWriter, r *http.Request) {
	principal, ok := s.principal(w, r)
	if !ok {
		return
	}
	query := r.URL.Query()
	filter := store.ScheduleFilter{Environment: query.Get("environment"), State: query.Get("state")}
	switch filter.State {
	case "", "active", "paused", "done":
	default:
		invalid(w, "state must be active, paused or done")
		return
	}
	if ref := query.Get("job"); ref != "" {
		job, err := s.jobByRef(r.Context(), ref)
		switch {
		case errors.Is(err, store.ErrNotFound):
			filter.JobSourceID = -1 // no such job, so nothing matches
		case err != nil:
			s.internalError(w, r, err)
			return
		default:
			filter.JobSourceID = job.ID
		}
	}
	if owner := query.Get("owner"); owner != "" {
		id, err := strconv.ParseInt(owner, 10, 64)
		if err != nil || id < 1 {
			invalid(w, "owner must be a user id")
			return
		}
		filter.OwnerID = id
	}
	list, err := store.ListSchedules(r.Context(), s.Pool, filter)
	if err != nil {
		s.internalError(w, r, err)
		return
	}
	world, err := s.loadScheduleWorld(r.Context())
	if err != nil {
		s.internalError(w, r, err)
		return
	}
	out := scheduleListResponse{Schedules: make([]scheduleView, 0, len(list))}
	for _, sched := range list {
		out.Schedules = append(out.Schedules, world.view(principal, sched))
	}
	writeJSON(w, http.StatusOK, out)
}

func (s *server) getSchedule(w http.ResponseWriter, r *http.Request) {
	principal, ok := s.principal(w, r)
	if !ok {
		return
	}
	id, ok := pathID(r)
	if !ok {
		notFound(w, "schedule")
		return
	}
	s.respondSchedule(w, r, principal, id, http.StatusOK)
}

func (s *server) respondSchedule(w http.ResponseWriter, r *http.Request, principal auth.Principal, id int64, status int) {
	sched, err := store.GetSchedule(r.Context(), s.Pool, id)
	if errors.Is(err, store.ErrNotFound) {
		notFound(w, "schedule")
		return
	}
	var world scheduleWorld
	var firings []store.ScheduleFiring
	if err == nil {
		world, err = s.loadScheduleWorld(r.Context())
	}
	if err == nil {
		firings, err = store.ListFirings(r.Context(), s.Pool, id, scheduleFiringsShown)
	}
	if err != nil {
		s.internalError(w, r, err)
		return
	}
	out := scheduleDetailResponse{scheduleView: world.view(principal, sched), Firings: make([]firingView, 0, len(firings))}
	for _, f := range firings {
		out.Firings = append(out.Firings, firingOf(f))
	}
	writeJSON(w, status, out)
}

type scheduleRequest struct {
	Name        string                    `json:"name"`
	Job         string                    `json:"job"`
	Environment string                    `json:"environment"`
	Selection   map[string]selectionGroup `json:"selection"`
	Inputs      map[string]any            `json:"inputs"`
	Kind        string                    `json:"kind"`
	Weekdays    []int                     `json:"weekdays"`
	Time        string                    `json:"time"`
	OnceAt      *time.Time                `json:"once_at"`
	Timezone    string                    `json:"timezone"`
}

func (s *server) createSchedule(w http.ResponseWriter, r *http.Request) {
	s.saveSchedule(w, r, nil)
}

func (s *server) updateSchedule(w http.ResponseWriter, r *http.Request) {
	id, ok := pathID(r)
	if !ok {
		notFound(w, "schedule")
		return
	}
	existing, err := store.GetSchedule(r.Context(), s.Pool, id)
	if errors.Is(err, store.ErrNotFound) {
		notFound(w, "schedule")
		return
	}
	if err != nil {
		s.internalError(w, r, err)
		return
	}
	s.saveSchedule(w, r, &existing)
}

// saveSchedule creates a schedule or, when existing is set, replaces what an
// edit may change. The person saving becomes the owner either way.
func (s *server) saveSchedule(w http.ResponseWriter, r *http.Request, existing *store.Schedule) {
	principal, ok := s.principal(w, r)
	if !ok {
		return
	}
	var req scheduleRequest
	if !decodeBody(w, r, &req) {
		return
	}
	name := strings.TrimSpace(req.Name)
	if name == "" || utf8.RuneCountInString(name) > maxScheduleNameRunes {
		invalid(w, "name is required and at most 100 characters")
		return
	}
	now := s.Now()
	timing := schedule.Timing{Kind: req.Kind, LocalTime: req.Time, Timezone: req.Timezone}
	for _, d := range req.Weekdays {
		timing.Weekdays = append(timing.Weekdays, time.Weekday(d))
	}
	if req.OnceAt != nil {
		timing.OnceAt = req.OnceAt.UTC()
	}
	if err := timing.Validate(now); err != nil {
		unprocessable(w, err.Error())
		return
	}
	if timing.Kind == schedule.Once {
		timing.Weekdays, timing.LocalTime = nil, ""
	} else {
		timing.OnceAt = time.Time{}
	}

	job, err := s.jobByRef(r.Context(), req.Job)
	if errors.Is(err, store.ErrNotFound) {
		unprocessable(w, fmt.Sprintf("job %q is not a known job", req.Job))
		return
	}
	if err != nil {
		s.internalError(w, r, err)
		return
	}
	world, err := s.loadScheduleWorld(r.Context())
	if err != nil {
		s.internalError(w, r, err)
		return
	}
	if _, known := world.labels[req.Environment]; !known {
		unprocessable(w, fmt.Sprintf("environment %q is not in the inventory", req.Environment))
		return
	}
	target := auth.Target{Label: world.labels[req.Environment], Environment: req.Environment, FolderID: job.FolderID}
	if !principal.Can(auth.ManageSchedules, target) {
		forbidden(w)
		return
	}
	if existing != nil && !principal.Can(auth.ManageSchedules, world.target(*existing)) {
		forbidden(w)
		return
	}

	selection := engine.Selection{}
	stored := map[string]selectionGroup{}
	for group, choice := range req.Selection {
		services := choice.Services
		if services == nil {
			services = map[string]string{}
		}
		selection[group] = engine.GroupSelection{Version: choice.Version, ConfigBranch: choice.ConfigBranch, Services: services}
		stored[group] = selectionGroup{Version: choice.Version, ConfigBranch: choice.ConfigBranch, Services: services}
	}
	inputs, inputsErr := inputTexts(req.Inputs)
	if inputsErr != nil {
		s.scheduleSaveError(w, r, inputsErr)
		return
	}
	// The schedule keeps the final values, defaults filled in, as a run does.
	inputs, err = s.Runs.CheckSchedulableWithInputs(r.Context(), principal, job.ID, req.Environment, selection, inputs)
	if err != nil {
		s.scheduleSaveError(w, r, err)
		return
	}
	inputsStored, err := json.Marshal(inputs)
	if err != nil {
		s.internalError(w, r, err)
		return
	}
	if len(inputs) == 0 {
		inputsStored = []byte("{}")
	}
	selectionJSON, err := json.Marshal(stored)
	if err != nil {
		s.internalError(w, r, err)
		return
	}
	next, hasNext := timing.Next(now)
	if !hasNext {
		unprocessable(w, "the schedule would never run")
		return
	}

	sched := store.Schedule{
		Name: name, JobSourceID: job.ID, Environment: req.Environment, Selection: selectionJSON, Inputs: inputsStored, Kind: timing.Kind,
		LocalTime: timing.LocalTime, Timezone: timing.Timezone, State: "active", OwnerID: principal.UserID, NextFireAt: &next,
	}
	for _, d := range timing.Weekdays {
		sched.Weekdays = append(sched.Weekdays, int(d))
	}
	if timing.Kind == schedule.Once {
		at := timing.OnceAt
		sched.OnceAt = &at
	}
	var saved store.Schedule
	status := http.StatusCreated
	err = s.auditedWrite(r, func(ctx context.Context, tx pgx.Tx) (audit.Event, error) {
		detail := map[string]any{"name": name, "job": job.JobID, "environment": req.Environment, "when": schedule.Describe(timing)}
		if existing == nil {
			owned, err := store.LockAndCountSchedulesOwnedBy(ctx, tx, principal.UserID)
			if err != nil {
				return audit.Event{}, err
			}
			if owned >= schedule.MaxPerOwner {
				return audit.Event{}, errTooManySchedules
			}
			saved, err = store.CreateSchedule(ctx, tx, sched)
			return audit.Event{Action: "schedule.create", TargetType: "schedule", TargetID: idString(saved.ID), Detail: detail}, err
		}
		// What follows is decided from the row as it is now, held until this commits: a pause or an
		// edit made since the request was first read is neither undone nor overwritten blindly.
		current, err := store.LockScheduleForUpdate(ctx, tx, existing.ID)
		if err != nil {
			return audit.Event{}, err
		}
		if !principal.Can(auth.ManageSchedules, world.target(current)) {
			return audit.Event{}, errNotYours
		}
		if current.OwnerID != principal.UserID {
			owned, err := store.LockAndCountSchedulesOwnedBy(ctx, tx, principal.UserID)
			if err != nil {
				return audit.Event{}, err
			}
			if owned >= schedule.MaxPerOwner {
				return audit.Event{}, errTooManySchedules
			}
		}
		sched.ID = current.ID
		sched.State, sched.PauseReason = current.State, current.PauseReason
		if sched.PauseReason == pauseReasonOwnerDisabled {
			sched.PauseReason = "" // taking it over is what that reason waited for
		}
		if sched.State == "done" {
			sched.State = "active" // a time in the future: it has something to fire
		}
		status = http.StatusOK
		saved, err = store.UpdateSchedule(ctx, tx, sched)
		detail["old_owner"], detail["new_owner"] = current.OwnerName, displayNameOf(principal)
		detail["old_owner_id"], detail["new_owner_id"] = current.OwnerID, principal.UserID
		return audit.Event{Action: "schedule.update", TargetType: "schedule", TargetID: idString(current.ID), Detail: detail}, err
	})
	switch {
	case errors.Is(err, errTooManySchedules):
		unprocessable(w, fmt.Sprintf("you already own %d schedules", schedule.MaxPerOwner))
		return
	case errors.Is(err, errNotYours):
		forbidden(w)
		return
	case err != nil:
		s.writeAccessError(w, r, err, "schedule")
		return
	}
	s.respondSchedule(w, r, principal, saved.ID, status)
}

var (
	errTooManySchedules = errors.New("too many schedules")
	errNotYours         = errors.New("not allowed to manage this schedule")
)

func displayNameOf(p auth.Principal) string {
	if p.Name != "" {
		return p.Name
	}
	return p.Email
}

// scheduleSaveError answers a refusal from the engine's check with its reason.
func (s *server) scheduleSaveError(w http.ResponseWriter, r *http.Request, err error) {
	var selection *engine.SelectionError
	var inputs *engine.InputsError
	var notSchedulable *engine.NotSchedulableError
	var foreign *engine.ForeignChangeError
	switch {
	case errors.As(err, &selection):
		unprocessableWithProblems(w, selection.Error(), selection.Problems)
	case errors.As(err, &inputs):
		unprocessableWithProblems(w, inputs.Error(), inputs.Problems)
	case errors.As(err, &notSchedulable):
		unprocessable(w, notSchedulable.Error())
	case errors.As(err, &foreign):
		writeError(w, http.StatusForbidden, codeForbidden, foreign.Error())
	case errors.Is(err, engine.ErrForbidden):
		forbidden(w)
	case errors.Is(err, engine.ErrNotRunnable):
		unprocessable(w, errorMessageOf(err))
	case errors.Is(err, store.ErrNotFound):
		unprocessable(w, "the job is not known")
	default:
		s.internalError(w, r, err)
	}
}

// scheduleToManage finds the schedule of the path and checks the caller holds
// manage_schedules for its target. It writes the refusal itself.
func (s *server) scheduleToManage(w http.ResponseWriter, r *http.Request) (store.Schedule, auth.Principal, bool) {
	principal, ok := s.principal(w, r)
	if !ok {
		return store.Schedule{}, principal, false
	}
	id, ok := pathID(r)
	if !ok {
		notFound(w, "schedule")
		return store.Schedule{}, principal, false
	}
	sched, err := store.GetSchedule(r.Context(), s.Pool, id)
	if errors.Is(err, store.ErrNotFound) {
		notFound(w, "schedule")
		return store.Schedule{}, principal, false
	}
	var world scheduleWorld
	if err == nil {
		world, err = s.loadScheduleWorld(r.Context())
	}
	if err != nil {
		s.internalError(w, r, err)
		return store.Schedule{}, principal, false
	}
	if !principal.Can(auth.ManageSchedules, world.target(sched)) {
		forbidden(w)
		return store.Schedule{}, principal, false
	}
	return sched, principal, true
}

var (
	errScheduleDone  = errors.New("this schedule is done; edit it to run it again")
	errOwnerDisabled = errors.New("the owner is disabled; edit the schedule to take it over")
	errTimePassed    = errors.New("its time has passed; edit the schedule to choose a new one")
)

// writeScheduleStateError answers the conflicts a pause or a resume can meet.
func (s *server) writeScheduleStateError(w http.ResponseWriter, r *http.Request, err error) {
	switch {
	case errors.Is(err, errScheduleDone), errors.Is(err, errOwnerDisabled), errors.Is(err, errTimePassed):
		writeError(w, http.StatusConflict, codeConflict, err.Error())
	default:
		s.writeAccessError(w, r, err, "schedule")
	}
}

// pauseSchedule and resumeSchedule decide from the schedule and its owner as
// they are while the row is locked, not from what the request first read.
func (s *server) pauseSchedule(w http.ResponseWriter, r *http.Request) {
	sched, principal, ok := s.scheduleToManage(w, r)
	if !ok {
		return
	}
	err := s.auditedWrite(r, func(ctx context.Context, tx pgx.Tx) (audit.Event, error) {
		current, err := store.LockScheduleForUpdate(ctx, tx, sched.ID)
		if err != nil {
			return audit.Event{}, err
		}
		switch current.State {
		case "done":
			return audit.Event{}, errScheduleDone
		case "paused":
			return audit.Event{}, errAlreadyInState
		}
		err = store.SetScheduleState(ctx, tx, current.ID, "paused", "")
		return audit.Event{Action: "schedule.pause", TargetType: "schedule", TargetID: idString(current.ID),
			Detail: map[string]any{"name": current.Name, "reason": ""}}, err
	})
	if err != nil && !errors.Is(err, errAlreadyInState) {
		s.writeScheduleStateError(w, r, err)
		return
	}
	s.respondSchedule(w, r, principal, sched.ID, http.StatusOK)
}

// errAlreadyInState means the schedule is already what the request asked for: nothing to write, nothing to audit.
var errAlreadyInState = errors.New("already in that state")

func (s *server) resumeSchedule(w http.ResponseWriter, r *http.Request) {
	sched, principal, ok := s.scheduleToManage(w, r)
	if !ok {
		return
	}
	err := s.auditedWrite(r, func(ctx context.Context, tx pgx.Tx) (audit.Event, error) {
		current, err := store.LockScheduleForUpdate(ctx, tx, sched.ID)
		if err != nil {
			return audit.Event{}, err
		}
		switch current.State {
		case "done":
			return audit.Event{}, errScheduleDone
		case "active":
			return audit.Event{}, errAlreadyInState
		}
		owner, err := store.UserByID(ctx, tx, current.OwnerID)
		if err != nil {
			return audit.Event{}, err
		}
		if owner.Disabled {
			return audit.Event{}, errOwnerDisabled
		}
		// The time it was waiting for may be long past: count from now.
		next, hasNext := timingOf(current).Next(s.Now())
		if !hasNext {
			return audit.Event{}, errTimePassed
		}
		if err := store.SetScheduleState(ctx, tx, current.ID, "active", ""); err != nil {
			return audit.Event{}, err
		}
		err = store.SetNextFire(ctx, tx, current.ID, &next, "active", nil)
		return audit.Event{Action: "schedule.resume", TargetType: "schedule", TargetID: idString(current.ID),
			Detail: map[string]any{"name": current.Name}}, err
	})
	if err != nil && !errors.Is(err, errAlreadyInState) {
		s.writeScheduleStateError(w, r, err)
		return
	}
	s.respondSchedule(w, r, principal, sched.ID, http.StatusOK)
}

func (s *server) deleteSchedule(w http.ResponseWriter, r *http.Request) {
	sched, _, ok := s.scheduleToManage(w, r)
	if !ok {
		return
	}
	err := s.auditedWrite(r, func(ctx context.Context, tx pgx.Tx) (audit.Event, error) {
		err := store.DeleteSchedule(ctx, tx, sched.ID)
		return audit.Event{Action: "schedule.delete", TargetType: "schedule", TargetID: idString(sched.ID),
			Detail: map[string]any{"name": sched.Name, "job": sched.JobID, "environment": sched.Environment, "owner": sched.OwnerName}}, err
	})
	if err != nil {
		s.writeAccessError(w, r, err, "schedule")
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

// inputsJSON is the stored inputs of a schedule as a JSON object, {} when unset.
func inputsJSON(raw []byte) json.RawMessage {
	if len(raw) == 0 {
		return json.RawMessage("{}")
	}
	return json.RawMessage(raw)
}
