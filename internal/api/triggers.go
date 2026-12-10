package api

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/rcss-labs/yumdrake/internal/audit"
	"github.com/rcss-labs/yumdrake/internal/auth"
	"github.com/rcss-labs/yumdrake/internal/engine"
	"github.com/rcss-labs/yumdrake/internal/spec"
	"github.com/rcss-labs/yumdrake/internal/store"
)

// triggerFiringsShown is how many firings a trigger's page lists.
const triggerFiringsShown = 20

// triggerRoutes: everyone who can sign in sees a job's triggers. Switching one
// on needs the permission to run the job in its environment (checked against
// that environment); switching off, pausing and resuming belong to the owner and
// to whoever holds manage_schedules for the target.
func (s *server) triggerRoutes() []routeDef {
	return []routeDef{
		{"GET /api/v1/jobs/{id}/triggers", auth.View, s.listTriggers},
		{"GET /api/v1/jobs/{id}/triggers/{name}", auth.View, s.getTrigger},
		{"POST /api/v1/jobs/{id}/triggers/{name}/enable", auth.View, s.enableTrigger},
		{"POST /api/v1/jobs/{id}/triggers/{name}/disable", auth.View, s.disableTrigger},
		{"POST /api/v1/jobs/{id}/triggers/{name}/pause", auth.View, s.pauseTrigger},
		{"POST /api/v1/jobs/{id}/triggers/{name}/resume", auth.View, s.resumeTrigger},
	}
}

type triggerFiringView struct {
	Outcome string    `json:"outcome"`
	Reason  string    `json:"reason"`
	Detail  string    `json:"detail"`
	FiredAt time.Time `json:"fired_at"`
	RunID   *int64    `json:"run_id"`
}

type triggerView struct {
	// ID is the trigger's number once it has been switched on; webhook requests name it.
	ID          *int64 `json:"id"`
	Name        string `json:"name"`
	On          string `json:"on"`
	Group       string `json:"group"`
	Match       string `json:"match"`
	Environment string `json:"environment"`
	Label       string `json:"label"`
	Secret      string `json:"secret"`
	// AllowApproval says runs of this trigger may wait for approval.
	AllowApproval bool              `json:"allow_approval"`
	Inputs        map[string]string `json:"inputs"`
	// State is "off", "active" or "paused".
	State       string `json:"state"`
	OffReason   string `json:"off_reason"`
	PauseReason string `json:"pause_reason"`
	OwnerID     *int64 `json:"owner_id"`
	OwnerName   string `json:"owner_name"`
	// FireURL is where a webhook trigger takes requests; "" until it is switched on.
	FireURL        string             `json:"fire_url"`
	NextLookAt     *time.Time         `json:"next_look_at"`
	PollError      string             `json:"poll_error"`
	PendingVersion string             `json:"pending_version"`
	LastFiring     *triggerFiringView `json:"last_firing"`
	// CanEnable says whether the caller may switch it on (they may run the job there).
	CanEnable bool `json:"can_enable"`
	// CanManage says whether the caller may switch it off, pause and resume it.
	CanManage bool `json:"can_manage"`
}

type triggerListResponse struct {
	Triggers []triggerView `json:"triggers"`
}

type triggerDetailResponse struct {
	triggerView
	Firings []triggerFiringView `json:"firings"`
}

func firingOfTrigger(f store.TriggerFiring) triggerFiringView {
	return triggerFiringView{Outcome: f.Outcome, Reason: f.Reason, Detail: f.Detail, FiredAt: f.FiredAt.UTC(), RunID: f.RunID}
}

// triggerWorld is a job's triggers as its file declares them and as people have switched them on.
type triggerWorld struct {
	source    store.JobSource
	job       spec.Job
	labels    map[string]string
	rows      map[string]store.Trigger
	publicURL string
}

func (s *server) loadTriggerWorld(ctx context.Context, source store.JobSource) (triggerWorld, error) {
	world := triggerWorld{source: source, rows: map[string]store.Trigger{}, publicURL: s.PublicURL}
	if len(source.LastGood) > 0 {
		if err := json.Unmarshal(source.LastGood, &world.job); err != nil {
			return world, fmt.Errorf("decode job: %w", err)
		}
	}
	scheduleWorld, err := s.loadScheduleWorld(ctx)
	if err != nil {
		return world, err
	}
	world.labels = scheduleWorld.labels
	rows, err := store.ListTriggers(ctx, s.Pool, source.ID)
	if err != nil {
		return world, err
	}
	for _, row := range rows {
		world.rows[row.Name] = row
	}
	return world, nil
}

func (w triggerWorld) target(environment string) auth.Target {
	return auth.Target{Label: w.labels[environment], Environment: environment, FolderID: w.source.FolderID}
}

