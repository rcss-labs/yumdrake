//go:build integration

package api

import (
	"context"
	"encoding/json"
	"net/http"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/rcss-labs/yumdrake/internal/assistantproxy"
	"github.com/rcss-labs/yumdrake/internal/auth"
	"github.com/rcss-labs/yumdrake/internal/session"
	"github.com/rcss-labs/yumdrake/internal/store"
)

// paletteFake is the assistant service as the palette tests need it: the chat
// fake plus Palette, which answers with the test's script.
type paletteFake struct {
	*chatFake
	pmu      sync.Mutex
	answer   func(assistantproxy.PaletteRequest) (assistantproxy.PaletteResult, error)
	requests []assistantproxy.PaletteRequest
}

var _ assistantproxy.PaletteFiller = (*paletteFake)(nil)

func (p *paletteFake) Palette(_ context.Context, req assistantproxy.PaletteRequest) (assistantproxy.PaletteResult, error) {
	p.pmu.Lock()
	p.requests = append(p.requests, req)
	answer := p.answer
	p.pmu.Unlock()
	if answer == nil {
		return assistantproxy.PaletteResult{Outcome: assistantproxy.PaletteDone}, nil
	}
	return answer(req)
}

func (p *paletteFake) calls() int {
	p.pmu.Lock()
	defer p.pmu.Unlock()
	return len(p.requests)
}

func (p *paletteFake) request(i int) assistantproxy.PaletteRequest {
	p.pmu.Lock()
	defer p.pmu.Unlock()
	return p.requests[i]
}

func newPaletteFixture(t *testing.T, change func(*store.AssistantSettings)) (*chatFixture, *paletteFake) {
	t.Helper()
	fake := &paletteFake{chatFake: &chatFake{}}
	c := newChatFixture(t, change, func(d *Deps) { d.Assistant = fake })
	return c, fake
}

func (c *chatFixture) askPalette(sessionID, text string) (int, map[string]any) {
	c.t.Helper()
	raw, _ := json.Marshal(map[string]any{"text": text})
	req, err := http.NewRequest(http.MethodPost, c.server.URL+"/api/v1/assistant/palette", strings.NewReader(string(raw)))
	if err != nil {
		c.t.Fatal(err)
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Origin", publicURL)
	if sessionID != "" {
		req.Header.Set("Cookie", session.CookieName+"="+sessionID)
	}
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		c.t.Fatal(err)
	}
	defer func() { _ = resp.Body.Close() }()
	var body map[string]any
	_ = json.NewDecoder(resp.Body).Decode(&body)
	return resp.StatusCode, body
}

func environmentsOf(req assistantproxy.PaletteRequest, jobID string) []string {
	out := []string{}
	for _, job := range req.Jobs {
		if job.ID == jobID {
			for _, environment := range job.Environments {
				out = append(out, environment.Name)
			}
		}
	}
	return out
}

func TestPaletteFillsTheRunFormForAJobThePersonMayStart(t *testing.T) {
	c, fake := newPaletteFixture(t, nil)
	fake.answer = func(assistantproxy.PaletteRequest) (assistantproxy.PaletteResult, error) {
		return assistantproxy.PaletteResult{Outcome: assistantproxy.PaletteDone, UnitsIn: 100, UnitsOut: 20, Choices: []assistantproxy.PaletteChoice{{
			JobID: "release", Environment: devEnvironment, Confidence: 0.95,
			Selection: []assistantproxy.PaletteGroupChoice{{Group: "g", Version: "1.4.2", Services: []string{"s1", "nope"}}},
		}}}, nil
	}
	runs := c.count("SELECT count(*) FROM runs")
	status, body := c.askPalette(c.adminSession(), "  deploy release 1.4.2 to staging  ")
	if status != http.StatusOK || body["outcome"] != "fill" {
		t.Fatalf("status %d body %v", status, body)
	}
	matches := body["matches"].([]any)
	match := matches[0].(map[string]any)
	selection := match["selection"].([]any)[0].(map[string]any)
	if len(matches) != 1 || match["job_id"] != "release" || match["environment"] != devEnvironment || selection["version"] != "1.4.2" ||
		len(selection["services"].([]any)) != 1 || len(match["unresolved"].([]any)) != 1 {
		t.Fatalf("match %v", match)
	}
	req := fake.request(0)
	if req.Text != "deploy release 1.4.2 to staging" || req.Model != "fast-model" || req.MaxUnits != 60000 {
		t.Fatalf("request %+v", req)
	}
	row := c.request(req.RequestID)
	if row.Task != assistantproxy.TaskPaletteAsk || row.Outcome != store.OutcomeDone || row.EndedAt == nil || row.UnitsIn != 100 ||
		row.UnitsOut != 20 || row.CostMicros != store.AssistantCostMicros(100, 20, store.AssistantPrice{In: 1, Out: 5}) || row.UserID != c.admin.ID {
		t.Fatalf("row %+v", row)
	}
	var entries []store.AuditEntry
	for _, e := range c.auditEntries() {
		if e.Action == "assistant.palette" {
			entries = append(entries, e)
		}
	}
	if len(entries) != 1 || entries[0].TargetID != req.RequestID || strings.Contains(string(entries[0].Detail), "deploy release") {
		t.Fatalf("audit entries %+v", entries)
	}
	var detail map[string]any
	_ = json.Unmarshal(entries[0].Detail, &detail)
	if detail["candidates"] != float64(2) || detail["model"] != "fast-model" {
		t.Fatalf("detail %v", detail)
	}
	if got := c.count("SELECT count(*) FROM runs"); got != runs {
		t.Fatalf("runs %d, want %d: the palette must not start anything", got, runs)
	}
	if got := c.count("SELECT count(*) FROM api_tokens WHERE kind = 'assistant'"); got != 0 {
		t.Fatalf("a delegated token was minted")
	}
}

