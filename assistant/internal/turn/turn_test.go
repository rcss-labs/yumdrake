package turn

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"log/slog"
	"net/url"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/rcss-labs/yumdrake/assistant/internal/convo"
	"github.com/rcss-labs/yumdrake/assistant/internal/provider"
	"github.com/rcss-labs/yumdrake/assistant/internal/redact"
	"github.com/rcss-labs/yumdrake/assistant/internal/tools"
	"github.com/rcss-labs/yumdrake/assistant/internal/wire"
)

const (
	testHost  = "db-prod-3.internal.example.com"
	testToken = "ymd_marker0123456789abcdefghijklmnopqrstuvwxyzABCDEFG"
)

// memStore is an in-memory convo.Store that filters by user as the real one does.
type memStore struct {
	mu       sync.Mutex
	convs    map[string]convo.Conversation
	messages map[string][]convo.Message
	entries  map[string][]redact.Entry
	appends  int
}

func newMemStore() *memStore {
	return &memStore{convs: map[string]convo.Conversation{}, messages: map[string][]convo.Message{}, entries: map[string][]redact.Entry{}}
}

func (s *memStore) Create(_ context.Context, c convo.Conversation) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.convs[c.ID] = c
	return nil
}

func (s *memStore) Get(_ context.Context, userID int64, id string) (convo.Conversation, []convo.Message, []redact.Entry, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	c, ok := s.convs[id]
	if !ok || c.UserID != userID {
		return convo.Conversation{}, nil, nil, convo.ErrNotFound
	}
	return c, append([]convo.Message(nil), s.messages[id]...), append([]redact.Entry(nil), s.entries[id]...), nil
}

func (s *memStore) List(context.Context, int64, int) ([]convo.Conversation, error) { return nil, nil }

func (s *memStore) Append(_ context.Context, userID int64, id string, msgs []convo.Message, entries []redact.Entry, labels []string, _ time.Time) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if c, ok := s.convs[id]; !ok || c.UserID != userID {
		return convo.ErrNotFound
	}
	s.appends++
	c := s.convs[id]
	c.Labels = unionLabels(c.Labels, labels)
	s.convs[id] = c
	for _, m := range msgs {
		m.Seq = len(s.messages[id]) + 1
		s.messages[id] = append(s.messages[id], m)
	}
	have := map[string]bool{}
	for _, e := range s.entries[id] {
		have[e.Placeholder] = true
	}
	for _, e := range entries {
		if !have[e.Placeholder] {
			s.entries[id] = append(s.entries[id], e)
		}
	}
	return nil
}

func unionLabels(a, b []string) []string {
	seen := map[string]bool{}
	var out []string
	for _, l := range append(append([]string(nil), a...), b...) {
		if !seen[l] {
			seen[l] = true
			out = append(out, l)
		}
	}
	return out
}

func (s *memStore) FindPlanSummary(_ context.Context, userID int64, runID int64, manifestID string) (string, bool, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	for id, c := range s.convs {
		if c.UserID != userID || c.Task != "plan_summary" {
			continue
		}
		var ctx struct {
			RunID      int64  `json:"run_id"`
			ManifestID string `json:"manifest_id"`
		}
		if json.Unmarshal(c.Context, &ctx) == nil && ctx.RunID == runID && ctx.ManifestID == manifestID {
			return id, true, nil
		}
	}
	return "", false, nil
}

func (s *memStore) Delete(context.Context, int64, string) error               { return nil }
func (s *memStore) DeleteUser(context.Context, int64) (int64, error)          { return 0, nil }
func (s *memStore) DeleteOlderThan(context.Context, time.Time) (int64, error) { return 0, nil }

// everything is every stored byte of the store, for "nowhere in the store" checks.
func (s *memStore) everything() string {
	s.mu.Lock()
	defer s.mu.Unlock()
	var out strings.Builder
	for id, c := range s.convs {
		raw, _ := json.Marshal(c)
		out.Write(raw)
		for _, m := range s.messages[id] {
			out.WriteString(m.Role + string(m.Content))
		}
		raw, _ = json.Marshal(s.entries[id])
		out.Write(raw)
	}
	return out.String()
}

