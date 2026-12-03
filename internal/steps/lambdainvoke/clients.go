package lambdainvoke

import (
	"github.com/aws/aws-sdk-go-v2/aws"
	"github.com/aws/aws-sdk-go-v2/service/lambda"

	"github.com/rcss-labs/yumdrake/internal/awsx"
	"github.com/rcss-labs/yumdrake/internal/steps/resolve"
)

// Clients are the AWS clients for one account and region.
type Clients struct {
	Lambda resolve.LambdaAPI
}

// NewClients builds the SDK client over cfg. When o names an endpoint (a local
// emulator) it is pointed at it, whatever cfg says.
func NewClients(cfg aws.Config, o awsx.Options) Clients {
	return Clients{Lambda: lambda.NewFromConfig(cfg, func(opts *lambda.Options) {
		if o.EndpointURL != "" {
			opts.BaseEndpoint = aws.String(o.EndpointURL)
		}
	})}
}
