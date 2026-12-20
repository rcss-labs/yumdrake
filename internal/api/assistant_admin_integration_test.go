//go:build integration

package api

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"math"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/rcss-labs/yumdrake/internal/assistantproxy"
	"github.com/rcss-labs/yumdrake/internal/session"
	"github.com/rcss-labs/yumdrake/internal/store"
)

// fakeAssistantClient is the assistant service as the admin routes see it.
type fakeAssistantClient struct {
	info      assistantproxy.Info
	infoErr   error
	test      assistantproxy.TestResult
	testErr   error
	testCalls int

	// priceRows answers a price lookup for the models asked about, by model; a model not in it is not found.
	priceRows  map[string]assistantproxy.PriceRow
	pricesErr  error
	priceCalls []assistantproxy.PricesRequest
}

var _ assistantproxy.PriceLister = (*fakeAssistantClient)(nil)

func (f *fakeAssistantClient) Prices(_ context.Context, req assistantproxy.PricesRequest) (assistantproxy.PricesResult, error) {
	f.priceCalls = append(f.priceCalls, req)
	if f.pricesErr != nil {
		return assistantproxy.PricesResult{}, f.pricesErr
	}
	var res assistantproxy.PricesResult
	for _, model := range req.Models {
		row, ok := f.priceRows[model]
		if !ok {
			row = assistantproxy.PriceRow{Model: model, Source: assistantproxy.PriceSourceAWS, Error: "no price found for this model"}
		}
		res.Prices = append(res.Prices, row)
	}
	return res, nil
}

func (f *fakeAssistantClient) Chat(context.Context, assistantproxy.Envelope) (io.ReadCloser, error) {
	return nil, errors.New("fakeAssistantClient: Chat is not used by the admin routes")
}

func (f *fakeAssistantClient) Conversations(context.Context, int64) (json.RawMessage, error) {
	return nil, errors.New("fakeAssistantClient: Conversations is not used by the admin routes")
}

func (f *fakeAssistantClient) Conversation(context.Context, int64, string) (json.RawMessage, error) {
	return nil, errors.New("fakeAssistantClient: Conversation is not used by the admin routes")
}

func (f *fakeAssistantClient) DeleteConversation(context.Context, int64, string) error {
	return errors.New("fakeAssistantClient: DeleteConversation is not used by the admin routes")
}

func (f *fakeAssistantClient) DeleteUserConversations(context.Context, int64) error {
	return errors.New("fakeAssistantClient: DeleteUserConversations is not used by the admin routes")
}

func (f *fakeAssistantClient) Test(context.Context, string, string, map[string]string) (assistantproxy.TestResult, error) {
	f.testCalls++
	return f.test, f.testErr
}

func (f *fakeAssistantClient) Info(context.Context) (assistantproxy.Info, error) {
	return f.info, f.infoErr
}

// assistantAdminCall sends one request, authenticated by a bearer token or a
// browser session cookie, and returns the status and the raw body.
func assistantAdminCall(h *harness, method, path, bearer, sessionID string, body any) (int, []byte) {
	h.t.Helper()
	var reader *bytes.Reader
	if body != nil {
		raw, err := json.Marshal(body)
		if err != nil {
			h.t.Fatalf("encode body: %v", err)
		}
		reader = bytes.NewReader(raw)
	} else {
		reader = bytes.NewReader(nil)
	}
	req := httptest.NewRequest(method, path, reader)
	if bearer != "" {
		req.Header.Set("Authorization", "Bearer "+bearer)
	}
	if sessionID != "" {
		req.AddCookie(&http.Cookie{Name: session.CookieName, Value: sessionID})
		req.Header.Set("Origin", publicURL)
	}
	rec := httptest.NewRecorder()
	h.handler.ServeHTTP(rec, req)
	return rec.Code, rec.Body.Bytes()
}

func assistantErrorMessage(t *testing.T, raw []byte) string {
	t.Helper()
	var body struct {
		Error struct {
			Message string `json:"message"`
		} `json:"error"`
	}
	if err := json.Unmarshal(raw, &body); err != nil {
		t.Fatalf("decode error body %s: %v", raw, err)
	}
	return body.Error.Message
}

