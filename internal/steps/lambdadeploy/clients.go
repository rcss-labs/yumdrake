package lambdadeploy

import (
	"github.com/aws/aws-sdk-go-v2/aws"
	"github.com/aws/aws-sdk-go-v2/service/cloudwatch"
	"github.com/aws/aws-sdk-go-v2/service/lambda"

	"github.com/rcss-labs/yumdrake/internal/awsx"
	"github.com/rcss-labs/yumdrake/internal/lambdametrics"
	"github.com/rcss-labs/yumdrake/internal/steps/resolve"
)

// Clients are the AWS clients for one account and region.
type Clients struct {
	Lambda resolve.LambdaAPI
	// CloudWatch is used by lambda-shift's check only.
	CloudWatch lambdametrics.CloudWatchAPI
}

// NewClients builds the SDK client over cfg. When o names an endpoint (a local
// emulator) it is pointed at it, whatever cfg says.
func NewClients(cfg aws.Config, o awsx.Options) Clients {
	return Clients{
		Lambda: lambda.NewFromConfig(cfg, func(opts *lambda.Options) {
			if o.EndpointURL != "" {
				opts.BaseEndpoint = aws.String(o.EndpointURL)
			}
		}),
		CloudWatch: cloudwatch.NewFromConfig(cfg, func(opts *cloudwatch.Options) {
			if o.EndpointURL != "" {
				opts.BaseEndpoint = aws.String(o.EndpointURL)
			}
		}),
	}
}

// singleAttempt asks the SDK to make a call once. A change is never sent again
// by the SDK: the leg decides after an unanswered call by reading the function.
func singleAttempt(o *lambda.Options) {
	o.Retryer = aws.NopRetryer{}
	o.RetryMaxAttempts = 1
}
