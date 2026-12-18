// Package eksaction holds the "eks-nodegroup" and "eks-addon" executors: they
// update an EKS managed node group (Kubernetes or AMI release version, or its
// sizes) or an EKS add-on to the version the plan pinned, through the EKS API
// with the deployment role of the run's account in the run location's region,
// and wait for the update to finish.
package eksaction

import (
	"github.com/aws/aws-sdk-go-v2/aws"
	"github.com/aws/aws-sdk-go-v2/service/eks"

	"github.com/rcss-labs/yumdrake/internal/awsx"
	"github.com/rcss-labs/yumdrake/internal/steps/resolve"
)

// Clients are the AWS clients for one account and region.
type Clients struct {
	EKS resolve.EKSAPI
}

// NewClients builds the SDK client over cfg. When o names an endpoint (a local
// emulator) it is pointed at it, whatever cfg says.
func NewClients(cfg aws.Config, o awsx.Options) Clients {
	return Clients{EKS: eks.NewFromConfig(cfg, func(opts *eks.Options) {
		if o.EndpointURL != "" {
			opts.BaseEndpoint = aws.String(o.EndpointURL)
		}
	})}
}
