package ecsdeploy

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"sort"
	"strings"
	"time"

	"github.com/aws/aws-sdk-go-v2/aws"
	"github.com/aws/aws-sdk-go-v2/service/ecs"
	ecstypes "github.com/aws/aws-sdk-go-v2/service/ecs/types"

	"github.com/rcss-labs/yumdrake/internal/queue"
	"github.com/rcss-labs/yumdrake/internal/runner"
	"github.com/rcss-labs/yumdrake/internal/spec"
	"github.com/rcss-labs/yumdrake/internal/steps/resolve"
)

// Rollout is what ECS itself said about the leg's deployment: the service's
// deployment strategy and, when the service deployment was found, its status,
// lifecycle stage, circuit breaker, alarms, rollback and lifecycle hooks. The
// leg saves it with its result whenever it changes, so the run page shows it
// while the leg waits, and it is the "rollout" block of the result.
type Rollout struct {
	// Strategy is the service's deploymentConfiguration.strategy as ECS
	// reports it: ROLLING, BLUE_GREEN, LINEAR or CANARY ("" when the service
	// reports none, which ECS treats as ROLLING).
	Strategy string `json:"strategy"`
	// BakeTimeMinutes is the service's deploymentConfiguration.bakeTimeInMinutes,
	// for a strategy that has one.
	BakeTimeMinutes *int32 `json:"bake_time_minutes,omitempty"`
	// ServiceDeployment is the ARN of the ECS service deployment that puts the
	// service on the leg's revision; "" until the leg has found it.
	ServiceDeployment string `json:"service_deployment,omitempty"`
	// Status is the service deployment's status (PENDING, IN_PROGRESS,
	// SUCCESSFUL, STOPPED, STOP_REQUESTED, ROLLBACK_REQUESTED,
	// ROLLBACK_IN_PROGRESS, ROLLBACK_SUCCESSFUL, ROLLBACK_FAILED).
	Status       string `json:"status,omitempty"`
	StatusReason string `json:"status_reason,omitempty"`
	// Stage is the service deployment's lifecycle stage (RECONCILE_SERVICE ...
	// BAKE_TIME, CLEAN_UP).
	Stage          string         `json:"stage,omitempty"`
	CircuitBreaker *BreakerState  `json:"circuit_breaker,omitempty"`
	Alarms         *AlarmState    `json:"alarms,omitempty"`
	Rollback       *RollbackState `json:"rollback,omitempty"`
	Hooks          []HookState    `json:"hooks,omitempty"`
	// Via is how the leg changed the service: ViaUpdate, or ViaECSRollback for
	// a restore that had ECS roll back a deployment still in progress.
	Via string `json:"via,omitempty"`
}

// The values of Rollout.Via.
const (
	ViaUpdate      = "update"
	ViaECSRollback = "ecs-rollback"
)

// BreakerState is the deployment circuit breaker of a service deployment.
type BreakerState struct {
	// Status is TRIGGERED, MONITORING, MONITORING_COMPLETE or DISABLED.
	Status    string `json:"status"`
	Failures  int32  `json:"failures"`
	Threshold int32  `json:"threshold"`
}

// AlarmState is the CloudWatch alarm monitor of a service deployment.
type AlarmState struct {
	// Status is TRIGGERED, MONITORING, MONITORING_COMPLETE or DISABLED.
	Status    string   `json:"status"`
	Triggered []string `json:"triggered,omitempty"`
}

// RollbackState is the rollback ECS started for a service deployment.
type RollbackState struct {
	Reason string `json:"reason"`
	// ServiceRevision is the ARN of the service revision the rollback deploys.
	ServiceRevision string     `json:"service_revision,omitempty"`
	StartedAt       *time.Time `json:"started_at,omitempty"`
}

// HookState is one lifecycle hook of a service deployment as ECS reports it.
type HookState struct {
	ID         string     `json:"id"`
	Target     string     `json:"target,omitempty"`      // the Lambda function ARN; "" for a PAUSE hook
	TargetType string     `json:"target_type,omitempty"` // AWS_LAMBDA or PAUSE
	Status     string     `json:"status"`                // as ECS reports it, e.g. IN_PROGRESS, SUCCEEDED, FAILED, AWAITING_ACTION
	ExpiresAt  *time.Time `json:"expires_at,omitempty"`
}

