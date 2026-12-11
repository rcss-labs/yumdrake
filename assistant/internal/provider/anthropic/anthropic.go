// Package anthropic is the adapter for the Anthropic API.
package anthropic

import (
	anthropicsdk "github.com/anthropics/anthropic-sdk-go/v2"
	"github.com/anthropics/anthropic-sdk-go/v2/option"
	"github.com/rcss-labs/yumdrake/assistant/internal/provider"
	"github.com/rcss-labs/yumdrake/assistant/internal/provider/claude"
)

// Name is the provider name used in events and errors.
const Name = "anthropic"

// New returns the Anthropic API provider. The SDK's default retries for 429 and 5xx stay on. Tests pass
// option.WithBaseURL to point it at a local server.
func New(apiKey string, opts ...option.RequestOption) provider.Provider {
	all := append([]option.RequestOption{option.WithAPIKey(apiKey)}, opts...)
	return claude.NewProvider(Name, anthropicsdk.NewClient(all...))
}
