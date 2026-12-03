package ecsservice

import (
	"context"
	"fmt"

	"github.com/aws/aws-sdk-go-v2/aws"
	aas "github.com/aws/aws-sdk-go-v2/service/applicationautoscaling"

	"github.com/rcss-labs/yumdrake/internal/queue"
	"github.com/rcss-labs/yumdrake/internal/steps/resolve"
	"github.com/rcss-labs/yumdrake/internal/steps/resumestate"
)

// scale sets the service's desired count and the bounds of its auto scaling to
// the plan's values. Raising puts the bounds in first (so the count is allowed)
// and then the count; lowering sets the count first and then the bounds. Both
// changes are safe to repeat, so a leg taken over after a crash reads the live
// state and does what is still missing. It waits until the service is steady.
func (l *leg) scale() queue.Outcome {
	want := l.plan.Set
	if want == nil || (want.Min == nil && want.Max == nil && want.Desired == nil) {
		l.env.Log("error", "The run's plan has no sizes for this step.")
		return l.end("failed", "the run's plan has no sizes for this step", "")
	}
	svc, err := l.describe(true)
	if err != nil {
		return *l.readFailed("scale", "ecs:DescribeServices", err)
	}
	if hasResumeTag(svc) {
		short := fmt.Sprintf("service %q was stopped by ecs-shutdown; use ecs-resume to start it", l.service.Name)
		l.env.Log("error", short+"; nothing was changed.")
		return l.end("failed", short, "")
	}
	live, err := l.readScaling()
	if err != nil {
		l.env.Log("error", fmt.Sprintf("Auto scaling could not be read (%s); nothing was changed.", codeOf(err)))
		return l.end("failed", "could not read the service's auto scaling: "+codeOf(err), resolve.ErrorDetail("application-autoscaling:DescribeScalableTargets", err))
	}
	if live == nil && (want.Min != nil || want.Max != nil) {
		short := fmt.Sprintf("service %q has no auto scaling, so min and max cannot be set", l.service.Name)
		l.env.Log("error", short+"; nothing was changed.")
		return l.end("failed", short, "")
	}

	desired := svc.DesiredCount
	if want.Desired != nil {
		desired = *want.Desired
	}
	var bounds *resumestate.Scaling
	if live != nil {
		next := *live
		if want.Min != nil {
			next.Min = *want.Min
		}
		if want.Max != nil {
			next.Max = *want.Max
		}
		if desired < next.Min || desired > next.Max {
			short := fmt.Sprintf("desired %d is outside the auto scaling range %d to %d", desired, next.Min, next.Max)
			l.env.Log("error", short+"; nothing was changed.")
			return l.end("failed", short, "")
		}
		if next != *live || l.hasOp(opSetScaling) || l.hasOp(opTightenScaling) {
			bounds = &next
		}
	}
	l.res.Count = desired
	changeCount := desired != svc.DesiredCount || l.hasOp(opSetDesiredCount)

	if bounds == nil && !changeCount {
		l.env.Log("ok", "The service is already at the wanted size; nothing was changed.")
		return l.end("succeeded", "", "")
	}
	if len(l.ops) == 0 && l.env.CancelRequested(l.ctx) {
		l.env.Log("warn", "Cancelled before anything was changed.")
		return l.end("cancelled", "cancelled before the service was changed", "")
	}

	// The count must never sit outside the bounds auto scaling holds at that
	// moment (it would be refused or pushed back): widen first (a lower min, a
	// higher max where the new value is wider), then set the count, then tighten
	// to the wanted bounds.
	if bounds != nil {
		widened := *bounds
		widened.Min, widened.Max = min(live.Min, bounds.Min), max(live.Max, bounds.Max)
		if out := l.setScaling(opSetScaling, widened); out != nil {
			return *out
		}
	}
	if changeCount {
		if out := l.setDesiredCount(desired); out != nil {
			return *out
		}
	}
	if bounds != nil {
		if out := l.setScaling(opTightenScaling, *bounds); out != nil {
			return *out
		}
	}

	current, err := l.describe(false)
	if err != nil {
		return *l.readFailed("scale", "ecs:DescribeServices", err)
	}
	target := Target{}
	if _, primary := find(current, Target{}); primary != nil {
		target.DeploymentID = aws.ToString(primary.Id)
		if primary.CreatedAt != nil {
			target.CreatedAt = *primary.CreatedAt
		}
	}
	return l.waitRollout(target, l.x.d.Clock.Now().Add(-clockSkew))
}

// setScaling puts the bounds on the service's scalable target, keeping its
// suspended state, when the live bounds differ.
func (l *leg) setScaling(name string, want resumestate.Scaling) *queue.Outcome {
	needed := func() (bool, error) {
		live, err := l.readScaling()
		if err != nil {
			return false, err
		}
		if live == nil {
			return false, fmt.Errorf("the service has no scalable target any more")
		}
		return *live != want, nil
	}
	return l.ensure(name, "change of the auto scaling bounds", "application-autoscaling:RegisterScalableTarget",
		map[string]any{"resource": resumestate.ScalableTargetID(l.ref), "min": want.Min, "max": want.Max}, needed,
		func(ctx context.Context) (any, error) {
			_, err := l.cl.Scaling.RegisterScalableTarget(ctx, &aas.RegisterScalableTargetInput{
				ServiceNamespace: resumestate.ScalableNamespace, ScalableDimension: resumestate.ScalableDimension, ResourceId: aws.String(resumestate.ScalableTargetID(l.ref)),
				MinCapacity: aws.Int32(want.Min), MaxCapacity: aws.Int32(want.Max), SuspendedState: resumestate.SuspendedState(want),
			})
			return map[string]int32{"min": want.Min, "max": want.Max}, err
		})
}
