package ecsservice

import (
	"context"
	"fmt"
	"time"

	"github.com/aws/aws-sdk-go-v2/aws"
	aas "github.com/aws/aws-sdk-go-v2/service/applicationautoscaling"
	"github.com/aws/aws-sdk-go-v2/service/ecs"
	ecstypes "github.com/aws/aws-sdk-go-v2/service/ecs/types"

	"github.com/rcss-labs/yumdrake/internal/queue"
	"github.com/rcss-labs/yumdrake/internal/steps/resolve"
	"github.com/rcss-labs/yumdrake/internal/steps/resumestate"
)

// shutdownPlan is the leg's checkpoint. Record is what the shutdown saves on the
// service; nil means there was nothing to record. A second attempt uses it
// instead of reading the live state again, which by then may be half lowered.
type shutdownPlan struct {
	Record *resumestate.Record `json:"record"`
}

// PlanShutdown builds the record a shutdown saves from the live state, except
// that a part which already looks shut down is taken from the service's existing
// record: the count when desired is 0, the scaling when min is 0 and every kind
// of scaling is suspended. A service at 0 with no record has nothing to record
// (nil). desired is the live desired count; scaling the live scalable target
// (nil when there is none); saved the existing record (nil when none).
func PlanShutdown(desired int32, scaling *resumestate.Scaling, saved *resumestate.Record, runID int64) *resumestate.Record {
	if desired == 0 && saved == nil {
		return nil
	}
	r := resumestate.Record{Count: desired, RunID: runID}
	fromSaved := false
	if desired == 0 {
		r.Count, fromSaved = saved.Count, true
	}
	if scaling != nil {
		live := *scaling
		switch {
		case !live.IsShutDown():
			r.Scaling = &live
		case saved != nil && saved.Scaling != nil:
			r.Scaling, fromSaved = saved.Scaling, true
		}
		// A scaling that already looks shut down with no recorded settings is not
		// recorded: restoring it later would leave auto scaling off for good.
	}
	if fromSaved {
		r.RunID = saved.RunID // the run that really recorded the values
	}
	return &r
}

// shutdown records the task count and the auto scaling in a tag on the service,
// lowers the scaling, scales the service to 0 and waits until no task runs. The
// tag is written before anything is lowered, so a crash never loses the count.
func (l *leg) shutdown() queue.Outcome {
	var plan shutdownPlan
	found, err := l.env.Resume(&plan)
	if err != nil {
		l.env.Log("error", "The leg's saved progress could not be read.")
		return l.end("unknown", "could not read the leg's saved progress", resolve.ErrorDetail("reading progress", err))
	}
	if !found {
		svc, err := l.describe(true)
		if err != nil {
			return *l.readFailed("shutdown", "ecs:DescribeServices", err)
		}
		saved, err := savedRecord(svc)
		if err != nil {
			l.env.Log("error", "The state saved on the service could not be read; it is not overwritten.")
			return l.end("failed", "the state saved on the service could not be read", "The "+resumestate.ResumeTagKey+" tag holds a value this version cannot read, so it was left as it is.")
		}
		scaling, err := l.readScaling()
		if err != nil {
			l.env.Log("error", fmt.Sprintf("Auto scaling could not be read (%s); nothing was changed.", codeOf(err)))
			return l.end("failed", "could not read the service's auto scaling: "+codeOf(err), resolve.ErrorDetail("application-autoscaling:DescribeScalableTargets", err))
		}
		plan = shutdownPlan{Record: PlanShutdown(svc.DesiredCount, scaling, saved, l.task.Run.ID)}
		switch {
		case plan.Record == nil && scaling != nil && !scaling.IsShutDown():
			l.env.Log("warn", "auto scaling is still active for this service and may start tasks again; it was not changed because nothing recorded its settings")
		case plan.Record != nil && plan.Record.Scaling == nil && scaling != nil && scaling.IsShutDown():
			l.env.Log("warn", "auto scaling already looks shut down and nothing recorded its settings, so only the task count is recorded; set the scaling by hand after the resume")
		}
		if out := l.checkpoint(plan); out != nil {
			return *out
		}
	}

	if plan.Record == nil {
		l.env.Log("ok", "The service's desired count is already 0 and nothing was recorded for it; nothing was changed.")
		return l.end("succeeded", "", "")
	}
	value, err := resumestate.EncodeRecord(*plan.Record)
	if err != nil {
		l.env.Log("error", "The record to save is not valid: "+err.Error())
		return l.end("failed", "the record to save is not valid", err.Error())
	}
	l.res.Count = plan.Record.Count
	if len(l.ops) == 0 && l.env.CancelRequested(l.ctx) {
		l.env.Log("warn", "Cancelled before anything was changed.")
		return l.end("cancelled", "cancelled before the service was changed", "")
	}

	if out := l.saveRecord(value); out != nil {
		return *out
	}
	if plan.Record.Scaling != nil {
		if out := l.lowerScaling(); out != nil {
			return *out
		}
	}
	if out := l.setDesiredCount(0); out != nil {
		return *out
	}
	return l.waitShutdown()
}

