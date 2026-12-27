package api

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"slices"
	"strconv"
	"time"
	"unicode/utf8"

	"github.com/rcss-labs/yumdrake/internal/auth"
	"github.com/rcss-labs/yumdrake/internal/engine"
	"github.com/rcss-labs/yumdrake/internal/logs"
	"github.com/rcss-labs/yumdrake/internal/spec"
	"github.com/rcss-labs/yumdrake/internal/store"
)

const (
	maxRunListLimit = 100
	maxLogLimit     = 1000
)

var (
	runStates = []string{"resolving", "planned", "waiting_approval", "queued", "running", "cancelling", "needs_reconciliation",
		"succeeded", "partially_succeeded", "failed", "cancelled", "rejected", "expired", "invalidated"}
	legStates  = []string{"pending", "queued", "claimed", "running", "succeeded", "failed", "skipped", "cancelled", "unknown"}
	logLevels  = []string{"info", "ok", "warn", "error"}
	finalRuns  = map[string]bool{"succeeded": true, "partially_succeeded": true, "failed": true, "cancelled": true, "rejected": true, "expired": true, "invalidated": true}
	knownState = func(list []string) map[string]bool {
		m := map[string]bool{}
		for _, s := range list {
			m[s] = true
		}
		return m
	}
)

// runRoutes are the run endpoints. Permissions that depend on the run's target
// (run, cancel, restore, view_logs) are checked after the run is found: a
// grant scoped to a label, environment or folder cannot be judged before the
// run is known, so those routes need only view at the route level. Releasing
// locks is for administrators: manage_access at the route, admin in the engine.
func (s *server) runRoutes() []routeDef {
	return []routeDef{
		{"POST /api/v1/jobs/{id}/runs", auth.View, s.createRun},
		{"GET /api/v1/runs", auth.View, s.listRuns},
		{"GET /api/v1/runs/filters", auth.View, s.listRunFilters},
		{"GET /api/v1/runs/{id}", auth.View, s.getRun},
		{"GET /api/v1/runs/{id}/log", auth.View, s.getRunLog},
		{"GET /api/v1/runs/{id}/plan", auth.View, s.getRunPlan},
		{"GET /api/v1/runs/{id}/changes", auth.View, s.getRunChanges},
		{"GET /api/v1/runs/{id}/handoff", auth.View, s.getRunHandoff},
		{"GET /api/v1/runs/{id}/blockers", auth.View, s.getRunBlockers},
		{"GET /api/v1/runs/{id}/events", auth.View, s.streamEvents},
		{"POST /api/v1/runs/{id}/start", auth.View, s.startRun},
		{"POST /api/v1/runs/{id}/cancel", auth.View, s.cancelRun},
		{"POST /api/v1/runs/{id}/restore", auth.View, s.restoreRun},
		{"POST /api/v1/runs/{id}/rerun-failed", auth.View, s.rerunFailed},
		{"GET /api/v1/approvals", auth.View, s.listApprovals},
		{"POST /api/v1/runs/{id}/approve", auth.View, s.approveRun},
		{"POST /api/v1/runs/{id}/reject", auth.View, s.rejectRun},
		{"POST /api/v1/runs/{id}/legs/{leg}/reconcile", auth.View, s.reconcileLeg},
		{"POST /api/v1/runs/{id}/legs/{leg}/check-again", auth.View, s.checkLegAgain},
		{"POST /api/v1/admin/runs/{id}/release-locks", auth.ManageAccess, s.releaseLocks},
		{"POST /api/v1/runs/{id}/emergency-start", auth.View, s.requestEmergencyStart},
		{"POST /api/v1/runs/{id}/emergency-start/confirm", auth.View, s.confirmEmergencyStart},
	}
}

// ---- response shapes ----

type stepView struct {
	ID          int64  `json:"id"`
	Name        string `json:"name"`
	Use         string `json:"use"`
	Group       string `json:"group"`
	Position    int    `json:"position"`
	MaxParallel int    `json:"max_parallel"`
	// RetryAttempts is how many tries the step may have in all; 0 for a step without retry.
	RetryAttempts int `json:"retry_attempts"`
	// AllowFailure is true when a leg of the step that fails does not fail the run.
	AllowFailure bool `json:"allow_failure"`
	// BatchSize is how many legs run per wave; 0 for a step without batch.
	// BatchWait is the pause after a wave, in whole seconds.
	BatchSize int `json:"batch_size"`
	BatchWait int `json:"batch_wait"`
	// Batches is how many waves the step has; NextBatchAt is when the next wave
	// that waits on the clock may start, nil when none is waiting on it.
	Batches     int        `json:"batches"`
	NextBatchAt *time.Time `json:"next_batch_at"`
	// OnFailure is true for a step of the job's on_failure block: it runs only
	// after the run has failed.
	OnFailure bool `json:"on_failure"`
	// Phase is "run" for an ordinary step, else the block the step belongs to:
	// "on_failure", "on_success" or "always". The steps of a block run only after
	// the ordinary steps have finished.
	Phase string `json:"phase"`
}

type legView struct {
	ID      int64  `json:"id"`
	StepID  *int64 `json:"step_id"`
	Step    string `json:"step"`
	Kind    string `json:"kind"`
	Service string `json:"service"`
	Version string `json:"version"`
	State   string `json:"state"`
	Attempt int    `json:"attempt"`
	// Allowed is true for a failed leg of a step with allow_failure: it failed,
	// and the run went on. Shown as "failed (allowed)".
	Allowed bool `json:"allowed"`
	// Try is which whole try of a retried step the leg is on (1 without retry);
	// RetryAt is when a leg waiting for its next try may be queued.
	Try     int        `json:"try"`
	RetryAt *time.Time `json:"retry_at"`
	// Batch is the 1-based wave of a leg of a batched step; 0 without batch.
	Batch           int        `json:"batch"`
	CancelRequested bool       `json:"cancel_requested"`
	FailureShort    string     `json:"failure_short"`
	FailureDetail   string     `json:"failure_detail"`
	QueuedAt        *time.Time `json:"queued_at"`
	StartedAt       *time.Time `json:"started_at"`
	FinishedAt      *time.Time `json:"finished_at"`
	// Outputs are the values a succeeded run-code step wrote for later steps;
	// absent for a leg that wrote none.
	Outputs map[string]string `json:"outputs,omitempty"`
	// SSMCommand is the result an ssm-command leg recorded (the command id and
	// each instance's status); absent for every other leg.
	SSMCommand json.RawMessage `json:"ssm_command,omitempty"`
	// ECSRollout is the "rollout" block an ecs-deploy leg recorded (what ECS
	// said about the deployment: strategy, status, stage, circuit breaker,
	// rollback); absent for every other leg and before the leg recorded one.
	ECSRollout json.RawMessage `json:"ecs_rollout,omitempty"`
	// Terragrunt is the "terragrunt" view a terragrunt-plan or terragrunt-apply
	// leg recorded (its phase, summary, approvers and commit); absent for every
	// other leg and before the leg recorded one.
	Terragrunt json.RawMessage `json:"terragrunt,omitempty"`
	// Helm is the "helm" view a helm-diff, helm-upgrade, helm-rollback or
	// helm-uninstall leg recorded (kinds, names and counts, never values or
	// manifests); absent for every other leg and before the leg recorded one.
	Helm json.RawMessage `json:"helm,omitempty"`
	// K8s is the "k8s" view a k8s-* leg recorded (the workload, the counts and
	// the phase, never manifests or Secret values); absent for every other leg
	// and before the leg recorded one.
	K8s json.RawMessage `json:"k8s,omitempty"`
}