func (w triggerWorld) view(p auth.Principal, declared spec.Trigger) triggerView {
	inputs := declared.Inputs
	if inputs == nil {
		inputs = map[string]string{}
	}
	view := triggerView{
		Name: declared.Name, On: declared.On, Group: declared.Group, Match: declared.Match, Environment: declared.Environment,
		Label: w.labels[declared.Environment], Secret: declared.Secret, AllowApproval: declared.AllowApproval, Inputs: inputs, State: "off",
		CanEnable: p.Can(auth.Run, w.target(declared.Environment)),
	}
	row, switchedOn := w.rows[declared.Name]
	if !switchedOn {
		return view
	}
	id, owner := row.ID, row.OwnerID
	view.ID, view.OwnerID, view.OwnerName = &id, &owner, row.OwnerName
	view.State, view.OffReason, view.PauseReason = row.State, row.OffReason, row.PauseReason
	if row.State != "off" && (row.Definition != declared.Definition(w.job) || row.Kind != declared.On) {
		// The file changed and the sync has not got to the row yet: it is off as far as anyone is concerned.
		view.State, view.OffReason = "off", "the trigger's definition changed in the job's file; switch it on again to accept the change"
	}
	view.CanManage = ownsTrigger(p, row.OwnerID) || p.Can(auth.ManageSchedules, w.target(declared.Environment))
	if declared.On == spec.TriggerWebhook {
		view.FireURL = fmt.Sprintf("%s/api/v1/triggers/%d/fire", w.publicURL, row.ID)
	}
	if view.State == "active" && declared.On == spec.TriggerNewVersion {
		view.NextLookAt = utcPtr(row.NextPollAt)
	}
	view.PollError, view.PendingVersion = row.PollError, row.Pending
	if row.LastFiring != nil {
		f := firingOfTrigger(*row.LastFiring)
		view.LastFiring = &f
	}
	return view
}

func (s *server) listTriggers(w http.ResponseWriter, r *http.Request) {
	principal, ok := s.principal(w, r)
	if !ok {
		return
	}
	source, ok := s.jobFromPath(w, r)
	if !ok {
		return
	}
	world, err := s.loadTriggerWorld(r.Context(), source)
	if err != nil {
		s.internalError(w, r, err)
		return
	}
	out := triggerListResponse{Triggers: make([]triggerView, 0, len(world.job.Triggers))}
	for _, declared := range world.job.Triggers {
		out.Triggers = append(out.Triggers, world.view(principal, declared))
	}
	writeJSON(w, http.StatusOK, out)
}

// triggerOf finds the job and the declared trigger of the path.
func (s *server) triggerOf(w http.ResponseWriter, r *http.Request) (triggerWorld, spec.Trigger, auth.Principal, bool) {
	principal, ok := s.principal(w, r)
	if !ok {
		return triggerWorld{}, spec.Trigger{}, principal, false
	}
	source, ok := s.jobFromPath(w, r)
	if !ok {
		return triggerWorld{}, spec.Trigger{}, principal, false
	}
	world, err := s.loadTriggerWorld(r.Context(), source)
	if err != nil {
		s.internalError(w, r, err)
		return triggerWorld{}, spec.Trigger{}, principal, false
	}
	declared, found := world.job.Trigger(r.PathValue("name"))
	if !found {
		notFound(w, "trigger")
		return triggerWorld{}, spec.Trigger{}, principal, false
	}
	return world, declared, principal, true
}

func (s *server) respondTrigger(w http.ResponseWriter, r *http.Request, source store.JobSource, principal auth.Principal, name string, status int) {
	world, err := s.loadTriggerWorld(r.Context(), source)
	if err != nil {
		s.internalError(w, r, err)
		return
	}
	declared, found := world.job.Trigger(name)
	if !found {
		notFound(w, "trigger")
		return
	}
	out := triggerDetailResponse{triggerView: world.view(principal, declared), Firings: []triggerFiringView{}}
	if row, switchedOn := world.rows[name]; switchedOn {
		firings, err := store.ListTriggerFirings(r.Context(), s.Pool, row.ID, triggerFiringsShown)
		if err != nil {
			s.internalError(w, r, err)
			return
		}
		for _, f := range firings {
			out.Firings = append(out.Firings, firingOfTrigger(f))
		}
	}
	writeJSON(w, status, out)
}

func (s *server) getTrigger(w http.ResponseWriter, r *http.Request) {
	world, declared, principal, ok := s.triggerOf(w, r)
	if !ok {
		return
	}
	s.respondTrigger(w, r, world.source, principal, declared.Name, http.StatusOK)
}

var errTriggerConflict = errors.New("trigger conflict")

// errFirstLookRefused means the versions could not be listed, so the trigger was left as it was.
type errFirstLookRefused struct{ reason string }