func (s *memStore) onlyConversation(t *testing.T) (convo.Conversation, []convo.Message, []redact.Entry) {
	t.Helper()
	if len(s.convs) != 1 {
		t.Fatalf("want one conversation, have %d", len(s.convs))
	}
	for id, c := range s.convs {
		return c, s.messages[id], s.entries[id]
	}
	return convo.Conversation{}, nil, nil
}

// fakeAPI answers reads from handlers by path.
type fakeAPI struct {
	mu       sync.Mutex
	handlers map[string]func() (string, error)
	paths    []string
}

func (f *fakeAPI) Get(_ context.Context, path string, _ url.Values, into any) error {
	f.mu.Lock()
	f.paths = append(f.paths, path)
	handler := f.handlers[path]
	f.mu.Unlock()
	if handler == nil {
		return &tools.APIError{Status: 404, Code: "not_found", Message: "no such path"}
	}
	body, err := handler()
	if err != nil {
		return err
	}
	return json.Unmarshal([]byte(body), into)
}

func (f *fakeAPI) set(path string, handler func() (string, error)) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.handlers[path] = handler
}

func answer(body string) func() (string, error) { return func() (string, error) { return body, nil } }

func logBody(text string) string {
	raw, _ := json.Marshal(map[string]any{"lines": []map[string]any{{"leg_id": 1, "seq": 5, "at": "2026-01-01T00:00:00Z", "level": "error", "text": text}}})
	return string(raw)
}

// seqProvider replays one scripted reply per model call and records the requests.
type seqProvider struct {
	mu       sync.Mutex
	scripts  [][]provider.Event
	requests []provider.Request
	failWith error
}

func (p *seqProvider) Stream(_ context.Context, req provider.Request) (provider.Stream, error) {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.requests = append(p.requests, req)
	if p.failWith != nil {
		return nil, p.failWith
	}
	events := []provider.Event{{Kind: provider.EventTextDelta, Text: "(no script)"}, {Kind: provider.EventStop, StopReason: provider.StopEnd}}
	if len(p.requests) <= len(p.scripts) {
		events = p.scripts[len(p.requests)-1]
	}
	return &seqStream{events: events}, nil
}

func (p *seqProvider) recorded() []provider.Request {
	p.mu.Lock()
	defer p.mu.Unlock()
	return append([]provider.Request(nil), p.requests...)
}

type seqStream struct {
	events []provider.Event
	next   int
}

func (s *seqStream) Next() (provider.Event, error) {
	if s.next >= len(s.events) {
		return provider.Event{}, errors.New("EOF")
	}
	s.next++
	return s.events[s.next-1], nil
}
func (s *seqStream) Close() error { return nil }

func say(text string) []provider.Event {
	return []provider.Event{
		{Kind: provider.EventTextDelta, Text: text},
		{Kind: provider.EventUsage, Usage: provider.Usage{In: 10, Out: 5}},
		{Kind: provider.EventStop, StopReason: provider.StopEnd},
	}
}

func callTool(name, args string) []provider.Event {
	return []provider.Event{
		{Kind: provider.EventToolCall, ToolCall: &provider.ToolCall{ID: "c1", Name: name, Args: json.RawMessage(args)}},
		{Kind: provider.EventStop, StopReason: provider.StopToolUse},
	}
}

type fakeProviders struct {
	prov  *seqProvider
	calls int
}

func (f *fakeProviders) For(_ context.Context, _, _ string, _ map[string]string) (provider.Provider, error) {
	f.calls++
	return f.prov, nil
}

type harness struct {
	store     *memStore
	prov      *seqProvider
	provs     *fakeProviders
	api       *fakeAPI
	svc       *Service
	logs      *bytes.Buffer
	tokensGot []string
}

