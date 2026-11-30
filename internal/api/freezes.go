package api

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"slices"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/jackc/pgx/v5"

	"github.com/rcss-labs/yumdrake/internal/audit"
	"github.com/rcss-labs/yumdrake/internal/auth"
	"github.com/rcss-labs/yumdrake/internal/spec"
	"github.com/rcss-labs/yumdrake/internal/store"
)

const (
	// maxFreezeLength is the longest a freeze may last from the moment it is made.
	maxFreezeLength = 30 * 24 * time.Hour
	// maxFreezeReasonRunes bounds the reason, which is shown in run wait reasons and messages.
	maxFreezeReasonRunes = 300
	// endedFreezeWindow and endedFreezeLimit bound the ended freezes the list shows.
	endedFreezeWindow = 30 * 24 * time.Hour
	endedFreezeLimit  = 50
)

func (s *server) freezeRoutes() []routeDef {
	return []routeDef{
		{"GET /api/v1/freezes", auth.View, s.listFreezes},
		{"POST /api/v1/admin/freezes", auth.Freeze, s.createFreeze},
		{"DELETE /api/v1/admin/freezes/{id}", auth.LiftFreeze, s.liftFreeze},
	}
}

type freezeResponse struct {
	ID          int64  `json:"id"`
	Environment string `json:"environment"`
	// Jobs are the job ids the freeze covers; empty means every job.
	Jobs          []string   `json:"jobs"`
	Reason        string     `json:"reason"`
	CreatedBy     int64      `json:"created_by"`
	CreatedByName string     `json:"created_by_name"`
	CreatedAt     time.Time  `json:"created_at"`
	ExpiresAt     time.Time  `json:"expires_at"`
	EndedAt       *time.Time `json:"ended_at"`
	// EndedByName is the lifter's name, or their email; "" unless the freeze was lifted.
	EndedByName string `json:"ended_by_name"`
	Active      bool   `json:"active"`
}

type freezeListResponse struct {
	Active []freezeResponse `json:"active"`
	Ended  []freezeResponse `json:"ended"`
}

// freezeView shapes a freeze for the API. ended_at is null while the freeze
// is active; names are looked up through names, a cache for one response.
func (s *server) freezeView(ctx context.Context, names map[int64]string, f store.Freeze, now time.Time) (freezeResponse, error) {
	creator, err := s.personName(ctx, names, f.CreatedBy)
	if err != nil {
		return freezeResponse{}, err
	}
	view := freezeResponse{
		ID: f.ID, Environment: f.Environment, Jobs: nonNilStrings(f.Jobs), Reason: f.Reason,
		CreatedBy: f.CreatedBy, CreatedByName: creator,
		CreatedAt: f.CreatedAt.UTC(), ExpiresAt: f.ExpiresAt.UTC(),
		Active: f.LiftedAt == nil && f.ExpiresAt.After(now),
	}
	if !view.Active {
		at := endedAt(f).UTC()
		view.EndedAt = &at
	}
	if f.LiftedBy != nil {
		lifter, err := s.personName(ctx, names, *f.LiftedBy)
		if err != nil {
			return freezeResponse{}, err
		}
		view.EndedByName = lifter
	}
	return view, nil
}

// endedAt is when the freeze stopped applying: lifted, or expired, whichever came first.
func endedAt(f store.Freeze) time.Time {
	if f.LiftedAt != nil && f.LiftedAt.Before(f.ExpiresAt) {
		return *f.LiftedAt
	}
	return f.ExpiresAt
}

func (s *server) listFreezes(w http.ResponseWriter, r *http.Request) {
	now := s.Now()
	all, err := store.ListFreezes(r.Context(), s.Pool, 500)
	if err != nil {
		s.internalError(w, r, err)
		return
	}
	out := freezeListResponse{Active: []freezeResponse{}, Ended: []freezeResponse{}}
	names := map[int64]string{}
	// ListFreezes is newest first; active ones are shown oldest first.
	for i := len(all) - 1; i >= 0; i-- {
		if f := all[i]; f.LiftedAt == nil && f.ExpiresAt.After(now) {
			view, err := s.freezeView(r.Context(), names, f, now)
			if err != nil {
				s.internalError(w, r, err)
				return
			}
			out.Active = append(out.Active, view)
		}
	}
	for _, f := range all {
		active := f.LiftedAt == nil && f.ExpiresAt.After(now)
		if !active && endedAt(f).After(now.Add(-endedFreezeWindow)) && len(out.Ended) < endedFreezeLimit {
			view, err := s.freezeView(r.Context(), names, f, now)
			if err != nil {
				s.internalError(w, r, err)
				return
			}
			out.Ended = append(out.Ended, view)
		}
	}
	writeJSON(w, http.StatusOK, out)
}

