package ecsservice

import (
	"context"
	"errors"
	"fmt"

	"github.com/aws/aws-sdk-go-v2/aws"
	aas "github.com/aws/aws-sdk-go-v2/service/applicationautoscaling"
	"github.com/aws/aws-sdk-go-v2/service/ecs"

	"github.com/rcss-labs/yumdrake/internal/queue"
	"github.com/rcss-labs/yumdrake/internal/steps/resolve"
	"github.com/rcss-labs/yumdrake/internal/steps/resumestate"
)

// errNoCount is returned by ResumeCount when nothing says how many tasks to run.
var errNoCount = errors.New("nothing recorded how many tasks this service had, and the step has no count")

// ResumeCount decides how many tasks a resume puts back: the recorded count; else
// the step's count when the service is stopped; else, when tasks already run, the
// current desired count (nothing to change). saved is the service's record (nil
// when none), stepCount the step's count (0 when not set), desired the live
// desired count. It fails with errNoCount when none applies.
//
// The step's count is a fallback for a stopped service only: it never scales a
// service that already runs.
func ResumeCount(saved *resumestate.Record, stepCount int, desired int32) (int32, error) {
	switch {
	case saved != nil:
		return saved.Count, nil
	case desired > 0:
		return desired, nil
	case stepCount > 0:
		return int32(stepCount), nil //nolint:gosec // the job parser limits count to 1..10000
	}
	return 0, errNoCount
}

// resume puts back what a shutdown recorded: the scaling first (so scaling does
// not fight the count), then the count; it waits for a steady rollout and only
// then removes the record, so a failed resume can be run again.
func (l *leg) resume() queue.Outcome {
	svc, err := l.describe(true)
	if err != nil {
		return *l.readFailed("resume", "ecs:DescribeServices", err)
	}
	saved, err := savedRecord(svc)
	if err != nil {
		l.env.Log("error", "The state saved on the service could not be read; nothing was changed.")
		return l.end("failed", "the state saved on the service could not be read", "The "+resumestate.ResumeTagKey+" tag holds a value this version cannot read, so nothing was changed.")
	}
	scaling, err := l.readScaling()
	if err != nil {
		l.env.Log("error", fmt.Sprintf("Auto scaling could not be read (%s); nothing was changed.", codeOf(err)))
		return l.end("failed", "could not read the service's auto scaling: "+codeOf(err), resolve.ErrorDetail("application-autoscaling:DescribeScalableTargets", err))
	}
	count, err := ResumeCount(saved, l.step.Count, svc.DesiredCount)
	if err != nil {
		l.env.Log("error", err.Error()+".")
		return l.end("failed", err.Error(), "")
	}
	l.res.Count = count

	if (saved == nil || saved.Scaling == nil) && scaling != nil && scaling.IsShutDown() {
		l.env.Log("warn", "auto scaling is paused and nothing recorded its settings; set it by hand")
	}
	if saved != nil && saved.Scaling != nil {
		if scaling == nil {
			l.env.Log("warn", "The service has no scalable target any more; the recorded scaling is not put back.")
		} else if out := l.restoreScaling(*saved.Scaling); out != nil {
			return *out
		}
	}
	if count != svc.DesiredCount || l.hasOp(opSetDesiredCount) {
		if out := l.setDesiredCount(count); out != nil {
			return *out
		}
	}

	// The count of the current deployment changes; no deployment is created, so
	// the PRIMARY one is the one to follow.
	current, err := l.describe(false)
	if err != nil {
		return *l.readFailed("resume", "ecs:DescribeServices", err)
	}
	target := Target{}
	if _, primary := find(current, Target{}); primary != nil {
		target.DeploymentID = aws.ToString(primary.Id)
		if primary.CreatedAt != nil {
			target.CreatedAt = *primary.CreatedAt
		}
	}
	out := l.waitRollout(target, l.x.d.Clock.Now().Add(-clockSkew))
	if out.State != "succeeded" || saved == nil {
		return out
	}
	if cleared := l.clearRecord(); cleared != nil {
		l.env.Log("error", "The service runs again, but its saved state could not be removed.")
		return *cleared
	}
	return out
}

// restoreScaling puts the recorded min, max and suspensions back on the scalable
// target.
func (l *leg) restoreScaling(want resumestate.Scaling) *queue.Outcome {
	needed := func() (bool, error) {
		live, err := l.readScaling()
		if err != nil {
			return false, err
		}
		if live == nil {
			l.env.Log("warn", "The service has no scalable target any more; the recorded scaling is not put back.")
			return false, nil
		}
		return *live != want, nil
	}
	return l.ensure(opRestoreScaling, "restoring of auto scaling", "application-autoscaling:RegisterScalableTarget",
		map[string]any{"resource": resumestate.ScalableTargetID(l.ref), "scaling": want}, needed,
		func(ctx context.Context) (any, error) {
			_, err := l.cl.Scaling.RegisterScalableTarget(ctx, &aas.RegisterScalableTargetInput{
				ServiceNamespace: resumestate.ScalableNamespace, ScalableDimension: resumestate.ScalableDimension, ResourceId: aws.String(resumestate.ScalableTargetID(l.ref)),
				MinCapacity: aws.Int32(want.Min), MaxCapacity: aws.Int32(want.Max), SuspendedState: resumestate.SuspendedState(want),
			})
			return want, err
		})
}

// clearRecord removes the saved state from the service.
func (l *leg) clearRecord() *queue.Outcome {
	needed := func() (bool, error) {
		svc, err := l.describe(true)
		if err != nil {
			return false, err
		}
		return hasResumeTag(svc), nil
	}
	return l.ensure(opClearResumeState, "removal of the saved state", "ecs:UntagResource",
		map[string]string{"service": l.ref.Service, "tag": resumestate.ResumeTagKey}, needed,
		func(ctx context.Context) (any, error) {
			_, err := l.cl.ECS.UntagResource(ctx, &ecs.UntagResourceInput{
				ResourceArn: aws.String(l.service.ECSService), TagKeys: []string{resumestate.ResumeTagKey},
			})
			return map[string]string{"removed": resumestate.ResumeTagKey}, err
		})
}
