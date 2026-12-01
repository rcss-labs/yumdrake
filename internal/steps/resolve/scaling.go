package resolve

import (
	"context"
	"errors"
	"fmt"

	"github.com/aws/aws-sdk-go-v2/aws"
	aas "github.com/aws/aws-sdk-go-v2/service/applicationautoscaling"
	"github.com/aws/aws-sdk-go-v2/service/ecs"
	ecstypes "github.com/aws/aws-sdk-go-v2/service/ecs/types"

	"github.com/rcss-labs/yumdrake/internal/awsx"
	"github.com/rcss-labs/yumdrake/internal/manifest"
	"github.com/rcss-labs/yumdrake/internal/steps/resumestate"
)

// inspectScaling reads what an ecs-shutdown or ecs-resume step acts on: the
// service's task counts and saved state (its yumdrake:resume tag), and its
// auto scaling. They are shown in the plan and not part of the manifest's
// identity. Services no such step covers are never inspected, so existing jobs
// make no extra AWS calls and need no extra permissions.
func (s *serviceRun) inspectScaling(ctx context.Context) {
	if !s.serviceOK {
		return // the service could not be read at all; its own check says why
	}
	ref, err := awsx.ParseECSService(s.t.env.ECSService)
	if err != nil {
		return
	}
	clients, err := s.r.clientsFor(ctx, ref.Region)
	if err != nil {
		return
	}

	var found *ecstypes.Service
	err = s.call(ctx, "ecs:DescribeServices (with tags)", ref.Service, func(ctx context.Context) error {
		out, callErr := clients.ECS.DescribeServices(ctx, &ecs.DescribeServicesInput{
			Cluster: aws.String(ref.Cluster), Services: []string{ref.Service}, Include: []ecstypes.ServiceField{ecstypes.ServiceFieldTags},
		})
		if callErr != nil {
			return callErr
		}
		for i := range out.Services {
			if aws.ToString(out.Services[i].ServiceName) == ref.Service || aws.ToString(out.Services[i].ServiceArn) == s.t.env.ECSService || len(out.Services) == 1 {
				found = &out.Services[i]
			}
		}
		if found == nil {
			return errors.New("the service was not in the answer")
		}
		return nil
	})
	var saved *resumestate.Record
	savedReadable := false
	if err != nil {
		s.add(&s.core, checkSavedReadable, "failed", ErrorDetail("ecs:DescribeServices", err))
	} else {
		desired, running := found.DesiredCount, found.RunningCount
		s.svc.DesiredCount, s.svc.RunningCount = &desired, &running
		saved, savedReadable = s.readSaved(found)
	}

	s.readScaling(ctx, ref)
	if savedReadable && saved != nil {
		s.svc.SavedState = &manifest.SavedState{Count: saved.Count, RunID: saved.RunID, Scaling: scalingInfo(saved.Scaling)}
	}
	if s.t.resume && savedReadable {
		s.checkResumeCount(saved, found.DesiredCount)
	}
}

// readSaved decodes the saved state tag; ok is false (and a check has failed)
// when the tag holds a value that cannot be read.
func (s *serviceRun) readSaved(svc *ecstypes.Service) (saved *resumestate.Record, ok bool) {
	for _, tag := range svc.Tags {
		if aws.ToString(tag.Key) != resumestate.ResumeTagKey {
			continue
		}
		record, err := resumestate.DecodeRecord(aws.ToString(tag.Value))
		if err != nil {
			s.add(&s.core, checkSavedReadable, "failed", "the "+resumestate.ResumeTagKey+" tag holds a value this version cannot read, so the service's saved state is not used")
			return
		}
		saved = &record
		break
	}
	detail := "no state is saved on the service"
	if saved != nil {
		detail = fmt.Sprintf("recorded %d tasks, by run #%d", saved.Count, saved.RunID)
	}
	s.add(&s.core, checkSavedReadable, "passed", detail)
	return saved, true
}

// readScaling asks Application Auto Scaling about the service's scalable target.
func (s *serviceRun) readScaling(ctx context.Context, ref awsx.ECSServiceRef) {
	clients, err := s.r.clientsFor(ctx, ref.Region)
	if err != nil || clients.Scaling == nil {
		s.add(&s.core, checkScalingReadable, "failed", "no Application Auto Scaling client is available")
		return
	}
	var out *aas.DescribeScalableTargetsOutput
	err = s.call(ctx, "application-autoscaling:DescribeScalableTargets", ref.Service, func(ctx context.Context) (callErr error) {
		out, callErr = clients.Scaling.DescribeScalableTargets(ctx, &aas.DescribeScalableTargetsInput{
			ServiceNamespace: resumestate.ScalableNamespace, ScalableDimension: resumestate.ScalableDimension,
			ResourceIds: []string{resumestate.ScalableTargetID(ref)},
		})
		return callErr
	})
	if err != nil {
		s.add(&s.core, checkScalingReadable, "failed", ErrorDetail("application-autoscaling:DescribeScalableTargets", err))
		return
	}
	for _, target := range out.ScalableTargets {
		if aws.ToString(target.ResourceId) == resumestate.ScalableTargetID(ref) {
			scaling := resumestate.ScalingOf(target)
			s.svc.Scaling = scalingInfo(&scaling)
			s.add(&s.core, checkScalingReadable, "passed", fmt.Sprintf("auto scaling holds the service between %d and %d tasks", scaling.Min, scaling.Max))
			return
		}
	}
	s.svc.Scaling = &manifest.ScalingInfo{}
	s.add(&s.core, checkScalingReadable, "passed", "the service has no scalable target, so auto scaling is not involved")
}

func scalingInfo(s *resumestate.Scaling) *manifest.ScalingInfo {
	if s == nil {
		return nil
	}
	return &manifest.ScalingInfo{Exists: true, Min: s.Min, Max: s.Max, Suspended: s.SuspendedScaleIn && s.SuspendedScaleOut && s.SuspendedSchedule}
}

// checkResumeCount fails the plan when an ecs-resume step could not know how
// many tasks to start, so the run cannot start and then fail half way.
func (s *serviceRun) checkResumeCount(saved *resumestate.Record, desired int32) {
	switch {
	case saved != nil:
		s.add(&s.core, checkResumeCount, "passed", fmt.Sprintf("the service recorded %d tasks (run #%d)", saved.Count, saved.RunID))
	case desired > 0 && s.t.shutdown:
		s.add(&s.core, checkResumeCount, "passed", fmt.Sprintf("the service runs %d tasks and an ecs-shutdown step in this job records them before the resume", desired))
	case desired > 0:
		s.add(&s.core, checkResumeCount, "passed", fmt.Sprintf("the service already runs %d tasks and keeps that count", desired))
	case s.t.resumeCount > 0:
		s.add(&s.core, checkResumeCount, "passed", fmt.Sprintf("nothing is recorded, so the step's count of %d is used", s.t.resumeCount))
	case s.t.shutdown:
		// A shutdown of a service already at 0 with no tag records nothing.
		s.add(&s.core, checkResumeCount, "failed", "nothing recorded how many tasks this service had, it is at 0 so an ecs-shutdown step in this job would record nothing, and the step has no count")
	default:
		s.add(&s.core, checkResumeCount, "failed", "nothing recorded how many tasks this service had, and the step has no count")
	}
}
