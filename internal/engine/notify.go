package engine

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"sort"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/rcss-labs/yumdrake/internal/manifest"
	"github.com/rcss-labs/yumdrake/internal/notify"
	"github.com/rcss-labs/yumdrake/internal/spec"
	"github.com/rcss-labs/yumdrake/internal/steps/outputs"
	"github.com/rcss-labs/yumdrake/internal/store"
)

// enqueueNotification queues the message of kind for a run's transition in the
// transaction that makes it. The run is read again so the message words the
// state stored now. A job whose event has no channel (see notifyChannel) queues
// nothing. Message content
// never fails a transition: what cannot be read is left out of the text; only
// database errors are returned.
func (e *Engine) enqueueNotification(ctx context.Context, tx pgx.Tx, runID int64, kind, actor string, now time.Time) error {
	run, err := store.GetRun(ctx, tx, runID)
	if err != nil {
		return err
	}
	var job spec.Job
	if err := json.Unmarshal(run.JobSnapshot, &job); err != nil {
		return nil
	}
	if kind == notify.KindFinished || kind == notify.KindFinishedFinal {
		// Markers do not depend on notify, so they are queued before the early
		// return below for a job with nowhere to send a message.
		if err := e.enqueueMarkers(ctx, tx, run, job, now); err != nil {
			return err
		}
	}
	name := notify.EventName(kind, run.State)
	channel := slackChannelFor(job, kind, name)
	toWebhook := webhookWanted(job, kind, name)
	if channel == "" && !toWebhook {
		return nil
	}
	event := notify.Event{
		Kind: kind, Run: run, JobTitle: job.Title, Versions: VersionsSummary(run), Actor: actor,
		Groups: GroupVersions(run),
	}
	if kind == notify.KindApprovalRequested && job.Approval != nil {
		event.ApprovalExpires = job.Approval.Expires
	}
	if kind == notify.KindApprovalRequested {
		if values, err := DecodeInputs(run.Inputs); err == nil {
			for _, input := range job.Inputs {
				if value, ok := values[input.Name]; ok {
					event.Inputs = append(event.Inputs, notify.InputValue{Name: input.Title, Value: value})
				}
			}
		}
	}
	if user, err := store.UserByID(ctx, tx, run.RequestedBy); err == nil {
		event.Requester = user.Name
		if event.Requester == "" {
			event.Requester = user.Email
		}
	} else if !errors.Is(err, store.ErrNotFound) {
		return err
	}
	if kind == notify.KindFinished || kind == notify.KindFinishedFinal {
		if err := e.describeOutcome(ctx, tx, &event); err != nil {
			return err
		}
	}
	if err := notify.Enqueue(ctx, tx, channel, event, e.publicURL, now); err != nil {
		return err
	}
	if toWebhook {
		return notify.EnqueueWebhook(ctx, tx, *job.Webhook, event, name, e.publicURL, now)
	}
	return nil
}

// slackChannelFor is notifyChannel with the job's notify.on applied: "" when
// the event is not one the job sends. A channel that approval.slack names is
// that setting's own routing, so on does not touch it.
func slackChannelFor(job spec.Job, kind, event string) string {
	channel := notifyChannel(job, kind)
	if channel == "" || approvalHasItsOwnChannel(job, kind) || job.NotifyAllows(event) {
		return channel
	}
	return ""
}

// approvalHasItsOwnChannel says whether the approval message of kind goes to a
// channel approval.slack names.
func approvalHasItsOwnChannel(job spec.Job, kind string) bool {
	switch kind {
	case notify.KindApprovalRequested, notify.KindApproved, notify.KindRejected, notify.KindApprovalExpired:
		return job.Approval != nil && job.Approval.Slack != "" && job.Approval.Slack != spec.ApprovalSlackNone
	}
	return false
}

// webhookWanted says whether the job's webhook gets the event: it has a
// webhook, the event is one it sends (on) and there is a run to tell about.
// approval.slack does not matter: it is a Slack setting.
func webhookWanted(job spec.Job, kind, event string) bool {
	return job.Webhook != nil && kind != notify.KindScheduleRefused && job.NotifyAllows(event)
}

