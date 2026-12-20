package claude

import (
	"encoding/json"
	"strings"
	"testing"

	"github.com/rcss-labs/yumdrake/assistant/internal/provider"
	"github.com/rcss-labs/yumdrake/assistant/internal/tools"
)

func sampleRequest() provider.Request {
	return provider.Request{
		Model:     "claude-test",
		System:    "You are the assistant.",
		MaxOutput: 1234,
		Tools: []provider.ToolDef{
			{Name: "zeta", Description: "last by name", Schema: json.RawMessage(`{"type":"object","properties":{"b":{"type":"string"},"a":{"type":"integer"}},"required":["a"],"additionalProperties":false}`)},
			{Name: "alpha", Description: "first by name", Schema: json.RawMessage(`{"type":"object","properties":{},"additionalProperties":false}`)},
		},
		Messages: []provider.Message{
			{Role: provider.RoleUser, Parts: []provider.Part{{Text: "why did it fail?"}}},
			{Role: provider.RoleAssistant, Parts: []provider.Part{
				{Text: "Looking."},
				{ToolCall: &provider.ToolCall{ID: "toolu_a", Name: "zeta", Args: json.RawMessage(`{"a":1}`)}},
				{ToolCall: &provider.ToolCall{ID: "toolu_b", Name: "alpha", Args: nil}},
			}},
			{Role: provider.RoleUser, Parts: []provider.Part{
				{ToolResult: &provider.ToolResult{CallID: "toolu_a", Content: "result a"}},
				{ToolResult: &provider.ToolResult{CallID: "toolu_b", Content: "boom", IsError: true}},
			}},
		},
	}
}

func marshalParams(t *testing.T, req provider.Request) map[string]any {
	t.Helper()
	raw, err := json.Marshal(Params(req))
	if err != nil {
		t.Fatalf("marshal params: %v", err)
	}
	var out map[string]any
	if err := json.Unmarshal(raw, &out); err != nil {
		t.Fatalf("unmarshal params: %v", err)
	}
	return out
}

func TestParamsRules(t *testing.T) {
	body := marshalParams(t, sampleRequest())
	for _, key := range []string{"temperature", "top_p", "top_k", "tool_choice", "thinking"} {
		if _, ok := body[key]; ok {
			t.Errorf("request carries %q", key)
		}
	}
	if body["max_tokens"] != float64(1234) {
		t.Errorf("max_tokens = %v", body["max_tokens"])
	}
	system := body["system"].([]any)
	if len(system) != 1 {
		t.Fatalf("system blocks = %d, want 1", len(system))
	}
	block := system[0].(map[string]any)
	if block["text"] != "You are the assistant." || block["cache_control"] == nil {
		t.Errorf("system block = %v", block)
	}
	tools := body["tools"].([]any)
	if len(tools) != 2 || tools[0].(map[string]any)["name"] != "zeta" || tools[1].(map[string]any)["name"] != "alpha" {
		t.Errorf("tools are not in the order given: %v", tools)
	}
	first := tools[0].(map[string]any)
	if _, present := first["strict"]; present {
		t.Errorf("strict = %v, want it left out (Bedrock allows at most 20 strict tools)", first["strict"])
	}
	schema := first["input_schema"].(map[string]any)
	if schema["additionalProperties"] != false {
		t.Errorf("additionalProperties lost: %v", schema)
	}
	if _, ok := first["eager_input_streaming"]; ok {
		t.Error("eager_input_streaming is set")
	}
}

func TestParallelToolResultsShareOneUserMessage(t *testing.T) {
	body := marshalParams(t, sampleRequest())
	messages := body["messages"].([]any)
	if len(messages) != 3 {
		t.Fatalf("messages = %d, want 3", len(messages))
	}
	last := messages[2].(map[string]any)
	if last["role"] != "user" {
		t.Fatalf("last role = %v", last["role"])
	}
	content := last["content"].([]any)
	if len(content) != 2 {
		t.Fatalf("tool results in last message = %d, want 2", len(content))
	}
	second := content[1].(map[string]any)
	if second["type"] != "tool_result" || second["tool_use_id"] != "toolu_b" || second["is_error"] != true {
		t.Errorf("second result = %v", second)
	}
	assistant := messages[1].(map[string]any)["content"].([]any)
	if input := assistant[2].(map[string]any)["input"]; input == nil {
		t.Error("a tool call with no arguments must send an empty object, not null")
	}
}

func TestOpaqueBlocksAreSentBackUnchanged(t *testing.T) {
	thinking := `{"type":"thinking","thinking":"Let me think.","signature":"sig-abc=="}`
	redacted := `{"type":"redacted_thinking","data":"cmVkYWN0ZWQ="}`
	req := provider.Request{Model: "m", MaxOutput: 10, Messages: []provider.Message{
		{Role: provider.RoleUser, Parts: []provider.Part{{Text: "hi"}}},
		{Role: provider.RoleAssistant, Parts: []provider.Part{
			{Opaque: &provider.Opaque{Provider: "anthropic", Data: json.RawMessage(thinking)}},
			{Opaque: &provider.Opaque{Provider: "anthropic", Data: json.RawMessage(redacted)}},
			{Text: "answer"},
		}},
		{Role: provider.RoleUser, Parts: []provider.Part{{Text: "more"}}},
	}}
	content := marshalParams(t, req)["messages"].([]any)[1].(map[string]any)["content"].([]any)
	if len(content) != 3 {
		t.Fatalf("assistant blocks = %d, want 3", len(content))
	}
	for i, want := range []string{thinking, redacted} {
		got, _ := json.Marshal(content[i])
		var wantAny any
		_ = json.Unmarshal([]byte(want), &wantAny)
		wantJSON, _ := json.Marshal(wantAny)
		if string(got) != string(wantJSON) {
			t.Errorf("block %d = %s, want %s", i, got, wantJSON)
		}
	}
}