// nonNilStrings keeps a list a JSON array when it is empty.
func nonNilStrings(list []string) []string {
	if list == nil {
		return []string{}
	}
	return list
}

type createFreezeRequest struct {
	Environment string     `json:"environment"`
	Jobs        []string   `json:"jobs"` // job ids; empty or absent means every job
	Reason      string     `json:"reason"`
	ExpiresAt   *time.Time `json:"expires_at"`
}

func (s *server) createFreeze(w http.ResponseWriter, r *http.Request) {
	var req createFreezeRequest
	if !decodeBody(w, r, &req) {
		return
	}
	now := s.Now()
	if problem := validateFreeze(req, now); problem != "" {
		invalid(w, problem)
		return
	}
	jobs := uniqueStrings(req.Jobs)
	// The environment must exist before its label, and so the permission, is known.
	if problem, err := s.unknownFreezeTarget(r.Context(), req.Environment, nil); err != nil {
		s.internalError(w, r, err)
		return
	} else if problem != "" {
		invalid(w, problem)
		return
	}
	principal, _ := PrincipalFrom(r.Context())
	label, _, err := s.environmentLabel(r.Context(), req.Environment)
	if err != nil {
		s.internalError(w, r, err)
		return
	}
	if !principal.Can(auth.Freeze, auth.Target{Label: label, Environment: req.Environment}) {
		forbidden(w)
		return
	}
	if problem, err := s.unknownFreezeTarget(r.Context(), req.Environment, jobs); err != nil {
		s.internalError(w, r, err)
		return
	} else if problem != "" {
		invalid(w, problem)
		return
	}
	var created store.Freeze
	err = s.auditedWrite(r, func(ctx context.Context, tx pgx.Tx) (audit.Event, error) {
		var err error
		created, err = store.CreateFreeze(ctx, tx, store.Freeze{
			Environment: req.Environment, Jobs: jobs, Reason: strings.TrimSpace(req.Reason),
			CreatedBy: principal.UserID, CreatedAt: now, ExpiresAt: *req.ExpiresAt,
		})
		return audit.Event{Action: "freeze.create", TargetType: "freeze", TargetID: idString(created.ID), Detail: map[string]any{
			"environment": created.Environment, "jobs": nonNilStrings(created.Jobs), "reason": created.Reason, "expires_at": created.ExpiresAt.UTC(),
		}}, err
	})
	if err != nil {
		s.writeAccessError(w, r, err, "freeze")
		return
	}
	view, err := s.freezeView(r.Context(), map[int64]string{}, created, now)
	if err != nil {
		s.internalError(w, r, err)
		return
	}
	writeJSON(w, http.StatusCreated, view)
}

// validateFreeze returns what is wrong with a create request, or "".
func validateFreeze(req createFreezeRequest, now time.Time) string {
	reason := strings.TrimSpace(req.Reason)
	switch {
	case reason == "":
		return "reason is required"
	case utf8.RuneCountInString(reason) > maxFreezeReasonRunes:
		return "reason is too long"
	case req.Environment == "":
		return "environment is required"
	case !environmentPattern.MatchString(req.Environment):
		return "environment must be an environment name: lower case letters, digits and hyphens, at most 63 characters"
	case slices.ContainsFunc(req.Jobs, func(id string) bool { return strings.TrimSpace(id) == "" }):
		return "job ids must not be empty"
	case req.ExpiresAt == nil:
		return "expires_at is required"
	case !req.ExpiresAt.After(now):
		return "expires_at must be in the future"
	case req.ExpiresAt.After(now.Add(maxFreezeLength)):
		return "expires_at must be at most 30 days from now"
	}
	return ""
}