// rollbackOp is the operation name of a restore's StopServiceDeployment with
// stopType ROLLBACK.
const rollbackOp = "rollback-service-deployment"

// isNative reports whether ECS itself runs the deployment steps (shifting
// traffic, baking, rolling back): every strategy but ROLLING.
func isNative(s ecstypes.DeploymentStrategy) bool {
	switch s {
	case ecstypes.DeploymentStrategyBlueGreen, ecstypes.DeploymentStrategyLinear, ecstypes.DeploymentStrategyCanary:
		return true
	}
	return false
}

// judgeNative is Judge for a service ECS deploys with a native strategy, after
// rules 1 and 2: only the service deployment decides.
func judgeNative(o Observation, ourTaskDef string, timeout time.Duration) Verdict {
	dep := o.Deployment
	if dep != nil {
		switch dep.Status {
		case ecstypes.ServiceDeploymentStatusSuccessful:
			if aws.ToString(o.Service.TaskDefinition) == ourTaskDef {
				return Verdict{State: "succeeded"}
			}
			return Verdict{"failed", "another revision replaced this one",
				"the ECS deployment succeeded, but the service now runs " + aws.ToString(o.Service.TaskDefinition)}
		case ecstypes.ServiceDeploymentStatusRollbackSuccessful:
			return Verdict{"failed", "ECS rolled back", withECSWords("ECS rolled the deployment back", dep)}
		case ecstypes.ServiceDeploymentStatusStopped:
			return Verdict{"failed", "the ECS deployment was stopped", withECSWords("the deployment's status is STOPPED", dep)}
		case ecstypes.ServiceDeploymentStatusRollbackFailed:
			return Verdict{"unknown", "ECS could not roll back", withECSWords("the deployment's status is ROLLBACK_FAILED; the service may be on either revision", dep)}
		}
	}
	return waitOrTimeout(o, timeout)
}

// judgeECSRollback is Judge for a restore that had ECS roll back a deployment
// in progress to ourTaskDef (the restore's target).
func judgeECSRollback(o Observation, ourTaskDef string, timeout time.Duration) Verdict {
	dep := o.Deployment
	if dep != nil {
		switch dep.Status {
		case ecstypes.ServiceDeploymentStatusRollbackSuccessful:
			if aws.ToString(o.Service.TaskDefinition) == ourTaskDef {
				return Verdict{State: "succeeded"}
			}
			detail := "ECS finished the rollback, but the service runs " + aws.ToString(o.Service.TaskDefinition) + ", not " + ourTaskDef
			if dep.Rollback != nil && aws.ToString(dep.Rollback.ServiceRevisionArn) != "" {
				detail += "; ECS rolled back to " + aws.ToString(dep.Rollback.ServiceRevisionArn)
			}
			return Verdict{"failed", "ECS rolled back to another revision", detail}
		case ecstypes.ServiceDeploymentStatusRollbackFailed:
			return Verdict{"unknown", "ECS could not roll back", withECSWords("the deployment's status is ROLLBACK_FAILED; the service may be on either revision", dep)}
		case ecstypes.ServiceDeploymentStatusSuccessful, ecstypes.ServiceDeploymentStatusStopped:
			return Verdict{"failed", "ECS did not roll the deployment back",
				"the deployment's status is " + string(dep.Status) + ", not a rollback"}
		}
	}
	return waitOrTimeout(o, timeout)
}

// waitOrTimeout is rule 7 for the verdicts that only the service deployment
// decides: waiting, then out of time. A deployment that ECS is rolling back or
// stopping may still change the service, so its timeout is unknown, not failed.
func waitOrTimeout(o Observation, timeout time.Duration) Verdict {
	if o.Elapsed <= timeout {
		return Verdict{State: "waiting"}
	}
	svc := o.Service
	detail := fmt.Sprintf("running %d of %d desired", svc.RunningCount, svc.DesiredCount)
	state := "failed"
	if dep := o.Deployment; dep != nil {
		detail = fmt.Sprintf("the ECS deployment is %s", dep.Status)
		if dep.LifecycleStage != "" {
			detail += ", stage " + string(dep.LifecycleStage)
		}
		detail += fmt.Sprintf("; running %d of %d desired", svc.RunningCount, svc.DesiredCount)
		switch dep.Status {
		case ecstypes.ServiceDeploymentStatusRollbackRequested, ecstypes.ServiceDeploymentStatusRollbackInProgress,
			ecstypes.ServiceDeploymentStatusStopRequested:
			state = "unknown"
		}
		detail = withECSWords(detail, dep)
	} else {
		detail = "the ECS service deployment was not found; " + detail
	}
	return Verdict{state, "timed out after " + timeout.String(), detail}
}