type failureView struct {
	LegID   int64  `json:"leg_id"`
	Service string `json:"service"`
	Step    string `json:"step"`
	Kind    string `json:"kind"`
	State   string `json:"state"`
	Short   string `json:"short"`
	Detail  string `json:"detail"`
}

type summaryView struct {
	// Counts has an entry for every leg state, zero included. A leg that failed
	// with allow_failure is counted as failed: it did fail.
	Counts map[string]int `json:"counts"`
	// Failures are the failed and unknown legs that fail the run; the failed
	// legs of steps with allow_failure are in AllowedFailures instead.
	Failures []failureView `json:"failures"`
	// AllowedFailures are the legs that failed on a step with allow_failure,
	// the reason a succeeded run reads "with warnings". Always a list.
	AllowedFailures []failureView `json:"allowed_failures"`
}

// runProgress is how far a run's legs have come.
type runProgress struct {
	CancelRequested bool        `json:"cancel_requested"`
	Legs            []legView   `json:"legs"`
	Locks           []string    `json:"locks"`
	Summary         summaryView `json:"summary"`
	// Waits are what the run waited for, oldest first; always a list.
	Waits []waitView `json:"waits"`
}

// runStateView is what changes while a run goes: it is the body of the stream's
// state event, and its fields are the same as the run detail's. A final run's
// reason is end_reason; a waiting run's is wait_reason (never both).
type runStateView struct {
	ID             int64      `json:"id"`
	State          string     `json:"state"`
	WaitReason     string     `json:"wait_reason"`
	EndReason      string     `json:"end_reason"`
	StateChangedAt time.Time  `json:"state_changed_at"`
	StartedAt      *time.Time `json:"started_at"`
	FinishedAt     *time.Time `json:"finished_at"`
	runProgress
}

type runSummaryView struct {
	ID          int64  `json:"id"`
	Kind        string `json:"kind"`
	JobSourceID int64  `json:"job_source_id"`
	JobID       string `json:"job_id"`
	JobName     string `json:"job_name"` // the job source's title, "" when unset
	Environment string `json:"environment"`
	Label       string `json:"label"`
	State       string `json:"state"`
	WaitReason  string `json:"wait_reason"`
	EndReason   string `json:"end_reason"`
	ManifestID  string `json:"manifest_id"`
	RequestedBy int64  `json:"requested_by"`
	// RequestedByName is the requester's name, else their email.
	RequestedByName string `json:"requested_by_name"`
	Via             string `json:"via"`
	// ScheduleID and ScheduleName say which schedule started the run (via
	// "schedule"); null and "" for any other run, or when the schedule has been
	// deleted. The person it ran as is RequestedByName.
	ScheduleID   *int64 `json:"schedule_id"`
	ScheduleName string `json:"schedule_name"`
	// TriggerID and TriggerName say which trigger started the run (via
	// "trigger"); null and "" for any other run, or when the trigger is gone.
	TriggerID   *int64 `json:"trigger_id"`
	TriggerName string `json:"trigger_name"`
	// RestoreOf is the run a restore restores; null for any other run.
	RestoreOf *int64 `json:"restore_of"`
	// StartedByRun is the run whose run-job step started this one; null for any other run.
	StartedByRun   *int64     `json:"started_by_run"`
	CreatedAt      time.Time  `json:"created_at"`
	StateChangedAt time.Time  `json:"state_changed_at"`
	StartedAt      *time.Time `json:"started_at"`
	FinishedAt     *time.Time `json:"finished_at"`
}

type runDetailView struct {
	runSummaryView
	AWSAccount       string `json:"aws_account"`
	FolderID         int64  `json:"folder_id"`
	InventoryCommit  string `json:"inventory_commit"`
	JobCommit        string `json:"job_commit"`
	ApprovalRequired bool   `json:"approval_required"`
	AutoStart        bool   `json:"auto_start"`
	// WebhookFailure is why the job's webhook call was given up on (a short
	// code such as "HTTP 502"); "" when none was.
	WebhookFailure string `json:"webhook_failure"`
	// Approval is the run's open approval, else the latest one; null when it never asked.
	Approval *approvalView `json:"approval"`
	Steps    []stepView    `json:"steps"`
	// ForeignChanges are the AWS accounts other than the run's own that its
	// selected steps change; empty for most runs.
	ForeignChanges []foreignChangeView `json:"foreign_changes"`
	// ForeignRefusals says, for the person asking, why the cross-account rule
	// refuses each action the run page offers; "" when it does not.
	ForeignRefusals foreignRefusalsView `json:"foreign_refusals"`
	// FailureStepsStartedAt is when the run released the steps of its on_failure
	// block; null when it did not. RestoreNote says why the automatic restore of
	// a failed run was not made; "" otherwise.
	FailureStepsStartedAt *time.Time `json:"failure_steps_started_at"`
	// SuccessStepsStartedAt and AlwaysStepsStartedAt are the same for the on_success
	// and always blocks.
	SuccessStepsStartedAt *time.Time `json:"success_steps_started_at"`
	AlwaysStepsStartedAt  *time.Time `json:"always_steps_started_at"`
	RestoreNote           string     `json:"restore_note"`
	// AutomaticRestoreRun is the restore run this run started by itself
	// (on_failure.restore); null when none.
	AutomaticRestoreRun *int64 `json:"automatic_restore_run"`
	// RequiresMet is the run that satisfied each requires entry of the run's job;
	// always a list.
	RequiresMet []store.RequiresMet `json:"requires_met"`
	// ChangeWindow says whether change windows hold the run back now; null for a restore.
	ChangeWindow *changeWindowStatusView `json:"change_window"`
	// EmergencyStart is the run's request to start outside its windows; null when none.
	EmergencyStart *emergencyStartView `json:"emergency_start"`
	// StartedRuns are the runs the run's run-job steps started, in the order
	// they were started; always a list. A run the viewer may not see into is
	// listed without its content (see startedRunView).
	StartedRuns []startedRunView `json:"started_runs"`
	// SkippedSteps are the steps the plan leaves out for some services because
	// their when is false there; always a list.
	SkippedSteps []skippedStepView `json:"skipped_steps"`
	// Inputs are the answers the run was planned with, in the order the job
	// declares them; always a list.
	Inputs []inputView `json:"inputs"`
	// Selection is what the run was made with, by group id; always an object.
	Selection map[string]selectionGroup `json:"selection"`
	runProgress
}

// foreignRefusalsView is engine.ForeignRefusals for the person asking.
type foreignRefusalsView struct {
	Start    string `json:"start"`
	Rerun    string `json:"rerun"`
	RunAgain string `json:"run_again"`
	Restore  string `json:"restore"`
}

// skippedStepView is a step left out for some services. Reason is the text
// after "when" in the line shown to people.
type skippedStepView struct {
	Step     string   `json:"step"`
	Services []string `json:"services"`
	Reason   string   `json:"reason"`
}