func TestSystemAndToolsMarshalIdenticallyAcrossCalls(t *testing.T) {
	marshal := func() (string, string) {
		params := Params(sampleRequest())
		system, _ := json.Marshal(params.System)
		tools, _ := json.Marshal(params.Tools)
		return string(system), string(tools)
	}
	system1, tools1 := marshal()
	for range 20 {
		system2, tools2 := marshal()
		if system1 != system2 || tools1 != tools2 {
			t.Fatal("system or tools bytes changed between calls")
		}
	}
}

func TestParamsForcesTheNamedTool(t *testing.T) {
	req := sampleRequest()
	req.ToolChoice = "alpha"
	body := marshalParams(t, req)
	choice, _ := body["tool_choice"].(map[string]any)
	if choice["type"] != "tool" || choice["name"] != "alpha" {
		t.Errorf("tool_choice = %v, want the named tool alpha", body["tool_choice"])
	}
}

func TestParamsLeavesToolChoiceUnsetByDefault(t *testing.T) {
	body := marshalParams(t, sampleRequest())
	if _, ok := body["tool_choice"]; ok {
		t.Errorf("request carries tool_choice without a named tool: %v", body["tool_choice"])
	}
}

// strictUnsupported are the keywords strict tool use rejects with a 400.
var strictUnsupported = []string{
	"minimum", "maximum", "exclusiveMinimum", "exclusiveMaximum", "multipleOf",
	"minLength", "maxLength", "maxItems", "uniqueItems",
}

func convertedSchema(t *testing.T, def provider.ToolDef) map[string]any {
	t.Helper()
	body := marshalParams(t, provider.Request{Tools: []provider.ToolDef{def}})
	return body["tools"].([]any)[0].(map[string]any)["input_schema"].(map[string]any)
}

func TestToolSchemaDropsKeywordsStrictRejects(t *testing.T) {
	schema := convertedSchema(t, provider.ToolDef{Name: "t", Description: "d", Schema: json.RawMessage(`{
		"type":"object",
		"properties":{
			"limit":{"type":"integer","minimum":1,"maximum":50,"description":"Page size."},
			"name":{"type":"string","minLength":2,"maxLength":10,"enum":["ab","cd"]},
			"ids":{"type":"array","maxItems":5,"items":{"type":"integer","minimum":0,"maximum":9}},
			"nested":{"type":"object","properties":{"n":{"type":"integer","minimum":3}},"required":["n"],"additionalProperties":false}
		},
		"required":["limit"],
		"additionalProperties":false}`)})

	raw, _ := json.Marshal(schema)
	for _, keyword := range strictUnsupported {
		if strings.Contains(string(raw), `"`+keyword+`"`) {
			t.Errorf("schema still carries %q: %s", keyword, raw)
		}
	}
	props := schema["properties"].(map[string]any)
	limit := props["limit"].(map[string]any)
	if limit["type"] != "integer" || limit["description"] != "Page size. Minimum 1. Maximum 50." {
		t.Errorf("limit = %v", limit)
	}
	if name := props["name"].(map[string]any); name["enum"] == nil || name["description"] != "Min length 2. Max length 10." {
		t.Errorf("name = %v", name)
	}
	ids := props["ids"].(map[string]any)
	if item := ids["items"].(map[string]any); item["type"] != "integer" || item["description"] != "Minimum 0. Maximum 9." {
		t.Errorf("items = %v", item)
	}
	if ids["description"] != "Max items 5." {
		t.Errorf("ids = %v", ids)
	}
	nested := props["nested"].(map[string]any)
	if nested["additionalProperties"] != false || nested["required"] == nil {
		t.Errorf("nested lost structure: %v", nested)
	}
	if schema["additionalProperties"] != false || schema["required"] == nil {
		t.Errorf("top level lost structure: %v", schema)
	}
}

func TestToolSchemaDropsKeywordsInsideCombinatorsAndDefs(t *testing.T) {
	schema := convertedSchema(t, provider.ToolDef{Name: "t", Schema: json.RawMessage(`{
		"type":"object",
		"properties":{"x":{"anyOf":[{"type":"integer","minimum":1},{"type":"null"}]}},
		"$defs":{"d":{"type":"string","maxLength":4}}}`)})
	raw, _ := json.Marshal(schema)
	for _, keyword := range strictUnsupported {
		if strings.Contains(string(raw), `"`+keyword+`"`) {
			t.Errorf("schema still carries %q: %s", keyword, raw)
		}
	}
}

// TestEveryRegisteredToolSchemaIsStrictSafe keeps a future tool from reintroducing a keyword strict tool use rejects.
func TestEveryRegisteredToolSchemaIsStrictSafe(t *testing.T) {
	for _, tool := range tools.All(tools.Deps{}) {
		def := tool.Def()
		raw, _ := json.Marshal(convertedSchema(t, def))
		var walk func(node any, path string)
		walk = func(node any, path string) {
			switch n := node.(type) {
			case map[string]any:
				for key, value := range n {
					for _, bad := range strictUnsupported {
						if key == bad && path != "properties" {
							t.Errorf("tool %s: %s carries %q: %s", def.Name, path, key, raw)
						}
					}
					walk(value, key)
				}
			case []any:
				for _, value := range n {
					walk(value, path)
				}
			}
		}
		walk(convertedSchema(t, def), "$")
	}
}
