package ecsservice

import (
	"context"

	"github.com/aws/aws-sdk-go-v2/aws"
	aas "github.com/aws/aws-sdk-go-v2/service/applicationautoscaling"
	"github.com/aws/aws-sdk-go-v2/service/ecs"
	elb "github.com/aws/aws-sdk-go-v2/service/elasticloadbalancingv2"

	"github.com/rcss-labs/yumdrake/internal/awsx"
)

// ECSAPI is the part of the ECS client the executors use. *ecs.Client
// satisfies it.
type ECSAPI interface {
	DescribeServices(ctx context.Context, in *ecs.DescribeServicesInput, opts ...func(*ecs.Options)) (*ecs.DescribeServicesOutput, error)
	UpdateService(ctx context.Context, in *ecs.UpdateServiceInput, opts ...func(*ecs.Options)) (*ecs.UpdateServiceOutput, error)
	TagResource(ctx context.Context, in *ecs.TagResourceInput, opts ...func(*ecs.Options)) (*ecs.TagResourceOutput, error)
	UntagResource(ctx context.Context, in *ecs.UntagResourceInput, opts ...func(*ecs.Options)) (*ecs.UntagResourceOutput, error)
	ListTasks(ctx context.Context, in *ecs.ListTasksInput, opts ...func(*ecs.Options)) (*ecs.ListTasksOutput, error)
	DescribeTasks(ctx context.Context, in *ecs.DescribeTasksInput, opts ...func(*ecs.Options)) (*ecs.DescribeTasksOutput, error)
}

// ScalingAPI is the part of the Application Auto Scaling client the executors
// use. *applicationautoscaling.Client satisfies it.
type ScalingAPI interface {
	DescribeScalableTargets(ctx context.Context, in *aas.DescribeScalableTargetsInput, opts ...func(*aas.Options)) (*aas.DescribeScalableTargetsOutput, error)
	RegisterScalableTarget(ctx context.Context, in *aas.RegisterScalableTargetInput, opts ...func(*aas.Options)) (*aas.RegisterScalableTargetOutput, error)
}

// LoadBalancingAPI is the part of the Elastic Load Balancing v2 client the
// verify step uses. *elasticloadbalancingv2.Client satisfies it.
type LoadBalancingAPI interface {
	DescribeTargetHealth(ctx context.Context, in *elb.DescribeTargetHealthInput, opts ...func(*elb.Options)) (*elb.DescribeTargetHealthOutput, error)
}

// Clients are the AWS clients for one account and region.
type Clients struct {
	ECS     ECSAPI
	Scaling ScalingAPI
	ELB     LoadBalancingAPI
}

// NewClients builds the SDK clients over cfg. When o names an endpoint (a
// local emulator) every client is pointed at it, whatever cfg says.
func NewClients(cfg aws.Config, o awsx.Options) Clients {
	endpoint := func() *string {
		if o.EndpointURL == "" {
			return nil
		}
		return aws.String(o.EndpointURL)
	}()
	return Clients{
		ECS:     ecs.NewFromConfig(cfg, func(opts *ecs.Options) { overrideEndpoint(&opts.BaseEndpoint, endpoint) }),
		Scaling: aas.NewFromConfig(cfg, func(opts *aas.Options) { overrideEndpoint(&opts.BaseEndpoint, endpoint) }),
		ELB:     elb.NewFromConfig(cfg, func(opts *elb.Options) { overrideEndpoint(&opts.BaseEndpoint, endpoint) }),
	}
}

func overrideEndpoint(base **string, endpoint *string) {
	if endpoint != nil {
		*base = endpoint
	}
}