func (e *errFirstLookRefused) Error() string { return "the trigger was not resumed: " + e.reason }

// enableTrigger switches the trigger on as the caller, who becomes its owner.
// What they switch on is what the job's file says now; a webhook trigger's
// secret must exist.
func (s *server) enableTrigger(w http.ResponseWriter, r *http.Request) {
	world, declared, principal, ok := s.triggerOf(w, r)
	if !ok {
		return
	}
	if _, known := world.labels[declared.Environment]; !known {
		unprocessable(w, fmt.Sprintf("environment %q is not in the inventory", declared.Environment))
		return
	}
	if !principal.Can(auth.Run, world.target(declared.Environment)) {
		forbidden(w)
		return
	}
	if !world.source.Runnable {
		writeError(w, http.StatusConflict, codeConflict, "the job has problems, so a trigger cannot be switched on")
		return
	}
	if declared.On == spec.TriggerWebhook {
		if _, err := store.SecretByName(r.Context(), s.Pool, declared.Secret); errors.Is(err, store.ErrNotFound) {
			unprocessable(w, fmt.Sprintf("the secret %q is not defined; define it on the Secrets screen first", declared.Secret))
			return
		} else if err != nil {
			s.internalError(w, r, err)
			return
		}
	}
	final, problems := world.job.CheckInputs(declared.Inputs)
	if len(problems) > 0 {
		unprocessableWithProblems(w, "the trigger's inputs are not valid", problemsOf(problems))
		return
	}
	stored, err := json.Marshal(final)
	if err != nil {
		s.internalError(w, r, err)
		return
	}
	// The first look at a new-version trigger's versions is made now, so that
	// only a version published after this call returns can start a run; if the
	// versions cannot be listed the trigger stays as it was.
	var baseline []byte
	if declared.On == spec.TriggerNewVersion {
		var reason string
		var err error
		if baseline, reason, err = s.firstLook(r.Context(), world.job, declared); err != nil {
			s.internalError(w, r, err)
			return
		} else if reason != "" {
			writeError(w, http.StatusServiceUnavailable, codeUnavailable, "the trigger was not switched on: "+reason)
			return
		}
	}
	err = s.auditedWrite(r, func(ctx context.Context, tx pgx.Tx) (audit.Event, error) {
		previous, hadPrevious := world.rows[declared.Name]
		saved, err := store.SwitchOnTrigger(ctx, tx, store.Trigger{
			JobSourceID: world.source.ID, Name: declared.Name, Kind: declared.On, Definition: declared.Definition(world.job),
			Environment: declared.Environment, Inputs: stored, OwnerID: principal.UserID, Baseline: baseline,
		}, s.Now())
		detail := map[string]any{"job": world.source.JobID, "trigger": declared.Name, "kind": declared.On, "environment": declared.Environment, "owner": displayNameOf(principal)}
		if hadPrevious {
			detail["previous_owner"], detail["previous_state"] = previous.OwnerName, previous.State
		}
		return audit.Event{Action: "trigger.enable", TargetType: "trigger", TargetID: idString(saved.ID), Detail: detail}, err
	})
	if err != nil {
		s.writeAccessError(w, r, err, "trigger")
		return
	}
	s.respondTrigger(w, r, world.source, principal, declared.Name, http.StatusOK)
}

// firstLook lists the versions a new-version trigger watches and returns what
// exists now as its baseline. reason is why that could not be done, "" when it was.
func (s *server) firstLook(ctx context.Context, job spec.Job, declared spec.Trigger) (baseline []byte, reason string, err error) {
	if s.Versions == nil {
		return nil, "version lists are not available", nil
	}
	_, inventory, _, active, err := s.inventoryView(ctx)
	if err != nil {
		return nil, "", err
	}
	if !active {
		return nil, "no inventory is active", nil
	}
	listed, err := s.Versions.ForJob(ctx, job, inventory, declared.Environment)
	if err != nil {
		return nil, "the versions could not be listed: " + err.Error(), nil
	}
	baseline, err = engine.FirstLookBaseline(declared, listed)
	if err != nil {
		return nil, err.Error(), nil
	}
	return baseline, "", nil
}

// ownsTrigger reports whether p may manage the trigger as its owner. A limited
// token is not let through on that: it may do only what its own grants say, so
// it needs manage_schedules like anyone else.
func ownsTrigger(p auth.Principal, ownerID int64) bool {
	return p.UserID == ownerID && !p.Limited()
}

