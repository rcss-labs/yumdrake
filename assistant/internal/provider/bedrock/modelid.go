package bedrock

import (
	"errors"
	"strings"
)

const (
	foundationModelPrefix = "anthropic."
	// globalProfilePrefix marks Bedrock's global cross-region inference profile. Current Claude models are
	// offered on Bedrock only through inference profiles, so an operator who accepts that a call may be served
	// from any commercial AWS region names the model as global.anthropic.<model>.
	globalProfilePrefix = "global."
)

// ValidateModelID accepts a plain foundation-model id such as anthropic.claude-haiku-5-5, served in the
// configured region, or the global inference profile of one, such as global.anthropic.claude-sonnet-5-5,
// which may be served from any commercial region. Geographic profiles (us., eu., apac., jp. and any other
// prefix), ARNs and empty ids are refused.
func ValidateModelID(id string) error {
	name := strings.TrimPrefix(id, globalProfilePrefix)
	switch {
	case id == "":
		return errors.New("bedrock: the model id is empty")
	case !strings.HasPrefix(name, foundationModelPrefix):
		return errors.New("bedrock: the model id must start with \"anthropic.\" or \"global.anthropic.\" (no other inference profile, no ARN)")
	case len(name) == len(foundationModelPrefix):
		return errors.New("bedrock: the model id has no model name")
	case strings.ContainsAny(name, "/ \t\r\n"):
		return errors.New("bedrock: the model id has characters a foundation-model id cannot have")
	}
	return nil
}