// judgeUnsettledDeployment reads a rolling service's deployment that ECS
// could not roll back or that was stopped; these decide whatever the primary
// deployment says.
func judgeUnsettledDeployment(dep *ecstypes.ServiceDeployment) (Verdict, bool) {
	if dep == nil {
		return Verdict{}, false
	}
	switch dep.Status {
	case ecstypes.ServiceDeploymentStatusRollbackFailed:
		return Verdict{"unknown", "ECS could not roll back", withECSWords("the deployment's status is ROLLBACK_FAILED; the service may be on either revision", dep)}, true
	case ecstypes.ServiceDeploymentStatusStopped:
		return Verdict{"failed", "the ECS deployment was stopped", withECSWords("the deployment's status is STOPPED", dep)}, true
	}
	return Verdict{}, false
}

// judgeEndedDeployment reads a rolling service's deployment that ECS rolled
// back before the primary deployment flipped.
func judgeEndedDeployment(dep *ecstypes.ServiceDeployment) (Verdict, bool) {
	if dep == nil {
		return Verdict{}, false
	}
	switch dep.Status {
	case ecstypes.ServiceDeploymentStatusRollbackRequested, ecstypes.ServiceDeploymentStatusRollbackInProgress,
		ecstypes.ServiceDeploymentStatusRollbackSuccessful:
		return Verdict{"failed", "ECS rolled back", withECSWords("the ECS deployment's status is "+string(dep.Status), dep)}, true
	}
	return Verdict{}, false
}

// withECSWords appends what ECS said about why: the status reason, the
// rollback reason, a triggered circuit breaker and triggered alarms.
func withECSWords(detail string, dep *ecstypes.ServiceDeployment) string {
	if dep == nil {
		return detail
	}
	var parts []string
	if detail != "" {
		parts = append(parts, detail)
	}
	if r := aws.ToString(dep.StatusReason); r != "" {
		parts = append(parts, r)
	}
	if dep.Rollback != nil && aws.ToString(dep.Rollback.Reason) != "" {
		parts = append(parts, "rollback reason: "+aws.ToString(dep.Rollback.Reason))
	}
	if cb := dep.DeploymentCircuitBreaker; cb != nil && cb.Status == ecstypes.ServiceDeploymentRollbackMonitorsStatusTriggered {
		parts = append(parts, fmt.Sprintf("circuit breaker TRIGGERED (%d of %d failed tasks)", cb.FailureCount, cb.Threshold))
	}
	if al := dep.Alarms; al != nil && al.Status == ecstypes.ServiceDeploymentRollbackMonitorsStatusTriggered {
		text := "alarms TRIGGERED"
		if len(al.TriggeredAlarmNames) > 0 {
			text += ": " + strings.Join(al.TriggeredAlarmNames, ", ")
		}
		parts = append(parts, text)
	}
	return strings.Join(parts, "; ")
}

