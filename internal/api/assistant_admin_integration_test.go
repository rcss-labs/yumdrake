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
	want := "models.fast: Bedrock runs in one region; use a foundation-model id that starts with anthropic. (no us., eu. or global. profile, no ARN)"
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