func newHarness(scripts ...[]provider.Event) *harness {
	h := &harness{store: newMemStore(), prov: &seqProvider{scripts: scripts}, logs: &bytes.Buffer{}}
	h.provs = &fakeProviders{prov: h.prov}
	h.api = &fakeAPI{handlers: map[string]func() (string, error){
		"/api/v1/runs/7":     answer(`{"id":7,"label":"production","manifest_id":"m1"}`),
		"/api/v1/runs/9":     answer(`{"id":9,"label":"production","manifest_id":"m1"}`),
		"/api/v1/runs/5":     answer(`{"id":5,"label":"sandbox","manifest_id":"m1"}`),
		"/api/v1/runs/7/log": answer(logBody("connect to " + testHost + " failed")),
	}}
	h.svc = &Service{
		Store:     h.store,
		Providers: h.provs,
		API: func(token string) (tools.APIClient, error) {
			h.tokensGot = append(h.tokensGot, token)
			return h.api, nil
		},
		Now: func() time.Time { return time.Date(2026, 12, 11, 10, 0, 0, 0, time.UTC) },
		Log: slog.New(slog.NewTextHandler(h.logs, &slog.HandlerOptions{Level: slog.LevelDebug})),
	}
	return h
}

func baseEnvelope(message string) wire.Envelope {
	return wire.Envelope{
		RequestID: "req-1", User: wire.User{ID: 1, Name: "Dana"}, Task: "ask", Message: message,
		DelegatedToken: testToken, Provider: "bedrock", Model: "test-model",
		Policy: wire.Policy{
			Default: wire.LabelPolicy{Send: "any", Redact: true},
			Labels: map[string]wire.LabelPolicy{
				"production": {Send: "bedrock_only", Redact: true},
				"sandbox":    {Send: "any", Redact: false},
			},
		},
		Limits: wire.Limits{MaxUnits: 100000, MaxToolCalls: 12},
	}
}

type events struct {
	mu   sync.Mutex
	list []wire.Event
}

func (e *events) emit(ev wire.Event) {
	e.mu.Lock()
	defer e.mu.Unlock()
	e.list = append(e.list, ev)
}

func (e *events) names() []string {
	var names []string
	for _, ev := range e.list {
		names = append(names, ev.Name)
	}
	return names
}

func (e *events) text() string {
	var out strings.Builder
	for _, ev := range e.list {
		if t, ok := ev.Data.(wire.Text); ok {
			out.WriteString(t.Delta)
		}
	}
	return out.String()
}

func (e *events) find(name string) []wire.Event {
	var found []wire.Event
	for _, ev := range e.list {
		if ev.Name == name {
			found = append(found, ev)
		}
	}
	return found
}

func (e *events) json() string {
	raw, _ := json.Marshal(e.list)
	return string(raw)
}

func (h *harness) run(t *testing.T, env wire.Envelope) *events {
	t.Helper()
	out := &events{}
	if err := h.svc.Run(context.Background(), env, out.emit); err != nil {
		t.Fatalf("Run returned %v", err)
	}
	return out
}

func lastDone(t *testing.T, out *events) string {
	t.Helper()
	dones := out.find(wire.EventDone)
	if len(dones) != 1 || out.list[len(out.list)-1].Name != wire.EventDone {
		t.Fatalf("want exactly one done, last: %v", out.names())
	}
	return dones[0].Data.(wire.Done).Reason
}

func assistantRow(t *testing.T, m convo.Message) storedAssistant {
	t.Helper()
	if m.Role != "assistant" {
		t.Fatalf("role = %q, want assistant", m.Role)
	}
	var row storedAssistant
	if err := json.Unmarshal(m.Content, &row); err != nil {
		t.Fatal(err)
	}
	return row
}

func requestText(req provider.Request) string {
	var out strings.Builder
	for _, m := range req.Messages {
		for _, p := range m.Parts {
			out.WriteString(p.Text)
			if p.ToolResult != nil {
				out.WriteString(p.ToolResult.Content)
			}
			if p.ToolCall != nil {
				out.Write(p.ToolCall.Args)
			}
		}
	}
	return out.String()
}

