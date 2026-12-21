package api

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"sort"
	"strings"

	"github.com/jackc/pgx/v5"

	"github.com/rcss-labs/yumdrake/internal/assistantproxy"
	"github.com/rcss-labs/yumdrake/internal/audit"
	"github.com/rcss-labs/yumdrake/internal/store"
)

const assistantUnreachableMessage = "The assistant is not reachable. Try again shortly."

// assistantAdminView is the answer of GET /api/v1/admin/assistant.
type assistantAdminView struct {
	Settings      store.AssistantSettings `json:"settings"`
	MonthUsedUSD  float64                 `json:"month_used_usd"`
	EnvKeys       []string                `json:"env_keys"`
	SecretsPrefix string                  `json:"secrets_prefix"`
	Labels        []string                `json:"labels"`
	// Prices is what the assistant's models cost: looked up from public price lists, never typed.
	Prices assistantPricesView `json:"prices"`
	Access assistantAccessView `json:"access"`
	// Catalogue is what can be switched off, so the web draws the switches from it.
	Catalogue assistantproxy.Catalogue `json:"catalogue"`
}

// assistantAccessView is who may use the assistant: the people (not disabled) and the groups that give them
// the right.
type assistantAccessView struct {
	GrantedPeople int64                  `json:"granted_people"`
	Groups        []assistantAccessGroup `json:"groups"`
}

type assistantAccessGroup struct {
	GroupID int64  `json:"group_id"`
	Name    string `json:"name"`
	Members int64  `json:"members"`
}

// assistantTestRequest is the body of POST /api/v1/admin/assistant/test.
type assistantTestRequest struct {
	Provider string            `json:"provider"`
	Model    string            `json:"model"`
	Config   map[string]string `json:"config"`
}

// requireAssistantAdmin answers 404 when the assistant is not configured, 403
// for a bearer token or for a caller who is not an administrator, and reports
// whether the handler may go on.
func (s *server) requireAssistantAdmin(w http.ResponseWriter, r *http.Request) bool {
	if !s.assistantConfigured(w) {
		return false
	}
	principal, ok := sessionOnly(w, r)
	if !ok {
		return false
	}
	if !principal.Admin {
		writeError(w, http.StatusForbidden, codeForbidden, "an administrator is required")
		return false
	}
	return true
}

func (s *server) getAssistantSettings(w http.ResponseWriter, r *http.Request) {
	if !s.requireAssistantAdmin(w, r) {
		return
	}
	ctx := r.Context()
	settings, err := store.LoadAssistantSettings(ctx, s.Pool)
	if err != nil {
		s.internalError(w, r, err)
		return
	}
	view := assistantAdminView{Settings: settings, EnvKeys: []string{}, Catalogue: assistantproxy.FeatureCatalogue}
	if info, err := s.Assistant.Info(ctx); err == nil {
		view.EnvKeys = nonNilStrings(info.EnvKeys)
		view.SecretsPrefix = info.SecretsPrefix
	}
	general, err := store.LoadGeneralSettings(ctx, s.Pool)
	if err != nil {
		s.internalError(w, r, err)
		return
	}
	start, err := monthStart(s.Now(), general.DefaultTimezone)
	if err != nil {
		s.internalError(w, r, err)
		return
	}
	costMicros, err := store.AssistantCostSince(ctx, s.Pool, start)
	if err != nil {
		s.internalError(w, r, err)
		return
	}
	view.MonthUsedUSD = float64(costMicros) / 1e6
	labels, err := s.assistantInventoryLabels(ctx)
	if err != nil {
		s.internalError(w, r, err)
		return
	}
	view.Labels = labels
	book, err := store.LoadAssistantPriceBook(ctx, s.Pool)
	if err != nil {
		s.internalError(w, r, err)
		return
	}
	view.Prices = newAssistantPricesView(book, settings, s.Now())
	granted, err := store.AssistantGrantedPeople(ctx, s.Pool)
	if err != nil {
		s.internalError(w, r, err)
		return
	}
	groups, err := store.AssistantAccessGroups(ctx, s.Pool)
	if err != nil {
		s.internalError(w, r, err)
		return
	}
	view.Access = assistantAccessView{GrantedPeople: granted, Groups: make([]assistantAccessGroup, 0, len(groups))}
	for _, group := range groups {
		view.Access.Groups = append(view.Access.Groups, assistantAccessGroup{GroupID: group.GroupID, Name: group.Name, Members: group.Members})
	}
	writeJSON(w, http.StatusOK, view)
}

