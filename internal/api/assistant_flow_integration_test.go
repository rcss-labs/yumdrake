//go:build integration

package api

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/rcss-labs/yumdrake/internal/assistantproxy"
	"github.com/rcss-labs/yumdrake/internal/session"
	"github.com/rcss-labs/yumdrake/internal/store"
)

// flowClock is the server's clock in the flow tests; the test moves it.
type flowClock struct {
	mu sync.Mutex
	at time.Time
}

func (c *flowClock) Now() time.Time {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.at
}

func (c *flowClock) Advance(d time.Duration) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.at = c.at.Add(d)
}

// flowRead is one call the stand-in made to the orchestrator during a turn.
type flowRead struct {
	method, path string
	status       int
}

// flowStandIn plays the assistant service. Chat calls the orchestrator's own
// handler with the delegated token it was given, the way the real service
// calls the API, records what each call returned, then streams the frames
// its script returns. Only Chat is used by these tests.
type flowStandIn struct {
	assistantproxy.Client
	handler http.Handler
	script  func(read func(method, path string) int, e assistantproxy.Envelope) []string

	mu        sync.Mutex
	envelopes []assistantproxy.Envelope
	reads     []flowRead
}

func (s *flowStandIn) Chat(_ context.Context, e assistantproxy.Envelope) (io.ReadCloser, error) {
	s.mu.Lock()
	s.envelopes = append(s.envelopes, e)
	s.mu.Unlock()
	read := func(method, path string) int {
		req := httptest.NewRequest(method, path, nil)
		req.Header.Set("Authorization", "Bearer "+e.DelegatedToken)
		rec := httptest.NewRecorder()
		s.handler.ServeHTTP(rec, req)
		s.mu.Lock()
		s.reads = append(s.reads, flowRead{method: method, path: path, status: rec.Code})
		s.mu.Unlock()
		return rec.Code
	}
	return scriptedStream(s.script(read, e)...), nil
}

func (s *flowStandIn) recorded() ([]assistantproxy.Envelope, []flowRead) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return append([]assistantproxy.Envelope(nil), s.envelopes...), append([]flowRead(nil), s.reads...)
}

type flowFixture struct {
	*runFixture
	standIn *flowStandIn
	server  *httptest.Server
}

// newFlowFixture serves the chat route with the stand-in as the assistant and
// the given clock as the server's clock.
func newFlowFixture(t *testing.T, clock *flowClock, script func(read func(string, string) int, e assistantproxy.Envelope) []string) *flowFixture {
	t.Helper()
	f := newRunFixture(t)
	if err := store.SaveAssistantSettings(context.Background(), f.pool, chatSettings()); err != nil {
		t.Fatalf("SaveAssistantSettings: %v", err)
	}
	standIn := &flowStandIn{script: script}
	f.rebuild(func(d *Deps) {
		d.Assistant = standIn
		d.Now = clock.Now
		d.AssistantKeepAlive = time.Hour
	})
	standIn.handler = f.handler
	server := httptest.NewServer(f.handler)
	t.Cleanup(server.Close)
	return &flowFixture{runFixture: f, standIn: standIn, server: server}
}

// ask posts one explain_failure question about the run as the session's person
// and returns the events of the answer.
func (f *flowFixture) ask(sessionID string, runID int64) []sseEvent {
	f.t.Helper()
	raw, err := json.Marshal(map[string]any{"task": "explain_failure", "message": "why did it fail?",
		"context": map[string]any{"page": "run", "run_id": runID}})
	if err != nil {
		f.t.Fatalf("encode: %v", err)
	}
	req, err := http.NewRequestWithContext(context.Background(), http.MethodPost, f.server.URL+"/api/v1/assistant/chat", strings.NewReader(string(raw)))
	if err != nil {
		f.t.Fatalf("new request: %v", err)
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Origin", publicURL)
	req.Header.Set("Cookie", session.CookieName+"="+sessionID)
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		f.t.Fatalf("chat: %v", err)
	}
	defer func() { _ = resp.Body.Close() }()
	body, err := io.ReadAll(resp.Body)
	if err != nil {
		f.t.Fatalf("read answer: %v", err)
	}
	if resp.StatusCode != http.StatusOK {
		f.t.Fatalf("chat = %d %s, want 200", resp.StatusCode, body)
	}
	return parseChatEvents(string(body))
}