func TestNewConversationIsCreatedAndMetaComesFirst(t *testing.T) {
	h := newHarness(say("All fine."))
	env := baseEnvelope("Why is the deploy slow?")
	out := h.run(t, env)

	if names := out.names(); names[0] != wire.EventMeta {
		t.Fatalf("first event %q, want meta: %v", names[0], names)
	}
	meta := out.list[0].Data.(wire.Meta)
	if meta.Provider != "bedrock" || meta.Model != "test-model" || meta.ConversationID == "" {
		t.Fatalf("meta = %+v", meta)
	}
	if reason := lastDone(t, out); reason != wire.DoneComplete {
		t.Fatalf("done = %q", reason)
	}
	conv, msgs, _ := h.store.onlyConversation(t)
	if conv.ID != meta.ConversationID || conv.UserID != 1 || conv.Task != "ask" || conv.Provider != "bedrock" || conv.Title != "Why is the deploy slow?" {
		t.Fatalf("conversation = %+v", conv)
	}
	if len(msgs) != 2 || msgs[0].Role != "user" || string(msgs[0].Content) != `{"text":"Why is the deploy slow?"}` {
		t.Fatalf("messages = %+v", msgs)
	}
	if row := assistantRow(t, msgs[1]); row.Text != "All fine." || row.Risk != nil {
		t.Fatalf("assistant row = %+v", row)
	}
}

func TestProviderSeesPlaceholdersOwnerSeesRealNames(t *testing.T) {
	h := newHarness(callTool("get_run_log", `{"run_id":7}`), say("host-1 is down [[log:7:1:5]]"))
	out := h.run(t, baseEnvelope("what happened in run 7?"))

	reqs := h.prov.recorded()
	if len(reqs) != 2 {
		t.Fatalf("provider requests = %d", len(reqs))
	}
	seen := requestText(reqs[1])
	if strings.Contains(seen, testHost) || !strings.Contains(seen, "host-1") {
		t.Fatalf("provider saw: %s", seen)
	}
	if got := out.text(); got != testHost+" is down [1]" {
		t.Fatalf("owner text = %q", got)
	}
	cites := out.find(wire.EventCite)
	if len(cites) != 1 || !strings.Contains(cites[0].Data.(wire.Cite).Quote, testHost) {
		t.Fatalf("cite events = %+v", cites)
	}
	_, msgs, entries := h.store.onlyConversation(t)
	row := assistantRow(t, msgs[1])
	if row.Text != "host-1 is down [1]" || len(row.Citations) != 1 || strings.Contains(row.Citations[0].Quote, testHost) {
		t.Fatalf("stored assistant = %+v", row)
	}
	if len(entries) != 1 || entries[0].Placeholder != "host-1" || entries[0].Value != testHost {
		t.Fatalf("entries = %+v", entries)
	}
}

func TestFollowUpUsesTheSamePlaceholders(t *testing.T) {
	h := newHarness(callTool("get_run_log", `{"run_id":7}`), say("host-1 is down"), say("host-1 again"))
	first := h.run(t, baseEnvelope("what happened in run 7?"))
	id := first.list[0].Data.(wire.Meta).ConversationID

	env := baseEnvelope("is " + testHost + " healthy now?")
	env.ConversationID = &id
	second := h.run(t, env)

	reqs := h.prov.recorded()
	last := reqs[len(reqs)-1]
	if text := requestText(last); strings.Contains(text, testHost) || !strings.Contains(text, "is host-1 healthy now?") {
		t.Fatalf("follow-up request: %s", text)
	}
	if second.text() != testHost+" again" {
		t.Fatalf("owner text = %q", second.text())
	}
	_, msgs, entries := h.store.onlyConversation(t)
	if len(entries) != 1 || len(msgs) != 4 {
		t.Fatalf("entries %+v, messages %d", entries, len(msgs))
	}
}