// assistantInventoryLabels returns the distinct, sorted environment labels of
// the active inventory, empty labels skipped.
func (s *server) assistantInventoryLabels(ctx context.Context) ([]string, error) {
	view, _, _, _, err := s.inventoryView(ctx)
	if err != nil {
		return nil, err
	}
	seen := map[string]bool{}
	labels := []string{}
	for _, environment := range view.Environments {
		if environment.Label == "" || seen[environment.Label] {
			continue
		}
		seen[environment.Label] = true
		labels = append(labels, environment.Label)
	}
	sort.Strings(labels)
	return labels, nil
}

func (s *server) putAssistantSettings(w http.ResponseWriter, r *http.Request) {
	if !s.requireAssistantAdmin(w, r) {
		return
	}
	var raw store.AssistantSettings
	if !decodeBody(w, r, &raw) {
		return
	}
	info, err := s.Assistant.Info(r.Context())
	if err != nil {
		writeError(w, http.StatusServiceUnavailable, codeAssistantUnavailable, assistantUnreachableMessage)
		return
	}
	if problem := checkAssistantSettings(raw, info, s.AssistantAllowFake); problem != "" {
		invalid(w, problem)
		return
	}
	previous, err := store.LoadAssistantSettings(r.Context(), s.Pool)
	if err != nil {
		s.internalError(w, r, err)
		return
	}
	settings := normalizeAssistantSettings(raw)
	// Prices are looked up, not typed. The field stays in the stored document as an older version left it: the
	// refresh seeds the price book from it once, so cost keeps counting if the first lookup fails.
	settings.Prices = previous.Prices
	detail, err := assistantSettingsAuditDetail(settings)
	if err != nil {
		s.internalError(w, r, err)
		return
	}
	err = s.auditedWrite(r, func(ctx context.Context, tx pgx.Tx) (audit.Event, error) {
		if err := store.SaveAssistantSettings(ctx, tx, settings); err != nil {
			return audit.Event{}, err
		}
		return audit.Event{Action: "assistant.settings.update", TargetType: "settings", TargetID: "assistant", Detail: detail}, nil
	})
	if err != nil {
		s.internalError(w, r, err)
		return
	}
	s.refreshPricesAfterSave(r.Context(), previous, settings)
	writeJSON(w, http.StatusOK, settings)
}

// refreshPricesAfterSave looks the prices of the saved models up when the provider, the region or a model changed,
// or a model has no price yet, so the administrator sees them at once. A failure never fails the save: the price
// view says why a price is missing.
func (s *server) refreshPricesAfterSave(ctx context.Context, previous, saved store.AssistantSettings) {
	changed := previous.Provider != saved.Provider || previous.Models != saved.Models ||
		(saved.Provider == store.ProviderBedrock && previous.Providers.Bedrock.Region != saved.Providers.Bedrock.Region)
	if !changed {
		book, err := store.LoadAssistantPriceBook(ctx, s.Pool)
		if err != nil {
			s.Log.Error("load assistant prices failed", "error", err.Error())
			return
		}
		for _, slot := range []string{store.SlotFast, store.SlotDeep} {
			if entry, ok := book.Entry(saved, slot); !ok || entry.FetchedAt.IsZero() {
				changed = true
			}
		}
	}
	if !changed {
		return
	}
	if _, err := s.assistantRefresher().Refresh(context.WithoutCancel(ctx)); err != nil {
		s.Log.Error("assistant price refresh after a save failed", "error", err.Error())
	}
}