func TestPaletteNeverOffersAJobThePersonCannotStart(t *testing.T) {
	c, fake := newPaletteFixture(t, nil)
	_, devUser := c.userWithID("dev-runner",
		store.Grant{Action: string(auth.Run), Label: "dev"}, store.Grant{Action: string(auth.UseAssistant), Label: "dev"})
	_, viewer := c.userWithID("assistant-only", store.Grant{Action: string(auth.UseAssistant), Label: "dev"})
	fake.answer = func(assistantproxy.PaletteRequest) (assistantproxy.PaletteResult, error) {
		return assistantproxy.PaletteResult{Outcome: assistantproxy.PaletteDone, Choices: []assistantproxy.PaletteChoice{
			{JobID: "release", Environment: prodEnvironment, Confidence: 0.99},
			{JobID: "release", Environment: devEnvironment, Confidence: 0.6},
		}}, nil
	}
	status, body := c.askPalette(c.newSession(devUser), "release to prod")
	if status != http.StatusOK || body["outcome"] != "choose" {
		t.Fatalf("status %d body %v", status, body)
	}
	matches := body["matches"].([]any)
	if len(matches) != 1 || matches[0].(map[string]any)["environment"] != devEnvironment {
		t.Fatalf("matches %v", matches)
	}
	if got := environmentsOf(fake.request(0), "release"); len(got) != 1 || got[0] != devEnvironment {
		t.Fatalf("the assistant was shown environments %v", got)
	}
	if got := fake.request(0).Labels; len(got) != 1 || got[0] != "dev" {
		t.Fatalf("labels %v", got)
	}
	// A person who may run everywhere but let the assistant read only dev is offered dev only.
	_, runsEverywhere := c.userWithID("run-everywhere",
		store.Grant{Action: string(auth.Run)}, store.Grant{Action: string(auth.UseAssistant), Label: "dev"})
	if status, _ := c.askPalette(c.newSession(runsEverywhere), "release"); status != http.StatusOK {
		t.Fatalf("status %d", status)
	}
	if got := environmentsOf(fake.request(1), "release"); len(got) != 1 || got[0] != devEnvironment {
		t.Fatalf("without use_assistant on prod the assistant was shown environments %v", got)
	}
	// Without run anywhere there is nothing to offer, and the assistant is not asked.
	status, body = c.askPalette(c.newSession(viewer), "release")
	if status != http.StatusOK || body["outcome"] != "none" || fake.calls() != 2 {
		t.Fatalf("status %d body %v calls %d", status, body, fake.calls())
	}
}

func TestPaletteLeavesOutEnvironmentsThePolicyKeepsFromTheProvider(t *testing.T) {
	c, fake := newPaletteFixture(t, func(s *store.AssistantSettings) {
		s.Policy.Labels = map[string]store.LabelPolicy{"prod": {Send: store.SendNone}}
	})
	if status, _ := c.askPalette(c.adminSession(), "release"); status != http.StatusOK {
		t.Fatalf("status %d", status)
	}
	req := fake.request(0)
	if got := environmentsOf(req, "release"); len(got) != 1 || got[0] != devEnvironment || len(req.Labels) != 1 || req.Labels[0] != "dev" {
		t.Fatalf("environments %v labels %v", got, req.Labels)
	}
}

func TestPaletteHallucinatedJobIsNone(t *testing.T) {
	c, fake := newPaletteFixture(t, nil)
	fake.answer = func(assistantproxy.PaletteRequest) (assistantproxy.PaletteResult, error) {
		return assistantproxy.PaletteResult{Outcome: assistantproxy.PaletteDone, Choices: []assistantproxy.PaletteChoice{
			{JobID: "drop-database", Environment: devEnvironment, Confidence: 1}}}, nil
	}
	status, body := c.askPalette(c.adminSession(), "drop everything")
	if status != http.StatusOK || body["outcome"] != "none" || len(body["matches"].([]any)) != 0 || body["message"] == "" {
		t.Fatalf("status %d body %v", status, body)
	}
}