// triggerToManage finds the switched-on trigger and checks the caller owns it
// or holds manage_schedules for its target.
func (s *server) triggerToManage(w http.ResponseWriter, r *http.Request) (triggerWorld, store.Trigger, auth.Principal, bool) {
	world, declared, principal, ok := s.triggerOf(w, r)
	if !ok {
		return triggerWorld{}, store.Trigger{}, principal, false
	}
	row, switchedOn := world.rows[declared.Name]
	if !switchedOn {
		writeError(w, http.StatusConflict, codeConflict, "the trigger was never switched on")
		return triggerWorld{}, store.Trigger{}, principal, false
	}
	if !ownsTrigger(principal, row.OwnerID) && !principal.Can(auth.ManageSchedules, world.target(row.Environment)) {
		forbidden(w)
		return triggerWorld{}, store.Trigger{}, principal, false
	}
	return world, row, principal, true
}

// changeTrigger holds the trigger's row and applies change to it as it is now.
func (s *server) changeTrigger(w http.ResponseWriter, r *http.Request, action string, change func(ctx context.Context, tx pgx.Tx, current store.Trigger, actor auth.Principal) error) {
	world, row, principal, ok := s.triggerToManage(w, r)
	if !ok {
		return
	}
	err := s.auditedWrite(r, func(ctx context.Context, tx pgx.Tx) (audit.Event, error) {
		current, err := store.LockTriggerForUpdate(ctx, tx, row.ID)
		if err != nil {
			return audit.Event{}, err
		}
		if err := change(ctx, tx, current, principal); err != nil {
			return audit.Event{}, err
		}
		return audit.Event{Action: action, TargetType: "trigger", TargetID: idString(current.ID),
			Detail: map[string]any{"job": world.source.JobID, "trigger": current.Name}}, nil
	})
	switch {
	case errors.Is(err, errAlreadyInState):
		s.respondTrigger(w, r, world.source, principal, row.Name, http.StatusOK)
	case errors.Is(err, errTriggerConflict) || errors.Is(err, errOwnerDisabled):
		writeError(w, http.StatusConflict, codeConflict, err.Error())
	case errors.As(err, new(*errFirstLookRefused)):
		writeError(w, http.StatusServiceUnavailable, codeUnavailable, err.Error())
	case err != nil:
		s.writeAccessError(w, r, err, "trigger")
	default:
		s.respondTrigger(w, r, world.source, principal, row.Name, http.StatusOK)
	}
}

func (s *server) disableTrigger(w http.ResponseWriter, r *http.Request) {
	s.changeTrigger(w, r, "trigger.disable", func(ctx context.Context, tx pgx.Tx, current store.Trigger, actor auth.Principal) error {
		if current.State == "off" {
			return errAlreadyInState
		}
		return store.SetTriggerState(ctx, tx, current.ID, "off", "", "switched off by "+displayNameOf(actor))
	})
}

func (s *server) pauseTrigger(w http.ResponseWriter, r *http.Request) {
	s.changeTrigger(w, r, "trigger.pause", func(ctx context.Context, tx pgx.Tx, current store.Trigger, _ auth.Principal) error {
		switch current.State {
		case "off":
			return fmt.Errorf("%w: it is switched off", errTriggerConflict)
		case "paused":
			return errAlreadyInState
		}
		return store.SetTriggerState(ctx, tx, current.ID, "paused", "", "")
	})
}

func (s *server) resumeTrigger(w http.ResponseWriter, r *http.Request) {
	s.changeTrigger(w, r, "trigger.resume", func(ctx context.Context, tx pgx.Tx, current store.Trigger, _ auth.Principal) error {
		switch current.State {
		case "off":
			return fmt.Errorf("%w: it is switched off; switch it on again", errTriggerConflict)
		case "active":
			return errAlreadyInState
		}
		owner, err := store.UserByID(ctx, tx, current.OwnerID)
		if err != nil {
			return err
		}
		if owner.Disabled {
			return errOwnerDisabled
		}
		var baseline []byte
		if current.Kind == spec.TriggerNewVersion {
			source, err := store.GetJobSource(ctx, tx, current.JobSourceID)
			if err != nil {
				return err
			}
			var job spec.Job
			if err := json.Unmarshal(source.LastGood, &job); err != nil {
				return fmt.Errorf("decode job: %w", err)
			}
			declared, found := job.Trigger(current.Name)
			if !found {
				return fmt.Errorf("%w: the trigger is no longer in the job's file; switch it on again after the file is fixed", errTriggerConflict)
			}
			var reason string
			if baseline, reason, err = s.firstLook(ctx, job, declared); err != nil {
				return err
			} else if reason != "" {
				return &errFirstLookRefused{reason}
			}
		}
		return store.ResumeTrigger(ctx, tx, current.ID, s.Now(), baseline)
	})
}

// problemsOf wraps the plain problems CheckInputs returns.
func problemsOf(texts []string) spec.Problems {
	problems := make(spec.Problems, 0, len(texts))
	for _, text := range texts {
		problems = append(problems, spec.Problem{Message: text})
	}
	return problems
}
