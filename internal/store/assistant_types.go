package store

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"time"

	"github.com/jackc/pgx/v5"
)

const assistantSettingsKey = "assistant"

// What the assistant may do: explain what it reads, or also propose actions
// as cards the person confirms.
const (
	LevelExplain = "explain"
	LevelSuggest = "suggest"
)

// The provider the installation sends questions to. ProviderFake exists for
// demos and browser tests and is accepted only when the assistant allows it.
const (
	ProviderBedrock   = "bedrock"
	ProviderAnthropic = "anthropic"
	ProviderOpenAI    = "openai"
	ProviderGemini    = "gemini"
	ProviderFake      = "fake"
)

// What a label's policy lets the assistant send to the provider.
const (
	SendBedrockOnly = "bedrock_only"
	SendAny         = "any"
	SendNone        = "none"
)

// Kinds of card the assistant may propose.
const (
	CardRun         = "run"
	CardRerunFailed = "rerun_failed"
	CardCancel      = "cancel"
)

// How an assistant request ended (OutcomeOpen while it is still running).
const (
	OutcomeOpen      = "open"
	OutcomeDone      = "done"
	OutcomeError     = "error"
	OutcomeCancelled = "cancelled"
	OutcomeBudget    = "budget"
	OutcomeTimeout   = "timeout"
)

// AssistantRequest is one row of the usage ledger: one turn of one person.
type AssistantRequest struct {
	ID         string
	UserID     int64
	StartedAt  time.Time
	EndedAt    *time.Time
	Task       string
	Provider   string
	Model      string
	Context    json.RawMessage
	UnitsIn    int64
	UnitsOut   int64
	CostMicros int64
	Outcome    string
	// Priced is false while no price of the model was known when usage was booked: the cost is 0 until the price
	// refresh fills it in.
	Priced bool
}

// AssistantCard is an action the assistant proposed. JobID is job_sources.id.
// The person confirms it with their own session; UsedAt is set once they do.
type AssistantCard struct {
	ID        string
	RequestID string
	UserID    int64
	Kind      string
	RunID     *int64
	JobID     *int64
	Params    json.RawMessage
	CreatedAt time.Time
	UsedAt    *time.Time
}

// LabelPolicy says what may be sent to the provider for data of one label.
type LabelPolicy struct {
	Send   string `json:"send"`
	Redact bool   `json:"redact"`
}

// AssistantPolicy is the data policy by environment label. A label without an
// entry in Labels gets Default.
type AssistantPolicy struct {
	Default LabelPolicy            `json:"default"`
	Labels  map[string]LabelPolicy `json:"labels"`
}

// AssistantBedrockConfig is the Bedrock provider's setting: one region.
type AssistantBedrockConfig struct {
	Region string `json:"region"`
}

// AssistantKeyConfig is the setting of a provider that uses an API key: the
// name of the secret that holds it.
type AssistantKeyConfig struct {
	KeySecret string `json:"key_secret"`
}

// AssistantProviders holds the setting of each provider.
type AssistantProviders struct {
	Bedrock   AssistantBedrockConfig `json:"bedrock"`
	Anthropic AssistantKeyConfig     `json:"anthropic"`
	OpenAI    AssistantKeyConfig     `json:"openai"`
	Gemini    AssistantKeyConfig     `json:"gemini"`
}

// AssistantModels names the model of each slot: fast for summaries and chat,
// deep for root cause and jobs.
type AssistantModels struct {
	Fast string `json:"fast"`
	Deep string `json:"deep"`
}

// AssistantPrice is a model's price in USD per million tokens.
type AssistantPrice struct {
	In  float64 `json:"in"`
	Out float64 `json:"out"`
}

// AssistantPrices holds the price of each slot.
type AssistantPrices struct {
	Fast AssistantPrice `json:"fast"`
	Deep AssistantPrice `json:"deep"`
}

// AssistantBudget bounds the spend: dollars per month, units (tokens) per
// person per day and per answer.
type AssistantBudget struct {
	MonthlyUSD float64 `json:"monthly_usd"`
	DailyUnits int64   `json:"daily_units"`
	TurnUnits  int64   `json:"turn_units"`
}