func TestPaletteWhenTheAssistantIsOffIs404(t *testing.T) {
	c, _ := newPaletteFixture(t, func(s *store.AssistantSettings) { s.Enabled = false })
	if status, _ := c.askPalette(c.adminSession(), "release"); status != http.StatusNotFound {
		t.Fatalf("disabled: status %d", status)
	}
	unset := newChatFixture(t, nil, func(d *Deps) { d.Assistant = nil })
	if status, _ := unset.askPalette(unset.adminSession(), "release"); status != http.StatusNotFound {
		t.Fatalf("not configured: status %d", status)
	}
	chatOnly := newChatFixture(t, nil, nil)
	if status, _ := chatOnly.askPalette(chatOnly.adminSession(), "release"); status != http.StatusNotFound {
		t.Fatalf("a service without palette: status %d", status)
	}
}

func TestPaletteBudgetSpentIs429(t *testing.T) {
	c, fake := newPaletteFixture(t, nil)
	c.ledger(c.admin.ID, 200000, 0, 0, time.Now())
	status, body := c.askPalette(c.adminSession(), "release")
	errorBody, _ := body["error"].(map[string]any)
	if status != http.StatusTooManyRequests || errorBody["code"] != "assistant_budget" || fake.calls() != 0 {
		t.Fatalf("status %d body %v", status, body)
	}
}

func TestPaletteNeedsABrowserSession(t *testing.T) {
	c, fake := newPaletteFixture(t, nil)
	raw, _ := json.Marshal(map[string]any{"text": "release"})
	req, _ := http.NewRequest(http.MethodPost, c.server.URL+"/api/v1/assistant/palette", strings.NewReader(string(raw)))
	req.Header.Set("Authorization", "Bearer "+c.adminToken)
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	_ = resp.Body.Close()
	if resp.StatusCode != http.StatusForbidden || fake.calls() != 0 {
		t.Fatalf("status %d calls %d", resp.StatusCode, fake.calls())
	}
}

func TestPaletteWithoutCandidatesDoesNotCallTheAssistant(t *testing.T) {
	c, fake := newPaletteFixture(t, func(s *store.AssistantSettings) {
		s.Policy.Default = store.LabelPolicy{Send: store.SendNone}
	})
	rows := c.count("SELECT count(*) FROM assistant_requests")
	status, body := c.askPalette(c.adminSession(), "release")
	if status != http.StatusOK || body["outcome"] != "none" || body["message"] != "There is no job you may start that the assistant may read." ||
		fake.calls() != 0 || c.count("SELECT count(*) FROM assistant_requests") != rows {
		t.Fatalf("status %d body %v calls %d", status, body, fake.calls())
	}
}

func TestPaletteAnswersWhenTheAssistantFailsOrRefuses(t *testing.T) {
	c, fake := newPaletteFixture(t, nil)
	fake.answer = func(assistantproxy.PaletteRequest) (assistantproxy.PaletteResult, error) {
		return assistantproxy.PaletteResult{Outcome: assistantproxy.PaletteLimitUnits, UnitsIn: 50}, nil
	}
	status, body := c.askPalette(c.adminSession(), "release")
	if status != http.StatusOK || body["outcome"] != "none" || body["message"] != paletteOverLimitMessage {
		t.Fatalf("limit: status %d body %v", status, body)
	}
	if row := c.request(fake.request(0).RequestID); row.Outcome != store.OutcomeBudget || row.UnitsIn != 50 {
		t.Fatalf("row %+v", row)
	}
	fake.answer = func(assistantproxy.PaletteRequest) (assistantproxy.PaletteResult, error) {
		return assistantproxy.PaletteResult{}, assistantproxy.ErrUnavailable
	}
	status, body = c.askPalette(c.adminSession(), "release")
	errorBody, _ := body["error"].(map[string]any)
	if status != http.StatusServiceUnavailable || errorBody["code"] != codeAssistantUnavailable {
		t.Fatalf("down: status %d body %v", status, body)
	}
	if row := c.request(fake.request(1).RequestID); row.Outcome != store.OutcomeError || row.EndedAt == nil {
		t.Fatalf("row %+v", row)
	}
}

func TestPaletteRefusedWhenItsSwitchIsOff(t *testing.T) {
	c, fake := newPaletteFixture(t, func(s *store.AssistantSettings) {
		s.Features.Off = []string{assistantproxy.TaskPaletteAsk}
	})
	status, body := c.askPalette(c.adminSession(), "release")
	errorBody, _ := body["error"].(map[string]any)
	if status != http.StatusForbidden || errorBody["code"] != "assistant_feature_off" || fake.calls() != 0 {
		t.Fatalf("status %d body %v calls %d", status, body, fake.calls())
	}
	if c.count("SELECT count(*) FROM assistant_requests") != 0 {
		t.Fatal("a refused palette question left a ledger row")
	}
}
