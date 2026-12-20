package api

import (
	"encoding/json"
	"reflect"
	"testing"
)

func TestDiffAssistantSettingsNamesEveryChangedField(t *testing.T) {
	before := json.RawMessage(`{"enabled":true,"models":{"fast":"haiku","deep":"sonnet"},
		"budget":{"monthly_usd":0,"daily_units":1000},"providers":{"bedrock":{"region":"eu-central-1"}},
		"policy":{"default":{"send":"bedrock_only","redact":true},"labels":{"prod":{"send":"none","redact":true}}}}`)
	after := json.RawMessage(`{"enabled":true,"models":{"fast":"haiku","deep":"opus"},
		"budget":{"monthly_usd":50,"daily_units":1000},"providers":{"bedrock":{"region":"eu-central-1"}},
		"policy":{"default":{"send":"bedrock_only","redact":true},"labels":{"prod":{"send":"any","redact":true},"dev":{"send":"any","redact":false}}}}`)
	got := diffAssistantSettings(before, after)
	want := []assistantSettingChange{
		{Field: "budget.monthly_usd", From: "0", To: "50"},
		{Field: "models.deep", From: "sonnet", To: "opus"},
		{Field: "policy.labels.dev.redact", From: "", To: "false"},
		{Field: "policy.labels.dev.send", From: "", To: "any"},
		{Field: "policy.labels.prod.send", From: "none", To: "any"},
	}
	if !reflect.DeepEqual(got, want) {
		t.Errorf("changes = %+v, want %+v", got, want)
	}
}

func TestDiffAssistantSettingsIgnoresPricesAndIdenticalSaves(t *testing.T) {
	// Entries written before prices were looked up carry them; they are not a setting any more.
	before := json.RawMessage(`{"enabled":true,"prices":{"fast":{"in":1,"out":5}}}`)
	after := json.RawMessage(`{"enabled":true,"prices":{"fast":{"in":2,"out":9}}}`)
	if got := diffAssistantSettings(before, after); len(got) != 0 {
		t.Errorf("changes = %+v, want none", got)
	}
}
