package api

import (
	"fmt"
	"regexp"
	"slices"
	"sort"
	"strings"
	"unicode"
	"unicode/utf8"

	"github.com/rcss-labs/yumdrake/internal/assistantproxy"
	"github.com/rcss-labs/yumdrake/internal/spec"
	"github.com/rcss-labs/yumdrake/internal/store"
)

const maxAssistantLabels = 200

var awsRegionPattern = regexp.MustCompile(`^[a-z]{2}(-[a-z]+)+-[0-9]$`)

// normalizeAssistantSettings trims every string and lower-cases the provider,
// the level and the send values. Label keys are trimmed too, so the caller
// must run checkAssistantSettings first: it refuses keys that collide after
// trimming, which would otherwise merge silently.
func normalizeAssistantSettings(s store.AssistantSettings) store.AssistantSettings {
	s.Level = normalizeWord(s.Level)
	s.Provider = normalizeWord(s.Provider)
	s.Providers.Bedrock.Region = strings.TrimSpace(s.Providers.Bedrock.Region)
	s.Providers.Anthropic.KeySecret = strings.TrimSpace(s.Providers.Anthropic.KeySecret)
	s.Providers.OpenAI.KeySecret = strings.TrimSpace(s.Providers.OpenAI.KeySecret)
	s.Providers.Gemini.KeySecret = strings.TrimSpace(s.Providers.Gemini.KeySecret)
	s.Models.Fast = strings.TrimSpace(s.Models.Fast)
	s.Models.Deep = strings.TrimSpace(s.Models.Deep)
	s.Policy.Default.Send = normalizeWord(s.Policy.Default.Send)
	labels := make(map[string]store.LabelPolicy, len(s.Policy.Labels))
	for key, policy := range s.Policy.Labels {
		policy.Send = normalizeWord(policy.Send)
		labels[strings.TrimSpace(key)] = policy
	}
	s.Policy.Labels = labels
	s.Features = store.AssistantFeatures{
		Off:           normalizeIDList(s.Features.Off),
		CategoriesOff: normalizeIDList(s.Features.CategoriesOff),
		ToolsOff:      normalizeIDList(s.Features.ToolsOff),
	}
	return s
}

// normalizeIDList trims and lower-cases each id, drops empty ones and duplicates and sorts the rest; never nil.
func normalizeIDList(ids []string) []string {
	out := make([]string, 0, len(ids))
	for _, id := range ids {
		if id = normalizeWord(id); id != "" {
			out = append(out, id)
		}
	}
	slices.Sort(out)
	return slices.Compact(out)
}

func normalizeWord(value string) string {
	return strings.ToLower(strings.TrimSpace(value))
}

// checkAssistantSettings returns "" when s may be stored, else the first
// problem. It reads the same trimmed and lower-cased values that
// normalizeAssistantSettings stores, except that label keys are checked as
// given, so that keys which collide after trimming are refused.
func checkAssistantSettings(s store.AssistantSettings, info assistantproxy.Info, allowFake bool) string {
	n := normalizeAssistantSettings(s)

	if n.Level != store.LevelExplain && n.Level != store.LevelSuggest {
		return "level must be explain or suggest"
	}
	if !providerAllowed(n.Provider, allowFake, info) {
		return "provider must be bedrock, anthropic, openai or gemini"
	}
	if n.Provider == store.ProviderBedrock && !awsRegionPattern.MatchString(n.Providers.Bedrock.Region) {
		return "providers.bedrock.region is not an AWS region"
	}
	keySecrets := []struct {
		name, secret string
	}{
		{store.ProviderAnthropic, n.Providers.Anthropic.KeySecret},
		{store.ProviderOpenAI, n.Providers.OpenAI.KeySecret},
		{store.ProviderGemini, n.Providers.Gemini.KeySecret},
	}
	for _, key := range keySecrets {
		if n.Provider == key.name && key.secret == "" && !slices.Contains(info.EnvKeys, key.name) {
			return fmt.Sprintf("providers.%s.key_secret is required", key.name)
		}
		if key.secret != "" && !strings.HasPrefix(key.secret, info.SecretsPrefix) {
			return fmt.Sprintf("providers.%s.key_secret must start with %s", key.name, info.SecretsPrefix)
		}
	}
	models := []struct {
		slot, id string
	}{
		{"fast", n.Models.Fast},
		{"deep", n.Models.Deep},
	}
	for _, model := range models {
		if !validModelID(model.id) {
			return fmt.Sprintf("models.%s is required", model.slot)
		}
		if n.Provider == store.ProviderBedrock && !bedrockModelAllowed(model.id) {
			return fmt.Sprintf("models.%s: on Bedrock use a model id that starts with anthropic. or global.anthropic. (no other inference profile, no ARN)", model.slot)
		}
	}
	if n.Budget.DailyUnits < 1000 || n.Budget.DailyUnits > 1000000 {
		return "budget.daily_units is out of range"
	}
	if n.Budget.TurnUnits < 1000 || n.Budget.TurnUnits > 200000 {
		return "budget.turn_units is out of range"
	}
	if !(n.Budget.MonthlyUSD >= 0 && n.Budget.MonthlyUSD <= 1000) {
		return "budget.monthly_usd is out of range"
	}
	if problem := checkAssistantFeatures(s.Features, n.Features); problem != "" {
		return problem
	}
	return checkAssistantPolicy(s, n)
}