func TestAdminAssistantNeedsAnAdministrator(t *testing.T) {
	h := newHarness(t)
	h.rebuild(func(d *Deps) {
		d.Assistant = &fakeAssistantClient{info: assistantproxy.Info{SecretsPrefix: "yumdrake/assistant/"}}
	})
	operator := h.newUser("operator")
	h.grant(operator.ID, "manage_connections")
	operatorSession := h.newSession(operator.ID)
	adminToken, _ := h.newToken(h.admin.ID)
	testRequest := map[string]any{"provider": "bedrock", "model": "anthropic.claude-haiku-5-5",
		"config": map[string]string{"region": "eu-central-1"}}

	routes := []struct {
		method, path string
		body         any
	}{
		{http.MethodGet, "/api/v1/admin/assistant", nil},
		{http.MethodPut, "/api/v1/admin/assistant", validAssistantSettings()},
		{http.MethodPost, "/api/v1/admin/assistant/test", testRequest},
		{http.MethodPost, "/api/v1/admin/assistant/prices/refresh", nil},
	}
	for _, route := range routes {
		if code, _ := assistantAdminCall(h, route.method, route.path, "", operatorSession, route.body); code != http.StatusForbidden {
			t.Errorf("%s %s as a manage_connections holder: status %d, want 403", route.method, route.path, code)
		}
		if code, _ := assistantAdminCall(h, route.method, route.path, adminToken, "", route.body); code != http.StatusForbidden {
			t.Errorf("%s %s with a token: status %d, want 403", route.method, route.path, code)
		}
	}
}

func TestGetAssistantSettingsDefaults(t *testing.T) {
	h := newHarness(t)
	h.rebuild(func(d *Deps) {
		d.Assistant = &fakeAssistantClient{info: assistantproxy.Info{SecretsPrefix: "yumdrake/assistant/", EnvKeys: []string{"anthropic"}}}
	})
	err := store.InsertAssistantRequest(context.Background(), h.pool, store.AssistantRequest{
		ID: "11111111-1111-4111-8111-111111111111", UserID: h.admin.ID, StartedAt: time.Now(),
		Task: "chat", Provider: "bedrock", Model: "anthropic.claude-haiku-5-5",
		UnitsIn: 1000, UnitsOut: 200, CostMicros: 29600, Outcome: store.OutcomeDone,
	})
	if err != nil {
		t.Fatalf("InsertAssistantRequest: %v", err)
	}

	code, raw := assistantAdminCall(h, http.MethodGet, "/api/v1/admin/assistant", "", h.newSession(h.admin.ID), nil)
	if code != http.StatusOK {
		t.Fatalf("GET status %d: %s", code, raw)
	}
	var body struct {
		Settings     store.AssistantSettings `json:"settings"`
		MonthUsedUSD float64                 `json:"month_used_usd"`
		EnvKeys      []string                `json:"env_keys"`
		SecretsPref  string                  `json:"secrets_prefix"`
	}
	if err := json.Unmarshal(raw, &body); err != nil {
		t.Fatalf("decode %s: %v", raw, err)
	}
	if body.Settings.Provider != store.ProviderBedrock || body.Settings.Enabled {
		t.Errorf("settings = %+v, want the defaults", body.Settings)
	}
	if math.Abs(body.MonthUsedUSD-0.0296) > 1e-9 {
		t.Errorf("month_used_usd = %v, want 0.0296", body.MonthUsedUSD)
	}
	if len(body.EnvKeys) != 1 || body.EnvKeys[0] != "anthropic" || body.SecretsPref != "yumdrake/assistant/" {
		t.Errorf("env_keys %v, secrets_prefix %q", body.EnvKeys, body.SecretsPref)
	}
}

func TestPutAssistantSettings(t *testing.T) {
	h := newHarness(t)
	h.rebuild(func(d *Deps) {
		d.Assistant = &fakeAssistantClient{info: assistantproxy.Info{SecretsPrefix: "yumdrake/assistant/"}}
	})
	settings := validAssistantSettings()
	settings.Enabled = true
	code, raw := assistantAdminCall(h, http.MethodPut, "/api/v1/admin/assistant", "", h.newSession(h.admin.ID), settings)
	if code != http.StatusOK {
		t.Fatalf("PUT status %d: %s", code, raw)
	}
	stored, err := store.LoadAssistantSettings(context.Background(), h.pool)
	if err != nil {
		t.Fatalf("LoadAssistantSettings: %v", err)
	}
	if !stored.Enabled || stored.Models.Fast != "anthropic.claude-haiku-5-5" {
		t.Errorf("stored settings = %+v", stored)
	}

	var updates []store.AuditEntry
	for _, entry := range h.auditEntries() {
		if entry.Action == "assistant.settings.update" {
			updates = append(updates, entry)
		}
	}
	if len(updates) != 1 {
		t.Fatalf("%d assistant.settings.update entries, want 1", len(updates))
	}
	detail := strings.ToLower(string(updates[0].Detail))
	if !strings.Contains(detail, `"key_ref"`) || strings.Contains(detail, `"key_secret"`) {
		t.Errorf("audit detail %s: want key_ref and no key_secret", detail)
	}
	if strings.Contains(detail, "secret") || strings.Contains(detail, "token") {
		t.Errorf("audit detail %s names a secret or a token", detail)
	}
}

