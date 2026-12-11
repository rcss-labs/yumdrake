// Package sdkpins keeps the model SDKs in go.mod until the provider adapters import them.
// Task P6 deletes this package once every blank import below is made by an adapter.
package sdkpins

import (
	_ "github.com/anthropics/anthropic-sdk-go/v2"
	_ "github.com/anthropics/anthropic-sdk-go/v2/bedrock"
	_ "github.com/aws/aws-sdk-go-v2/aws"
	_ "github.com/aws/aws-sdk-go-v2/config"
	_ "github.com/aws/aws-sdk-go-v2/service/secretsmanager"
	_ "github.com/openai/openai-go/v4"
	_ "google.golang.org/genai"
)