// rolloutOf builds the leg's Rollout block from the service and the service
// deployment (nil when not found). deploymentARN is the deployment's ARN as far
// as the leg knows it; via is how the leg changed the service ("" means update).
func rolloutOf(svc ecstypes.Service, dep *ecstypes.ServiceDeployment, deploymentARN, via string) *Rollout {
	if via == "" {
		via = ViaUpdate
	}
	r := &Rollout{ServiceDeployment: deploymentARN, Via: via}
	if cfg := svc.DeploymentConfiguration; cfg != nil {
		r.Strategy = string(cfg.Strategy)
		r.BakeTimeMinutes = cfg.BakeTimeInMinutes
	}
	if dep == nil {
		return r
	}
	r.Status, r.StatusReason, r.Stage = string(dep.Status), aws.ToString(dep.StatusReason), string(dep.LifecycleStage)
	if cb := dep.DeploymentCircuitBreaker; cb != nil {
		r.CircuitBreaker = &BreakerState{Status: string(cb.Status), Failures: cb.FailureCount, Threshold: cb.Threshold}
	}
	if al := dep.Alarms; al != nil {
		r.Alarms = &AlarmState{Status: string(al.Status), Triggered: al.TriggeredAlarmNames}
	}
	if rb := dep.Rollback; rb != nil {
		r.Rollback = &RollbackState{Reason: aws.ToString(rb.Reason), ServiceRevision: aws.ToString(rb.ServiceRevisionArn), StartedAt: rb.StartedAt}
	}
	for _, h := range dep.LifecycleHookDetails {
		r.Hooks = append(r.Hooks, HookState{
			ID: aws.ToString(h.HookId), Target: aws.ToString(h.TargetArn), TargetType: string(h.TargetType),
			Status: string(h.Status), ExpiresAt: h.ExpiresAt,
		})
	}
	return r
}

// --- what the leg reads of the service ----------------------------------------------

// strategyOf is the service's deployment strategy; "" means ROLLING.
func strategyOf(svc ecstypes.Service) ecstypes.DeploymentStrategy {
	if svc.DeploymentConfiguration == nil {
		return ""
	}
	return svc.DeploymentConfiguration.Strategy
}

// breakerRollsBack reports whether the service's circuit breaker is enabled
// with rollback.
func breakerRollsBack(svc ecstypes.Service) bool {
	cfg := svc.DeploymentConfiguration
	return cfg != nil && cfg.DeploymentCircuitBreaker != nil && cfg.DeploymentCircuitBreaker.Enable && cfg.DeploymentCircuitBreaker.Rollback
}

// noteConfig reads the timeout off the first read of the service: when the
// step sets none, a native strategy gets the bake time on top of the default.
// The first read is enough: the strategy is not changed while a leg runs, and
// reading it from the read the leg makes anyway adds no call before the update.
func (r *leg) noteConfig(svc ecstypes.Service) {
	if r.configRead {
		return
	}
	r.configRead = true
	if cfg := svc.DeploymentConfiguration; !r.stepTimeout && isNative(strategyOf(svc)) && cfg.BakeTimeInMinutes != nil {
		r.timeout += time.Duration(*cfg.BakeTimeInMinutes) * time.Minute
	}
}

// resume restores what an earlier attempt checkpointed of the rollout, so a
// takeover keeps the service deployment it found; it returns the task
// definition that checkpoint was for.
func (r *leg) resume() string {
	var saved Result
	if found, err := r.env.Resume(&saved); !found || err != nil || saved.TaskDefinition == "" {
		return ""
	}
	if saved.Rollout != nil {
		r.res.Rollout, r.deploymentARN = saved.Rollout, saved.Rollout.ServiceDeployment
		r.savedRollout, _ = json.Marshal(saved.Rollout)
	}
	return saved.TaskDefinition
}

// strategyName is how a message names a service's strategy.
func strategyName(s ecstypes.DeploymentStrategy) string {
	if s == "" {
		return string(ecstypes.DeploymentStrategyRolling)
	}
	return string(s)
}

// strategyMatches reports whether the service's strategy is what a step asked
// for (spec.StrategyRolling or spec.StrategyBlueGreen).
func strategyMatches(asked string, s ecstypes.DeploymentStrategy) bool {
	switch asked {
	case spec.StrategyRolling:
		return s == "" || s == ecstypes.DeploymentStrategyRolling
	case spec.StrategyBlueGreen:
		return s == ecstypes.DeploymentStrategyBlueGreen
	}
	return true
}

