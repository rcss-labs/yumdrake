//go:build integration

package api

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"reflect"
	"testing"
	"time"

	"github.com/rcss-labs/yumdrake/internal/assistantproxy"
	"github.com/rcss-labs/yumdrake/internal/store"
)

const (
	statusPath         = "/api/v1/assistant/status"
	statusRequestToday = "00000000-0000-4000-8000-000000000001"
	statusRequestOld   = "00000000-0000-4000-8000-000000000002"
)

// statusClient stands in for the assistant service; the status answer never calls it.
type statusClient struct{ assistantproxy.Client }

func (h *harness) withAssistant() {
	h.t.Helper()
	h.rebuild(func(d *Deps) { d.Assistant = statusClient{} })
}

func (h *harness) saveAssistant(change func(*store.AssistantSettings)) {
	h.t.Helper()
	settings := store.DefaultAssistantSettings()
	settings.Enabled = true
	change(&settings)
	if err := store.SaveAssistantSettings(context.Background(), h.pool, settings); err != nil {
		h.t.Fatalf("SaveAssistantSettings: %v", err)
	}
}

// grantOnLabel gives userID a new group holding the action, limited to the label.
func (h *harness) grantOnLabel(userID int64, action, label string) {
	h.t.Helper()
	ctx := context.Background()
	group, err := store.CreateGroup(ctx, h.pool, "g-"+uniqueEmail(h.t, action+label), false)
	if err != nil {
		h.t.Fatalf("CreateGroup: %v", err)
	}
	if err := store.SetManualMembership(ctx, h.pool, userID, group.ID, true); err != nil {
		h.t.Fatalf("SetManualMembership: %v", err)
	}
	if _, err := store.CreateGrant(ctx, h.pool, store.Grant{GroupID: group.ID, Action: action, Label: label}); err != nil {
		h.t.Fatalf("CreateGrant: %v", err)
	}
}

func (h *harness) ledgerRow(id string, userID int64, startedAt time.Time, unitsIn, unitsOut, costMicros int64) {
	h.t.Helper()
	endedAt := startedAt
	err := store.InsertAssistantRequest(context.Background(), h.pool, store.AssistantRequest{
		ID: id, UserID: userID, StartedAt: startedAt, EndedAt: &endedAt, Task: "ask",
		Provider: "bedrock", Model: "test-model", UnitsIn: unitsIn, UnitsOut: unitsOut,
		CostMicros: costMicros, Outcome: "done",
	})
	if err != nil {
		h.t.Fatalf("InsertAssistantRequest: %v", err)
	}
}

// statusBySession asks the status from a browser session and decodes the answer.
func (h *harness) statusBySession(sessionID string) map[string]any {
	h.t.Helper()
	rec := h.sessionSend(sessionID, http.MethodGet, statusPath, nil)
	return decodeStatus(h.t, rec)
}

func decodeStatus(t *testing.T, rec *httptest.ResponseRecorder) map[string]any {
	t.Helper()
	if rec.Code != http.StatusOK {
		t.Fatalf("GET %s = %d, want 200 (body %s)", statusPath, rec.Code, rec.Body.String())
	}
	var body map[string]any
	if err := json.Unmarshal(rec.Body.Bytes(), &body); err != nil {
		t.Fatalf("decode status: %v", err)
	}
	return body
}

func TestStatusWhenNotConfigured(t *testing.T) {
	h := newHarness(t)
	body := h.mustDo("GET", statusPath, nil, http.StatusOK)
	want := map[string]any{
		"available": false, "enabled": false, "may_use": false, "level": "",
		"provider": "", "models": map[string]any{"fast": "", "deep": ""},
		"day_used": float64(0), "day_cap": float64(0), "month_exhausted": false,
		"day_resets_at": "", "month_resets_at": "", "features_off": []any{},
	}
	if !reflect.DeepEqual(body, want) {
		t.Fatalf("status = %v, want %v", body, want)
	}
}

func TestStatusFields(t *testing.T) {
	h := newHarness(t)
	h.withAssistant()
	h.saveAssistant(func(*store.AssistantSettings) {})
	alice := h.newUser("alice")
	h.grantOnLabel(alice.ID, "use_assistant", "dev")
	now := time.Now().UTC()
	today, err := dayStart(now, "UTC")
	if err != nil {
		t.Fatalf("dayStart: %v", err)
	}
	h.ledgerRow(statusRequestToday, alice.ID, now, 1000, 200, 0)
	h.ledgerRow(statusRequestOld, alice.ID, today.Add(-time.Hour), 400, 100, 0)

	body := h.statusBySession(h.newSession(alice.ID))
	if body["available"] != true || body["enabled"] != true {
		t.Fatalf("available and enabled = %v, %v; want true, true", body["available"], body["enabled"])
	}
	if body["may_use"] != true {
		t.Fatalf("may_use = %v, want true", body["may_use"])
	}
	if body["day_used"] != float64(1200) {
		t.Fatalf("day_used = %v, want 1200", body["day_used"])
	}
	if body["day_cap"] != float64(200000) {
		t.Fatalf("day_cap = %v, want 200000", body["day_cap"])
	}
}

func TestStatusMayUseIsFalseForATokenAndWithoutTheGrant(t *testing.T) {
	h := newHarness(t)
	h.withAssistant()
	h.saveAssistant(func(*store.AssistantSettings) {})

	code, raw := h.doRaw(http.MethodGet, statusPath, h.adminToken, nil)
	var fromToken map[string]any
	if err := json.Unmarshal(raw, &fromToken); err != nil || code != http.StatusOK {
		t.Fatalf("token status = %d %s, want 200", code, raw)
	}
	if fromToken["available"] != true || fromToken["may_use"] != false {
		t.Fatalf("token status available, may_use = %v, %v; want true, false", fromToken["available"], fromToken["may_use"])
	}

	bob := h.newUser("bob")
	body := h.statusBySession(h.newSession(bob.ID))
	if body["may_use"] != false {
		t.Fatalf("session without the grant: may_use = %v, want false", body["may_use"])
	}
}