func TestFollowUpRereadsEvidenceWithTodaysPermissions(t *testing.T) {
	h := newHarness(callTool("get_run_log", `{"run_id":7}`), say("done"), callTool("get_run_log", `{"run_id":7}`), say("no access"))
	h.api.set("/api/v1/runs/7/log", answer(logBody("LOGSECRET line one")))
	first := h.run(t, baseEnvelope("read the log of run 7"))
	id := first.list[0].Data.(wire.Meta).ConversationID

	h.api.set("/api/v1/runs/7/log", func() (string, error) {
		return "", &tools.APIError{Status: 403, Code: "forbidden", Message: "no"}
	})
	env := baseEnvelope("and again?")
	env.ConversationID = &id
	second := h.run(t, env)

	reqs := h.prov.recorded()
	for _, req := range reqs[2:] {
		if strings.Contains(requestText(req), "LOGSECRET") {
			t.Fatalf("turn two carried turn one's log: %s", requestText(req))
		}
	}
	if !strings.Contains(requestText(reqs[2]), `(earlier: get_run_log {"run_id":7} → ok)`) {
		t.Fatalf("no earlier line: %s", requestText(reqs[2]))
	}
	tool := second.find(wire.EventTool)
	if len(tool) != 1 || tool[0].Data.(wire.ToolLine).Status != "denied" {
		t.Fatalf("tool events = %+v", tool)
	}
}

const followUpMarker = "PRODMARKER-quoted-log-line"

// quotedConversation runs turn one on bedrock: the model reads prod's log and its answer quotes a marker.
func quotedConversation(t *testing.T) (*harness, string) {
	t.Helper()
	h := newHarness(callTool("get_run_log", `{"run_id":7}`), say("The log says "+followUpMarker), say("follow-up answer"))
	first := h.run(t, baseEnvelope("read the log of run 7"))
	return h, first.list[0].Data.(wire.Meta).ConversationID
}

func assertRefusedFollowUp(t *testing.T, h *harness, out *events, wantMessage string) {
	t.Helper()
	if got := len(h.prov.recorded()); got != 2 {
		t.Fatalf("the refused follow-up reached a provider: %d requests", got)
	}
	errs := out.find(wire.EventError)
	if len(errs) != 1 || errs[0].Data.(wire.ErrorEvent).Code != "data_policy" ||
		!strings.Contains(errs[0].Data.(wire.ErrorEvent).Message, wantMessage) {
		t.Fatalf("error events = %+v", errs)
	}
	if done := out.find(wire.EventDone); len(done) != 1 || done[0].Data.(wire.Done).Reason != wire.DoneError {
		t.Fatalf("done events = %+v", done)
	}
	if strings.Contains(h.logs.String(), "production") {
		t.Fatalf("log holds a label: %s", h.logs.String())
	}
}

func TestFollowUpOnAnotherProviderIsRefused(t *testing.T) {
	h, id := quotedConversation(t)
	env := baseEnvelope("and the host?")
	env.Provider = "openai"
	env.Policy.Labels["production"] = wire.LabelPolicy{Send: "any", Redact: false}
	env.ConversationID = &id
	out := h.run(t, env)

	assertRefusedFollowUp(t, h, out, "This conversation used Amazon Bedrock. Start a new conversation.")
}

func TestFollowUpAfterPolicyForbidsAStoredLabelIsRefused(t *testing.T) {
	h, id := quotedConversation(t)
	env := baseEnvelope("and the host?")
	env.Policy.Labels["production"] = wire.LabelPolicy{Send: "none"}
	env.ConversationID = &id
	out := h.run(t, env)

	assertRefusedFollowUp(t, h, out, "This conversation includes data from production that may no longer go to Amazon Bedrock. Start a new conversation.")
}

func TestFollowUpWithUnchangedPolicyAndProviderIncludesHistory(t *testing.T) {
	h, id := quotedConversation(t)
	env := baseEnvelope("and the host?")
	env.ConversationID = &id
	out := h.run(t, env)

	reqs := h.prov.recorded()
	if len(reqs) != 3 || !strings.Contains(requestText(reqs[2]), "The log says") {
		t.Fatalf("follow-up did not carry history: %d requests", len(reqs))
	}
	if len(out.find(wire.EventError)) != 0 {
		t.Fatalf("unexpected error: %s", out.json())
	}
}