// listedTokenIDs decodes the "tokens" array of a token list answer.
func (f *flowFixture) listedTokenIDs(body map[string]any) map[float64]bool {
	f.t.Helper()
	tokens, ok := body["tokens"].([]any)
	if !ok {
		f.t.Fatalf("answer has no tokens array: %v", body)
	}
	ids := map[float64]bool{}
	for _, raw := range tokens {
		ids[raw.(map[string]any)["id"].(float64)] = true
	}
	return ids
}

// getWithSession is GET path as the session's person; it must answer 200.
func (f *flowFixture) getWithSession(sessionID, path string) map[string]any {
	f.t.Helper()
	req := httptest.NewRequest(http.MethodGet, path, nil)
	req.AddCookie(&http.Cookie{Name: session.CookieName, Value: sessionID})
	rec := httptest.NewRecorder()
	f.handler.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		f.t.Fatalf("GET %s = %d, want 200", path, rec.Code)
	}
	var body map[string]any
	if err := json.Unmarshal(rec.Body.Bytes(), &body); err != nil {
		f.t.Fatalf("decode %s: %v", path, err)
	}
	return body
}

func (f *flowFixture) auditRows(action string) []store.AuditEntry {
	f.t.Helper()
	entries, err := store.ListAudit(context.Background(), f.pool, store.AuditFilter{Limit: 200, Action: action})
	if err != nil {
		f.t.Fatalf("ListAudit: %v", err)
	}
	return entries
}

func (f *flowFixture) emailOf(userID int64) string {
	f.t.Helper()
	var email string
	if err := f.pool.QueryRow(context.Background(), `SELECT email FROM users WHERE id = $1`, userID).Scan(&email); err != nil {
		f.t.Fatalf("read email: %v", err)
	}
	return email
}

// cardIDOf is the id the orchestrator gave the first card event of the answer.
func cardIDOf(t *testing.T, events []sseEvent) string {
	t.Helper()
	for _, e := range events {
		if e.Name != "card" {
			continue
		}
		var card struct {
			ID string `json:"id"`
		}
		if err := json.Unmarshal([]byte(e.Data), &card); err != nil || card.ID == "" {
			t.Fatalf("card event %q has no id: %v", e.Data, err)
		}
		return card.ID
	}
	t.Fatalf("no card event in %v", chatNames(events))
	return ""
}

