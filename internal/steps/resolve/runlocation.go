package resolve

import (
	"context"
	"fmt"

	"github.com/aws/aws-sdk-go-v2/aws"
	"github.com/aws/aws-sdk-go-v2/service/ecs"

	"github.com/rcss-labs/yumdrake/internal/manifest"
	"github.com/rcss-labs/yumdrake/internal/spec"
)

// checkRunLocation is the name of the plan check of a run-code step with
// run_in, followed by " <step name>".
const checkRunLocation = "run location is usable"

// ClusterDescriber is the part of the ECS client the run location check uses.
// The client behind Clients.ECS implements it when the step needs it;
// *ecs.Client does.
type ClusterDescriber interface {
	DescribeClusters(ctx context.Context, in *ecs.DescribeClustersInput, opts ...func(*ecs.Options)) (*ecs.DescribeClustersOutput, error)
}

// planRunLocation checks, with the deployment role of the run's account, that
// the run location a run-code step names can be used: its cluster can be
// described and is active. The detail says the account, the location and its
// region, which is what an approver reads. The run location comes from the
// inventory snapshot the run was planned against; the files rule guarantees
// that every account the job may run in has it, so a missing one is only
// possible for a snapshot that does not match the job.
func (s *serviceRun) planRunLocation(ctx context.Context, step spec.Step, plan *manifest.StepPlan) {
	name := checkRunLocation + " " + step.Name
	fail := func(detail string) {
		plan.Unreadable = true
		s.add(&s.core, name, "failed", detail)
	}
	account := s.r.run.AWSAccount
	location, found := s.r.inventory.RunLocation(account, step.RunIn)
	if !found {
		fail(fmt.Sprintf("account %s has no run location %q in the run's inventory snapshot", account, step.RunIn))
		return
	}
	where := fmt.Sprintf("run location %q of account %s (%s)", step.RunIn, account, location.Region)
	clients, err := s.r.clientsForAccount(ctx, account, location.Region)
	if err != nil {
		fail(where + ": " + ErrorDetail("sign-in", err))
		return
	}
	describer, ok := clients.ECS.(ClusterDescriber)
	if !ok {
		fail(where + ": this runner cannot describe ECS clusters")
		return
	}
	var out *ecs.DescribeClustersOutput
	err = s.call(ctx, "ecs:DescribeClusters", location.Cluster, func(ctx context.Context) (callErr error) {
		out, callErr = describer.DescribeClusters(ctx, &ecs.DescribeClustersInput{Clusters: []string{location.Cluster}})
		return callErr
	})
	switch {
	case err != nil:
		fail(where + ": " + ErrorDetail("ecs:DescribeClusters", err))
	case len(out.Clusters) == 0:
		fail(fmt.Sprintf("%s: cluster %s was not found", where, location.Cluster))
	case aws.ToString(out.Clusters[0].Status) != "ACTIVE":
		fail(fmt.Sprintf("%s: cluster %s is %s, not ACTIVE", where, location.Cluster, aws.ToString(out.Clusters[0].Status)))
	default:
		s.add(&s.core, name, "passed", fmt.Sprintf("%s: cluster %s is active; the task starts there with the deployment role of the account", where, location.Cluster))
	}
}
