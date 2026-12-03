package resolve

import (
	"fmt"

	"github.com/rcss-labs/yumdrake/internal/manifest"
	"github.com/rcss-labs/yumdrake/internal/spec"
)

// checkScaleApplies is the name of the plan check of an ecs-scale step, followed
// by " <step name>".
const checkScaleApplies = "scale applies"

// planScale checks an ecs-scale step against what inspectScaling read: the
// service must not be stopped by ecs-shutdown, min and max need an auto scaling
// target, and after the step min <= desired <= max must hold (with only some of
// the three given, against the service's present values). The reads themselves
// were checked by inspectScaling; when one failed there is nothing to compare.
func (s *serviceRun) planScale(step spec.Step, plan *manifest.StepPlan) {
	name := checkScaleApplies + " " + step.Name
	if s.svc.DesiredCount == nil || s.svc.Scaling == nil {
		plan.Unreadable = true
		return
	}
	fail := func(detail string) {
		plan.Unreadable = true
		s.add(&s.core, name, "failed", detail)
	}
	if s.svc.SavedState != nil {
		fail(fmt.Sprintf("service %q was stopped by ecs-shutdown; use ecs-resume to start it", s.t.name))
		return
	}
	want := plan.Set
	current := s.svc.Scaling
	if !current.Exists {
		if want.Min != nil || want.Max != nil {
			fail(fmt.Sprintf("service %q has no auto scaling, so min and max cannot be set", s.t.name))
			return
		}
		s.add(&s.core, name, "passed", fmt.Sprintf("the desired count goes from %d to %d", *s.svc.DesiredCount, *want.Desired))
		return
	}
	low, high, desired := current.Min, current.Max, *s.svc.DesiredCount
	if want.Min != nil {
		low = *want.Min
	}
	if want.Max != nil {
		high = *want.Max
	}
	if want.Desired != nil {
		desired = *want.Desired
	}
	if desired < low || desired > high {
		fail(fmt.Sprintf("desired %d is outside the auto scaling range %d to %d", desired, low, high))
		return
	}
	s.add(&s.core, name, "passed", fmt.Sprintf("the service will have %d tasks within the auto scaling range %d to %d", desired, low, high))
}