// checkStrategy is run before the leg's first UpdateService: the plan checked
// that the service deploys with the strategy the step asks for, and the service
// may have changed since. ecs-deploy never changes the service's deployment
// configuration (Terraform owns it), so a mismatch ends the leg with nothing
// changed.
func (r *leg) checkStrategy() *queue.Outcome {
	asked := r.service.DeployStrategy
	if asked == "" || r.hasOp(updateOp) || r.hasOp(rollbackOp) {
		return nil
	}
	svc, err := r.describeService()
	if err != nil {
		code := codeOf(err)
		r.env.Log("error", fmt.Sprintf("The service could not be read before the update (%s); nothing was changed.", code))
		state := "failed"
		if r.ctx.Err() != nil {
			state = "unknown"
		}
		return r.stopped(state, code+" on ecs:DescribeServices", resolve.ErrorDetail("ecs:DescribeServices", err))
	}
	if strategyMatches(asked, strategyOf(svc)) {
		return nil
	}
	r.env.Log("error", "The service's deployment strategy is not the one the step asks for; the service was not changed.")
	return r.stopped("failed", "the service's deployment strategy changed since the plan", fmt.Sprintf(
		"the service deploys with %s; the step asks for %s; ecs-deploy does not change the deployment configuration",
		strategyName(strategyOf(svc)), asked))
}

// --- the service deployment ---------------------------------------------------------

// maxDeploymentPages bounds how many pages of service deployments one lookup reads.
const maxDeploymentPages = 5

// revisionBatch is how many service revisions one DescribeServiceRevisions reads.
const revisionBatch = 20

// deploymentReadError is a failed read of the service deployment APIs; action
// is the IAM action that failed.
type deploymentReadError struct {
	action string
	err    error
}

func (e *deploymentReadError) Error() string { return e.action + ": " + e.err.Error() }
func (e *deploymentReadError) Unwrap() error { return e.err }

// isThrottle reports whether err is ECS asking us to slow down (a 400 that is
// not a refusal of the request).
func isThrottle(err error) bool {
	switch resolve.ErrorCode(err) {
	case "ThrottlingException", "ThrottledException", "RequestLimitExceeded", "TooManyRequestsException":
		return true
	}
	return false
}

// readServiceDeployment returns our service deployment, finding it first if
// the leg does not know it yet; nil when it is not found or the API is not
// available. A 4xx refusal (no permission, an endpoint that does not know the
// API) switches the reads off for the leg: a rolling leg judges from the
// service alone, a native one (needed) ends unknown in the wait. Any other
// failure is returned to count as a failed read.
func (r *leg) readServiceDeployment(needed bool) (*ecstypes.ServiceDeployment, error) {
	if r.apiGone {
		return nil, nil
	}
	arn := r.deploymentARN
	var err error
	if arn == "" {
		arn, err = r.findServiceDeployment()
	}
	var dep *ecstypes.ServiceDeployment
	if err == nil && arn != "" {
		r.deploymentARN = arn
		dep, err = r.describeServiceDeployment(arn)
	}
	if err == nil {
		return dep, nil
	}
	if isRefusal(err) && !isThrottle(err) && r.ctx.Err() == nil {
		r.apiGone, r.apiGoneErr = true, err
		if !needed {
			r.env.Log("info", fmt.Sprintf("ECS service deployments could not be read (%s); judging the rollout from the service alone.", codeOf(err)))
		}
		return nil, nil
	}
	return nil, err
}

// deploymentUnreadable ends a leg that needs the service deployment (a native
// strategy, or a rollback ECS performs) and cannot read it.
func (r *leg) deploymentUnreadable(svc ecstypes.Service) queue.Outcome {
	code := codeOf(r.apiGoneErr)
	r.env.Log("error", fmt.Sprintf("The ECS service deployment could not be read (%s); the outcome is not known.", code))
	action := "ecs:ListServiceDeployments"
	var failed *deploymentReadError
	if errors.As(r.apiGoneErr, &failed) {
		action = failed.action
	}
	what := strategyName(strategyOf(svc)) + " deployment"
	if r.viaRollback {
		what = "rollback"
	}
	return r.end("unknown", "could not read the ECS service deployment", resolve.ErrorDetail(action, r.apiGoneErr)+
		"; following a "+what+" needs ecs:ListServiceDeployments, ecs:DescribeServiceDeployments and ecs:DescribeServiceRevisions")
}

// updateTime is when the leg's update was intended: the earliest recorded
// update of this revision, else when this attempt began it; zero when unknown.
func (r *leg) updateTime() time.Time {
	prefix := updateOp + ":" + r.res.TaskDefinition
	var at time.Time
	for _, op := range r.ops {
		if op.Name == updateOp && strings.HasPrefix(op.Key, prefix) && !op.At.IsZero() && (at.IsZero() || op.At.Before(at)) {
			at = op.At
		}
	}
	if at.IsZero() {
		return r.updateIntended
	}
	return at
}

