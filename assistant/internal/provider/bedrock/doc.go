// Package bedrock is the Amazon Bedrock provider adapter.
//
// Spike verdict (task A1, run against the Floci emulator on eu-central-1, never a real account):
// the adapter is the thin variant. It uses the Anthropic SDK's bedrock-runtime client,
//
//	anthropic.NewClient(bedrock.WithConfig(cfg))   // github.com/anthropics/anthropic-sdk-go/v2/bedrock
//
// which sends InvokeModel and InvokeModelWithResponseStream to
// https://bedrock-runtime.<region>.amazonaws.com with a plain foundation-model id
// (anthropic.claude-haiku-5-5, anthropic.claude-sonnet-5-5, anthropic.claude-opus-5-5), or the global inference
// profile of one (global.anthropic.claude-sonnet-5-5): a real account offers current Claude models only through
// inference profiles (seen 2026-12-20 in us-east-1). Other profiles (us., eu., apac.) and ARNs are refused.
// The Mantle client (bedrock.NewMantleClient) is not used: it targets a different endpoint
// (bedrock-mantle.<region>.api.aws) and Floci does not serve it.
//
// Verified against Floci: (a) plain id accepted, (b) every request went only to the configured endpoint,
// (e) a replay without thinking blocks accepted. Not verifiable in Floci: (c) least-privilege IAM, the real
// on-demand model list, and streamed text, tool call and usage (d), because Floci answers
// InvokeModelWithResponseStream with 501 and its InvokeModel reply is a canned stub. Run
// `make -C assistant live-check` (P7) against a real account to settle those.
// The full record is the "Spike result" block in the plan's index.
//
// To point the client at another endpoint (tests, an emulator) add option.WithBaseURL(url) after bedrock.WithConfig.
package bedrock