// shapeRequiresMet reads the stored list of the runs that satisfied requires;
// a list that cannot be read, or none, shows as an empty list.
func shapeRequiresMet(raw []byte) []store.RequiresMet {
	met := []store.RequiresMet{}
	if len(raw) == 0 {
		return met
	}
	var stored []store.RequiresMet
	if json.Unmarshal(raw, &stored) != nil || stored == nil {
		return met
	}
	return stored
}

// shapeSkippedSteps reads the stored list. A list that cannot be read shows as
// empty: it only explains the plan, and the run's own steps are unaffected.
func shapeSkippedSteps(raw []byte) []skippedStepView {
	views := []skippedStepView{}
	var stored []engine.SkippedStep
	if len(raw) == 0 || json.Unmarshal(raw, &stored) != nil {
		return views
	}
	for _, s := range stored {
		view := skippedStepView{Step: s.Step, Services: s.Services, Reason: s.Reason}
		if view.Services == nil {
			view.Services = []string{}
		}
		views = append(views, view)
	}
	return views
}

// foreignChangeView is one account a run changes besides its environment's: the
// environments of it the job may run in (which the person needed run for, and
// whose labels decide approval and freezes), and why it needs approval.
type foreignChangeView struct {
	Account              string                    `json:"account"`
	Steps                []string                  `json:"steps"`
	Environments         []spec.ForeignEnvironment `json:"environments"`
	ApprovalEnvironments []string                  `json:"approval_environments"`
	ApprovalReason       string                    `json:"approval_reason"`
}

func shapeForeignChanges(job spec.Job, changes []spec.ForeignChange) []foreignChangeView {
	views := make([]foreignChangeView, 0, len(changes))
	required := engine.ForeignApprovalEnvironments(job, changes)
	for _, c := range changes {
		view := foreignChangeView{Account: c.Account, Steps: c.Steps, Environments: c.Environments, ApprovalEnvironments: []string{}}
		for _, env := range required[c.Account] {
			view.ApprovalEnvironments = append(view.ApprovalEnvironments, env.Name)
		}
		if len(required[c.Account]) > 0 {
			view.ApprovalReason = engine.ApprovalReason(c.Account, required[c.Account])
		}
		views = append(views, view)
	}
	return views
}

func summarizeRun(r store.Run, names store.RunNames) runSummaryView {
	var restoreOf *int64
	if r.Kind == "restore" {
		restoreOf = r.ParentRunID
	}
	return runSummaryView{
		ID: r.ID, Kind: r.Kind, JobSourceID: r.JobSourceID, JobID: r.JobID, JobName: names.JobName, Environment: r.Environment, Label: r.Label,
		State: r.State, WaitReason: r.WaitReason, EndReason: r.EndReason, ManifestID: r.ManifestID,
		RequestedBy: r.RequestedBy, RequestedByName: names.RequestedByName, Via: r.Via, ScheduleID: r.ScheduleID, ScheduleName: names.ScheduleName, TriggerID: r.TriggerID, TriggerName: names.TriggerName, RestoreOf: restoreOf, StartedByRun: r.StartedByRunID, CreatedAt: r.CreatedAt, StateChangedAt: r.StateChangedAt,
		StartedAt: r.StartedAt, FinishedAt: r.FinishedAt,
	}
}

// runRowView is a run's row in the list: the run, where each of its services stands and how its legs add up.
type runRowView struct {
	runSummaryView
	Services []serviceStrip `json:"services"`
	Summary  summaryView    `json:"summary"`
}

// buildRows shapes listed runs with one query for all their legs, one for their step names and one for the names.
func (s *server) buildRows(ctx context.Context, runs []store.Run) ([]runRowView, error) {
	ids := make([]int64, 0, len(runs))
	for _, run := range runs {
		ids = append(ids, run.ID)
	}
	names, err := store.NamesOfRuns(ctx, s.Pool, ids)
	if err != nil {
		return nil, err
	}
	stepNames, err := store.StepNamesOfRuns(ctx, s.Pool, ids)
	if err != nil {
		return nil, err
	}
	legs, err := store.LegsOfRuns(ctx, s.Pool, ids)
	if err != nil {
		return nil, err
	}
	afterPhases, err := store.AfterStepIDsOfRuns(ctx, s.Pool, ids)
	if err != nil {
		return nil, err
	}
	allowed, err := store.AllowFailureStepIDsOfRuns(ctx, s.Pool, ids)
	if err != nil {
		return nil, err
	}
	afterwards := make(map[int64]bool, len(afterPhases))
	for id := range afterPhases {
		afterwards[id] = true
	}
	legsOf := make(map[int64][]store.Leg, len(runs))
	for _, l := range legs {
		legsOf[l.RunID] = append(legsOf[l.RunID], l)
	}
	rows := make([]runRowView, 0, len(runs))
	for _, run := range runs {
		rows = append(rows, runRowView{
			runSummaryView: summarizeRun(run, names[run.ID]),
			Services:       serviceStripsAllowing(legsOf[run.ID], afterwards, allowed),
			Summary:        summarizeLegsAllowing(legsOf[run.ID], stepNames, afterwards, allowed),
		})
	}
	return rows, nil
}

// buildProgress reads a run's legs and locks and shapes them. steps names the
// steps of the legs (they never change after the run is created).
func (s *server) buildProgress(ctx context.Context, run store.Run, steps []store.RunStep) (runProgress, error) {
	legs, err := store.LegsOfRun(ctx, s.Pool, run.ID)
	if err != nil {
		return runProgress{}, err
	}
	locks, err := store.LocksOfRun(ctx, s.Pool, run.ID)
	if err != nil {
		return runProgress{}, err
	}
	stored, err := store.RunWaitsOfRun(ctx, s.Pool, run.ID)
	if err != nil {
		return runProgress{}, err
	}
	now, err := engine.DatabaseNow(ctx, s.Pool) // the engine judges batch waits on the database clock
	if err != nil {
		return runProgress{}, err
	}
	stepName := make(map[int64]string, len(steps))
	stepUse := make(map[int64]string, len(steps))
	for _, st := range steps {
		stepName[st.ID] = st.Name
		stepUse[st.ID] = st.Use
	}
	afterwards := afterStepIDs(steps)
	allowed := make(map[int64]bool, len(steps))
	for _, st := range steps {
		allowed[st.ID] = st.AllowFailure
	}
	view := runProgress{
		CancelRequested: run.CancelRequestedAt != nil || run.CancelRequestedBy != nil,
		Legs:            make([]legView, 0, len(legs)), Locks: locks,
		Summary: summarizeLegsAllowing(legs, stepName, afterwards, allowed),
		Waits:   shapeWaits(stored, steps, legs, now),
	}
	for _, l := range legs {
		name := ""
		var ssmResult, ecsRollout, terragrunt, helm, k8s json.RawMessage
		if l.StepID != nil {
			name = stepName[*l.StepID]
			// Only a leg of an ssm-command step shows its result; no other leg's result is exposed.
			if stepUse[*l.StepID] == "ssm-command" && len(l.Result) > 0 && string(l.Result) != "null" {
				ssmResult = l.Result
			}
			// Only an ecs-deploy leg shows its rollout block: the final result's, or while the leg runs, its checkpoint's.
			if stepUse[*l.StepID] == "ecs-deploy" {
				ecsRollout = ecsRolloutOf(l.Result, l.Resume)
			}
			// Only a terragrunt-plan or terragrunt-apply leg shows its view: the final result's, or while the leg runs, its checkpoint's.
			if use := stepUse[*l.StepID]; use == "terragrunt-plan" || use == "terragrunt-apply" {
				terragrunt = terragruntOf(l.Result, l.Resume)
			}
			// Only a helm-* leg shows its view, from the same two documents.
			if spec.IsHelm(stepUse[*l.StepID]) {
				helm = helmOf(l.Result, l.Resume)
			}
			// Only a k8s-* leg shows its view, from the same two documents.
			if spec.IsK8s(stepUse[*l.StepID]) {
				k8s = recordedBlock("k8s", l.Result, l.Resume)
			}
		}
		view.Legs = append(view.Legs, legView{
			ID: l.ID, StepID: l.StepID, Step: name, Kind: l.Kind, Service: l.Service, Version: l.Version, State: l.State,
			Allowed: l.Kind == "step" && l.State == "failed" && l.StepID != nil && allowed[*l.StepID],
			Attempt: l.Attempt, Try: l.Try, RetryAt: l.RetryAt, Batch: l.Batch, CancelRequested: l.CancelRequested, FailureShort: l.FailureShort, FailureDetail: l.FailureDetail,
			QueuedAt: l.QueuedAt, StartedAt: l.StartedAt, FinishedAt: l.FinishedAt, Outputs: l.Outputs,
			SSMCommand: ssmResult, ECSRollout: ecsRollout, Terragrunt: terragrunt, Helm: helm, K8s: k8s,
		})
	}
	return view, nil
}