// findServiceDeployment finds the service deployment that puts the service on
// our revision: the newest one created since the update whose target service
// revision has our task definition. "" when there is none yet.
func (r *leg) findServiceDeployment() (string, error) {
	var after time.Time
	if at := r.updateTime(); !at.IsZero() {
		after = at.Add(-clockSkew)
	}
	briefs, err := r.listServiceDeployments(nil, after)
	if err != nil {
		return "", err
	}
	var arns []string
	for _, b := range briefs {
		if b.TargetServiceRevisionArn != nil {
			arns = append(arns, *b.TargetServiceRevisionArn)
		}
	}
	taskDefs, err := r.revisionTaskDefs(arns)
	if err != nil {
		return "", err
	}
	for _, b := range briefs { // newest first
		if b.TargetServiceRevisionArn != nil && taskDefs[*b.TargetServiceRevisionArn] == r.res.TaskDefinition {
			return aws.ToString(b.ServiceDeploymentArn), nil
		}
	}
	return "", nil
}

// listServiceDeployments lists the service's deployments, newest first, with
// the statuses (all when empty) and created after the time (any when zero).
func (r *leg) listServiceDeployments(statuses []ecstypes.ServiceDeploymentStatus, after time.Time) ([]ecstypes.ServiceDeploymentBrief, error) {
	in := &ecs.ListServiceDeploymentsInput{
		Cluster: aws.String(r.ref.Cluster), Service: aws.String(r.ref.Service), Status: statuses, MaxResults: aws.Int32(20),
	}
	if !after.IsZero() {
		in.CreatedAt = &ecstypes.CreatedAt{After: aws.Time(after)}
	}
	var all []ecstypes.ServiceDeploymentBrief
	for page := 0; page < maxDeploymentPages; page++ {
		callCtx, cancel := r.callContext()
		out, err := r.client.ListServiceDeployments(callCtx, in)
		cancel()
		if err != nil {
			return nil, &deploymentReadError{"ecs:ListServiceDeployments", err}
		}
		all = append(all, out.ServiceDeployments...)
		if out.NextToken == nil {
			break
		}
		in.NextToken = out.NextToken
	}
	sort.SliceStable(all, func(i, j int) bool {
		a, b := all[i].CreatedAt, all[j].CreatedAt
		switch {
		case a == nil:
			return false
		case b == nil:
			return true
		}
		return a.After(*b)
	})
	return all, nil
}

// revisionTaskDefs maps service revision ARNs to their task definition ARNs.
// A revision never changes, so the answers are kept for the leg.
func (r *leg) revisionTaskDefs(arns []string) (map[string]string, error) {
	if r.revisionTD == nil {
		r.revisionTD = map[string]string{}
	}
	var missing []string
	for _, arn := range arns {
		if _, known := r.revisionTD[arn]; !known && !slices.Contains(missing, arn) {
			missing = append(missing, arn)
		}
	}
	for chunk := range slices.Chunk(missing, revisionBatch) {
		callCtx, cancel := r.callContext()
		out, err := r.client.DescribeServiceRevisions(callCtx, &ecs.DescribeServiceRevisionsInput{ServiceRevisionArns: chunk})
		cancel()
		if err != nil {
			return nil, &deploymentReadError{"ecs:DescribeServiceRevisions", err}
		}
		for _, rev := range out.ServiceRevisions {
			r.revisionTD[aws.ToString(rev.ServiceRevisionArn)] = aws.ToString(rev.TaskDefinition)
		}
	}
	return r.revisionTD, nil
}

// describeServiceDeployment reads one service deployment; nil when ECS does
// not know it.
func (r *leg) describeServiceDeployment(arn string) (*ecstypes.ServiceDeployment, error) {
	callCtx, cancel := r.callContext()
	defer cancel()
	out, err := r.client.DescribeServiceDeployments(callCtx, &ecs.DescribeServiceDeploymentsInput{ServiceDeploymentArns: []string{arn}})
	if err != nil {
		return nil, &deploymentReadError{"ecs:DescribeServiceDeployments", err}
	}
	for i := range out.ServiceDeployments {
		if aws.ToString(out.ServiceDeployments[i].ServiceDeploymentArn) == arn || len(out.ServiceDeployments) == 1 {
			return &out.ServiceDeployments[i], nil
		}
	}
	return nil, nil
}