const maxAssistantFeatureEntries = 100

// checkAssistantFeatures reads the lists as given (for their length) and the normalized ones (for their ids).
func checkAssistantFeatures(given, n store.AssistantFeatures) string {
	lists := []struct {
		name         string
		given, ids   []string
		known        func(string) bool
		unknownLabel string
	}{
		{"features.off", given.Off, n.Off, assistantproxy.KnownFeature, "a feature"},
		{"features.categories_off", given.CategoriesOff, n.CategoriesOff, assistantproxy.KnownCategory, "a tool category"},
		{"features.tools_off", given.ToolsOff, n.ToolsOff, assistantproxy.KnownTool, "a tool"},
	}
	for _, list := range lists {
		if len(list.given) > maxAssistantFeatureEntries {
			return list.name + ": at most 100 entries"
		}
		for _, id := range list.ids {
			if assistantproxy.IsWhoami(id) && list.name == "features.tools_off" {
				return list.name + ": whoami cannot be turned off"
			}
			if !list.known(id) {
				return fmt.Sprintf("%s: %q is not %s", list.name, id, list.unknownLabel)
			}
		}
	}
	return ""
}

// checkAssistantPolicy reads the label keys of s, before trimming, and the
// send values of n, which are trimmed and lower-cased.
func checkAssistantPolicy(s, n store.AssistantSettings) string {
	if len(s.Policy.Labels) > maxAssistantLabels {
		return "policy: at most 200 labels"
	}
	rawKeys := make([]string, 0, len(s.Policy.Labels))
	for key := range s.Policy.Labels {
		rawKeys = append(rawKeys, key)
	}
	sort.Strings(rawKeys)
	seen := make(map[string]bool, len(rawKeys))
	for _, raw := range rawKeys {
		key := strings.TrimSpace(raw)
		if seen[key] {
			return fmt.Sprintf(`policy: label "%s" appears twice`, key)
		}
		seen[key] = true
	}
	if !validSend(n.Policy.Default.Send) {
		return "policy: send must be bedrock_only, any or none"
	}
	keys := make([]string, 0, len(n.Policy.Labels))
	for key := range n.Policy.Labels {
		keys = append(keys, key)
	}
	sort.Strings(keys)
	for _, key := range keys {
		if !validSend(n.Policy.Labels[key].Send) {
			return "policy: send must be bedrock_only, any or none"
		}
		if !spec.ValidLabel(key) {
			return fmt.Sprintf(`policy: label "%s" is invalid`, key)
		}
	}
	return ""
}

func providerAllowed(provider string, allowFake bool, info assistantproxy.Info) bool {
	switch provider {
	case store.ProviderBedrock, store.ProviderAnthropic, store.ProviderOpenAI, store.ProviderGemini:
		return true
	case store.ProviderFake:
		return allowFake && info.AllowFake
	}
	return false
}

func validModelID(id string) bool {
	length := utf8.RuneCountInString(id)
	return length >= 1 && length <= 200 && !strings.ContainsFunc(id, unicode.IsSpace)
}

func validSend(send string) bool {
	return send == store.SendBedrockOnly || send == store.SendAny || send == store.SendNone
}
