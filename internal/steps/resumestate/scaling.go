package resumestate

import (
	"github.com/aws/aws-sdk-go-v2/aws"
	aastypes "github.com/aws/aws-sdk-go-v2/service/applicationautoscaling/types"

	"github.com/rcss-labs/yumdrake/internal/awsx"
)

// ScalableTargetID returns the Application Auto Scaling identity of an ECS
// service's desired count: the namespace is always "ecs", the dimension
// "ecs:service:DesiredCount", and the resource id "service/<cluster>/<service>".
func ScalableTargetID(ref awsx.ECSServiceRef) string {
	return "service/" + ref.Cluster + "/" + ref.Service
}

// ScalableNamespace and ScalableDimension are the fixed parts of that identity.
const (
	ScalableNamespace = aastypes.ServiceNamespaceEcs
	ScalableDimension = aastypes.ScalableDimensionECSServiceDesiredCount
)

// ScalingOf reads a scalable target's min, max and suspensions.
func ScalingOf(t aastypes.ScalableTarget) Scaling {
	s := Scaling{Min: aws.ToInt32(t.MinCapacity), Max: aws.ToInt32(t.MaxCapacity)}
	if st := t.SuspendedState; st != nil {
		s.SuspendedScaleIn = aws.ToBool(st.DynamicScalingInSuspended)
		s.SuspendedScaleOut = aws.ToBool(st.DynamicScalingOutSuspended)
		s.SuspendedSchedule = aws.ToBool(st.ScheduledScalingSuspended)
	}
	return s
}

// SuspendedState is the SDK form of s's suspensions.
func SuspendedState(s Scaling) *aastypes.SuspendedState {
	return &aastypes.SuspendedState{
		DynamicScalingInSuspended:  aws.Bool(s.SuspendedScaleIn),
		DynamicScalingOutSuspended: aws.Bool(s.SuspendedScaleOut),
		ScheduledScalingSuspended:  aws.Bool(s.SuspendedSchedule),
	}
}
