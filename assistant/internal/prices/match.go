// Package prices looks up what a model costs from public sources: the AWS Price List for Bedrock and the OpenRouter
// model list for the other providers. It sends nothing about the installation.
package prices

import (
	"regexp"
	"strings"
)

var (
	versionSuffix = regexp.MustCompile(`(:\d+)$`)
	releaseSuffix = regexp.MustCompile(`-v\d+$`)
	dateSuffix    = regexp.MustCompile(`-\d{8}$`)
	notAlnum      = regexp.MustCompile(`[^a-z0-9]+`)
)

// Normalise reduces a model id to the form the spellings of one model share, so that
// "global.anthropic.claude-sonnet-5-5-20261001-v1:0", "claude-sonnet-5.5" and "Claude Sonnet 5.5" all become
// "claudesonnet55": it drops the Bedrock profile and vendor prefix, the ":N", "-vN" and "-YYYYMMDD" suffixes, and
// everything that is not a letter or a digit.
func Normalise(model string) string {
	id := strings.ToLower(strings.TrimSpace(model))
	id = strings.TrimPrefix(id, "global.")
	id = strings.TrimPrefix(id, "anthropic.")
	id = versionSuffix.ReplaceAllString(id, "")
	id = releaseSuffix.ReplaceAllString(id, "")
	id = dateSuffix.ReplaceAllString(id, "")
	return notAlnum.ReplaceAllString(id, "")
}