// terragruntOf returns the "terragrunt" view of a terragrunt-plan or
// terragrunt-apply leg: the one in its final result when it has one, otherwise
// the one in its live checkpoint (resume) while the leg runs. Only that key is
// read. It is nil when neither document holds a usable block.
func terragruntOf(result, resume []byte) json.RawMessage {
	return recordedBlock("terragrunt", result, resume)
}

// recordedBlock returns the value of key in result when it has a usable one,
// otherwise the one in resume. Only that key is read; nil when neither holds it.
func recordedBlock(key string, result, resume []byte) json.RawMessage {
	for _, doc := range [][]byte{result, resume} {
		if len(doc) == 0 || string(doc) == "null" {
			continue
		}
		var recorded map[string]json.RawMessage
		if json.Unmarshal(doc, &recorded) != nil {
			continue
		}
		if block := recorded[key]; len(block) > 0 && string(block) != "null" {
			return block
		}
	}
	return nil
}

// ecsRolloutOf returns the "rollout" block of an ecs-deploy leg: the one in its
// final result when it has one, otherwise the one in its live checkpoint (resume)
// while the leg runs. It is nil when neither holds a usable block.
func ecsRolloutOf(result, resume []byte) json.RawMessage {
	for _, doc := range [][]byte{result, resume} {
		if len(doc) == 0 || string(doc) == "null" {
			continue
		}
		var recorded struct {
			Rollout json.RawMessage `json:"rollout"`
		}
		if json.Unmarshal(doc, &recorded) == nil && len(recorded.Rollout) > 0 && string(recorded.Rollout) != "null" {
			return recorded.Rollout
		}
	}
	return nil
}

// summarizeLegs counts a run's legs by state (every state is present, zero included) and lists the failed and unknown ones.
//
// Legs of failure steps (afterwards) are never counted: the counts describe the
// work the person asked for. One that failed or is unknown is still listed in
// Failures, so it can be seen.
func summarizeLegs(legs []store.Leg, stepName map[int64]string, afterwards map[int64]bool) summaryView {
	return summarizeLegsAllowing(legs, stepName, afterwards, nil)
}

// summarizeLegsAllowing is summarizeLegs for a run with steps that allow
// failure (allowed): a failed leg of one is listed in AllowedFailures, not in
// Failures. An unknown leg never is allowed.
func summarizeLegsAllowing(legs []store.Leg, stepName map[int64]string, afterwards, allowed map[int64]bool) summaryView {
	summary := summaryView{Counts: make(map[string]int, len(legStates)), Failures: []failureView{}, AllowedFailures: []failureView{}}
	for _, state := range legStates {
		summary.Counts[state] = 0
	}
	for _, l := range legs {
		if l.Kind == "step" && l.State == "failed" && l.StepID != nil && allowed[*l.StepID] {
			if !afterwards[*l.StepID] {
				summary.Counts[l.State]++
			}
			summary.AllowedFailures = append(summary.AllowedFailures, failureView{
				LegID: l.ID, Service: l.Service, Step: stepName[*l.StepID], Kind: l.Kind, State: l.State, Short: l.FailureShort, Detail: l.FailureDetail})
			continue
		}
		if l.StepID != nil && afterwards[*l.StepID] {
			if l.State == "failed" || l.State == "unknown" {
				summary.Failures = append(summary.Failures, failureView{
					LegID: l.ID, Service: l.Service, Step: stepName[*l.StepID], Kind: l.Kind, State: l.State, Short: l.FailureShort, Detail: l.FailureDetail})
			}
			continue
		}
		summary.Counts[l.State]++
		if l.State == "failed" || l.State == "unknown" {
			name := ""
			if l.StepID != nil {
				name = stepName[*l.StepID]
			}
			summary.Failures = append(summary.Failures, failureView{
				LegID: l.ID, Service: l.Service, Step: name, Kind: l.Kind, State: l.State, Short: l.FailureShort, Detail: l.FailureDetail})
		}
	}
	return summary
}

// serviceStrip is one service of a run in the list: its version and where it stands.
type serviceStrip struct {
	Service string `json:"service"`
	Version string `json:"version"`
	State   string `json:"state"`
}

// serviceStrips lists the services of a run's step legs (resolve and revalidate legs have none), in the order the
// run first mentions them. It is the Go side of serviceProgress in web/src/features/runs/runModel.ts.
func serviceStrips(legs []store.Leg, afterwards map[int64]bool) []serviceStrip {
	return serviceStripsAllowing(legs, afterwards, nil)
}

// serviceStripsAllowing is serviceStrips where a failed leg of a step that
// allows failure counts as done: the service did not fail because of it.
func serviceStripsAllowing(legs []store.Leg, afterwards, allowed map[int64]bool) []serviceStrip {
	strips := []serviceStrip{}
	index := map[string]int{}
	states := map[string][]string{}
	for _, l := range legs {
		if l.Kind != "step" || l.Service == "" || (l.StepID != nil && afterwards[*l.StepID]) {
			continue
		}
		i, seen := index[l.Service]
		if !seen {
			i = len(strips)
			index[l.Service] = i
			strips = append(strips, serviceStrip{Service: l.Service})
		}
		if strips[i].Version == "" {
			strips[i].Version = l.Version
		}
		state := l.State
		if state == "failed" && l.StepID != nil && allowed[*l.StepID] {
			state = "succeeded"
		}
		states[l.Service] = append(states[l.Service], state)
	}
	for i := range strips {
		strips[i].State = overallServiceState(states[strips[i].Service])
	}
	return strips
}

// overallServiceState is the one state that stands for all of a service's step legs: the worst problem first, then
// anything still live, then done, cancelled or skipped; a mix of finished and waiting legs reads as running.
func overallServiceState(states []string) string {
	has := func(want string) bool { return slices.Contains(states, want) }
	for _, worst := range []string{"failed", "unknown", "running", "claimed", "queued"} {
		if has(worst) {
			return worst
		}
	}
	switch {
	case len(states) > 0 && !slices.ContainsFunc(states, func(s string) bool { return s != "succeeded" }):
		return "succeeded"
	case has("cancelled"):
		return "cancelled"
	case has("skipped"):
		return "skipped"
	case has("succeeded"):
		return "running"
	}
	return "pending"
}