// --- the leg's display ----------------------------------------------------------------

// recordRollout puts what ECS said into the leg's result, logs what changed
// and checkpoints the result when the Rollout differs from the last one saved.
func (r *leg) recordRollout(svc ecstypes.Service, dep *ecstypes.ServiceDeployment) {
	via := ViaUpdate
	if r.viaRollback {
		via = ViaECSRollback
	}
	next := rolloutOf(svc, dep, r.deploymentARN, via)
	r.logRolloutChanges(r.res.Rollout, next)
	r.res.Rollout = next
	raw, err := json.Marshal(next)
	if err != nil || bytes.Equal(raw, r.savedRollout) {
		return
	}
	if err := r.env.Checkpoint(r.ctx, r.res); err != nil {
		if !r.saveFailing {
			r.saveFailing = true
			r.env.Log("warn", "Progress could not be saved; trying again.")
		}
		return
	}
	r.saveFailing = false
	r.savedRollout = raw
}

// logRolloutChanges logs the status or stage, the circuit breaker and the
// lifecycle hooks when they differ from the previous poll.
func (r *leg) logRolloutChanges(prev, next *Rollout) {
	if next.Status != "" && (prev == nil || prev.Status != next.Status || prev.Stage != next.Stage) {
		line := "ECS deployment " + next.Status
		if next.Stage != "" {
			line += ", stage " + next.Stage
		}
		r.env.Log("info", line)
	}
	if cb := next.CircuitBreaker; cb != nil && (prev == nil || prev.CircuitBreaker == nil || *prev.CircuitBreaker != *cb) {
		r.env.Log("info", fmt.Sprintf("circuit breaker %s: %d of %d failed tasks", cb.Status, cb.Failures, cb.Threshold))
	}
	for _, h := range next.Hooks {
		before := ""
		if prev != nil {
			for _, p := range prev.Hooks {
				if p.ID == h.ID {
					before = p.Status
				}
			}
		}
		if before == h.Status {
			continue
		}
		if h.TargetType == string(ecstypes.DeploymentLifecycleHookTargetTypePause) && h.Status == string(ecstypes.DeploymentLifecycleHookStatusAwaitingAction) {
			r.env.Log("warn", fmt.Sprintf("lifecycle hook %s is waiting: continue or roll back the deployment in ECS", h.ID))
		} else {
			r.env.Log("info", fmt.Sprintf("lifecycle hook %s: %s", h.ID, h.Status))
		}
	}
}

// --- a restore through ECS's own rollback -----------------------------------------------

// rollbackOpARN is the service deployment an earlier attempt recorded a
// rollback of ("" when none).
func (r *leg) rollbackOpARN() string {
	for _, op := range r.ops {
		if op.Name != rollbackOp {
			continue
		}
		var intent struct {
			ServiceDeployment string `json:"service_deployment"`
		}
		if json.Unmarshal(op.Intent, &intent) == nil && intent.ServiceDeployment != "" {
			return intent.ServiceDeployment
		}
	}
	return ""
}