func TestPutRefusesInvalid(t *testing.T) {
	h := newHarness(t)
	h.rebuild(func(d *Deps) {
		d.Assistant = &fakeAssistantClient{info: assistantproxy.Info{SecretsPrefix: "yumdrake/assistant/"}}
	})
	settings := validAssistantSettings()
	settings.Enabled = true
	settings.Models.Fast = "us.anthropic.claude-haiku-5-5"
	code, raw := assistantAdminCall(h, http.MethodPut, "/api/v1/admin/assistant", "", h.newSession(h.admin.ID), settings)
	want := "models.fast: on Bedrock use a model id that starts with anthropic. or global.anthropic. (no other inference profile, no ARN)"
	if code != http.StatusBadRequest || assistantErrorMessage(t, raw) != want {
		t.Fatalf("PUT status %d, body %s; want 400 with %q", code, raw, want)
	}
	stored, err := store.LoadAssistantSettings(context.Background(), h.pool)
	if err != nil {
		t.Fatalf("LoadAssistantSettings: %v", err)
	}
	if stored.Enabled {
		t.Errorf("a refused change was stored: %+v", stored)
	}
	for _, entry := range h.auditEntries() {
		if entry.Action == "assistant.settings.update" {
			t.Errorf("a refused change left an audit entry: %+v", entry)
		}
	}
}

func TestPutWhenAssistantIsDown(t *testing.T) {
	h := newHarness(t)
	h.rebuild(func(d *Deps) {
		d.Assistant = &fakeAssistantClient{infoErr: fmt.Errorf("%w: down", assistantproxy.ErrUnavailable)}
	})
	code, raw := assistantAdminCall(h, http.MethodPut, "/api/v1/admin/assistant", "", h.newSession(h.admin.ID), validAssistantSettings())
	if code != http.StatusServiceUnavailable || !strings.Contains(string(raw), "assistant_unavailable") {
		t.Fatalf("PUT status %d, body %s; want 503 assistant_unavailable", code, raw)
	}
}

func TestAssistantTestRoute(t *testing.T) {
	h := newHarness(t)
	fake := &fakeAssistantClient{
		info: assistantproxy.Info{SecretsPrefix: "yumdrake/assistant/"},
		test: assistantproxy.TestResult{OK: true, Reply: "ready"},
	}
	h.rebuild(func(d *Deps) { d.Assistant = fake })
	session := h.newSession(h.admin.ID)

	code, raw := assistantAdminCall(h, http.MethodPost, "/api/v1/admin/assistant/test", "", session, map[string]any{
		"provider": "bedrock", "model": "anthropic.claude-haiku-5-5", "config": map[string]string{"region": "eu-central-1"},
	})
	var answer assistantproxy.TestResult
	if code != http.StatusOK || json.Unmarshal(raw, &answer) != nil || !answer.OK || answer.Reply != "ready" {
		t.Fatalf("test status %d, body %s; want 200 with ok and reply ready", code, raw)
	}

	before := fake.testCalls
	code, _ = assistantAdminCall(h, http.MethodPost, "/api/v1/admin/assistant/test", "", session, map[string]any{
		"provider": "bedrock", "model": "us.anthropic.claude-haiku-5-5", "config": map[string]string{"region": "eu-central-1"},
	})
	if code != http.StatusBadRequest {
		t.Errorf("geo-prefixed model: status %d, want 400", code)
	}
	if fake.testCalls != before {
		t.Errorf("the client was called for a refused model")
	}
}

// bedrockPrices is what the fake assistant knows of the two models validAssistantSettings names.
func bedrockPrices() map[string]assistantproxy.PriceRow {
	return map[string]assistantproxy.PriceRow{
		"anthropic.claude-haiku-5-5":  {Model: "anthropic.claude-haiku-5-5", In: 0.55, Out: 2.75, Source: assistantproxy.PriceSourceAWS, Rate: "regional", Found: true},
		"anthropic.claude-sonnet-5-5": {Model: "anthropic.claude-sonnet-5-5", In: 2.2, Out: 11, Source: assistantproxy.PriceSourceAWS, Rate: "regional", Found: true},
	}
}