// notifyChannel is the Slack channel a message of kind goes to, or "" when it
// goes nowhere. Approval messages use approval.slack when the job names one
// ("none" silences them) and notify.slack otherwise; started and finished
// always use notify.slack.
func notifyChannel(job spec.Job, kind string) string {
	switch kind {
	case notify.KindApprovalRequested, notify.KindApproved, notify.KindRejected, notify.KindApprovalExpired:
		if job.Approval != nil {
			switch job.Approval.Slack {
			case "":
			case spec.ApprovalSlackNone:
				return ""
			default:
				return job.Approval.Slack
			}
		}
	}
	return job.SlackChannel
}

// describeOutcome fills a finished event's counts and failures from the run's
// step legs: a service is updated when every one of its step legs succeeded,
// and fails at its first failed or unknown leg, with that leg's short reason.
func (e *Engine) describeOutcome(ctx context.Context, tx pgx.Tx, event *notify.Event) error {
	steps, err := store.StepsOfRun(ctx, tx, event.Run.ID)
	if err != nil {
		return err
	}
	legs, err := store.LegsOfRun(ctx, tx, event.Run.ID)
	if err != nil {
		return err
	}
	stepName := map[int64]string{}
	stepPosition := map[int64]int{}
	afterwards := afterStepPhases(steps)
	allowed := allowedStepIDs(steps)
	stepOrder := map[string]int{}
	runJobStep := map[int64]bool{}
	approvalStep := map[int64]bool{}
	for _, s := range steps {
		runJobStep[s.ID] = s.Use == "run-job"
		approvalStep[s.ID] = s.Use == "approval"
		stepName[s.ID] = s.Name
		stepPosition[s.ID] = s.Position
		stepOrder[s.Name] = s.Position
	}

	allSucceeded := map[string]bool{}
	firstFailure := map[string]notify.Failure{}
	failurePosition := map[string]int{}
	for _, l := range legs {
		if l.Kind != "step" || l.StepID == nil {
			continue
		}
		if runJobStep[*l.StepID] || approvalStep[*l.StepID] {
			// Not a service: the message names the run it started instead, or the
			// approval step itself.
			if runJobStep[*l.StepID] {
				if child, found, err := store.ChildOfLeg(ctx, tx, l.ID); err != nil {
					return err
				} else if found {
					event.ChildRuns = append(event.ChildRuns, notify.ChildRun{Run: child.ID, Job: child.JobID, Result: child.State})
				}
			}
			if l.State == legFailed || l.State == legUnknown {
				failure := notify.Failure{Service: stepName[*l.StepID], Step: stepName[*l.StepID], Short: l.FailureShort}
				if _, after := afterwards[*l.StepID]; after {
					event.AlsoFailed = append(event.AlsoFailed, failure)
				} else {
					event.Failures = append(event.Failures, failure)
				}
			}
			continue
		}
		if isAllowedFailure(l, allowed) {
			// Allowed to fail: not a failure of the service; the message lists it
			// on its own line.
			event.Allowed = append(event.Allowed, notify.Failure{Service: l.Service, Step: stepName[*l.StepID], Short: l.FailureShort})
			if _, after := afterwards[*l.StepID]; after {
				continue
			}
			if _, seen := allSucceeded[l.Service]; !seen {
				allSucceeded[l.Service] = true
			}
			continue
		}
		if _, after := afterwards[*l.StepID]; after {
			// A step that runs after a failure does not count towards the services
			// updated; when it failed, the message lists it on its own.
			if l.State == legFailed || l.State == legUnknown {
				event.AlsoFailed = append(event.AlsoFailed, notify.Failure{Service: l.Service, Step: stepName[*l.StepID], Short: l.FailureShort})
			}
			continue
		}
		if _, seen := allSucceeded[l.Service]; !seen {
			allSucceeded[l.Service] = true
		}
		if l.State != legSucceeded {
			allSucceeded[l.Service] = false
		}
		if l.State != legFailed && l.State != legUnknown {
			continue
		}
		position := stepPosition[*l.StepID]
		if previous, found := failurePosition[l.Service]; found && previous <= position {
			continue
		}
		failurePosition[l.Service] = position
		firstFailure[l.Service] = notify.Failure{Service: l.Service, Step: stepName[*l.StepID], Short: l.FailureShort}
	}

	event.Total = len(allSucceeded)
	for service, ok := range allSucceeded {
		if ok {
			event.Updated++
			event.UpdatedServices = append(event.UpdatedServices, service)
		}
	}
	sort.Strings(event.UpdatedServices)
	for _, f := range firstFailure {
		event.Failures = append(event.Failures, f)
	}
	sort.Slice(event.Failures, func(i, j int) bool { return event.Failures[i].Service < event.Failures[j].Service })
	for _, list := range [][]notify.Failure{event.AlsoFailed, event.Allowed} {
		sort.SliceStable(list, func(i, j int) bool {
			a, b := list[i], list[j]
			if stepOrder[a.Step] != stepOrder[b.Step] {
				return stepOrder[a.Step] < stepOrder[b.Step]
			}
			return a.Service < b.Service
		})
	}
	// No service failed, yet the run is not a success: its steps after it are why.
	event.FailedAfterwards = len(event.Failures) == 0 && len(event.AlsoFailed) > 0
	event.RestoreNote = event.Run.RestoreNote
	if id, found, err := store.AutomaticRestoreOf(ctx, tx, event.Run.ID); err != nil {
		return err
	} else if found {
		event.RestoreRunID = id
	}
	return nil
}