// assistantSettingsAuditDetail is the settings as the audit log keeps them:
// every key_secret key is renamed key_ref.
func assistantSettingsAuditDetail(settings store.AssistantSettings) (map[string]any, error) {
	raw, err := json.Marshal(settings)
	if err != nil {
		return nil, fmt.Errorf("encode assistant settings: %w", err)
	}
	var decoded any
	if err := json.Unmarshal(raw, &decoded); err != nil {
		return nil, fmt.Errorf("decode assistant settings: %w", err)
	}
	detail, ok := renameJSONKey(decoded, "key_secret", "key_ref").(map[string]any)
	if !ok {
		return nil, fmt.Errorf("assistant settings are not an object")
	}
	return detail, nil
}

func renameJSONKey(value any, from, to string) any {
	switch typed := value.(type) {
	case map[string]any:
		out := make(map[string]any, len(typed))
		for key, item := range typed {
			if key == from {
				key = to
			}
			out[key] = renameJSONKey(item, from, to)
		}
		return out
	case []any:
		for i := range typed {
			typed[i] = renameJSONKey(typed[i], from, to)
		}
		return typed
	default:
		return value
	}
}

func (s *server) testAssistantProvider(w http.ResponseWriter, r *http.Request) {
	if !s.requireAssistantAdmin(w, r) {
		return
	}
	var body assistantTestRequest
	if !decodeBody(w, r, &body) {
		return
	}
	info, err := s.Assistant.Info(r.Context())
	if err != nil {
		writeError(w, http.StatusServiceUnavailable, codeAssistantUnavailable, assistantUnreachableMessage)
		return
	}
	if problem := checkAssistantTestTarget(body.Provider, body.Model, body.Config["region"], s.AssistantAllowFake, info); problem != "" {
		invalid(w, problem)
		return
	}
	result, err := s.Assistant.Test(r.Context(), normalizeWord(body.Provider), strings.TrimSpace(body.Model), body.Config)
	if errors.Is(err, assistantproxy.ErrUnavailable) {
		writeError(w, http.StatusServiceUnavailable, codeAssistantUnavailable, assistantUnreachableMessage)
		return
	}
	if err != nil {
		s.internalError(w, r, err)
		return
	}
	writeJSON(w, http.StatusOK, result)
}

// checkAssistantTestTarget applies rules 2, 3 and 5 of checkAssistantSettings
// to the provider, region and model of one provider test. It returns "" or the
// first problem.
func checkAssistantTestTarget(provider, model, region string, allowFake bool, info assistantproxy.Info) string {
	provider = normalizeWord(provider)
	if !providerAllowed(provider, allowFake, info) {
		return "provider must be bedrock, anthropic, openai or gemini"
	}
	if provider == store.ProviderBedrock && !awsRegionPattern.MatchString(strings.TrimSpace(region)) {
		return "providers.bedrock.region is not an AWS region"
	}
	model = strings.TrimSpace(model)
	if !validModelID(model) {
		return "model is required"
	}
	if provider == store.ProviderBedrock && !bedrockModelAllowed(model) {
		return "model: on Bedrock use a model id that starts with anthropic. or global.anthropic. (no other inference profile, no ARN)"
	}
	return ""
}

// bedrockModelAllowed reports whether model is a Bedrock model id the assistant accepts: a plain foundation-model
// id (anthropic.<model>, served in the configured region) or its global inference profile
// (global.anthropic.<model>, which may be served from any commercial region; current Claude models are offered
// on Bedrock only through inference profiles). Other profiles and ARNs are refused. The assistant checks the
// same rule again before each call (assistant/internal/provider/bedrock).
func bedrockModelAllowed(model string) bool {
	return strings.HasPrefix(strings.TrimPrefix(model, "global."), "anthropic.")
}