// buildState is the state event's body.
func (s *server) buildState(ctx context.Context, run store.Run, steps []store.RunStep) (runStateView, error) {
	progress, err := s.buildProgress(ctx, run, steps)
	if err != nil {
		return runStateView{}, err
	}
	return runStateView{
		ID: run.ID, State: run.State, WaitReason: run.WaitReason, EndReason: run.EndReason,
		StateChangedAt: run.StateChangedAt, StartedAt: run.StartedAt, FinishedAt: run.FinishedAt, runProgress: progress,
	}, nil
}

func (s *server) buildDetail(ctx context.Context, run store.Run) (runDetailView, error) {
	steps, err := store.StepsOfRun(ctx, s.Pool, run.ID)
	if err != nil {
		return runDetailView{}, err
	}
	progress, err := s.buildProgress(ctx, run, steps)
	if err != nil {
		return runDetailView{}, err
	}
	names, err := store.NamesOfRuns(ctx, s.Pool, []int64{run.ID})
	if err != nil {
		return runDetailView{}, err
	}
	out := runDetailView{
		runSummaryView: summarizeRun(run, names[run.ID]), AWSAccount: run.AWSAccount, FolderID: run.FolderID,
		InventoryCommit: run.InventoryCommit, JobCommit: run.JobCommit,
		ApprovalRequired: run.ApprovalRequired, AutoStart: run.AutoStart,
		Steps: make([]stepView, 0, len(steps)), runProgress: progress, ForeignChanges: []foreignChangeView{},
		SkippedSteps: shapeSkippedSteps(run.SkippedSteps), Inputs: shapeInputs(run.JobSnapshot, run.Inputs),
		RequiresMet:           shapeRequiresMet(run.RequiresMet),
		FailureStepsStartedAt: run.FailureStepsStartedAt, SuccessStepsStartedAt: run.SuccessStepsStartedAt, AlwaysStepsStartedAt: run.AlwaysStepsStartedAt,
		RestoreNote: run.RestoreNote, Selection: shapeSelection(run.Kind, run.Selection),
	}
	if out.ChangeWindow, err = s.runChangeWindow(ctx, run, s.Now()); err != nil {
		return runDetailView{}, err
	}
	if out.EmergencyStart, err = s.runEmergencyStart(ctx, run.ID); err != nil {
		return runDetailView{}, err
	}
	if id, found, err := store.AutomaticRestoreOf(ctx, s.Pool, run.ID); err != nil {
		return runDetailView{}, err
	} else if found {
		out.AutomaticRestoreRun = &id
	}
	if changes, job, err := engine.RunForeignChanges(ctx, s.Pool, run); err == nil {
		out.ForeignChanges = shapeForeignChanges(job, changes)
	}
	// The stored flag is only what the code at creation knew; the pinned data decides too.
	if needed, err := engine.ApprovalNeeded(ctx, s.Pool, run); err == nil {
		out.ApprovalRequired = needed
	}
	allLegs, err := store.LegsOfRun(ctx, s.Pool, run.ID)
	if err != nil {
		return runDetailView{}, err
	}
	legsOfStep := make(map[int64][]store.Leg, len(steps))
	for _, l := range allLegs {
		if l.StepID != nil {
			legsOfStep[*l.StepID] = append(legsOfStep[*l.StepID], l)
		}
	}
	now, err := engine.DatabaseNow(ctx, s.Pool) // runners stamp finished_at with the database clock
	if err != nil {
		return runDetailView{}, err
	}
	for _, st := range steps {
		stepLegs := legsOfStep[st.ID]
		out.Steps = append(out.Steps, stepView{
			ID: st.ID, Name: st.Name, Use: st.Use, Group: st.GroupID, Position: st.Position, MaxParallel: st.MaxParallel,
			RetryAttempts: st.RetryAttempts, AllowFailure: st.AllowFailure,
			BatchSize: st.BatchSize, BatchWait: int(st.BatchWait / time.Second),
			Batches: engine.BatchWaves(stepLegs), NextBatchAt: engine.NextBatchAt(st, stepLegs, now),
			OnFailure: st.Phase == store.PhaseOnFailure, Phase: phaseOrRun(st.Phase),
		})
	}
	if reason, found, err := store.WebhookFailure(ctx, s.Pool, run.ID); err != nil {
		return runDetailView{}, err
	} else if found {
		out.WebhookFailure = reason
	}
	approval, asked, err := store.LatestApproval(ctx, s.Pool, run.ID)
	if err != nil {
		return runDetailView{}, err
	}
	if asked {
		out.Approval, err = s.shapeApproval(ctx, map[int64]string{}, approval)
		if err != nil {
			return runDetailView{}, err
		}
	}
	return out, nil
}

// ---- helpers ----

func targetOfRun(r store.Run) auth.Target {
	return auth.Target{Label: r.Label, Environment: r.Environment, FolderID: r.FolderID}
}

// runFromPath loads the run of the {id} path value; it answers 404 itself.
func (s *server) runFromPath(w http.ResponseWriter, r *http.Request) (store.Run, bool) {
	id, ok := pathID(r)
	if !ok {
		notFound(w, "run")
		return store.Run{}, false
	}
	run, err := store.GetRun(r.Context(), s.Pool, id)
	switch {
	case errors.Is(err, store.ErrNotFound):
		notFound(w, "run")
		return store.Run{}, false
	case err != nil:
		s.internalError(w, r, err)
		return store.Run{}, false
	}
	return run, true
}

func (s *server) principal(w http.ResponseWriter, r *http.Request) (auth.Principal, bool) {
	p, ok := PrincipalFrom(r.Context())
	if !ok {
		unauthorized(w)
	}
	return p, ok
}

func forbidden(w http.ResponseWriter) {
	writeError(w, http.StatusForbidden, codeForbidden, "you do not have permission to do this")
}

// problemsBody is the 422 answer for a selection that cannot be planned.
type problemsBody struct {
	Error struct {
		Code     string        `json:"code"`
		Message  string        `json:"message"`
		Problems spec.Problems `json:"problems"`
	} `json:"error"`
}