// checkSlackConnected refuses a run that has a slack-message step when no Slack
// token is stored: the message could not be posted, and a plan that cannot do
// what the job says fails instead of finishing without it.
func checkSlackConnected(ctx context.Context, db store.DBTX, job spec.Job, built Built) error {
	var problems spec.Problems
	for _, step := range built.Steps {
		if spec.RunsOnOrchestrator(step.Use) && step.Use == "slack-message" {
			problems = append(problems, spec.Problem{File: job.File, Message: fmt.Sprintf("step %q posts to Slack, but Slack is not connected (Admin, Slack)", step.Name)})
		}
	}
	if len(problems) == 0 {
		return nil
	}
	status, err := notify.LoadSlackStatus(ctx, db)
	if err != nil {
		return fmt.Errorf("create run: %w", err)
	}
	if status.Configured {
		return nil
	}
	return &SelectionError{Problems: problems}
}

// checkWebhookSecret refuses a run whose job signs its webhook with a secret
// that is not defined (Admin, Secrets): the call could never be signed.
func checkWebhookSecret(ctx context.Context, db store.DBTX, job spec.Job) error {
	if job.Webhook == nil || job.Webhook.Secret == "" {
		return nil
	}
	if _, err := store.SecretByName(ctx, db, job.Webhook.Secret); err != nil {
		if errors.Is(err, store.ErrNotFound) {
			return &SelectionError{Problems: spec.Problems{{File: job.File, Message: fmt.Sprintf("notify.webhook.secret %q is not defined (Admin, Secrets)", job.Webhook.Secret)}}}
		}
		return fmt.Errorf("create run: %w", err)
	}
	return nil
}

// checkMarkerSecrets refuses a run whose job marks deploys in Coralogix, Grafana
// or Datadog with a secret that is not defined (Admin, Secrets): the API key or
// token could never be read. The first undefined one is named.
func checkMarkerSecrets(ctx context.Context, db store.DBTX, job spec.Job) error {
	type markerSecret struct{ target, name string }
	var secrets []markerSecret
	if job.Coralogix != nil {
		secrets = append(secrets, markerSecret{"coralogix", job.Coralogix.Secret})
	}
	if job.Grafana != nil {
		secrets = append(secrets, markerSecret{"grafana", job.Grafana.Secret})
	}
	if job.Datadog != nil {
		secrets = append(secrets, markerSecret{"datadog", job.Datadog.Secret})
	}
	for _, s := range secrets {
		if s.name == "" {
			continue
		}
		if _, err := store.SecretByName(ctx, db, s.name); err != nil {
			if errors.Is(err, store.ErrNotFound) {
				return &SelectionError{Problems: spec.Problems{{File: job.File, Message: fmt.Sprintf("notify.%s.secret %q is not defined (Admin, Secrets)", s.target, s.name)}}}
			}
			return fmt.Errorf("create run: %w", err)
		}
	}
	return nil
}

