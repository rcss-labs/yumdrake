//go:build integration

package api

import (
	"context"
	"encoding/json"
	"net/http"
	"testing"
	"time"

	"github.com/rcss-labs/yumdrake/internal/assistantproxy"
	"github.com/rcss-labs/yumdrake/internal/store"
)

func TestAssistantAdminViewListsWhoMayUseIt(t *testing.T) {
	h := newHarness(t)
	h.rebuild(func(d *Deps) {
		d.Assistant = &fakeAssistantClient{info: assistantproxy.Info{SecretsPrefix: "yumdrake/assistant/"}}
	})
	ctx := context.Background()
	group, err := store.CreateGroup(ctx, h.pool, "g-"+uniqueEmail(t, "access"), false)
	if err != nil {
		t.Fatalf("CreateGroup: %v", err)
	}
	if _, err := store.CreateGrant(ctx, h.pool, store.Grant{GroupID: group.ID, Action: "use_assistant"}); err != nil {
		t.Fatalf("CreateGrant: %v", err)
	}
	active, gone := h.newUser("active"), h.newUser("gone")
	for _, user := range []store.User{active, gone} {
		if err := store.SetManualMembership(ctx, h.pool, user.ID, group.ID, true); err != nil {
			t.Fatalf("SetManualMembership: %v", err)
		}
	}
	if err := store.SetDisabled(ctx, h.pool, gone.ID, true); err != nil {
		t.Fatalf("SetDisabled: %v", err)
	}
	other, err := store.CreateGroup(ctx, h.pool, "g-"+uniqueEmail(t, "nogrant"), false)
	if err != nil {
		t.Fatalf("CreateGroup: %v", err)
	}

	code, raw := assistantAdminCall(h, http.MethodGet, "/api/v1/admin/assistant", "", h.newSession(h.admin.ID), nil)
	if code != http.StatusOK {
		t.Fatalf("GET status %d: %s", code, raw)
	}
	var body struct {
		Access struct {
			GrantedPeople int64 `json:"granted_people"`
			Groups        []struct {
				GroupID int64  `json:"group_id"`
				Name    string `json:"name"`
				Members int64  `json:"members"`
			} `json:"groups"`
		} `json:"access"`
	}
	if err := json.Unmarshal(raw, &body); err != nil {
		t.Fatalf("decode %s: %v", raw, err)
	}
	var found bool
	for _, g := range body.Access.Groups {
		if g.GroupID == other.ID {
			t.Errorf("a group without the grant is listed: %+v", g)
		}
		if g.GroupID == group.ID {
			found = true
			if g.Name != group.Name || g.Members != 1 {
				t.Errorf("group = %+v, want %q with 1 member (the disabled one is not counted)", g, group.Name)
			}
		}
	}
	if !found {
		t.Errorf("groups = %+v, want the granted group", body.Access.Groups)
	}
	if body.Access.GrantedPeople < 1 {
		t.Errorf("granted_people = %d, want at least 1", body.Access.GrantedPeople)
	}
}

