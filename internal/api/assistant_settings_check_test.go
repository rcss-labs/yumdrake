package api

import (
	"fmt"
	"reflect"
	"testing"

	"github.com/rcss-labs/yumdrake/internal/assistantproxy"
	"github.com/rcss-labs/yumdrake/internal/store"
)

func validAssistantSettings() store.AssistantSettings {
	s := store.DefaultAssistantSettings()
	s.Models = store.AssistantModels{Fast: "anthropic.claude-haiku-5-5", Deep: "anthropic.claude-sonnet-5-5"}
	s.Providers.Bedrock.Region = "eu-central-1"
	s.Prices = store.AssistantPrices{
		Fast: store.AssistantPrice{In: 1, Out: 5},
		Deep: store.AssistantPrice{In: 3, Out: 15},
	}
	return s
}

func TestCheckAssistantSettings(t *testing.T) {
	info := assistantproxy.Info{SecretsPrefix: "yumdrake/assistant/"}
	tests := []struct {
		name   string
		change func(*store.AssistantSettings)
		want   string
	}{
		{name: "defaults with models and region", change: func(*store.AssistantSettings) {}, want: ""},
		{name: "level", change: func(s *store.AssistantSettings) { s.Level = "act" },
			want: "level must be explain or suggest"},
		{name: "unknown provider", change: func(s *store.AssistantSettings) { s.Provider = "mistral" },
			want: "provider must be bedrock, anthropic, openai or gemini"},
		{name: "fake provider refused without both switches", change: func(s *store.AssistantSettings) { s.Provider = "fake" },
			want: "provider must be bedrock, anthropic, openai or gemini"},
		{name: "bedrock region", change: func(s *store.AssistantSettings) { s.Providers.Bedrock.Region = "central" },
			want: "providers.bedrock.region is not an AWS region"},
		{name: "anthropic key required", change: func(s *store.AssistantSettings) { s.Provider = "anthropic" },
			want: "providers.anthropic.key_secret is required"},
		{name: "key secret prefix", change: func(s *store.AssistantSettings) {
			s.Providers.OpenAI.KeySecret = "other/key"
		}, want: "providers.openai.key_secret must start with yumdrake/assistant/"},
		{name: "fast model required", change: func(s *store.AssistantSettings) { s.Models.Fast = "" },
			want: "models.fast is required"},
		{name: "deep model with whitespace", change: func(s *store.AssistantSettings) { s.Models.Deep = "anthropic.x y" },
			want: "models.deep is required"},
		{name: "us profile refused on bedrock", change: func(s *store.AssistantSettings) { s.Models.Fast = "us.anthropic.claude-sonnet-5-5" },
			want: "models.fast: on Bedrock use a model id that starts with anthropic. or global.anthropic. (no other inference profile, no ARN)"},
		{name: "eu profile refused on bedrock", change: func(s *store.AssistantSettings) { s.Models.Deep = "eu.anthropic.x" },
			want: "models.deep: on Bedrock use a model id that starts with anthropic. or global.anthropic. (no other inference profile, no ARN)"},
		{name: "global profile accepted on bedrock", change: func(s *store.AssistantSettings) {
			s.Models.Fast = "global.anthropic.claude-haiku-5-5"
			s.Models.Deep = "global.anthropic.claude-sonnet-5-5"
		}, want: ""},
		{name: "arn refused on bedrock", change: func(s *store.AssistantSettings) {
			s.Models.Fast = "arn:aws:bedrock:eu-central-1::foundation-model/anthropic.x"
		}, want: "models.fast: on Bedrock use a model id that starts with anthropic. or global.anthropic. (no other inference profile, no ARN)"},
		{name: "openai model names need no prefix", change: func(s *store.AssistantSettings) {
			s.Provider = "openai"
			s.Providers.OpenAI.KeySecret = "yumdrake/assistant/openai"
			s.Models.Fast = "gpt-x"
			s.Models.Deep = "gpt-x"
		}, want: ""},
		// Prices are looked up, not typed. An older web page may still send them; they are accepted and ignored.
		{name: "typed prices are ignored, whatever they hold", change: func(s *store.AssistantSettings) {
			s.Prices.Deep.Out = 10001
			s.Prices.Fast.In = -1
		}, want: ""},
		{name: "daily units out of range", change: func(s *store.AssistantSettings) { s.Budget.DailyUnits = 0 },
			want: "budget.daily_units is out of range"},
		{name: "turn units out of range", change: func(s *store.AssistantSettings) { s.Budget.TurnUnits = 999 },
			want: "budget.turn_units is out of range"},
		{name: "monthly cap out of range", change: func(s *store.AssistantSettings) { s.Budget.MonthlyUSD = 1000.01 },
			want: "budget.monthly_usd is out of range"},
		{name: "monthly cap at its top", change: func(s *store.AssistantSettings) { s.Budget.MonthlyUSD = 1000 }, want: ""},
		{name: "daily units below 1000", change: func(s *store.AssistantSettings) { s.Budget.DailyUnits = 999 },
			want: "budget.daily_units is out of range"},
		{name: "daily units above a million", change: func(s *store.AssistantSettings) { s.Budget.DailyUnits = 1000001 },
			want: "budget.daily_units is out of range"},
		{name: "daily units at their top", change: func(s *store.AssistantSettings) { s.Budget.DailyUnits = 1000000 }, want: ""},
		{name: "turn units above 200000", change: func(s *store.AssistantSettings) { s.Budget.TurnUnits = 200001 },
			want: "budget.turn_units is out of range"},
		{name: "turn units at their top", change: func(s *store.AssistantSettings) { s.Budget.TurnUnits = 200000 }, want: ""},
		{name: "a monthly cap on a fresh install needs no prices", change: func(s *store.AssistantSettings) {
			s.Prices = store.AssistantPrices{}
			s.Budget.MonthlyUSD = 150
		}, want: ""},
		{name: "send value", change: func(s *store.AssistantSettings) { s.Policy.Default.Send = "everyone" },
			want: "policy: send must be bedrock_only, any or none"},
		{name: "label send value", change: func(s *store.AssistantSettings) {
			s.Policy.Labels = map[string]store.LabelPolicy{"prod": {Send: "everyone"}}
		}, want: "policy: send must be bedrock_only, any or none"},
		{name: "label key invalid", change: func(s *store.AssistantSettings) {
			s.Policy.Labels = map[string]store.LabelPolicy{"Prod": {Send: store.SendAny}}
		}, want: `policy: label "Prod" is invalid`},
		{name: "too many labels", change: func(s *store.AssistantSettings) {
			labels := make(map[string]store.LabelPolicy, 201)
			for i := range 201 {
				labels[fmt.Sprintf("env-%d", i)] = store.LabelPolicy{Send: store.SendAny}
			}
			s.Policy.Labels = labels
		}, want: "policy: at most 200 labels"},
		{name: "label keys colliding after trim", change: func(s *store.AssistantSettings) {
			s.Policy.Labels = map[string]store.LabelPolicy{
				"ci":   {Send: store.SendAny},
				" ci ": {Send: store.SendNone},
			}
		}, want: `policy: label "ci" appears twice`},
		{name: "known feature, category and tool", change: func(s *store.AssistantSettings) {
			s.Features = store.AssistantFeatures{Off: []string{"plan_summary"}, CategoriesOff: []string{"runs"}, ToolsOff: []string{"get_job"}}
		}, want: ""},
		{name: "unknown feature", change: func(s *store.AssistantSettings) {
			s.Features.Off = []string{"explain_everything"}
		}, want: `features.off: "explain_everything" is not a feature`},
		{name: "unknown category", change: func(s *store.AssistantSettings) {
			s.Features.CategoriesOff = []string{"secrets"}
		}, want: `features.categories_off: "secrets" is not a tool category`},
		{name: "unknown tool", change: func(s *store.AssistantSettings) {
			s.Features.ToolsOff = []string{"delete_everything"}
		}, want: `features.tools_off: "delete_everything" is not a tool`},
		{name: "whoami cannot be turned off", change: func(s *store.AssistantSettings) {
			s.Features.ToolsOff = []string{"whoami"}
		}, want: "features.tools_off: whoami cannot be turned off"},
		{name: "feature ids are trimmed and lower-cased", change: func(s *store.AssistantSettings) {
			s.Features.Off = []string{" Plan_Summary "}
		}, want: ""},
		{name: "too many entries", change: func(s *store.AssistantSettings) {
			for i := range 101 {
				s.Features.Off = append(s.Features.Off, fmt.Sprintf("f%d", i))
			}
		}, want: "features.off: at most 100 entries"},
		{name: "send value trimmed and lower-cased", change: func(s *store.AssistantSettings) {
			s.Policy.Default.Send = " ANY "
		}, want: ""},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			s := validAssistantSettings()
			tt.change(&s)
			if got := checkAssistantSettings(s, info, false); got != tt.want {
				t.Fatalf("checkAssistantSettings() = %q, want %q", got, tt.want)
			}
		})
	}
}

