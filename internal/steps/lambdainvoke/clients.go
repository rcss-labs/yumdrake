package lambdainvoke

import (
	"time"

	"github.com/aws/aws-sdk-go-v2/aws"
	awshttp "github.com/aws/aws-sdk-go-v2/aws/transport/http"
	"github.com/aws/aws-sdk-go-v2/service/lambda"

	"github.com/rcss-labs/yumdrake/internal/awsx"
	"github.com/rcss-labs/yumdrake/internal/spec"
	"github.com/rcss-labs/yumdrake/internal/steps/resolve"
)

// Clients are the AWS clients for one account and region.
type Clients struct {
	Lambda resolve.LambdaAPI
}

// NewClients builds the SDK client over cfg. When o names an endpoint (a local
// emulator) it is pointed at it, whatever cfg says.
//
// The client makes every call once. The SDK's standard retryer would send an
// Invoke again after a connection reset or a 5xx, and the function may have run
// the first time: the step's "never twice" rule is kept by the step, so nothing
// below it may repeat the call. The HTTP client's own timeout is longer than the
// longest step timeout, so the SDK never cuts a call short before the step's
// own deadline does.
func NewClients(cfg aws.Config, o awsx.Options) Clients {
	return Clients{Lambda: lambda.NewFromConfig(cfg, func(opts *lambda.Options) {
		if o.EndpointURL != "" {
			opts.BaseEndpoint = aws.String(o.EndpointURL)
		}
		opts.Retryer = aws.NopRetryer{}
		opts.RetryMaxAttempts = 1
		opts.HTTPClient = invokeHTTPClient(cfg)
	})}
}

// invokeHTTPClient is cfg's HTTP client with a timeout after the longest step
// timeout. A client that is not the SDK's own (a test's transport) is kept.
func invokeHTTPClient(cfg aws.Config) aws.HTTPClient {
	longest := spec.MaxInvokeTimeout + time.Minute
	switch client := cfg.HTTPClient.(type) {
	case nil:
		return awshttp.NewBuildableClient().WithTimeout(longest)
	case *awshttp.BuildableClient:
		return client.WithTimeout(longest)
	}
	return cfg.HTTPClient
}