// engineError maps what the engine's actions return to an HTTP answer. The
// engine has already audited what it did, so nothing is recorded here.
func (s *server) engineError(w http.ResponseWriter, r *http.Request, err error) {
	var selection *engine.SelectionError
	var inputs *engine.InputsError
	var notRequester *engine.NotRequesterError
	var foreignChange *engine.ForeignChangeError
	var tooMany *engine.TooManyRunsError
	var requires *engine.RequiresError
	switch {
	case errors.As(err, &selection):
		var body problemsBody
		body.Error.Code, body.Error.Message = codeInvalid, "the selection cannot be planned"
		body.Error.Problems = selection.Problems
		if body.Error.Problems == nil {
			body.Error.Problems = spec.Problems{}
		}
		writeJSON(w, http.StatusUnprocessableEntity, body)
	case errors.As(err, &requires):
		var body problemsBody
		body.Error.Code, body.Error.Message = codeConflict, "the run is not allowed by requires"
		lines := requires.Lines()
		body.Error.Problems = make(spec.Problems, 0, len(lines))
		for _, line := range lines {
			body.Error.Problems = append(body.Error.Problems, spec.Problem{Message: line})
		}
		writeJSON(w, http.StatusConflict, body)
	case errors.As(err, &inputs):
		var body problemsBody
		body.Error.Code, body.Error.Message = codeInvalid, "the inputs cannot be used"
		body.Error.Problems = inputs.Problems
		writeJSON(w, http.StatusUnprocessableEntity, body)
	case errors.As(err, &notRequester):
		writeError(w, http.StatusForbidden, codeForbidden, notRequester.Error())
	case errors.As(err, &foreignChange):
		writeError(w, http.StatusForbidden, codeForbidden, foreignChange.Error())
	case errors.Is(err, engine.ErrForbidden):
		forbidden(w)
	case errors.As(err, &tooMany):
		writeError(w, http.StatusTooManyRequests, codeTooMany, tooMany.Error())
	case errors.Is(err, engine.ErrManifestChanged):
		writeError(w, http.StatusConflict, codeConflict, "The plan changed. Reload and review it again.")
	case errors.Is(err, engine.ErrApprovalExpired):
		writeError(w, http.StatusConflict, codeConflict, "The approval expired before the decision. The run has been expired.")
	case errors.Is(err, engine.ErrSecondPersonRequired):
		writeError(w, http.StatusForbidden, codeForbidden, errorMessageOf(err))
	case errors.Is(err, engine.ErrNoChangeWindow), errors.Is(err, engine.ErrEmergencyAlreadyRequested), errors.Is(err, engine.ErrNoEmergencyRequest):
		writeError(w, http.StatusConflict, codeConflict, errorMessageOf(err))
	case errors.Is(err, store.ErrAlreadyDecided):
		writeError(w, http.StatusConflict, codeConflict, "This run was already decided.")
	case errors.Is(err, engine.ErrWrongState), errors.Is(err, engine.ErrNotRunnable):
		writeError(w, http.StatusConflict, codeConflict, errorMessageOf(err))
	case errors.Is(err, store.ErrNotFound):
		notFound(w, "run or leg")
	case errors.Is(err, store.ErrInvalid):
		invalid(w, errorMessageOf(err))
	default:
		s.internalError(w, r, err)
	}
}

// errorMessageOf is the engine's explanation, which names no secret: it is
// built from states and names the person already sees.
func errorMessageOf(err error) string { return err.Error() }

// respondRun answers with the run's current detail.
func (s *server) respondRun(w http.ResponseWriter, r *http.Request, id int64, status int) {
	run, err := store.GetRun(r.Context(), s.Pool, id)
	if err == nil {
		var detail runDetailView
		if detail, err = s.buildDetail(r.Context(), run); err == nil {
			p, _ := PrincipalFrom(r.Context())
			refusals := s.Runs.ForeignRefusalsFor(r.Context(), p, run)
			detail.ForeignRefusals = foreignRefusalsView{Start: refusals.Start, Rerun: refusals.Rerun, RunAgain: refusals.RunAgain, Restore: refusals.Restore}
			if detail.StartedRuns, err = s.startedRuns(r.Context(), p, run); err == nil {
				if err = s.hideStartedRuns(r.Context(), p, run, &detail); err == nil {
					writeJSON(w, status, detail)
					return
				}
			}
		}
	}
	s.internalError(w, r, err)
}

// ---- handlers ----

type selectionGroup struct {
	Version string `json:"version"`
	// ConfigBranch is the env-config branch the group's env files are read
	// from; left out when it follows the version.
	ConfigBranch string            `json:"config_branch,omitempty"`
	Services     map[string]string `json:"services"`
}

type createRunRequest struct {
	Environment string                    `json:"environment"`
	Selection   map[string]selectionGroup `json:"selection"`
	// Inputs answers the job's inputs by name: text, number or true or false.
	Inputs map[string]any `json:"inputs"`
	Start  bool           `json:"start"`
}

func (s *server) createRun(w http.ResponseWriter, r *http.Request) {
	job, ok := s.jobFromPath(w, r)
	if !ok {
		return
	}
	jobID := job.ID
	principal, ok := s.principal(w, r)
	if !ok {
		return
	}
	var req createRunRequest
	if !decodeBody(w, r, &req) {
		return
	}
	selection := engine.Selection{}
	for group, choice := range req.Selection {
		selection[group] = engine.GroupSelection{Version: choice.Version, ConfigBranch: choice.ConfigBranch, Services: choice.Services}
	}
	inputs, inputsErr := inputTexts(req.Inputs)
	if inputsErr != nil {
		s.engineError(w, r, inputsErr)
		return
	}
	ctx, via, settle := s.cardVia(r, principal, store.CardRun, nil, &jobID, req.Environment)
	run, err := s.Runs.CreateWithInputs(ctx, principal, jobID, req.Environment, selection, inputs, via, req.Start)
	settle(err == nil)
	if err != nil {
		s.engineError(w, r, err)
		return
	}
	s.respondRun(w, r, run.ID, http.StatusCreated)
}

// viaOf is how a run was asked for: "cli" for a token, "web" for a session.
func viaOf(p auth.Principal) string {
	if p.Via == viaToken {
		return "cli"
	}
	return "web"
}

// doRunAction runs an engine action on the run of the path and answers with
// the run.
func (s *server) doRunAction(w http.ResponseWriter, r *http.Request, act func(ctx context.Context, p auth.Principal, runID int64) error) {
	id, ok := pathID(r)
	if !ok {
		notFound(w, "run")
		return
	}
	principal, ok := s.principal(w, r)
	if !ok {
		return
	}
	if err := act(r.Context(), principal, id); err != nil {
		s.engineError(w, r, err)
		return
	}
	s.respondRun(w, r, id, http.StatusOK)
}

func (s *server) startRun(w http.ResponseWriter, r *http.Request) { s.doRunAction(w, r, s.Runs.Start) }
func (s *server) cancelRun(w http.ResponseWriter, r *http.Request) {
	s.doRunAction(w, r, func(_ context.Context, p auth.Principal, runID int64) error {
		ctx, _, settle := s.cardVia(r, p, store.CardCancel, &runID, nil, "")
		err := s.Runs.Cancel(ctx, p, runID)
		settle(err == nil)
		return err
	})
}

// releaseLocks looks the run up first so that an unknown run is a 404 for
// everyone; the engine then refuses anyone who is not an administrator.
func (s *server) releaseLocks(w http.ResponseWriter, r *http.Request) {
	if _, ok := s.runFromPath(w, r); !ok {
		return
	}
	s.doRunAction(w, r, s.Runs.ReleaseLocks)
}

// doLegAction is doRunAction for an action on one leg of the run.
func (s *server) doLegAction(w http.ResponseWriter, r *http.Request, act func(ctx context.Context, p auth.Principal, runID, legID int64) error) {
	legID, err := strconv.ParseInt(r.PathValue("leg"), 10, 64)
	if err != nil || legID <= 0 {
		notFound(w, "leg")
		return
	}
	s.doRunAction(w, r, func(ctx context.Context, p auth.Principal, runID int64) error { return act(ctx, p, runID, legID) })
}