func TestStatusMonthExhausted(t *testing.T) {
	h := newHarness(t)
	h.withAssistant()
	h.saveAssistant(func(s *store.AssistantSettings) {
		s.Prices = store.AssistantPrices{
			Fast: store.AssistantPrice{In: 1, Out: 5},
			Deep: store.AssistantPrice{In: 3, Out: 15},
		}
		s.Budget.MonthlyUSD = 1
	})
	alice := h.newUser("alice")
	h.grantOnLabel(alice.ID, "use_assistant", "dev")
	h.ledgerRow(statusRequestToday, alice.ID, time.Now(), 10, 10, 1000000)

	body := h.statusBySession(h.newSession(alice.ID))
	if body["month_exhausted"] != true {
		t.Fatalf("month_exhausted = %v, want true", body["month_exhausted"])
	}
}

func TestAssistantRoutesAre404WhenNotConfigured(t *testing.T) {
	h := newHarness(t)
	routes := []struct{ method, path string }{
		{http.MethodPost, "/api/v1/assistant/chat"},
		{http.MethodGet, "/api/v1/assistant/conversations"},
		{http.MethodGet, "/api/v1/assistant/conversations/00000000-0000-4000-8000-000000000001"},
		{http.MethodDelete, "/api/v1/assistant/conversations/00000000-0000-4000-8000-000000000001"},
		{http.MethodGet, "/api/v1/admin/assistant"},
		{http.MethodPut, "/api/v1/admin/assistant"},
		{http.MethodPost, "/api/v1/admin/assistant/test"},
		{http.MethodPost, "/api/v1/admin/assistant/prices/refresh"},
		{http.MethodGet, "/api/v1/admin/assistant/changes"},
	}
	for _, route := range routes {
		if code, _ := h.do(route.method, route.path, nil); code != http.StatusNotFound {
			t.Errorf("%s %s = %d, want 404", route.method, route.path, code)
		}
	}
	h.mustDo(http.MethodGet, statusPath, nil, http.StatusOK)
}

// The reset times are the next local midnight and the first of next month in the installation's zone, with the
// zone's offset, so the web never has to guess a zone.
func TestStatusResetTimesAreInTheInstallationZone(t *testing.T) {
	h := newHarness(t)
	h.withAssistant()
	h.saveAssistant(func(*store.AssistantSettings) {})
	general := store.DefaultGeneralSettings()
	general.DefaultTimezone = "Asia/Tokyo"
	if err := store.SaveGeneralSettings(context.Background(), h.pool, general); err != nil {
		t.Fatalf("SaveGeneralSettings: %v", err)
	}
	alice := h.newUser("alice")
	h.grantOnLabel(alice.ID, "use_assistant", "dev")

	body := h.statusBySession(h.newSession(alice.ID))
	tokyo, _ := time.LoadLocation("Asia/Tokyo")
	local := time.Now().In(tokyo)
	wantDay := time.Date(local.Year(), local.Month(), local.Day()+1, 0, 0, 0, 0, tokyo)
	wantMonth := time.Date(local.Year(), local.Month()+1, 1, 0, 0, 0, 0, tokyo)
	for field, want := range map[string]time.Time{"day_resets_at": wantDay, "month_resets_at": wantMonth} {
		raw, _ := body[field].(string)
		got, err := time.Parse(time.RFC3339, raw)
		if err != nil {
			t.Fatalf("%s = %q, want an RFC 3339 time: %v", field, raw, err)
		}
		if !got.Equal(want) {
			t.Errorf("%s = %s, want %s", field, got, want)
		}
		if _, offset := got.Zone(); offset != 9*3600 {
			t.Errorf("%s = %q carries offset %d, want +09:00", field, raw, offset)
		}
	}
}

// features_off is always a list; it names the features an administrator switched off and those stopped
// because a tool they need is off.
func TestStatusListsFeaturesOffAndStopped(t *testing.T) {
	h := newHarness(t)
	h.withAssistant()
	h.saveAssistant(func(*store.AssistantSettings) {})
	alice := h.newUser("alice")
	h.grantOnLabel(alice.ID, "use_assistant", "dev")
	session := h.newSession(alice.ID)

	// Live AWS checks start off, so check_deploy, which needs their tools, is stopped.
	if got := h.statusBySession(session)["features_off"]; !reflect.DeepEqual(got, []any{"check_deploy"}) {
		t.Fatalf("features_off = %#v, want only check_deploy", got)
	}
	h.saveAssistant(func(s *store.AssistantSettings) {
		s.Features.CategoriesOff = nil
	})
	if got := h.statusBySession(session)["features_off"]; !reflect.DeepEqual(got, []any{}) {
		t.Fatalf("features_off = %#v, want an empty list", got)
	}
	h.saveAssistant(func(s *store.AssistantSettings) {
		s.Features.CategoriesOff = nil
		s.Features.Off = []string{"explain_sync"}
		s.Features.ToolsOff = []string{"get_plan"}
	})
	got := h.statusBySession(session)["features_off"]
	if want := []any{"explain_sync", "plan_summary"}; !reflect.DeepEqual(got, want) {
		t.Fatalf("features_off = %#v, want %#v", got, want)
	}
}