func TestAssistantSettingsChanges(t *testing.T) {
	h := newHarness(t)
	h.rebuild(func(d *Deps) {
		d.Assistant = &fakeAssistantClient{info: assistantproxy.Info{SecretsPrefix: "yumdrake/assistant/"}}
	})
	session := h.newSession(h.admin.ID)
	const path = "/api/v1/admin/assistant"

	type changesBody struct {
		Items []struct {
			At      time.Time `json:"at"`
			Actor   string    `json:"actor"`
			Changes []struct {
				Field string `json:"field"`
				From  string `json:"from"`
				To    string `json:"to"`
			} `json:"changes"`
		} `json:"items"`
	}
	get := func() changesBody {
		t.Helper()
		code, raw := assistantAdminCall(h, http.MethodGet, path+"/changes?limit=5", "", session, nil)
		if code != http.StatusOK {
			t.Fatalf("GET changes status %d: %s", code, raw)
		}
		var body changesBody
		if err := json.Unmarshal(raw, &body); err != nil {
			t.Fatalf("decode %s: %v", raw, err)
		}
		return body
	}
	if body := get(); body.Items == nil || len(body.Items) != 0 {
		t.Fatalf("items = %v, want an empty list before any save", body.Items)
	}

	settings := validAssistantSettings()
	for _, step := range []func(*store.AssistantSettings){
		func(*store.AssistantSettings) {},
		func(s *store.AssistantSettings) { s.Models.Deep = "anthropic.claude-opus-5-5" },
		func(s *store.AssistantSettings) { s.Budget.MonthlyUSD = 40 },
	} {
		step(&settings)
		if code, raw := assistantAdminCall(h, http.MethodPut, path, "", session, settings); code != http.StatusOK {
			t.Fatalf("PUT status %d: %s", code, raw)
		}
	}
	items := get().Items
	if len(items) != 2 {
		t.Fatalf("items = %+v, want the two saves that changed something (the first has nothing to compare with)", items)
	}
	if c := items[0].Changes; len(c) != 1 || c[0].Field != "budget.monthly_usd" || c[0].From != "150" || c[0].To != "40" {
		t.Errorf("newest changes = %+v, want the monthly cap 150 -> 40", c)
	}
	if c := items[1].Changes; len(c) != 1 || c[0].Field != "models.deep" || c[0].To != "anthropic.claude-opus-5-5" {
		t.Errorf("older changes = %+v, want the deep model", c)
	}
	if items[0].Actor == "" || items[0].At.IsZero() {
		t.Errorf("item = %+v, want an actor and a time", items[0])
	}

	operator := h.newUser("operator")
	h.grant(operator.ID, "manage_connections")
	token, _ := h.newToken(h.admin.ID)
	for name, call := range map[string]func() int{
		"operator": func() int {
			c, _ := assistantAdminCall(h, http.MethodGet, path+"/changes", "", h.newSession(operator.ID), nil)
			return c
		},
		"token": func() int { c, _ := assistantAdminCall(h, http.MethodGet, path+"/changes", token, "", nil); return c },
	} {
		if code := call(); code != http.StatusForbidden {
			t.Errorf("changes as %s = %d, want 403", name, code)
		}
	}
}

func TestAssistantUsageViewCarriesTheLongestAnswerAndTheEstimate(t *testing.T) {
	h := newHarness(t)
	session := h.usageAdmin()
	alice := h.newUser("alice")
	now := time.Now()
	h.seedUsage(
		usageSeed{userID: alice.ID, at: now, task: "ask", outcome: "done", in: 100_000, out: 40_000, cost: 2_000_000},
		usageSeed{userID: alice.ID, at: now, task: "explain_failure", outcome: "done", in: 10, out: 10, cost: 500_000},
	)
	// A past period still reports the estimate of the current month.
	for _, path := range []string{"/usage", "/usage?period=last_month"} {
		rec, body := h.usageGet(session, path)
		if rec.Code != http.StatusOK {
			t.Fatalf("GET %s = %d %s", path, rec.Code, rec.Body.String())
		}
		estimate, _ := body["estimate"].(map[string]any)
		slots, _ := estimate["slots"].([]any)
		if len(slots) != 2 || estimate["total_usd"].(float64) < 2.5 {
			t.Errorf("GET %s: estimate = %v, want two slots and at least $2.5", path, estimate)
		}
	}
	_, body := h.usageGet(session, "/usage")
	totals, _ := body["totals"].(map[string]any)
	if got, _ := totals["max_units_answer"].(float64); got < 140_000 {
		t.Errorf("max_units_answer = %v, want at least 140000", totals["max_units_answer"])
	}
}

func TestAssistantAdminViewServesTheCatalogue(t *testing.T) {
	h := newHarness(t)
	h.rebuild(func(d *Deps) {
		d.Assistant = &fakeAssistantClient{info: assistantproxy.Info{SecretsPrefix: "yumdrake/assistant/"}}
	})
	rec := h.sessionSend(h.newSession(h.admin.ID), http.MethodGet, "/api/v1/admin/assistant", nil)
	if rec.Code != http.StatusOK {
		t.Fatalf("status %d: %s", rec.Code, rec.Body.String())
	}
	var body struct {
		Catalogue json.RawMessage `json:"catalogue"`
		Settings  struct {
			Features json.RawMessage `json:"features"`
		} `json:"settings"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &body); err != nil {
		t.Fatal(err)
	}
	want, _ := json.Marshal(assistantproxy.FeatureCatalogue)
	if string(body.Catalogue) != string(want) {
		t.Fatalf("catalogue = %s, want %s", body.Catalogue, want)
	}
	if string(body.Settings.Features) != `{"off":[],"categories_off":["live_aws"],"tools_off":[]}` { // live_aws starts off
		t.Fatalf("features = %s", body.Settings.Features)
	}
}
