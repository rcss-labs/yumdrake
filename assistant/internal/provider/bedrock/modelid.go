package bedrock

import (
	"errors"
	"strings"
)

const foundationModelPrefix = "anthropic."

// ValidateModelID accepts only a plain in-region foundation-model id such as anthropic.claude-haiku-5-5.
// Geographic inference-profile ids (us., eu., global., apac. and any other prefix before "anthropic."), ARNs and
// empty ids are refused: they can route a call outside the configured region.
func ValidateModelID(id string) error {
	switch {
	case id == "":
		return errors.New("bedrock: the model id is empty")
	case !strings.HasPrefix(id, foundationModelPrefix):
		return errors.New("bedrock: the model id must be a plain foundation-model id starting with \"anthropic.\" (no region prefix, no ARN)")
	case len(id) == len(foundationModelPrefix):
		return errors.New("bedrock: the model id has no model name")
	case strings.ContainsAny(id, "/ \t\r\n"):
		return errors.New("bedrock: the model id has characters a foundation-model id cannot have")
	}
	return nil
}