type adminPricesBody struct {
	Prices struct {
		CheckedAt *time.Time `json:"checked_at"`
		Fast      struct {
			Model     string     `json:"model"`
			In        float64    `json:"in"`
			Out       float64    `json:"out"`
			Source    string     `json:"source"`
			Rate      string     `json:"rate"`
			State     string     `json:"state"`
			FetchedAt *time.Time `json:"fetched_at"`
			Error     string     `json:"error"`
		} `json:"fast"`
		Deep struct {
			Model string  `json:"model"`
			In    float64 `json:"in"`
			Out   float64 `json:"out"`
			State string  `json:"state"`
			Error string  `json:"error"`
		} `json:"deep"`
	} `json:"prices"`
}

func getAdminPrices(t *testing.T, h *harness) adminPricesBody {
	t.Helper()
	code, raw := assistantAdminCall(h, http.MethodGet, "/api/v1/admin/assistant", "", h.newSession(h.admin.ID), nil)
	if code != http.StatusOK {
		t.Fatalf("GET status %d: %s", code, raw)
	}
	var body adminPricesBody
	if err := json.Unmarshal(raw, &body); err != nil {
		t.Fatalf("decode %s: %v", raw, err)
	}
	return body
}

func TestGetAssistantSettingsHasAPricesBlockEvenBeforeAnyLookup(t *testing.T) {
	h := newHarness(t)
	h.rebuild(func(d *Deps) {
		d.Assistant = &fakeAssistantClient{info: assistantproxy.Info{SecretsPrefix: "yumdrake/assistant/"}}
	})
	body := getAdminPrices(t, h)
	if body.Prices.Fast.State != store.PriceStateMissing || body.Prices.Deep.State != store.PriceStateMissing || body.Prices.CheckedAt != nil {
		t.Fatalf("fresh install prices = %+v, want both slots missing and never checked", body.Prices)
	}
}

func TestRefreshPricesLooksTheCurrentModelsUpAndTheViewShowsThem(t *testing.T) {
	h := newHarness(t)
	fake := &fakeAssistantClient{info: assistantproxy.Info{SecretsPrefix: "yumdrake/assistant/"}, priceRows: bedrockPrices()}
	h.rebuild(func(d *Deps) { d.Assistant = fake })
	settings := validAssistantSettings()
	settings.Prices = store.AssistantPrices{} // an administrator no longer types them
	if err := store.SaveAssistantSettings(context.Background(), h.pool, settings); err != nil {
		t.Fatal(err)
	}

	code, raw := assistantAdminCall(h, http.MethodPost, "/api/v1/admin/assistant/prices/refresh", "", h.newSession(h.admin.ID), nil)
	if code != http.StatusOK {
		t.Fatalf("refresh status %d: %s", code, raw)
	}
	var refreshed adminPricesBody
	if err := json.Unmarshal([]byte(`{"prices":`+string(raw)+`}`), &refreshed); err != nil {
		t.Fatalf("decode %s: %v", raw, err)
	}
	if refreshed.Prices.Fast.In != 0.55 || refreshed.Prices.Deep.Out != 11 {
		t.Errorf("the refresh answered %s", raw)
	}

	body := getAdminPrices(t, h)
	fast := body.Prices.Fast
	if fast.Model != "anthropic.claude-haiku-5-5" || fast.In != 0.55 || fast.Out != 2.75 || fast.State != store.PriceStateLive ||
		fast.Source != "aws_price_list" || fast.Rate != "regional" || fast.FetchedAt == nil || body.Prices.CheckedAt == nil {
		t.Errorf("fast = %+v, checked %v", fast, body.Prices.CheckedAt)
	}
	if body.Prices.Deep.In != 2.2 || body.Prices.Deep.State != store.PriceStateLive {
		t.Errorf("deep = %+v", body.Prices.Deep)
	}
	if len(fake.priceCalls) != 1 || fake.priceCalls[0].ProviderConfig["region"] != "eu-central-1" {
		t.Errorf("lookups = %+v", fake.priceCalls)
	}
}