// uniqueStrings drops repeats and keeps the first occurrence's order.
func uniqueStrings(list []string) []string {
	out := make([]string, 0, len(list))
	for _, item := range list {
		if !slices.Contains(out, item) {
			out = append(out, item)
		}
	}
	return out
}

// unknownFreezeTarget returns what is wrong with the environment or job ids of
// a create request, checked against the active inventory and the registered
// jobs, or "".
func (s *server) unknownFreezeTarget(ctx context.Context, environment string, jobs []string) (string, error) {
	snapshot, active, err := store.ActiveSnapshot(ctx, s.Pool)
	if err != nil {
		return "", err
	}
	if !active {
		return "no inventory is active, so there is no environment to freeze", nil
	}
	var inventory spec.Inventory
	if err := json.Unmarshal(snapshot.Inventory, &inventory); err != nil {
		return "", fmt.Errorf("decode active inventory: %w", err)
	}
	target, ok := inventory.Environment(environment)
	if !ok {
		return fmt.Sprintf("environment %q is not in the inventory", environment), nil
	}
	if len(jobs) == 0 {
		return "", nil
	}
	sources, err := store.ListJobSources(ctx, s.Pool)
	if err != nil {
		return "", err
	}
	for _, job := range jobs {
		index := slices.IndexFunc(sources, func(source store.JobSource) bool { return source.JobID == job })
		if index < 0 {
			return fmt.Sprintf("job %q is not a known job", job), nil
		}
		labels, err := lastGoodLabels(sources[index])
		if err != nil {
			return "", err
		}
		if !slices.Contains(labels, target.Label) {
			return fmt.Sprintf("job %q cannot run in environment %q (label %q)", job, environment, target.Label), nil
		}
	}
	return "", nil
}

func (s *server) liftFreeze(w http.ResponseWriter, r *http.Request) {
	id, ok := pathID(r)
	if !ok {
		notFound(w, "freeze")
		return
	}
	principal, _ := PrincipalFrom(r.Context())
	freeze, err := store.GetFreeze(r.Context(), s.Pool, id)
	if err != nil {
		s.writeAccessError(w, r, err, "freeze")
		return
	}
	// An environment that left the inventory has no label: only a grant that
	// names no label (unscoped, or by environment name) covers it.
	label, _, err := s.environmentLabel(r.Context(), freeze.Environment)
	if err != nil {
		s.internalError(w, r, err)
		return
	}
	if !principal.Can(auth.LiftFreeze, auth.Target{Label: label, Environment: freeze.Environment}) {
		forbidden(w)
		return
	}
	err = s.auditedWrite(r, func(ctx context.Context, tx pgx.Tx) (audit.Event, error) {
		if err := store.LiftFreeze(ctx, tx, id, principal.UserID, s.Now()); err != nil {
			return audit.Event{}, err
		}
		return audit.Event{Action: "freeze.lift", TargetType: "freeze", TargetID: idString(id)}, nil
	})
	if err != nil {
		s.writeAccessError(w, r, err, "freeze")
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

// environmentLabel returns the label of an environment of the active
// inventory; found is false (and label "") when there is no active inventory
// or the environment is not in it.
func (s *server) environmentLabel(ctx context.Context, environment string) (label string, found bool, err error) {
	snapshot, active, err := store.ActiveSnapshot(ctx, s.Pool)
	if err != nil || !active {
		return "", false, err
	}
	var inventory spec.Inventory
	if err := json.Unmarshal(snapshot.Inventory, &inventory); err != nil {
		return "", false, fmt.Errorf("decode active inventory: %w", err)
	}
	target, ok := inventory.Environment(environment)
	if !ok {
		return "", false, nil
	}
	return target.Label, true, nil
}

// lastGoodLabels returns the environment labels the job's last good
// definition allows: [] (never nil) when it has none.
func lastGoodLabels(job store.JobSource) ([]string, error) {
	if job.LastGood == nil {
		return []string{}, nil
	}
	var definition spec.Job
	if err := json.Unmarshal(job.LastGood, &definition); err != nil {
		return nil, fmt.Errorf("decode last good of job source %d: %w", job.ID, err)
	}
	return nonNilStrings(definition.Labels), nil
}