func (s *server) reconcileLeg(w http.ResponseWriter, r *http.Request) {
	var req struct {
		Outcome string `json:"outcome"`
	}
	if !decodeBody(w, r, &req) {
		return
	}
	s.doLegAction(w, r, func(ctx context.Context, p auth.Principal, runID, legID int64) error {
		return s.Runs.Reconcile(ctx, p, runID, legID, req.Outcome)
	})
}

func (s *server) checkLegAgain(w http.ResponseWriter, r *http.Request) {
	s.doLegAction(w, r, s.Runs.CheckAgain)
}

func (s *server) getRun(w http.ResponseWriter, r *http.Request) {
	run, ok := s.runFromPath(w, r)
	if !ok {
		return
	}
	s.respondRun(w, r, run.ID, http.StatusOK)
}

// intParam reads an optional integer query parameter; ok is false (and the
// answer written) when it is present but not an integer in [min, ...).
func intParam(w http.ResponseWriter, r *http.Request, name string, min int64) (value int64, present, ok bool) {
	raw := r.URL.Query().Get(name)
	if raw == "" {
		return 0, false, true
	}
	n, err := strconv.ParseInt(raw, 10, 64)
	if err != nil || n < min {
		invalid(w, fmt.Sprintf("%s must be an integer of at least %d", name, min))
		return 0, true, false
	}
	return n, true, true
}

// maxFilterValues caps how many values one repeated filter parameter may carry.
const maxFilterValues = 200

// maxRunListOffset is the largest offset a run list accepts: a deeper page is a sign the caller should filter.
const maxRunListOffset = 100000

// multiParam returns the non-empty values of a repeated query parameter, at most maxFilterValues of them.
func multiParam(w http.ResponseWriter, r *http.Request, name string) ([]string, bool) {
	var out []string
	for _, v := range r.URL.Query()[name] {
		if v != "" {
			out = append(out, v)
		}
	}
	if len(out) > maxFilterValues {
		invalid(w, fmt.Sprintf("%s may be given at most %d times", name, maxFilterValues))
		return nil, false
	}
	return out, true
}

// multiIDParam is multiParam for ids: positive integers.
func multiIDParam(w http.ResponseWriter, r *http.Request, name string) ([]int64, bool) {
	values, ok := multiParam(w, r, name)
	if !ok {
		return nil, false
	}
	var out []int64
	for _, raw := range values {
		n, err := strconv.ParseInt(raw, 10, 64)
		if err != nil || n < 1 {
			invalid(w, fmt.Sprintf("%s must be an integer of at least 1", name))
			return nil, false
		}
		out = append(out, n)
	}
	return out, true
}

// runListSort reads sort and dir. The direction defaults to newest or biggest first for started, run and
// duration, and to a-z (problems first for status) for the others.
func runListSort(w http.ResponseWriter, r *http.Request) (sort string, asc, ok bool) {
	query := r.URL.Query()
	sort = query.Get("sort")
	if sort != "" && !slices.Contains(store.RunSortKeys, sort) {
		invalid(w, fmt.Sprintf("sort must be one of %v", store.RunSortKeys))
		return "", false, false
	}
	switch query.Get("dir") {
	case "asc":
		asc = true
	case "desc":
	case "":
		asc = sort != "" && sort != store.RunSortStarted && sort != store.RunSortRun && sort != store.RunSortDuration
	default:
		invalid(w, "dir must be asc or desc")
		return "", false, false
	}
	return sort, asc, true
}

// runFilterFromQuery reads the filter parameters of the run list: every one may repeat, several values meaning
// any of them.
func runFilterFromQuery(w http.ResponseWriter, r *http.Request) (store.RunFilter, bool) {
	query := r.URL.Query()
	filter := store.RunFilter{Query: query.Get("q"), Service: query.Get("service")}
	var ok bool
	if filter.Environments, ok = multiParam(w, r, "environment"); !ok {
		return filter, false
	}
	labels, ok := multiParam(w, r, "label")
	if !ok {
		return filter, false
	}
	for _, label := range labels {
		if !spec.ValidLabel(label) {
			invalid(w, fmt.Sprintf("unknown label %q", label))
			return filter, false
		}
	}
	filter.Labels = labels
	if utf8.RuneCountInString(filter.Service) > 200 {
		invalid(w, "service must be at most 200 characters")
		return filter, false
	}
	if raw := query.Get("since"); raw != "" {
		since, err := parseSince(raw, time.Now())
		if err != nil {
			invalid(w, "since must be an RFC 3339 time or a span such as 7d")
			return filter, false
		}
		filter.Since = since
	}
	if filter.JobSourceIDs, ok = multiIDParam(w, r, "job"); !ok {
		return filter, false
	}
	if filter.RequestedBy, ok = multiIDParam(w, r, "by"); !ok {
		return filter, false
	}
	states, ok := multiParam(w, r, "state")
	if !ok {
		return filter, false
	}
	known := knownState(runStates)
	for _, state := range states {
		if !known[state] {
			invalid(w, fmt.Sprintf("unknown state %q", state))
			return filter, false
		}
	}
	filter.States = states
	return filter, true
}

// listRuns answers GET /api/v1/runs. environment, label, job, by and state may repeat (any of the values).
// The default order is newest first by id and pages with before and next_before; any other order (sort and
// dir) pages with offset and next_offset. With total=1 the answer also has total, the number of runs matching
// the filters whatever the page; without it no count query runs and total is left out.
func (s *server) listRuns(w http.ResponseWriter, r *http.Request) {
	filter, ok := runFilterFromQuery(w, r)
	if !ok {
		return
	}
	if filter.BeforeID, _, ok = intParam(w, r, "before", 1); !ok {
		return
	}
	offset, _, ok := intParam(w, r, "offset", 0)
	if !ok {
		return
	}
	if offset > maxRunListOffset {
		invalid(w, fmt.Sprintf("offset must be at most %d", maxRunListOffset))
		return
	}
	filter.Offset = int(offset)
	if filter.Sort, filter.Asc, ok = runListSort(w, r); !ok {
		return
	}
	if filter.BeforeID != 0 && !filter.IsDefaultRunOrder() {
		invalid(w, "before pages only the default order; use offset with sort and dir")
		return
	}
	limit, present, ok := intParam(w, r, "limit", 1)
	if !ok {
		return
	}
	if !present {
		limit = 50
	}
	limit = min(limit, maxRunListLimit)
	wantTotal, ok := totalParam(w, r)
	if !ok {
		return
	}
	// One run more than the page tells whether another page follows, without a count query.
	filter.Limit = int(limit) + 1
	runs, err := store.ListRuns(r.Context(), s.Pool, filter)
	if err != nil {
		s.internalError(w, r, err)
		return
	}
	moreAfter := len(runs) > int(limit)
	runs = runs[:min(len(runs), int(limit))]
	var total *int
	if wantTotal {
		count := 0
		// A short page already tells the total; a full page, or an empty one past the end, needs the count query.
		if filter.BeforeID == 0 && len(runs) < int(limit) && (len(runs) > 0 || offset == 0) {
			count = filter.Offset + len(runs)
		} else if count, err = store.CountRuns(r.Context(), s.Pool, filter); err != nil {
			s.internalError(w, r, err)
			return
		}
		total = &count
	}
	rows, err := s.buildRows(r.Context(), runs)
	if err != nil {
		s.internalError(w, r, err)
		return
	}
	viewer, _ := PrincipalFrom(r.Context())
	for i, run := range runs {
		hidden, err := s.hiddenStartedLegs(r.Context(), viewer, run)
		if err != nil {
			s.internalError(w, r, err)
			return
		}
		for j := range rows[i].Summary.Failures {
			if hidden[rows[i].Summary.Failures[j].LegID] {
				rows[i].Summary.Failures[j].Detail = ""
			}
		}
	}
	out := struct {
		Runs       []runRowView `json:"runs"`
		NextBefore *int64       `json:"next_before"`
		NextOffset *int         `json:"next_offset"`
		Total      *int         `json:"total,omitempty"`
	}{Runs: rows, Total: total}
	if filter.IsDefaultRunOrder() && len(runs) == int(limit) {
		last := runs[len(runs)-1].ID
		out.NextBefore = &last
	}
	// An offset counts from the newest run, so it means nothing after a before page.
	if filter.BeforeID == 0 {
		out.NextOffset = nextRunOffset(filter.Offset, len(runs), moreAfter)
	}
	writeJSON(w, http.StatusOK, out)
}