func TestNothingStoredOrLoggedHoldsTheToken(t *testing.T) {
	h := newHarness(callTool("get_run_log", `{"run_id":7}`), say("ok"))
	out := h.run(t, baseEnvelope("my token is "+testToken+" for "+testHost))

	if len(h.tokensGot) != 1 || h.tokensGot[0] != testToken {
		t.Fatalf("the API factory got %v", h.tokensGot)
	}
	marker := testToken[:20]
	if strings.Contains(h.store.everything(), marker) {
		t.Fatalf("store holds the token: %s", h.store.everything())
	}
	if strings.Contains(h.logs.String(), marker) {
		t.Fatalf("log holds the token: %s", h.logs.String())
	}
	if strings.Contains(out.json(), marker) {
		t.Fatalf("events hold the token: %s", out.json())
	}
	for _, req := range h.prov.recorded() {
		if strings.Contains(requestText(req), marker) {
			t.Fatalf("provider saw the token")
		}
	}
}

func TestToolBodiesAreNotStored(t *testing.T) {
	long := "LINE-" + strings.Repeat("abcdefghij", 500)
	h := newHarness(callTool("get_run_log", `{"run_id":7}`), say("It failed [[log:7:1:5]]"))
	h.api.set("/api/v1/runs/7/log", answer(logBody(long+" "+testHost)))
	h.run(t, baseEnvelope("read run 7"))

	stored := h.store.everything()
	if strings.Contains(stored, strings.Repeat("abcdefghij", 30)) {
		t.Fatalf("store holds the tool body (%d bytes)", len(stored))
	}
	if strings.Contains(stored, testHost) {
		t.Fatalf("store holds a real hostname: %s", stored)
	}
	_, msgs, _ := h.store.onlyConversation(t)
	row := assistantRow(t, msgs[len(msgs)-1])
	if len(row.Citations) != 1 || !strings.HasPrefix(row.Citations[0].Quote, "LINE-abcdefghij") {
		t.Fatalf("citations = %+v", row.Citations)
	}
	if len(row.Tools) != 1 || row.Tools[0].Name != "get_run_log" || row.Tools[0].Status != "ok" {
		t.Fatalf("tools = %+v", row.Tools)
	}
	for _, m := range msgs {
		if m.Role == "tool" {
			t.Fatal("a tool-role row was stored")
		}
	}
}

func planSummaryEnvelope(userID int64) wire.Envelope {
	env := baseEnvelope("Summarise this plan")
	env.Task = "plan_summary"
	env.User.ID = userID
	env.Context = wire.PageContext{Page: "run", RunID: 9}
	return env
}

func TestPlanSummaryIsRememberedPerPersonAndManifest(t *testing.T) {
	reply := "RISK: low: small change\nThe plan is fine."
	h := newHarness(say(reply), say(reply), say(reply))

	first := h.run(t, planSummaryEnvelope(1))
	second := h.run(t, planSummaryEnvelope(1))
	if n := len(h.prov.recorded()); n != 1 {
		t.Fatalf("provider requests after a repeat = %d, want 1", n)
	}
	if first.text() != second.text() || second.text() == "" {
		t.Fatalf("answers differ: %q vs %q", first.text(), second.text())
	}
	risks := second.find(wire.EventRisk)
	if len(risks) != 1 || risks[0].Data.(wire.Risk).Level != "low" {
		t.Fatalf("replayed risk = %+v", risks)
	}
	if usage := second.find(wire.EventUsage); len(usage) != 1 || usage[0].Data.(wire.Usage) != (wire.Usage{}) {
		t.Fatalf("replayed usage = %+v", usage)
	}
	if second.names()[0] != wire.EventMeta || lastDone(t, second) != wire.DoneComplete {
		t.Fatalf("replay events: %v", second.names())
	}

	h.run(t, planSummaryEnvelope(2))
	if n := len(h.prov.recorded()); n != 2 {
		t.Fatalf("another user must get a new request: %d", n)
	}

	h.api.set("/api/v1/runs/9", answer(`{"id":9,"label":"production","manifest_id":"m2"}`))
	h.run(t, planSummaryEnvelope(1))
	if n := len(h.prov.recorded()); n != 3 {
		t.Fatalf("another manifest must get a new request: %d", n)
	}
}