func TestPutThatChangesAModelLooksItsPriceUp(t *testing.T) {
	h := newHarness(t)
	fake := &fakeAssistantClient{info: assistantproxy.Info{SecretsPrefix: "yumdrake/assistant/"}, priceRows: bedrockPrices()}
	h.rebuild(func(d *Deps) { d.Assistant = fake })
	settings := validAssistantSettings()
	settings.Enabled = true
	if code, raw := assistantAdminCall(h, http.MethodPut, "/api/v1/admin/assistant", "", h.newSession(h.admin.ID), settings); code != http.StatusOK {
		t.Fatalf("PUT status %d: %s", code, raw)
	}
	if len(fake.priceCalls) != 1 {
		t.Fatalf("a save that sets the models did %d lookups, want 1", len(fake.priceCalls))
	}
	if got := getAdminPrices(t, h); got.Prices.Fast.In != 0.55 || got.Prices.Fast.State != store.PriceStateLive {
		t.Errorf("fast after the save = %+v", got.Prices.Fast)
	}

	// Changing only the budget does not look anything up again.
	settings.Budget.MonthlyUSD = 200
	if code, raw := assistantAdminCall(h, http.MethodPut, "/api/v1/admin/assistant", "", h.newSession(h.admin.ID), settings); code != http.StatusOK {
		t.Fatalf("PUT status %d: %s", code, raw)
	}
	if len(fake.priceCalls) != 1 {
		t.Errorf("a budget-only save did %d lookups in all, want still 1", len(fake.priceCalls))
	}

	// Changing a model does.
	fake.priceRows["anthropic.claude-sonnet-5-5"] = assistantproxy.PriceRow{Model: "anthropic.claude-sonnet-5-5", In: 2.5, Out: 12, Source: assistantproxy.PriceSourceAWS, Rate: "regional", Found: true}
	settings.Models.Deep = "anthropic.claude-sonnet-5-5"
	settings.Models.Fast = "anthropic.claude-sonnet-5-5"
	if code, raw := assistantAdminCall(h, http.MethodPut, "/api/v1/admin/assistant", "", h.newSession(h.admin.ID), settings); code != http.StatusOK {
		t.Fatalf("PUT status %d: %s", code, raw)
	}
	if len(fake.priceCalls) != 2 {
		t.Errorf("a model change did %d lookups in all, want 2", len(fake.priceCalls))
	}
	if got := getAdminPrices(t, h); got.Prices.Fast.In != 2.5 {
		t.Errorf("fast after the model change = %+v, want the new model's price", got.Prices.Fast)
	}
}

func TestPutStillSavesWhenThePriceLookupFails(t *testing.T) {
	h := newHarness(t)
	fake := &fakeAssistantClient{
		info:      assistantproxy.Info{SecretsPrefix: "yumdrake/assistant/"},
		pricesErr: fmt.Errorf("%w: down", assistantproxy.ErrUnavailable),
	}
	h.rebuild(func(d *Deps) { d.Assistant = fake })
	settings := validAssistantSettings()
	settings.Enabled = true
	settings.Prices = store.AssistantPrices{}
	settings.Budget.MonthlyUSD = 150 // a cap with no prices at all saves
	if code, raw := assistantAdminCall(h, http.MethodPut, "/api/v1/admin/assistant", "", h.newSession(h.admin.ID), settings); code != http.StatusOK {
		t.Fatalf("PUT status %d: %s", code, raw)
	}
	stored, err := store.LoadAssistantSettings(context.Background(), h.pool)
	if err != nil || !stored.Enabled || stored.Budget.MonthlyUSD != 150 {
		t.Fatalf("stored = %+v, %v", stored, err)
	}
	got := getAdminPrices(t, h)
	if got.Prices.Fast.State != store.PriceStateMissing || got.Prices.Fast.Error == "" {
		t.Errorf("fast = %+v, want missing with the reason", got.Prices.Fast)
	}
}

func TestPutKeepsTheLegacyTypedPricesTheNewPageNoLongerSends(t *testing.T) {
	h := newHarness(t)
	fake := &fakeAssistantClient{info: assistantproxy.Info{SecretsPrefix: "yumdrake/assistant/"}, pricesErr: assistantproxy.ErrNotFound}
	h.rebuild(func(d *Deps) { d.Assistant = fake })
	old := validAssistantSettings() // carries typed prices, as an older version stored them
	if err := store.SaveAssistantSettings(context.Background(), h.pool, old); err != nil {
		t.Fatal(err)
	}
	next := validAssistantSettings()
	next.Enabled = true
	next.Prices = store.AssistantPrices{}
	if code, raw := assistantAdminCall(h, http.MethodPut, "/api/v1/admin/assistant", "", h.newSession(h.admin.ID), next); code != http.StatusOK {
		t.Fatalf("PUT status %d: %s", code, raw)
	}
	// The lookup failed (an old assistant), yet the typed price seeded the book, so cost keeps counting.
	got := getAdminPrices(t, h)
	if got.Prices.Fast.In != 1 || got.Prices.Fast.Source != assistantproxy.PriceSourceManual {
		t.Errorf("fast = %+v, want the typed price seeded as manual", got.Prices.Fast)
	}
}