// nextRunOffset is the offset of the page after one of shown runs at offset, or nil when none follows or the
// list would refuse that offset (a caller who follows next_offset must not get a 400).
func nextRunOffset(offset, shown int, moreAfter bool) *int {
	next := offset + shown
	if !moreAfter || next > maxRunListOffset {
		return nil
	}
	return &next
}

// totalParam reads total on the run list: 1 asks for the count of matching runs, 0 or nothing does not.
func totalParam(w http.ResponseWriter, r *http.Request) (want, ok bool) {
	switch r.URL.Query().Get("total") {
	case "", "0":
		return false, true
	case "1":
		return true, true
	}
	invalid(w, "total must be 0 or 1")
	return false, false
}

type runFilterJob struct {
	ID   int64  `json:"id"`
	Name string `json:"name"`
}

type runFilterPerson struct {
	Value string `json:"value"`
	Label string `json:"label"`
}

type runFiltersResponse struct {
	Environments []string          `json:"environments"`
	Labels       []string          `json:"labels"`
	Jobs         []runFilterJob    `json:"jobs"`
	People       []runFilterPerson `json:"people"`
}

// listRunFilters answers GET /api/v1/runs/filters: the values that occur in runs, which a person may choose
// to filter the list by. Like the list itself it is open to everyone who may view.
func (s *server) listRunFilters(w http.ResponseWriter, r *http.Request) {
	values, err := store.RunFilterValues(r.Context(), s.Pool)
	if err != nil {
		s.internalError(w, r, err)
		return
	}
	out := runFiltersResponse{Environments: values.Environments, Labels: values.Labels, Jobs: []runFilterJob{}, People: []runFilterPerson{}}
	for _, j := range values.Jobs {
		out.Jobs = append(out.Jobs, runFilterJob{ID: j.ID, Name: j.Name})
	}
	for _, p := range values.People {
		out.People = append(out.People, runFilterPerson{Value: strconv.FormatInt(p.ID, 10), Label: p.Name})
	}
	writeJSON(w, http.StatusOK, out)
}

type logLineView struct {
	LegID int64     `json:"leg_id"`
	Seq   int64     `json:"seq"`
	At    time.Time `json:"at"`
	Level string    `json:"level"`
	Text  string    `json:"text"`
}

type gapView struct {
	LegID   int64 `json:"leg_id"`
	FromSeq int64 `json:"from_seq"`
	ToSeq   int64 `json:"to_seq"`
	// Note says why the lines are missing, when it is known (an expired archive).
	Note string `json:"note,omitempty"`
}

type logPageView struct {
	Lines []logLineView `json:"lines"`
	Next  string        `json:"next"`
	Gaps  []gapView     `json:"gaps"`
}

func shapeLogPage(page logs.Page) logPageView {
	out := logPageView{Lines: make([]logLineView, 0, len(page.Lines)), Next: string(page.Next), Gaps: make([]gapView, 0, len(page.Gaps))}
	for _, l := range page.Lines {
		out.Lines = append(out.Lines, logLineView{LegID: l.LegID, Seq: l.Seq, At: l.At, Level: l.Level, Text: l.Text})
	}
	for _, g := range page.Gaps {
		out.Gaps = append(out.Gaps, gapView{LegID: g.LegID, FromSeq: g.FromSeq, ToSeq: g.ToSeq, Note: g.Note})
	}
	return out
}

func (s *server) getRunLog(w http.ResponseWriter, r *http.Request) {
	run, ok := s.runFromPath(w, r)
	if !ok {
		return
	}
	principal, ok := s.principal(w, r)
	if !ok {
		return
	}
	if !principal.Can(auth.ViewLogs, targetOfRun(run)) {
		forbidden(w)
		return
	}
	query := r.URL.Query()
	filter := logs.Filter{Service: query.Get("service"), Level: query.Get("level"), Query: query.Get("q")}
	if filter.Level != "" && !knownState(logLevels)[filter.Level] {
		invalid(w, fmt.Sprintf("unknown level %q", filter.Level))
		return
	}
	if name := query.Get("step"); name != "" {
		steps, err := store.StepsOfRun(r.Context(), s.Pool, run.ID)
		if err != nil {
			s.internalError(w, r, err)
			return
		}
		for _, st := range steps {
			if st.Name == name {
				id := st.ID
				filter.StepID = &id
			}
		}
		if filter.StepID == nil {
			invalid(w, fmt.Sprintf("the run has no step %q", name))
			return
		}
	}
	limit, present, ok := intParam(w, r, "limit", 1)
	if !ok {
		return
	}
	if !present {
		limit = 200
	}
	limit = min(limit, maxLogLimit)
	page, err := s.Logs.Read(r.Context(), run.ID, filter, logs.Cursor(query.Get("after")), int(limit))
	switch {
	case errors.Is(err, logs.ErrBadCursor):
		invalid(w, "the after cursor is not one this log produced")
	case err != nil:
		s.internalError(w, r, err)
	default:
		writeJSON(w, http.StatusOK, shapeLogPage(page))
	}
}

// afterStepIDs are the ids of the steps that run after the run's ordinary steps
// (on_failure, on_success, always): they stay out of how far the run has come.
func afterStepIDs(steps []store.RunStep) map[int64]bool {
	ids := map[int64]bool{}
	for _, st := range steps {
		ids[st.ID] = phaseOrRun(st.Phase) != store.PhaseRun
	}
	return ids
}

// phaseOrRun is a step's phase with the empty value of a step stored before
// phases existed read as an ordinary step.
func phaseOrRun(phase string) string {
	if phase == "" {
		return store.PhaseRun
	}
	return phase
}

// shapeSelection reads the selection stored with a run; an empty or unreadable
// one is an empty object. A restore stores only its own bookkeeping under the
// group "restore", which is not a selection a person made, so it is an empty
// object too.
func shapeSelection(kind string, raw []byte) map[string]selectionGroup {
	out := map[string]selectionGroup{}
	var stored engine.Selection
	if kind == "restore" || len(raw) == 0 || json.Unmarshal(raw, &stored) != nil {
		return out
	}
	for group, choice := range stored {
		services := choice.Services
		if services == nil {
			services = map[string]string{}
		}
		out[group] = selectionGroup{Version: choice.Version, ConfigBranch: choice.ConfigBranch, Services: services}
	}
	return out
}