func TestOneTurnEndToEnd(t *testing.T) {
	clock := &flowClock{at: time.Now().UTC()}
	f := newFlowFixture(t, clock, func(read func(string, string) int, e assistantproxy.Envelope) []string {
		runPath := fmt.Sprintf("/api/v1/runs/%d", e.Context.RunID)
		read("GET", runPath)
		read("GET", runPath+"/log")
		read("POST", runPath+"/cancel")
		read("GET", "/api/v1/tokens")
		read("GET", "/api/v1/admin/users")
		return []string{
			frame2("text", `{"text":"The deploy of s2 failed."}`),
			frame2("usage", `{"in":900,"out":100}`),
			frame2("card", fmt.Sprintf(`{"kind":"rerun_failed","run_id":%d,"params":{},"reason":"s2 failed to deploy"}`, e.Context.RunID)),
			frame2("done", `{"reason":"stop"}`),
		}
	})
	failed := f.finishedRun("failed")
	personID, _ := f.person("reader",
		store.Grant{Action: "use_assistant"},
		store.Grant{Action: "view_logs", Label: "dev"},
		store.Grant{Action: "run", Label: "dev"})
	_, personalToken := f.newToken(personID)
	personSession := f.newSession(personID)

	events := f.ask(personSession, failed)
	if got, want := strings.Join(chatNames(events), ","), "text,usage,card,done"; got != want {
		t.Fatalf("answer events = %s, want %s", got, want)
	}

	envelopes, reads := f.standIn.recorded()
	if len(envelopes) != 1 {
		t.Fatalf("assistant calls = %d, want 1", len(envelopes))
	}
	runPath := fmt.Sprintf("/api/v1/runs/%d", failed)
	want := []flowRead{
		{"GET", runPath, http.StatusOK},
		{"GET", runPath + "/log", http.StatusOK},
		{"POST", runPath + "/cancel", http.StatusForbidden},
		{"GET", "/api/v1/tokens", http.StatusForbidden},
		{"GET", "/api/v1/admin/users", http.StatusForbidden},
	}
	if len(reads) != len(want) {
		t.Fatalf("stand-in calls = %+v, want %+v", reads, want)
	}
	for i := range want {
		if reads[i] != want[i] {
			t.Errorf("call %d = %+v, want %+v", i, reads[i], want[i])
		}
	}

	token := envelopes[0].DelegatedToken
	if code, _ := f.status(token, "GET", "/api/v1/me"); code != http.StatusUnauthorized {
		t.Errorf("token after the stream = %d, want 401", code)
	}
	asks := f.auditRows("assistant.ask")
	if len(asks) != 1 {
		t.Errorf("assistant.ask entries = %d, want 1", len(asks))
	}
	personEmail := f.emailOf(personID)
	reading := f.assistantReads()
	if len(reading) != 2 {
		t.Errorf("assistant.read entries = %d, want 2", len(reading))
	}
	for _, entry := range reading {
		if entry.Actor != personEmail {
			t.Errorf("assistant.read actor = %q, want the person %q", entry.Actor, personEmail)
		}
	}

	var assistantTokenID int64
	if err := f.pool.QueryRow(context.Background(), `SELECT id FROM api_tokens WHERE assistant_request_id = $1`, envelopes[0].RequestID).Scan(&assistantTokenID); err != nil {
		t.Fatalf("find the assistant token: %v", err)
	}
	personList := f.listedTokenIDs(f.getWithSession(personSession, "/api/v1/tokens"))
	if !personList[float64(personalToken.ID)] || personList[float64(assistantTokenID)] {
		t.Errorf("person's token list = %v, want their own token and not the assistant's", personList)
	}
	adminList := f.listedTokenIDs(f.getWithSession(f.newSession(f.admin.ID), "/api/v1/admin/tokens"))
	if !adminList[float64(personalToken.ID)] || adminList[float64(assistantTokenID)] {
		t.Errorf("admin's token list = %v, want the person's token and not the assistant's", adminList)
	}

	card := cardIDOf(t, events)
	code, got := f.sessionPost(personID, runPath+"/rerun-failed", card, map[string]any{})
	if code != http.StatusCreated {
		t.Fatalf("confirm the card = %d %v, want 201", code, got)
	}
	newRun := int64(got["id"].(float64))
	if via := f.viaOfRun(newRun); via != "assistant" {
		t.Errorf("confirmed run via = %q, want assistant", via)
	}
}

func TestExpiredTokenMidTurn(t *testing.T) {
	clock := &flowClock{at: time.Now().UTC()}
	f := newFlowFixture(t, clock, func(read func(string, string) int, e assistantproxy.Envelope) []string {
		runPath := fmt.Sprintf("/api/v1/runs/%d", e.Context.RunID)
		read("GET", runPath)
		clock.Advance(6 * time.Minute)
		read("GET", runPath)
		return []string{frame2("done", `{"reason":"stop"}`)}
	})
	failed := f.finishedRun("failed")
	personID, _ := f.person("reader", store.Grant{Action: "use_assistant"}, store.Grant{Action: "view_logs", Label: "dev"})

	f.ask(f.newSession(personID), failed)

	_, reads := f.standIn.recorded()
	if len(reads) != 2 {
		t.Fatalf("stand-in calls = %+v, want 2", reads)
	}
	if reads[0].status != http.StatusOK {
		t.Errorf("first read = %d, want 200", reads[0].status)
	}
	if reads[1].status != http.StatusUnauthorized {
		t.Errorf("read after six minutes = %d, want 401", reads[1].status)
	}
}