// postMessageLeg carries out a ready slack-message leg: it puts the message
// the plan pinned for the leg's service into the outbox and ends the leg
// succeeded, in the transaction of the decision. The orchestrator does this
// itself because the Slack token never leaves it; the sender delivers the
// message, retries it and reports it when Slack refuses it, and a refusal does
// not touch the run.
func (e *Engine) postMessageLeg(ctx context.Context, tx pgx.Tx, run store.Run, steps []store.RunStep, leg store.Leg, now time.Time) error {
	var step store.RunStep
	for _, s := range steps {
		if leg.StepID != nil && s.ID == *leg.StepID {
			step = s
		}
	}
	plan, ok := messagePlanOf(run, leg.Service, step.Name)
	if !ok || plan.Channel == "" || plan.Text == "" {
		const reason = "the plan has no message for this service"
		if err := store.SettleLeg(ctx, tx, leg.ID, legFailed, reason, now); err != nil {
			return ignoreLegMoved(err)
		}
		return store.AppendLegLine(ctx, tx, run.ID, leg.ID, "error", reason+".", now)
	}
	// What an earlier step wrote is known only now; the legs of the same service
	// that the message reads are succeeded, since this leg needs them.
	filled, lines, err := outputs.Fill(ctx, plan, func(ctx context.Context, producer string) (map[string]string, bool, error) {
		values, err := store.LegOutputs(ctx, tx, run.ID, producer, leg.Service)
		return values, values != nil, err
	}, notify.EscapeSlack)
	if err != nil {
		reason := "could not fill in the outputs of earlier steps: " + err.Error()
		if err := store.SettleLeg(ctx, tx, leg.ID, legFailed, reason, now); err != nil {
			return ignoreLegMoved(err)
		}
		return store.AppendLegLine(ctx, tx, run.ID, leg.ID, "error", reason+".", now)
	}
	plan = filled
	for _, line := range lines {
		if err := store.AppendLegLine(ctx, tx, run.ID, leg.ID, "info", line, now); err != nil {
			return err
		}
	}
	if err := store.SettleLeg(ctx, tx, leg.ID, legSucceeded, "", now); err != nil {
		return ignoreLegMoved(err) // another orchestrator settled it first, and queued the message with it
	}
	if err := notify.EnqueueStepMessage(ctx, tx, run.ID, step.ID, plan.Channel, plan.Text, e.publicURL, now); err != nil {
		return err
	}
	return store.AppendLegLine(ctx, tx, run.ID, leg.ID, "ok", "Queued for "+plan.Channel+".", now)
}

func ignoreLegMoved(err error) error {
	if errors.Is(err, store.ErrLegMoved) {
		return nil
	}
	return err
}

// messagePlanOf finds what the plan pinned for the named slack-message step of
// a service.
func messagePlanOf(run store.Run, service, stepName string) (manifest.StepPlan, bool) {
	var m manifest.Manifest
	if len(run.Manifest) == 0 || json.Unmarshal(run.Manifest, &m) != nil {
		return manifest.StepPlan{}, false
	}
	for _, s := range m.Services {
		if s.Name != service {
			continue
		}
		for _, plan := range s.Steps {
			if plan.Name == stepName && plan.Use == "slack-message" {
				return plan, true
			}
		}
	}
	return manifest.StepPlan{}, false
}

// alertApprovedOutside queues one alert for each terraducktel-apply leg that
// ended with a result saying its TerraDuckTel run was approved in TerraDuckTel
// and not through Yumdrake. The runner only records it in the leg's result: it
// has no grant on notifications. The alert goes to the job's Slack channel;
// queuing it again for a leg is a no-op, so every decision may call this.
func (e *Engine) alertApprovedOutside(ctx context.Context, tx pgx.Tx, run store.Run, steps []store.RunStep, legs []store.Leg) error {
	stepOf := map[int64]store.RunStep{}
	for _, s := range steps {
		if s.Use == spec.UseTerraDuckTelApply {
			stepOf[s.ID] = s
		}
	}
	if len(stepOf) == 0 {
		return nil
	}
	var channel string
	var loaded bool
	for _, l := range legs {
		if l.Kind != "step" || l.StepID == nil || len(l.Result) == 0 {
			continue
		}
		step, ok := stepOf[*l.StepID]
		if !ok || (l.State != legSucceeded && l.State != legFailed && l.State != legUnknown) {
			continue
		}
		var result struct {
			ApprovedOutside string `json:"approved_outside"`
		}
		if json.Unmarshal(l.Result, &result) != nil || result.ApprovedOutside == "" {
			continue
		}
		if !loaded {
			loaded = true
			var job spec.Job
			if json.Unmarshal(run.JobSnapshot, &job) == nil {
				channel = job.SlackChannel
			}
		}
		if err := notify.EnqueueTerraDuckTelApprovedOutside(ctx, tx, run.ID, l.ID, step.Name, result.ApprovedOutside, channel, e.publicURL, e.now()); err != nil {
			return err
		}
	}
	return nil
}
