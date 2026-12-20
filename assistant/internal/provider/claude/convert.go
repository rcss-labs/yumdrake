// Package claude converts between the provider interface and the Anthropic Messages API. It is shared by the
// Anthropic API adapter and the Bedrock adapter, so nothing in it depends on how the client reaches the model.
package claude

import (
	"encoding/json"
	"fmt"
	"strings"

	anthropicsdk "github.com/anthropics/anthropic-sdk-go/v2"
	"github.com/rcss-labs/yumdrake/assistant/internal/provider"
)

// Params builds the request. Tool choice is unset unless the request names a tool, and sampling parameters and
// thinking are left unset on purpose. The system prompt is one cached block and tools keep the order given, so those
// bytes are identical across the calls of a task.
func Params(req provider.Request) anthropicsdk.MessageNewParams {
	params := anthropicsdk.MessageNewParams{
		Model:     anthropicsdk.Model(req.Model),
		MaxTokens: int64(req.MaxOutput),
		Messages:  messages(req.Messages),
	}
	if req.ToolChoice != "" {
		params.ToolChoice = anthropicsdk.ToolChoiceUnionParam{OfTool: &anthropicsdk.ToolChoiceToolParam{Name: req.ToolChoice}}
	}
	if req.System != "" {
		params.System = []anthropicsdk.TextBlockParam{{
			Text:         req.System,
			CacheControl: anthropicsdk.NewCacheControlEphemeralParam(),
		}}
	}
	for _, def := range req.Tools {
		params.Tools = append(params.Tools, anthropicsdk.ToolUnionParam{OfTool: tool(def)})
	}
	return params
}

func tool(def provider.ToolDef) *anthropicsdk.ToolParam {
	param := &anthropicsdk.ToolParam{
		Name:        def.Name,
		Description: anthropicsdk.String(def.Description),
		Strict:      anthropicsdk.Bool(true),
		InputSchema: inputSchema(def.Schema),
	}
	return param
}

// inputSchema splits a JSON Schema into the SDK's typed fields and keeps every other keyword (additionalProperties
// and the like) as extra fields, so the schema reaches the API as written.
func inputSchema(raw json.RawMessage) anthropicsdk.ToolInputSchemaParam {
	var root map[string]any
	if len(raw) == 0 || json.Unmarshal(raw, &root) != nil {
		return anthropicsdk.ToolInputSchemaParam{}
	}
	stripStrictUnsupported(root)
	stripped, err := json.Marshal(root)
	if err != nil {
		return anthropicsdk.ToolInputSchemaParam{}
	}
	var fields map[string]json.RawMessage
	if json.Unmarshal(stripped, &fields) != nil {
		return anthropicsdk.ToolInputSchemaParam{}
	}
	var schema anthropicsdk.ToolInputSchemaParam
	extra := map[string]any{}
	for key, value := range fields {
		switch key {
		case "type":
		case "properties":
			var properties any
			if json.Unmarshal(value, &properties) == nil {
				schema.Properties = properties
			}
		case "required":
			_ = json.Unmarshal(value, &schema.Required)
		default:
			var generic any
			if json.Unmarshal(value, &generic) == nil {
				extra[key] = generic
			}
		}
	}
	if len(extra) > 0 {
		schema.ExtraFields = extra
	}
	return schema
}

// strictLimits are the constraints strict tool use rejects with a 400 ("For 'integer' type, property 'minimum' is not
// supported"), in the order they are described to the model. The agent loop still enforces every one of them against
// the original schema before a tool runs, so dropping them from the request loses no validation.
var strictLimits = []struct{ keyword, label string }{
	{"minimum", "Minimum"}, {"exclusiveMinimum", "Exclusive minimum"},
	{"maximum", "Maximum"}, {"exclusiveMaximum", "Exclusive maximum"}, {"multipleOf", "Multiple of"},
	{"minLength", "Min length"}, {"maxLength", "Max length"},
	{"minItems", "Min items"}, {"maxItems", "Max items"}, {"uniqueItems", "Unique items"},
}