func TestForeignConversationIsNotFound(t *testing.T) {
	h := newHarness(say("first"), say("never"))
	first := h.run(t, baseEnvelope("hello"))
	id := first.list[0].Data.(wire.Meta).ConversationID
	appends := h.store.appends

	env := baseEnvelope("let me in")
	env.User.ID = 2
	env.ConversationID = &id
	out := h.run(t, env)

	errs := out.find(wire.EventError)
	if len(errs) != 1 || errs[0].Data.(wire.ErrorEvent).Code != "not_found" || errs[0].Data.(wire.ErrorEvent).Message != "That conversation is gone." {
		t.Fatalf("events: %v", out.names())
	}
	if lastDone(t, out) != wire.DoneError || h.store.appends != appends || len(h.prov.recorded()) != 1 {
		t.Fatal("a foreign conversation must change nothing and cost no model call")
	}
}

func TestMessageIsRedactedWhenTheContextLabelSaysSo(t *testing.T) {
	h := newHarness(say("ok"))
	env := baseEnvelope("is " + testHost + " down?")
	env.Context = wire.PageContext{Page: "run", RunID: 7}
	h.run(t, env)

	text := requestText(h.prov.recorded()[0])
	if strings.Contains(text, testHost) || !strings.Contains(text, "is host-1 down?") {
		t.Fatalf("provider saw: %s", text)
	}
	_, msgs, _ := h.store.onlyConversation(t)
	if string(msgs[0].Content) != `{"text":"is host-1 down?"}` {
		t.Fatalf("stored user row: %s", msgs[0].Content)
	}
}

func TestMessageKeepsNamesWhenTheContextLabelAllowsIt(t *testing.T) {
	h := newHarness(say("ok"))
	env := baseEnvelope("is " + testHost + " down?")
	env.Context = wire.PageContext{Page: "run", RunID: 5}
	h.run(t, env)

	if text := requestText(h.prov.recorded()[0]); !strings.Contains(text, "is "+testHost+" down?") {
		t.Fatalf("provider saw: %s", text)
	}
}

func TestCredentialInTheMessageIsAlwaysStripped(t *testing.T) {
	h := newHarness(say("ok"))
	env := baseEnvelope("key AKIAIOSFODNN7EXAMPLE on " + testHost)
	env.Context = wire.PageContext{Page: "run", RunID: 5} // sandbox: redact false
	h.run(t, env)

	text := requestText(h.prov.recorded()[0])
	if strings.Contains(text, "AKIAIOSFODNN7EXAMPLE") || !strings.Contains(text, "[credential removed]") {
		t.Fatalf("provider saw: %s", text)
	}
	if strings.Contains(h.store.everything(), "AKIAIOSFODNN7EXAMPLE") {
		t.Fatal("store holds the key")
	}
}

func TestErrorTurnPersistsANote(t *testing.T) {
	h := newHarness()
	h.prov.failWith = &provider.Error{Provider: "bedrock", Status: 500, Err: errors.New("boom")}
	out := h.run(t, baseEnvelope("hello there"))

	if len(out.find(wire.EventError)) != 1 || lastDone(t, out) != wire.DoneError {
		t.Fatalf("events: %v", out.names())
	}
	_, msgs, _ := h.store.onlyConversation(t)
	if len(msgs) != 2 || string(msgs[0].Content) != `{"text":"hello there"}` {
		t.Fatalf("messages = %+v", msgs)
	}
	if row := assistantRow(t, msgs[1]); row.Text != "(no answer: error)" {
		t.Fatalf("note = %q", row.Text)
	}
}