func (l *leg) saveRecord(value string) *queue.Outcome {
	needed := func() (bool, error) {
		svc, err := l.describe(true)
		if err != nil {
			return false, err
		}
		return tagValue(svc, resumestate.ResumeTagKey) != value, nil
	}
	return l.ensure(opSaveResumeState, "saving of the task count on the service", "ecs:TagResource",
		map[string]string{"service": l.ref.Service, "value": value}, needed,
		func(ctx context.Context) (any, error) {
			_, err := l.cl.ECS.TagResource(ctx, &ecs.TagResourceInput{
				ResourceArn: aws.String(l.service.ECSService),
				Tags:        []ecstypes.Tag{{Key: aws.String(resumestate.ResumeTagKey), Value: aws.String(value)}},
			})
			return map[string]string{"value": value}, err
		})
}

// lowerScaling sets the scalable target's minimum to 0 and suspends every kind
// of scaling, leaving the maximum. A target that no longer exists is not created.
func (l *leg) lowerScaling() *queue.Outcome {
	var live *resumestate.Scaling
	needed := func() (bool, error) {
		var err error
		live, err = l.readScaling()
		if err != nil {
			return false, err
		}
		if live == nil {
			l.env.Log("warn", "The service has no scalable target any more; auto scaling is left as it is.")
			return false, nil
		}
		return !live.IsShutDown(), nil
	}
	return l.ensure(opLowerScaling, "lowering of auto scaling", "application-autoscaling:RegisterScalableTarget",
		map[string]string{"resource": resumestate.ScalableTargetID(l.ref)}, needed,
		func(ctx context.Context) (any, error) {
			lowered := resumestate.Scaling{Min: 0, Max: live.Max, SuspendedScaleIn: true, SuspendedScaleOut: true, SuspendedSchedule: true}
			_, err := l.cl.Scaling.RegisterScalableTarget(ctx, &aas.RegisterScalableTargetInput{
				ServiceNamespace: resumestate.ScalableNamespace, ScalableDimension: resumestate.ScalableDimension, ResourceId: aws.String(resumestate.ScalableTargetID(l.ref)),
				MinCapacity: aws.Int32(lowered.Min), MaxCapacity: aws.Int32(lowered.Max), SuspendedState: resumestate.SuspendedState(lowered),
			})
			return lowered, err
		})
}

// setDesiredCount changes the service's desired count when it is not there yet.
func (l *leg) setDesiredCount(count int32) *queue.Outcome {
	needed := func() (bool, error) {
		svc, err := l.describe(false)
		if err != nil {
			return false, err
		}
		return svc.DesiredCount != count, nil
	}
	return l.ensure(opSetDesiredCount, "change of the desired count", "ecs:UpdateService",
		map[string]any{"cluster": l.ref.Cluster, "service": l.ref.Service, "desired_count": count}, needed,
		func(ctx context.Context) (any, error) {
			_, err := l.cl.ECS.UpdateService(ctx, &ecs.UpdateServiceInput{
				Cluster: aws.String(l.ref.Cluster), Service: aws.String(l.ref.Service), DesiredCount: aws.Int32(count),
			})
			return map[string]int32{"desired_count": count}, err
		})
}

// waitShutdown waits until no task runs and no deployment is rolling out. A
// wait that times out is failed: the count and scaling are already saved, and
// running the step again finishes the job.
func (l *leg) waitShutdown() queue.Outcome {
	clock := l.x.d.Clock
	start := clock.Now()
	var failingSince time.Time
	failing := false
	for {
		if l.ctx.Err() != nil {
			return l.interrupted()
		}
		l.noteCancel()
		svc, err := l.describe(false)
		switch {
		case err != nil && l.ctx.Err() != nil:
			return l.interrupted()
		case err != nil:
			if !failing {
				failing, failingSince = true, clock.Now()
				l.env.Log("warn", fmt.Sprintf("The service could not be read (%s); trying again.", codeOf(err)))
			}
			if clock.Now().Sub(failingSince) >= ReadFailureLimit {
				l.env.Log("error", "The service could not be read for "+ReadFailureLimit.String()+"; the outcome is not known.")
				return l.end("unknown", "could not read the service for "+ReadFailureLimit.String(), resolve.ErrorDetail("ecs:DescribeServices", err))
			}
		case ShutDown(svc):
			l.env.Log("ok", fmt.Sprintf("%s is shut down: no task runs.", l.ref.Service))
			return l.end("succeeded", "", "")
		default:
			failing = false
			if clock.Now().Sub(start) > l.timeout {
				short := "tasks were still stopping after " + l.timeout.String()
				l.env.Log("error", short)
				return l.end("failed", short, fmt.Sprintf("%d running, %d pending", svc.RunningCount, svc.PendingCount))
			}
		}
		if err := clock.Sleep(l.ctx, l.x.d.PollEvery); err != nil {
			return l.interrupted()
		}
	}
}