// AssistantFeatures is what an administrator has switched off for everyone: assistant features (by id), tool
// categories (by id) and single tools (by name). Everything not listed is on. A category switch never touches
// ToolsOff, so switching a category back on restores the per-tool choices.
type AssistantFeatures struct {
	Off           []string `json:"off"`
	CategoriesOff []string `json:"categories_off"`
	ToolsOff      []string `json:"tools_off"`
}

// AssistantSettings is the administrator's setting of the assistant, stored in
// instance_settings under the key "assistant".
type AssistantSettings struct {
	Enabled   bool               `json:"enabled"`
	Level     string             `json:"level"`
	Provider  string             `json:"provider"`
	Providers AssistantProviders `json:"providers"`
	Models    AssistantModels    `json:"models"`
	Prices    AssistantPrices    `json:"prices"`
	Policy    AssistantPolicy    `json:"policy"`
	Budget    AssistantBudget    `json:"budget"`
	Features  AssistantFeatures  `json:"features"`
}

// DefaultAssistantSettings are in force until an administrator stores others:
// off, read and explain only, and the strictest data policy.
func DefaultAssistantSettings() AssistantSettings {
	return AssistantSettings{
		Level:    LevelExplain,
		Provider: ProviderBedrock,
		Policy: AssistantPolicy{
			Default: LabelPolicy{Send: SendBedrockOnly, Redact: true},
			Labels:  map[string]LabelPolicy{},
		},
		Budget: AssistantBudget{MonthlyUSD: 150, DailyUnits: 200000, TurnUnits: 60000},
		// The live AWS checks read application logs and ECS/Lambda state, so that tool category starts off
		// (assistantproxy.CategoryLiveAWS; a test keeps the two in step).
		Features: nonNilFeatures(AssistantFeatures{CategoriesOff: []string{"live_aws"}}),
	}
}

// LoadAssistantSettings returns the stored settings, or the defaults when none
// are stored. A stored document missing a field reads as that field's default.
func LoadAssistantSettings(ctx context.Context, db DBTX) (AssistantSettings, error) {
	var raw []byte
	err := db.QueryRow(ctx, "SELECT value FROM instance_settings WHERE key = $1", assistantSettingsKey).Scan(&raw)
	s := DefaultAssistantSettings()
	switch {
	case errors.Is(err, pgx.ErrNoRows):
		return s, nil
	case err != nil:
		return AssistantSettings{}, fmt.Errorf("load assistant settings: %w", err)
	}
	if err := json.Unmarshal(raw, &s); err != nil {
		return AssistantSettings{}, fmt.Errorf("load assistant settings: decode: %w", err)
	}
	if s.Policy.Labels == nil {
		s.Policy.Labels = map[string]LabelPolicy{}
	}
	s.Features = nonNilFeatures(s.Features)
	return s, nil
}

// SaveAssistantSettings stores or replaces the settings. Pass a transaction to
// write an audit entry atomically with the change. It does not validate.
func SaveAssistantSettings(ctx context.Context, db DBTX, s AssistantSettings) error {
	raw, err := json.Marshal(s)
	if err != nil {
		return fmt.Errorf("save assistant settings: %w", err)
	}
	if _, err := db.Exec(ctx, `INSERT INTO instance_settings (key, value) VALUES ($1, $2)
ON CONFLICT (key) DO UPDATE SET value = EXCLUDED.value, updated_at = now()`, assistantSettingsKey, raw); err != nil {
		return fmt.Errorf("save assistant settings: %w", err)
	}
	return nil
}

// nonNilFeatures makes every list a list, so the JSON of the settings never holds null.
func nonNilFeatures(f AssistantFeatures) AssistantFeatures {
	if f.Off == nil {
		f.Off = []string{}
	}
	if f.CategoriesOff == nil {
		f.CategoriesOff = []string{}
	}
	if f.ToolsOff == nil {
		f.ToolsOff = []string{}
	}
	return f
}
