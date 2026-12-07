package ssmcommand

import (
	"github.com/aws/aws-sdk-go-v2/aws"
	"github.com/aws/aws-sdk-go-v2/service/ec2"
	"github.com/aws/aws-sdk-go-v2/service/ssm"

	"github.com/rcss-labs/yumdrake/internal/awsx"
	"github.com/rcss-labs/yumdrake/internal/steps/resolve"
)

// Clients are the AWS clients for one account and region.
type Clients struct {
	EC2 resolve.EC2API
	SSM resolve.SSMAPI
}

// NewClients builds the SDK clients over cfg. When o names an endpoint (a local
// emulator) they are pointed at it, whatever cfg says.
func NewClients(cfg aws.Config, o awsx.Options) Clients {
	return Clients{
		EC2: ec2.NewFromConfig(cfg, func(opts *ec2.Options) {
			if o.EndpointURL != "" {
				opts.BaseEndpoint = aws.String(o.EndpointURL)
			}
		}),
		SSM: ssm.NewFromConfig(cfg, func(opts *ssm.Options) {
			if o.EndpointURL != "" {
				opts.BaseEndpoint = aws.String(o.EndpointURL)
			}
		}),
	}
}