func TestFakeNeedsBothSwitches(t *testing.T) {
	for _, tc := range []struct {
		allowFake, infoAllowFake bool
	}{{false, false}, {false, true}, {true, false}, {true, true}} {
		s := validAssistantSettings()
		s.Provider = "fake"
		info := assistantproxy.Info{AllowFake: tc.infoAllowFake}
		got := checkAssistantSettings(s, info, tc.allowFake)
		wantPass := tc.allowFake && tc.infoAllowFake
		if wantPass && got != "" {
			t.Errorf("allowFake=%v info.AllowFake=%v: got %q, want pass", tc.allowFake, tc.infoAllowFake, got)
		}
		if !wantPass && got != "provider must be bedrock, anthropic, openai or gemini" {
			t.Errorf("allowFake=%v info.AllowFake=%v: got %q, want provider refusal", tc.allowFake, tc.infoAllowFake, got)
		}
	}
}

func TestNormalize(t *testing.T) {
	s := validAssistantSettings()
	s.Provider = " Bedrock "
	s.Level = " EXPLAIN "
	s.Providers.Bedrock.Region = " eu-central-1 "
	s.Models.Fast = " anthropic.claude-haiku-5-5 "
	s.Policy.Default.Send = " Bedrock_Only "
	s.Policy.Labels = map[string]store.LabelPolicy{" prod ": {Send: " ANY "}}

	got := normalizeAssistantSettings(s)
	if got.Provider != "bedrock" {
		t.Errorf("Provider = %q, want bedrock", got.Provider)
	}
	if got.Level != "explain" {
		t.Errorf("Level = %q, want explain", got.Level)
	}
	if got.Providers.Bedrock.Region != "eu-central-1" {
		t.Errorf("Region = %q, want eu-central-1", got.Providers.Bedrock.Region)
	}
	if got.Models.Fast != "anthropic.claude-haiku-5-5" {
		t.Errorf("Models.Fast = %q, want trimmed id", got.Models.Fast)
	}
	if got.Policy.Default.Send != "bedrock_only" {
		t.Errorf("Default.Send = %q, want bedrock_only", got.Policy.Default.Send)
	}
	if got.Policy.Labels["prod"].Send != "any" {
		t.Errorf(`Labels["prod"].Send = %q, want any`, got.Policy.Labels["prod"].Send)
	}
}

func TestAssistantBudgetDefaults(t *testing.T) {
	got := store.DefaultAssistantSettings().Budget
	if want := (store.AssistantBudget{MonthlyUSD: 150, DailyUnits: 200000, TurnUnits: 60000}); got != want {
		t.Fatalf("default budget = %+v, want %+v", got, want)
	}
}

func TestNormalizeAssistantFeaturesSortsDedupesAndNeverReturnsNil(t *testing.T) {
	s := validAssistantSettings()
	s.Features = store.AssistantFeatures{
		Off:           []string{" Plan_Summary", "ask", "ask", "PLAN_SUMMARY"},
		ToolsOff:      []string{"get_plan", "get_job"},
		CategoriesOff: nil,
	}
	got := normalizeAssistantSettings(s).Features
	want := store.AssistantFeatures{Off: []string{"ask", "plan_summary"}, CategoriesOff: []string{}, ToolsOff: []string{"get_job", "get_plan"}}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("Features = %#v, want %#v", got, want)
	}
}