func TestDoneComesAfterThePersist(t *testing.T) {
	h := newHarness(say("fine"))
	var seenAtDone int
	out := &events{}
	err := h.svc.Run(context.Background(), baseEnvelope("hi"), func(ev wire.Event) {
		if ev.Name == wire.EventDone {
			h.store.mu.Lock()
			for _, msgs := range h.store.messages {
				seenAtDone = len(msgs)
			}
			h.store.mu.Unlock()
		}
		out.emit(ev)
	})
	if err != nil || seenAtDone != 2 {
		t.Fatalf("err %v, stored messages when done was sent: %d", err, seenAtDone)
	}
}

// The panel shows who answered, what it cost and how long it took, and rates the answer by its request id; all four
// are kept with the stored assistant message.
func TestStoredAnswerKeepsRequestModelUnitsAndSeconds(t *testing.T) {
	h := newHarness(say("All fine."))
	var tick time.Duration
	start := time.Date(2026, 12, 11, 10, 0, 0, 0, time.UTC)
	h.svc.Now = func() time.Time {
		tick += 3 * time.Second
		return start.Add(tick)
	}
	h.run(t, baseEnvelope("Why is the deploy slow?"))

	_, msgs, _ := h.store.onlyConversation(t)
	row := assistantRow(t, msgs[1])
	if row.RequestID != "req-1" || row.Model != "test-model" {
		t.Errorf("request id and model = %q, %q; want req-1, test-model", row.RequestID, row.Model)
	}
	if row.Units != 15 {
		t.Errorf("units = %d, want the 10 in and 5 out tokens of the turn", row.Units)
	}
	if row.Seconds <= 0 {
		t.Errorf("seconds = %d, want the time the turn took", row.Seconds)
	}
}

func TestMetaCarriesTheRequestID(t *testing.T) {
	h := newHarness(say("All fine."))
	out := h.run(t, baseEnvelope("Why is the deploy slow?"))
	if meta := out.list[0].Data.(wire.Meta); meta.RequestID != "req-1" {
		t.Fatalf("meta request id = %q, want req-1", meta.RequestID)
	}
}

func offeredTools(req provider.Request) []string {
	var names []string
	for _, def := range req.Tools {
		names = append(names, def.Name)
	}
	return names
}

func TestDisabledToolsAreNotOfferedAndWhoamiSurvives(t *testing.T) {
	h := newHarness(say("ok"))
	env := baseEnvelope("what is on?")
	env.DisabledTools = []string{"get_plan", "diff_runs", "whoami"}
	h.run(t, env)

	offered := offeredTools(h.prov.recorded()[0])
	for _, name := range []string{"get_plan", "diff_runs"} {
		if slices.Contains(offered, name) {
			t.Errorf("%s is offered although it is turned off: %v", name, offered)
		}
	}
	if !slices.Contains(offered, "whoami") || !slices.Contains(offered, "get_run") {
		t.Errorf("tools that are on are missing: %v", offered)
	}
}

func TestTurnedOffLineNamesOnlyToolsTheTaskWouldHaveHad(t *testing.T) {
	h := newHarness(say("ok"))
	env := baseEnvelope("why did it fail?")
	env.Task = "explain_job"
	env.DisabledTools = []string{"get_job_versions", "get_plan"}
	h.run(t, env)

	text := requestText(h.prov.recorded()[0])
	if !strings.Contains(text, "[Turned off by an administrator: get_job_versions]") {
		t.Fatalf("the turned-off line is missing or wrong:\n%s", text)
	}
	if strings.Contains(text, "get_plan") {
		t.Fatalf("a tool this task never had is named:\n%s", text)
	}
}

func TestNoTurnedOffLineWhenNothingIsDisabled(t *testing.T) {
	h := newHarness(say("ok"))
	h.run(t, baseEnvelope("hello"))
	if text := requestText(h.prov.recorded()[0]); strings.Contains(text, "Turned off") {
		t.Fatalf("unexpected line:\n%s", text)
	}
}

func TestPageLineNamesTheService(t *testing.T) {
	got := pageLine(wire.PageContext{Page: "service", Service: "billing", Environment: "prod-eu"})
	want := "[Page context: page service, environment prod-eu, service billing]\n\n"
	if got != want {
		t.Errorf("pageLine = %q, want %q", got, want)
	}
}