// tryECSRollback is run before a restore's UpdateService. When ECS is still
// deploying a revision whose source is the restore's target, ECS rolls that
// deployment back (StopServiceDeployment ROLLBACK) and the leg waits for it.
// handled means the leg waits for the rollback instead of updating the
// service; a non-nil outcome ends the leg. Anything that keeps the rollback from
// being asked for (a failed read, a refusal) falls back to the update.
func (r *leg) tryECSRollback() (handled bool, out *queue.Outcome) {
	target := r.service.TargetTaskDefinition
	if target == "" {
		return false, nil
	}
	arn := r.rollbackOpARN()
	if arn == "" {
		if r.hasOp(updateOp) {
			return false, nil
		}
		var ok bool
		if arn, ok = r.findRollbackTarget(target); !ok {
			return false, nil
		}
	}
	r.env.Log("info", fmt.Sprintf("ECS is still deploying %s; having ECS roll it back to %s", r.ref.Service, target))
	key := rollbackOp + ":" + arn
	a := r.rollbackOnce(arn, key)
	if errors.Is(a.err, runner.ErrAmbiguous) {
		dep, err := r.describeServiceDeployment(arn)
		if err != nil {
			r.env.Log("error", fmt.Sprintf("An interrupted rollback could not be checked (%s).", codeOf(err)))
			return true, r.stopped("unknown", "could not check an interrupted rollback", resolve.ErrorDetail("ecs:DescribeServiceDeployments", err))
		}
		delete(r.pending, rollbackOp)
		if dep != nil && rollbackStarted(dep.Status) {
			r.env.Log("ok", "An earlier attempt's rollback is in place.")
			a = attempt{}
		} else {
			a = r.rollbackOnce(arn, fmt.Sprintf("%s:retry-%d", key, r.task.Leg.Attempt))
		}
	}
	if a.refuse || errors.Is(a.err, runner.ErrPreviouslyFailed) {
		why := "an earlier attempt's rollback was refused"
		if a.fnErr != nil {
			why = "ECS refused it: " + codeOf(a.fnErr)
		}
		r.env.Log("warn", fmt.Sprintf("ECS did not roll the deployment back (%s); updating the service instead.", why))
		return false, nil
	}
	if out := r.refused(a, "rollback", "StopServiceDeployment"); out != nil {
		return true, out
	}
	r.deploymentARN, r.viaRollback = arn, true
	r.res.Rollout = &Rollout{ServiceDeployment: arn, Via: ViaECSRollback}
	return true, r.checkpoint()
}

// rollbackStarted reports whether a service deployment's status shows a rollback was asked for.
func rollbackStarted(s ecstypes.ServiceDeploymentStatus) bool {
	switch s {
	case ecstypes.ServiceDeploymentStatusRollbackRequested, ecstypes.ServiceDeploymentStatusRollbackInProgress,
		ecstypes.ServiceDeploymentStatusRollbackSuccessful, ecstypes.ServiceDeploymentStatusRollbackFailed:
		return true
	}
	return false
}

// findRollbackTarget returns the newest service deployment still in progress
// when one of its source revisions is the restore's target.
func (r *leg) findRollbackTarget(target string) (arn string, ok bool) {
	fallback := func(err error) {
		r.env.Log("warn", fmt.Sprintf("ECS service deployments could not be read (%s); updating the service instead.", codeOf(err)))
	}
	briefs, err := r.listServiceDeployments([]ecstypes.ServiceDeploymentStatus{
		ecstypes.ServiceDeploymentStatusPending, ecstypes.ServiceDeploymentStatusInProgress,
	}, time.Time{})
	if err != nil {
		fallback(err)
		return "", false
	}
	if len(briefs) == 0 {
		return "", false
	}
	newest := aws.ToString(briefs[0].ServiceDeploymentArn)
	dep, err := r.describeServiceDeployment(newest)
	if err != nil {
		fallback(err)
		return "", false
	}
	if dep == nil {
		return "", false
	}
	var sources []string
	for _, s := range dep.SourceServiceRevisions {
		sources = append(sources, aws.ToString(s.Arn))
	}
	taskDefs, err := r.revisionTaskDefs(sources)
	if err != nil {
		fallback(err)
		return "", false
	}
	// The rollback lands on the deployment's sources: take it only when every
	// one of them is the revision the restore asks for.
	for _, source := range sources {
		if taskDefs[source] != target {
			return "", false
		}
	}
	return newest, len(sources) > 0
}

func (r *leg) rollbackOnce(arn, key string) attempt {
	var a attempt
	intent := map[string]string{"cluster": r.ref.Cluster, "service": r.ref.Service, "service_deployment": arn}
	_, err := r.env.Do(r.ctx, rollbackOp, key, intent, func() (any, error) {
		a.fnRan = true
		callCtx, cancel := r.callContext()
		defer cancel()
		_, err := r.client.StopServiceDeployment(callCtx, &ecs.StopServiceDeploymentInput{
			ServiceDeploymentArn: aws.String(arn), StopType: ecstypes.StopServiceDeploymentStopTypeRollback,
		})
		if err != nil {
			return nil, r.classify(&a, err)
		}
		return map[string]string{"service_deployment": arn}, nil
	})
	a.err = err
	return r.settle(a)
}