// stripStrictUnsupported removes those keywords from schema and every sub-schema, and appends them to the
// description of the schema they came from so the model still sees the limits. minItems of 0 or 1 is supported and
// stays.
func stripStrictUnsupported(schema map[string]any) {
	var notes []string
	for _, limit := range strictLimits {
		value, present := schema[limit.keyword]
		if !present {
			continue
		}
		if limit.keyword == "minItems" {
			if n, ok := value.(float64); ok && n <= 1 {
				continue
			}
		}
		delete(schema, limit.keyword)
		switch v := value.(type) {
		case bool:
			if v {
				notes = append(notes, limit.label+".")
			}
		default:
			notes = append(notes, fmt.Sprintf("%s %v.", limit.label, v))
		}
	}
	if len(notes) > 0 {
		description, _ := schema["description"].(string)
		schema["description"] = strings.TrimSpace(description + " " + strings.Join(notes, " "))
	}
	for _, key := range []string{"properties", "$defs", "definitions"} {
		if children, ok := schema[key].(map[string]any); ok {
			for _, child := range children {
				stripChild(child)
			}
		}
	}
	for _, key := range []string{"items", "additionalProperties", "not"} {
		stripChild(schema[key])
	}
	for _, key := range []string{"anyOf", "allOf", "oneOf", "prefixItems"} {
		if children, ok := schema[key].([]any); ok {
			for _, child := range children {
				stripChild(child)
			}
		}
	}
}

func stripChild(node any) {
	switch n := node.(type) {
	case map[string]any:
		stripStrictUnsupported(n)
	case []any:
		for _, child := range n {
			stripChild(child)
		}
	}
}

func messages(in []provider.Message) []anthropicsdk.MessageParam {
	out := make([]anthropicsdk.MessageParam, 0, len(in))
	for _, msg := range in {
		blocks := make([]anthropicsdk.ContentBlockParamUnion, 0, len(msg.Parts))
		for _, part := range msg.Parts {
			if block, ok := block(part); ok {
				blocks = append(blocks, block)
			}
		}
		if len(blocks) == 0 {
			continue
		}
		if msg.Role == provider.RoleAssistant {
			out = append(out, anthropicsdk.NewAssistantMessage(blocks...))
		} else {
			out = append(out, anthropicsdk.NewUserMessage(blocks...))
		}
	}
	return out
}

func block(part provider.Part) (anthropicsdk.ContentBlockParamUnion, bool) {
	switch {
	case part.Opaque != nil:
		var block anthropicsdk.ContentBlockParamUnion
		if err := json.Unmarshal(part.Opaque.Data, &block); err != nil {
			return block, false
		}
		return block, true
	case part.ToolCall != nil:
		args := part.ToolCall.Args
		if len(args) == 0 {
			args = json.RawMessage(`{}`)
		}
		return anthropicsdk.NewToolUseBlock(part.ToolCall.ID, args, part.ToolCall.Name), true
	case part.ToolResult != nil:
		return anthropicsdk.NewToolResultBlock(part.ToolResult.CallID, part.ToolResult.Content, part.ToolResult.IsError), true
	case part.Text != "":
		return anthropicsdk.NewTextBlock(part.Text), true
	}
	return anthropicsdk.ContentBlockParamUnion{}, false
}

// opaqueThinking and opaqueRedacted encode the blocks that must travel back unchanged.
func opaqueThinking(thinking, signature string) (json.RawMessage, error) {
	data, err := json.Marshal(anthropicsdk.NewThinkingBlock(signature, thinking))
	if err != nil {
		return nil, fmt.Errorf("encode thinking block: %w", err)
	}
	return data, nil
}

func opaqueRedacted(data string) (json.RawMessage, error) {
	encoded, err := json.Marshal(anthropicsdk.NewRedactedThinkingBlock(data))
	if err != nil {
		return nil, fmt.Errorf("encode redacted thinking block: %w", err)
	}
	return encoded, nil
}
