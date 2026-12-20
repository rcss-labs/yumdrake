package bedrock

import (
	"context"
	"errors"
	"fmt"

	anthropicsdk "github.com/anthropics/anthropic-sdk-go/v2"
	sdkbedrock "github.com/anthropics/anthropic-sdk-go/v2/bedrock"
	"github.com/anthropics/anthropic-sdk-go/v2/option"
	"github.com/aws/aws-sdk-go-v2/aws"
	"github.com/rcss-labs/yumdrake/assistant/internal/provider"
	"github.com/rcss-labs/yumdrake/assistant/internal/provider/claude"
)

// Name is the provider name used in events and errors.
const Name = "bedrock"

// New returns the Bedrock provider for one region. Requests are signed with awsCfg's credential chain (never
// static keys from this package), go to https://bedrock-runtime.<region>.amazonaws.com only, and use awsCfg's HTTP
// client when it has one. The ANTHROPIC_BEDROCK_BASE_URL environment variable is ignored on purpose.
func New(ctx context.Context, region string, awsCfg aws.Config) (provider.Provider, error) {
	return newProvider(ctx, region, awsCfg)
}

// newProvider is New plus request options after the fixed ones; tests use option.WithBaseURL to reach a local server.
func newProvider(_ context.Context, region string, awsCfg aws.Config, extra ...option.RequestOption) (provider.Provider, error) {
	if region == "" {
		return nil, errors.New("bedrock: the region is required")
	}
	awsCfg.Region = region
	opts := []option.RequestOption{
		sdkbedrock.WithConfig(awsCfg),
		option.WithBaseURL(fmt.Sprintf("https://bedrock-runtime.%s.amazonaws.com", region)),
	}
	if awsCfg.HTTPClient != nil {
		opts = append(opts, option.WithHTTPClient(awsCfg.HTTPClient))
	}
	opts = append(opts, extra...)
	client := anthropicsdk.NewClient(opts...)
	return &checked{inner: claude.NewProvider(Name, client)}, nil
}

// checked refuses a model id ValidateModelID does not accept before any request is made.
type checked struct{ inner provider.Provider }

func (c *checked) Stream(ctx context.Context, req provider.Request) (provider.Stream, error) {
	if err := ValidateModelID(req.Model); err != nil {
		return nil, &provider.Error{Provider: Name, Err: err, Detail: err.Error()}
	}
	return c.inner.Stream(ctx, req)
}
