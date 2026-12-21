//go:build integration

package api

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"reflect"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/rcss-labs/yumdrake/internal/assistantproxy"
	"github.com/rcss-labs/yumdrake/internal/auth"
	"github.com/rcss-labs/yumdrake/internal/session"
	"github.com/rcss-labs/yumdrake/internal/store"
)

// chatFake is the assistant service as the chat tests need it: Chat hands out
// whatever the test's script returns and remembers what it was asked.
type chatFake struct {
	mu        sync.Mutex
	script    func(ctx context.Context, call int, e assistantproxy.Envelope) (io.ReadCloser, error)
	envelopes []assistantproxy.Envelope
	contexts  []context.Context
}

var _ assistantproxy.Client = (*chatFake)(nil)

func (c *chatFake) Chat(ctx context.Context, e assistantproxy.Envelope) (io.ReadCloser, error) {
	c.mu.Lock()
	call := len(c.envelopes)
	c.envelopes = append(c.envelopes, e)
	c.contexts = append(c.contexts, ctx)
	script := c.script
	c.mu.Unlock()
	if script == nil {
		return scriptedStream(frame2("done", `{"reason":"stop"}`)), nil
	}
	return script(ctx, call, e)
}

func (c *chatFake) calls() int {
	c.mu.Lock()
	defer c.mu.Unlock()
	return len(c.envelopes)
}

func (c *chatFake) envelope(i int) assistantproxy.Envelope {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.envelopes[i]
}

func (c *chatFake) callContext(i int) context.Context {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.contexts[i]
}

func (*chatFake) Conversations(context.Context, int64) (json.RawMessage, error) { return nil, nil }
func (*chatFake) Conversation(context.Context, int64, string) (json.RawMessage, error) {
	return nil, nil
}
func (*chatFake) DeleteConversation(context.Context, int64, string) error { return nil }
func (*chatFake) DeleteUserConversations(context.Context, int64) error    { return nil }
func (*chatFake) Test(context.Context, string, string, map[string]string) (assistantproxy.TestResult, error) {
	return assistantproxy.TestResult{}, nil
}
func (*chatFake) Info(context.Context) (assistantproxy.Info, error) {
	return assistantproxy.Info{}, nil
}

func frame2(name, data string) string { return "event: " + name + "\ndata: " + data + "\n\n" }

// scriptedStream is a finished upstream body holding the frames.
func scriptedStream(frames ...string) io.ReadCloser {
	return io.NopCloser(strings.NewReader(strings.Join(frames, "")))
}

// heldStream is an upstream body the test writes to and ends by hand.
type heldStream struct {
	r *io.PipeReader
	w *io.PipeWriter
}

func newHeldStream() *heldStream {
	r, w := io.Pipe()
	return &heldStream{r: r, w: w}
}

func (h *heldStream) send(frames ...string) {
	_, _ = io.WriteString(h.w, strings.Join(frames, ""))
}
func (h *heldStream) end() { _ = h.w.Close() }

type chatFixture struct {
	*runFixture
	fake    *chatFake
	server  *httptest.Server
	devRun  int64
	prodRun int64
}

// chatSettings are enabled settings: Bedrock, prices set, the default budget.
func chatSettings() store.AssistantSettings {
	s := store.DefaultAssistantSettings()
	s.Enabled = true
	s.Level = store.LevelSuggest
	s.Provider = store.ProviderBedrock
	s.Providers.Bedrock.Region = "eu-west-1"
	s.Models = store.AssistantModels{Fast: "fast-model", Deep: "deep-model"}
	s.Prices = store.AssistantPrices{
		Fast: store.AssistantPrice{In: 1, Out: 5},
		Deep: store.AssistantPrice{In: 3, Out: 15},
	}
	return s
}

func newChatFixture(t *testing.T, change func(*store.AssistantSettings), deps func(*Deps)) *chatFixture {
	t.Helper()
	f := newRunFixture(t)
	settings := chatSettings()
	if change != nil {
		change(&settings)
	}
	if err := store.SaveAssistantSettings(context.Background(), f.pool, settings); err != nil {
		t.Fatalf("SaveAssistantSettings: %v", err)
	}
	fake := &chatFake{}
	f.rebuild(func(d *Deps) {
		d.Assistant = fake
		d.AssistantKeepAlive = time.Hour
		if deps != nil {
			deps(d)
		}
	})
	server := httptest.NewServer(f.handler)
	t.Cleanup(server.Close)
	c := &chatFixture{runFixture: f, fake: fake, server: server}
	c.devRun = f.newRun(f.jobID, devEnvironment, "s1")
	c.prodRun = f.newRun(f.jobID, prodEnvironment, "s1")
	return c
}

func (c *chatFixture) runBody(task string, runID int64) map[string]any {
	return map[string]any{"task": task, "message": "why did it fail?",
		"context": map[string]any{"page": "run", "run_id": runID}}
}

// post sends the body with the session of userID.
func (c *chatFixture) post(ctx context.Context, sessionID string, body any) (*http.Response, error) {
	raw, _ := json.Marshal(body)
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, c.server.URL+"/api/v1/assistant/chat", strings.NewReader(string(raw)))
	if err != nil {
		return nil, err
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Origin", publicURL)
	req.Header.Set("Cookie", session.CookieName+"="+sessionID)
	return http.DefaultClient.Do(req)
}

func (c *chatFixture) mustPost(sessionID string, body any) (int, []sseEvent, http.Header) {
	c.t.Helper()
	resp, err := c.post(context.Background(), sessionID, body)
	if err != nil {
		c.t.Fatalf("post: %v", err)
	}
	defer func() { _ = resp.Body.Close() }()
	raw, err := io.ReadAll(resp.Body)
	if err != nil {
		c.t.Fatalf("read body: %v", err)
	}
	return resp.StatusCode, parseChatEvents(string(raw)), resp.Header
}

func parseChatEvents(raw string) []sseEvent {
	var out []sseEvent
	var cur sseEvent
	scanner := bufio.NewScanner(strings.NewReader(raw))
	scanner.Buffer(make([]byte, 1<<20), 8<<20)
	for scanner.Scan() {
		line := scanner.Text()
		switch {
		case line == "":
			if cur.Name != "" || cur.Data != "" {
				out = append(out, cur)
			}
			cur = sseEvent{}
		case strings.HasPrefix(line, "event: "):
			cur.Name = line[len("event: "):]
		case strings.HasPrefix(line, "data: "):
			cur.Data += line[len("data: "):]
		}
	}
	return out
}

func chatNames(events []sseEvent) []string {
	out := make([]string, 0, len(events))
	for _, e := range events {
		out = append(out, e.Name)
	}
	return out
}

// errorOf decodes the JSON error answer of a refused request.
func (c *chatFixture) refusal(sessionID string, body any) (int, string, string, http.Header) {
	c.t.Helper()
	resp, err := c.post(context.Background(), sessionID, body)
	if err != nil {
		c.t.Fatalf("post: %v", err)
	}
	defer func() { _ = resp.Body.Close() }()
	var decoded struct {
		Error struct{ Code, Message string } `json:"error"`
	}
	_ = json.NewDecoder(resp.Body).Decode(&decoded)
	return resp.StatusCode, decoded.Error.Code, decoded.Error.Message, resp.Header
}

func (c *chatFixture) adminSession() string { return c.newSession(c.admin.ID) }

func (c *chatFixture) request(id string) store.AssistantRequest {
	c.t.Helper()
	row, err := store.AssistantRequestByID(context.Background(), c.pool, id)
	if err != nil {
		c.t.Fatalf("AssistantRequestByID(%s): %v", id, err)
	}
	return row
}

func (c *chatFixture) count(query string, args ...any) int {
	c.t.Helper()
	var n int
	if err := c.pool.QueryRow(context.Background(), query, args...).Scan(&n); err != nil {
		c.t.Fatalf("%s: %v", query, err)
	}
	return n
}

func (c *chatFixture) tokenWorks(plaintext string) bool {
	_, err := auth.VerifyTokenRecord(context.Background(), c.pool, plaintext, time.Now())
	if err != nil && !errors.Is(err, auth.ErrBadToken) {
		c.t.Fatalf("VerifyTokenRecord: %v", err)
	}
	return err == nil
}

func (c *chatFixture) eventually(what string, ok func() bool) {
	c.t.Helper()
	deadline := time.Now().Add(2 * time.Second)
	for !ok() {
		if time.Now().After(deadline) {
			c.t.Fatalf("not within 2s: %s", what)
		}
		time.Sleep(10 * time.Millisecond)
	}
}

func (c *chatFixture) ledger(userID, unitsIn, unitsOut, cost int64, at time.Time) {
	c.t.Helper()
	end := at
	id := fmt.Sprintf("00000000-0000-4000-8000-%012d", time.Now().UnixNano()%1_000_000_000_000)
	err := store.InsertAssistantRequest(context.Background(), c.pool, store.AssistantRequest{
		ID: id, UserID: userID, StartedAt: at, EndedAt: &end, Task: "ask", Provider: "bedrock", Model: "m",
		UnitsIn: unitsIn, UnitsOut: unitsOut, CostMicros: cost, Outcome: store.OutcomeDone})
	if err != nil {
		c.t.Fatalf("InsertAssistantRequest: %v", err)
	}
}

func TestChatHappyPath(t *testing.T) {
	c := newChatFixture(t, nil, nil)
	c.fake.script = func(context.Context, int, assistantproxy.Envelope) (io.ReadCloser, error) {
		return scriptedStream(
			frame2("meta", `{"conversation_id":"c1"}`),
			frame2("tool", `{"name":"get_run","status":"ok"}`),
			frame2("text", `{"text":"It failed."}`),
			frame2("usage", `{"in":900,"out":100}`),
			frame2("done", `{"reason":"stop"}`),
		), nil
	}
	status, events, header := c.mustPost(c.adminSession(), c.runBody("explain_failure", c.devRun))
	if status != http.StatusOK || !strings.HasPrefix(header.Get("Content-Type"), "text/event-stream") {
		t.Fatalf("status %d, content type %q", status, header.Get("Content-Type"))
	}
	if got, want := strings.Join(chatNames(events), ","), "meta,tool,text,usage,done"; got != want {
		t.Fatalf("events = %s, want %s", got, want)
	}
	row := c.request(c.fake.envelope(0).RequestID)
	deep := store.AssistantPrice{In: 3, Out: 15}
	if row.Outcome != store.OutcomeDone || row.UnitsIn != 900 || row.UnitsOut != 100 || row.CostMicros != store.AssistantCostMicros(900, 100, deep) {
		t.Fatalf("row = %+v", row)
	}
	if row.Model != "deep-model" || row.Provider != store.ProviderBedrock || row.UserID != c.admin.ID || row.EndedAt == nil {
		t.Fatalf("row = %+v", row)
	}
}

// A turn with no price known (a fresh install, the price source unreachable) is answered all the same: units are
// booked, the cost is 0 for now, and the row is marked unpriced so the price refresh can fill it in.
func TestChatWithNoKnownPriceIsAnsweredAndBookedUnpriced(t *testing.T) {
	c := newChatFixture(t, func(s *store.AssistantSettings) { s.Prices = store.AssistantPrices{} }, nil)
	c.fake.script = func(context.Context, int, assistantproxy.Envelope) (io.ReadCloser, error) {
		return scriptedStream(
			frame2("meta", `{"conversation_id":"c1"}`),
			frame2("text", `{"text":"It failed."}`),
			frame2("usage", `{"in":900,"out":100}`),
			frame2("done", `{"reason":"stop"}`),
		), nil
	}
	status, events, _ := c.mustPost(c.adminSession(), c.runBody("explain_failure", c.devRun))
	if status != http.StatusOK || strings.Join(chatNames(events), ",") != "meta,text,usage,done" {
		t.Fatalf("status %d, events %v", status, chatNames(events))
	}
	row := c.request(c.fake.envelope(0).RequestID)
	if row.Outcome != store.OutcomeDone || row.UnitsIn != 900 || row.UnitsOut != 100 || row.CostMicros != 0 || row.Priced {
		t.Fatalf("row = %+v, want done, 1000 units, cost 0 and priced false", row)
	}
}

// The monthly cap counts the cost booked; it never needed a price at the time of the check.
func TestMonthlyCapIsEnforcedWithNoTypedPrices(t *testing.T) {
	c := newChatFixture(t, func(s *store.AssistantSettings) {
		s.Prices = store.AssistantPrices{}
		s.Budget.MonthlyUSD = 2
	}, nil)
	c.ledger(c.admin.ID, 10, 0, 2_000_000, time.Now())
	status, code, message, _ := c.refusal(c.adminSession(), c.runBody("explain_failure", c.devRun))
	if status != http.StatusTooManyRequests || code != "assistant_budget" || !strings.HasPrefix(message, "The assistant's monthly budget ($2) is used up.") {
		t.Fatalf("status %d code %q message %q", status, code, message)
	}
	if c.fake.calls() != 0 {
		t.Fatal("the turn was forwarded")
	}
}

// A price in the book (looked up) is what a turn is booked at, not whatever an older version let someone type.
func TestChatBooksAtTheLookedUpPrice(t *testing.T) {
	c := newChatFixture(t, func(s *store.AssistantSettings) { s.Prices = store.AssistantPrices{} }, nil)
	settings := chatSettings()
	now := time.Now()
	book := store.AssistantPriceBook{CheckedAt: now, Entries: map[string]store.AssistantPriceEntry{
		settings.SlotPriceKey(store.SlotDeep): {In: 2, Out: 10, Source: "aws_price_list", FetchedAt: now, CheckedAt: now},
	}}
	if err := store.SaveAssistantPriceBook(context.Background(), c.pool, book); err != nil {
		t.Fatal(err)
	}
	c.fake.script = func(context.Context, int, assistantproxy.Envelope) (io.ReadCloser, error) {
		return scriptedStream(frame2("usage", `{"in":900,"out":100}`), frame2("done", `{"reason":"stop"}`)), nil
	}
	if status, _, _ := c.mustPost(c.adminSession(), c.runBody("explain_failure", c.devRun)); status != http.StatusOK {
		t.Fatalf("status %d", status)
	}
	row := c.request(c.fake.envelope(0).RequestID)
	if row.CostMicros != store.AssistantCostMicros(900, 100, store.AssistantPrice{In: 2, Out: 10}) || !row.Priced {
		t.Fatalf("row = %+v", row)
	}
}

func TestEnvelopeCarriesWhatTheSpecSays(t *testing.T) {
	c := newChatFixture(t, nil, nil)
	session := c.adminSession()
	body := c.runBody("explain_failure", c.devRun)
	body["conversation_id"] = "5b3c2a64-5d7e-4f6b-9a1c-0e2d4f6a8b10"
	if status, _, _ := c.mustPost(session, body); status != http.StatusOK {
		t.Fatalf("status %d", status)
	}
	raw, _ := json.Marshal(c.fake.envelope(0))
	var generic map[string]any
	_ = json.Unmarshal(raw, &generic)
	want := []string{"request_id", "user", "conversation_id", "task", "message", "context", "delegated_token", "provider",
		"model", "provider_config", "policy", "cards", "limits", "disabled_tools"} // live_aws starts off, so its tools are listed
	if len(generic) != len(want) {
		t.Fatalf("envelope keys = %v", generic)
	}
	for _, key := range want {
		if _, ok := generic[key]; !ok {
			t.Fatalf("envelope lacks %q", key)
		}
	}
	env := c.fake.envelope(0)
	if env.Limits.MaxUnits != 60000 || env.Limits.MaxToolCalls != 12 || !env.Cards || env.Provider != "bedrock" ||
		env.ProviderConfig["region"] != "eu-west-1" || env.Model != "deep-model" || env.User.ID != c.admin.ID ||
		env.ConversationID == nil || *env.ConversationID != "5b3c2a64-5d7e-4f6b-9a1c-0e2d4f6a8b10" ||
		env.Context.RunID != c.devRun || env.DelegatedToken == "" {
		t.Fatalf("envelope = %+v", env)
	}
	// A person who has used 180000 of the default 200000 units today has 20000 left.
	c.ledger(c.admin.ID, 150000, 30000, 0, time.Now())
	if status, _, _ := c.mustPost(session, c.runBody("explain_failure", c.devRun)); status != http.StatusOK {
		t.Fatalf("status %d", status)
	}
	if got := c.fake.envelope(1).Limits.MaxUnits; got != 20000 {
		t.Fatalf("max_units = %d, want 20000", got)
	}
}

func TestEnvelopeNamesTheKeySecretForAKeyProvider(t *testing.T) {
	c := newChatFixture(t, func(s *store.AssistantSettings) {
		s.Provider = store.ProviderOpenAI
		s.Providers.OpenAI.KeySecret = "assistant-openai"
		s.Level = store.LevelExplain
		s.Policy.Default = store.LabelPolicy{Send: store.SendAny}
	}, nil)
	if status, _, _ := c.mustPost(c.adminSession(), c.runBody("explain_failure", c.devRun)); status != http.StatusOK {
		t.Fatalf("status %d", status)
	}
	env := c.fake.envelope(0)
	if env.ProviderConfig["key_secret"] != "assistant-openai" || env.Cards {
		t.Fatalf("envelope = %+v", env)
	}
}

func TestAskIsAuditedWithoutTheQuestion(t *testing.T) {
	c := newChatFixture(t, nil, nil)
	body := c.runBody("ask", c.devRun)
	body["message"] = "the-very-private-question"
	if status, _, _ := c.mustPost(c.adminSession(), body); status != http.StatusOK {
		t.Fatalf("status %d", status)
	}
	var asks []store.AuditEntry
	for _, e := range c.auditEntries() {
		if e.Action == "assistant.ask" {
			asks = append(asks, e)
		}
	}
	if len(asks) != 1 || asks[0].ActorID == nil || *asks[0].ActorID != c.admin.ID || asks[0].TargetType != "assistant_request" ||
		asks[0].TargetID != c.fake.envelope(0).RequestID {
		t.Fatalf("ask entries = %+v", asks)
	}
	var detail map[string]any
	if err := json.Unmarshal(asks[0].Detail, &detail); err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(asks[0].Detail), "the-very-private-question") || detail["task"] != "ask" ||
		detail["run_id"] != float64(c.devRun) || detail["request"] != c.fake.envelope(0).RequestID {
		t.Fatalf("detail = %s", asks[0].Detail)
	}
}

func TestChatRefusesBearerTokens(t *testing.T) {
	c := newChatFixture(t, nil, nil)
	raw, _ := json.Marshal(c.runBody("ask", c.devRun))
	req, _ := http.NewRequest(http.MethodPost, c.server.URL+"/api/v1/assistant/chat", strings.NewReader(string(raw)))
	req.Header.Set("Authorization", "Bearer "+c.adminToken)
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	_ = resp.Body.Close()
	if resp.StatusCode != http.StatusForbidden || c.fake.calls() != 0 {
		t.Fatalf("status %d, calls %d", resp.StatusCode, c.fake.calls())
	}
}

func TestChatOffWhenDisabled(t *testing.T) {
	c := newChatFixture(t, func(s *store.AssistantSettings) { s.Enabled = false }, nil)
	status, _, _, _ := c.refusal(c.adminSession(), c.runBody("ask", c.devRun))
	if status != http.StatusNotFound || c.fake.calls() != 0 {
		t.Fatalf("status %d", status)
	}
}

func TestChatBadBodies(t *testing.T) {
	c := newChatFixture(t, nil, nil)
	session := c.adminSession()
	page := func(p string, ids map[string]any) map[string]any {
		ctx := map[string]any{"page": p}
		for k, v := range ids {
			ctx[k] = v
		}
		return ctx
	}
	cases := map[string]map[string]any{
		"unknown task":               {"task": "dance", "message": "hi", "context": page("other", nil)},
		"empty message":              {"task": "ask", "message": "", "context": page("other", nil)},
		"message too long":           {"task": "ask", "message": strings.Repeat("x", 4001), "context": page("other", nil)},
		"unknown page":               {"task": "ask", "message": "hi", "context": page("settings", nil)},
		"failure without run":        {"task": "explain_failure", "message": "hi", "context": page("run", nil)},
		"summary without run":        {"task": "plan_summary", "message": "hi", "context": page("approval", nil)},
		"changes without run":        {"task": "what_changed", "message": "hi", "context": page("run", nil)},
		"job without job":            {"task": "explain_job", "message": "hi", "context": page("job", nil)},
		"deploy without target":      {"task": "check_deploy", "message": "hi", "context": page("service", nil)},
		"deploy service without env": {"task": "check_deploy", "message": "hi", "context": page("service", map[string]any{"service": "s1"})},
		"deploy env without service": {"task": "check_deploy", "message": "hi", "context": page("service", map[string]any{"environment": prodEnvironment})},
		"service name too long":      {"task": "ask", "message": "hi", "context": page("service", map[string]any{"service": strings.Repeat("x", 201), "environment": prodEnvironment})},
		"conversation not uid":       {"task": "ask", "message": "hi", "context": page("other", nil), "conversation_id": "nope"},
		"unknown field":              {"task": "ask", "message": "hi", "context": page("other", nil), "extra": 1},
	}
	for name, body := range cases {
		t.Run(name, func(t *testing.T) {
			status, code, _, _ := c.refusal(session, body)
			if status != http.StatusBadRequest || code != codeInvalid {
				t.Fatalf("status %d code %q", status, code)
			}
		})
	}
	if c.fake.calls() != 0 {
		t.Fatalf("Chat was called")
	}
	// A message of exactly 4000 characters is accepted.
	body := map[string]any{"task": "ask", "message": strings.Repeat("é", 4000), "context": page("other", nil)}
	if status, _, _ := c.mustPost(session, body); status != http.StatusOK {
		t.Fatalf("4000 characters: status %d", status)
	}
}

func TestChatChecksUseAssistantOnTheContextTarget(t *testing.T) {
	c := newChatFixture(t, nil, nil)
	_, devUser := c.userWithID("dev-user", store.Grant{Action: string(auth.UseAssistant), Label: "dev"})
	devSession := c.newSession(devUser)
	if status, _, _, _ := c.refusal(devSession, c.runBody("explain_failure", c.prodRun)); status != http.StatusForbidden {
		t.Fatalf("prod run: status %d", status)
	}
	if status, _, _ := c.mustPost(devSession, c.runBody("explain_failure", c.devRun)); status != http.StatusOK {
		t.Fatalf("dev run: status %d", status)
	}
	if status, _, _, _ := c.refusal(devSession, c.runBody("explain_failure", 999999)); status != http.StatusNotFound {
		t.Fatalf("missing run: status %d", status)
	}
	_, nobody := c.userWithID("nobody")
	ask := map[string]any{"task": "ask", "message": "hi", "context": map[string]any{"page": "other"}}
	if status, _, _, _ := c.refusal(c.newSession(nobody), ask); status != http.StatusForbidden {
		t.Fatalf("no grant anywhere: status %d", status)
	}
	if status, _, _ := c.mustPost(devSession, ask); status != http.StatusOK {
		t.Fatalf("a grant somewhere: status %d", status)
	}
}

func TestChatChecksUseAssistantOnTheContextJob(t *testing.T) {
	c := newChatFixture(t, nil, nil)
	_, other := c.userWithID("other-folder", store.Grant{Action: string(auth.UseAssistant), FolderID: c.createFolder("elsewhere")})
	_, inFolder := c.userWithID("in-folder", store.Grant{Action: string(auth.UseAssistant), FolderID: c.folderID})
	body := map[string]any{"task": "explain_job", "message": "what is this?",
		"context": map[string]any{"page": "job", "job_id": c.jobID}}
	if status, _, _, _ := c.refusal(c.newSession(other), body); status != http.StatusForbidden {
		t.Fatalf("grant in another folder: status %d", status)
	}
	if status, _, _ := c.mustPost(c.newSession(inFolder), body); status != http.StatusOK {
		t.Fatalf("grant in the job's folder: status %d", status)
	}
	missing := map[string]any{"task": "explain_job", "message": "x", "context": map[string]any{"page": "job", "job_id": 999999}}
	if status, _, _, _ := c.refusal(c.adminSession(), missing); status != http.StatusNotFound {
		t.Fatalf("missing job: status %d", status)
	}
}

func TestChatRefusesWhenContextLabelForbidsProvider(t *testing.T) {
	c := newChatFixture(t, func(s *store.AssistantSettings) {
		s.Provider = store.ProviderOpenAI
		s.Providers.OpenAI.KeySecret = "assistant-openai"
		s.Policy.Labels = map[string]store.LabelPolicy{"prod": {Send: store.SendBedrockOnly, Redact: true}}
	}, nil)
	status, code, message, _ := c.refusal(c.adminSession(), c.runBody("explain_failure", c.prodRun))
	if status != http.StatusForbidden || code != "data_policy" ||
		message != "prod data may only go to Bedrock; the assistant is set to OpenAI." {
		t.Fatalf("status %d code %q message %q", status, code, message)
	}
	if c.fake.calls() != 0 {
		t.Fatal("Chat was called")
	}
}

func TestNoForwardWithoutBudget(t *testing.T) {
	cases := map[string]struct {
		units, cost int64
		change      func(*store.AssistantSettings)
		message     string
	}{
		"day": {units: 200000, message: "You have used today's assistant allowance (200,000 units). It resets at 00:00 on "},
		"month": {units: 10, cost: 2_000_000, change: func(s *store.AssistantSettings) { s.Budget.MonthlyUSD = 2 },
			message: "The assistant's monthly budget ($2) is used up. It resets on "},
	}
	for name, tc := range cases {
		t.Run(name, func(t *testing.T) {
			c := newChatFixture(t, tc.change, nil)
			c.ledger(c.admin.ID, tc.units, 0, tc.cost, time.Now())
			rows := c.count("SELECT count(*) FROM assistant_requests")
			status, code, message, _ := c.refusal(c.adminSession(), c.runBody("explain_failure", c.devRun))
			if status != http.StatusTooManyRequests || code != "assistant_budget" || !strings.HasPrefix(message, tc.message) {
				t.Fatalf("status %d code %q message %q", status, code, message)
			}
			if c.fake.calls() != 0 || c.count("SELECT count(*) FROM assistant_requests") != rows ||
				c.count("SELECT count(*) FROM api_tokens WHERE kind = 'assistant'") != 0 {
				t.Fatalf("something was forwarded, stored or minted")
			}
		})
	}
}

func TestThirdTurnIsRefused429(t *testing.T) {
	c := newChatFixture(t, nil, nil)
	held := []*heldStream{newHeldStream(), newHeldStream()}
	c.fake.script = func(_ context.Context, call int, _ assistantproxy.Envelope) (io.ReadCloser, error) {
		if call < len(held) {
			return held[call].r, nil
		}
		return scriptedStream(frame2("done", `{"reason":"stop"}`)), nil
	}
	session := c.adminSession()
	var wg sync.WaitGroup
	for range 2 {
		wg.Add(1)
		go func() {
			defer wg.Done()
			resp, err := c.post(context.Background(), session, c.runBody("explain_failure", c.devRun))
			if err == nil {
				_, _ = io.Copy(io.Discard, resp.Body)
				_ = resp.Body.Close()
			}
		}()
	}
	c.eventually("two turns open", func() bool { return c.fake.calls() == 2 })
	status, code, message, header := c.refusal(session, c.runBody("explain_failure", c.devRun))
	if status != http.StatusTooManyRequests || code != codeTooMany || header.Get("Retry-After") != "5" ||
		message != "You already have two answers in progress." {
		t.Fatalf("status %d code %q message %q retry %q", status, code, message, header.Get("Retry-After"))
	}
	held[0].send(frame2("done", `{"reason":"stop"}`))
	held[0].end()
	held[1].send(frame2("done", `{"reason":"stop"}`))
	held[1].end()
	wg.Wait()
	if status, _, _ := c.mustPost(session, c.runBody("explain_failure", c.devRun)); status != http.StatusOK {
		t.Fatalf("after the turns ended: status %d", status)
	}
}

func TestRelayDropsCards(t *testing.T) {
	card := func(kind string, runID int64) string {
		return frame2("card", fmt.Sprintf(`{"kind":%q,"run_id":%d,"params":{},"reason":"because"}`, kind, runID))
	}
	cases := map[string]struct {
		level   string
		kind    string
		runID   func(*chatFixture) int64
		forward bool
	}{
		"explain level":          {store.LevelExplain, store.CardRerunFailed, func(c *chatFixture) int64 { return c.devRun }, false},
		"kind approve":           {store.LevelSuggest, "approve", func(c *chatFixture) int64 { return c.devRun }, false},
		"missing run":            {store.LevelSuggest, store.CardRerunFailed, func(*chatFixture) int64 { return 999999 }, false},
		"existing run":           {store.LevelSuggest, store.CardRerunFailed, func(c *chatFixture) int64 { return c.devRun }, true},
		"cancel on existing":     {store.LevelSuggest, store.CardCancel, func(c *chatFixture) int64 { return c.devRun }, true},
		"run card without a job": {store.LevelSuggest, store.CardRun, func(*chatFixture) int64 { return 0 }, false},
	}
	for name, tc := range cases {
		t.Run(name, func(t *testing.T) {
			c := newChatFixture(t, func(s *store.AssistantSettings) { s.Level = tc.level }, nil)
			c.fake.script = func(_ context.Context, _ int, e assistantproxy.Envelope) (io.ReadCloser, error) {
				return scriptedStream(card(tc.kind, tc.runID(c)), frame2("done", `{"reason":"stop"}`)), nil
			}
			status, events, _ := c.mustPost(c.adminSession(), c.runBody("explain_failure", c.devRun))
			if status != http.StatusOK {
				t.Fatalf("status %d", status)
			}
			requestID := c.fake.envelope(0).RequestID
			stored := c.count("SELECT count(*) FROM assistant_cards WHERE request_id = $1", requestID)
			if !tc.forward {
				if strings.Join(chatNames(events), ",") != "done" || stored != 0 {
					t.Fatalf("events %v, stored %d", chatNames(events), stored)
				}
				return
			}
			if strings.Join(chatNames(events), ",") != "card,done" || stored != 1 {
				t.Fatalf("events %v, stored %d", chatNames(events), stored)
			}
			var forwarded assistantproxy.CardEvent
			if err := json.Unmarshal([]byte(events[0].Data), &forwarded); err != nil || forwarded.ID == "" {
				t.Fatalf("forwarded card %q: %v", events[0].Data, err)
			}
			if c.count("SELECT count(*) FROM assistant_cards WHERE id = $1 AND user_id = $2 AND request_id = $3",
				forwarded.ID, c.admin.ID, requestID) != 1 {
				t.Fatalf("card %s is not stored for this user and request", forwarded.ID)
			}
		})
	}
}

func TestRelayForwardsARunCardForAnExistingJob(t *testing.T) {
	c := newChatFixture(t, nil, nil)
	c.fake.script = func(context.Context, int, assistantproxy.Envelope) (io.ReadCloser, error) {
		return scriptedStream(
			frame2("card", fmt.Sprintf(`{"kind":"run","job_id":%d,"params":{"environment":"staging"},"reason":"r"}`, c.jobID)),
			frame2("card", `{"kind":"run","job_id":999999,"params":{},"reason":"r"}`),
			frame2("done", `{"reason":"stop"}`)), nil
	}
	_, events, _ := c.mustPost(c.adminSession(), c.runBody("explain_failure", c.devRun))
	if strings.Join(chatNames(events), ",") != "card,done" {
		t.Fatalf("events %v", chatNames(events))
	}
}

func TestAllowanceSpentEndsTheStream(t *testing.T) {
	c := newChatFixture(t, func(s *store.AssistantSettings) { s.Budget.TurnUnits = 1000 }, nil)
	c.fake.script = func(context.Context, int, assistantproxy.Envelope) (io.ReadCloser, error) {
		return scriptedStream(frame2("usage", `{"in":500,"out":100}`), frame2("usage", `{"in":500,"out":100}`),
			frame2("text", `{"text":"never seen"}`)), nil
	}
	_, events, _ := c.mustPost(c.adminSession(), c.runBody("explain_failure", c.devRun))
	if got := strings.Join(chatNames(events), ","); got != "usage,usage,error,done" {
		t.Fatalf("events = %s", got)
	}
	if !strings.Contains(events[2].Data, "assistant_budget") {
		t.Fatalf("error = %s", events[2].Data)
	}
	row := c.request(c.fake.envelope(0).RequestID)
	if row.Outcome != store.OutcomeBudget || row.UnitsIn+row.UnitsOut != 1200 {
		t.Fatalf("row = %+v", row)
	}
}

func TestBrokenStreamKeepsReportedUsage(t *testing.T) {
	c := newChatFixture(t, nil, nil)
	c.fake.script = func(context.Context, int, assistantproxy.Envelope) (io.ReadCloser, error) {
		return scriptedStream(frame2("usage", `{"in":500,"out":50}`), "event: text\ndata: {\"te"), nil
	}
	_, events, _ := c.mustPost(c.adminSession(), c.runBody("explain_failure", c.devRun))
	if got := strings.Join(chatNames(events), ","); got != "usage,error,done" {
		t.Fatalf("events = %s", got)
	}
	row := c.request(c.fake.envelope(0).RequestID)
	if row.Outcome != store.OutcomeError || row.UnitsIn != 500 || row.UnitsOut != 50 {
		t.Fatalf("row = %+v", row)
	}
}

func TestClientDisconnectCancelsAndRevokes(t *testing.T) {
	c := newChatFixture(t, nil, nil)
	held := newHeldStream()
	c.fake.script = func(context.Context, int, assistantproxy.Envelope) (io.ReadCloser, error) { return held.r, nil }
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	resp, err := c.post(ctx, c.adminSession(), c.runBody("explain_failure", c.devRun))
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = resp.Body.Close() }()
	go held.send(frame2("meta", `{}`))
	reader := bufio.NewReader(resp.Body)
	if line, err := reader.ReadString('\n'); err != nil || !strings.HasPrefix(line, "event: meta") {
		t.Fatalf("first line %q: %v", line, err)
	}
	env := c.fake.envelope(0)
	if !c.tokenWorks(env.DelegatedToken) {
		t.Fatal("the token should work while the answer streams")
	}
	cancel()
	c.eventually("the upstream context is cancelled", func() bool { return c.fake.callContext(0).Err() != nil })
	c.eventually("the token is revoked", func() bool { return !c.tokenWorks(env.DelegatedToken) })
	c.eventually("the row is cancelled", func() bool { return c.request(env.RequestID).Outcome == store.OutcomeCancelled })
}

func TestChatRevokesTheTokenOnEveryExit(t *testing.T) {
	cases := map[string]struct {
		script func(context.Context, int, assistantproxy.Envelope) (io.ReadCloser, error)
		deps   func(*Deps)
	}{
		"normal end": {script: func(context.Context, int, assistantproxy.Envelope) (io.ReadCloser, error) {
			return scriptedStream(frame2("done", `{"reason":"stop"}`)), nil
		}},
		"upstream error event": {script: func(context.Context, int, assistantproxy.Envelope) (io.ReadCloser, error) {
			return scriptedStream(frame2("error", `{"code":"boom","message":"x"}`), frame2("done", `{"reason":"error"}`)), nil
		}},
		"upstream closes early": {script: func(context.Context, int, assistantproxy.Envelope) (io.ReadCloser, error) {
			return scriptedStream(frame2("text", `{"text":"half"}`)), nil
		}},
		"turn timeout": {
			script: func(context.Context, int, assistantproxy.Envelope) (io.ReadCloser, error) {
				return newHeldStream().r, nil
			},
			deps: func(d *Deps) { d.AssistantTurnTimeout = 50 * time.Millisecond },
		},
		"chat fails": {script: func(context.Context, int, assistantproxy.Envelope) (io.ReadCloser, error) {
			return nil, assistantproxy.ErrUnavailable
		}},
	}
	for name, tc := range cases {
		t.Run(name, func(t *testing.T) {
			c := newChatFixture(t, nil, tc.deps)
			c.fake.script = tc.script
			status, _, _ := c.mustPost(c.adminSession(), c.runBody("explain_failure", c.devRun))
			if name == "chat fails" && status != http.StatusServiceUnavailable {
				t.Fatalf("status %d, want 503", status)
			}
			env := c.fake.envelope(0)
			if c.tokenWorks(env.DelegatedToken) {
				t.Fatal("the token still works")
			}
			if row := c.request(env.RequestID); row.EndedAt == nil || row.Outcome == store.OutcomeOpen {
				t.Fatalf("row = %+v", row)
			}
		})
	}
}

func TestChatUnavailableAnswersCode(t *testing.T) {
	c := newChatFixture(t, nil, nil)
	c.fake.script = func(context.Context, int, assistantproxy.Envelope) (io.ReadCloser, error) {
		return nil, assistantproxy.ErrUnavailable
	}
	status, code, _, _ := c.refusal(c.adminSession(), c.runBody("explain_failure", c.devRun))
	if status != http.StatusServiceUnavailable || code != "assistant_unavailable" {
		t.Fatalf("status %d code %q", status, code)
	}
	if got := c.request(c.fake.envelope(0).RequestID).Outcome; got != store.OutcomeError {
		t.Fatalf("outcome = %s", got)
	}
}

func TestTokenAppearsNowhere(t *testing.T) {
	c := newChatFixture(t, nil, nil)
	_, events, _ := c.mustPost(c.adminSession(), c.runBody("explain_failure", c.devRun))
	token := c.fake.envelope(0).DelegatedToken
	if token == "" {
		t.Fatal("no token was sent to the assistant")
	}
	for _, e := range events {
		if strings.Contains(e.Data, token) {
			t.Fatalf("token in a frame sent to the browser")
		}
	}
	for _, e := range c.auditEntries() {
		if strings.Contains(string(e.Detail), token) {
			t.Fatalf("token in the audit log")
		}
	}
	if strings.Contains(c.logs.String(), token) {
		t.Fatal("token in the log")
	}
}

// A feature an administrator turned off is refused for everyone, before a request row or a token exists.
func TestChatRefusesATaskThatIsSwitchedOff(t *testing.T) {
	c := newChatFixture(t, func(s *store.AssistantSettings) {
		s.Features.Off = []string{assistantproxy.TaskPlanSummary}
	}, nil)
	rows := c.count("SELECT count(*) FROM assistant_requests")
	status, code, message, _ := c.refusal(c.adminSession(), c.runBody("plan_summary", c.devRun))
	if status != http.StatusForbidden || code != "assistant_feature_off" || message != "This assistant feature is turned off by an admin." {
		t.Fatalf("status %d code %q message %q", status, code, message)
	}
	if c.fake.calls() != 0 || c.count("SELECT count(*) FROM assistant_requests") != rows ||
		c.count("SELECT count(*) FROM api_tokens WHERE kind = 'assistant'") != 0 {
		t.Fatal("a refused feature left a request row or a token, or reached the assistant")
	}
	// Other tasks still answer.
	if status, _, _ := c.mustPost(c.adminSession(), c.runBody("explain_failure", c.devRun)); status != http.StatusOK {
		t.Fatalf("explain_failure: status %d", status)
	}
}

// A feature whose tool is off is stopped, and refused the same way.
func TestChatRefusesATaskWhoseToolIsSwitchedOff(t *testing.T) {
	c := newChatFixture(t, func(s *store.AssistantSettings) {
		s.Features.CategoriesOff = []string{"runs"}
	}, nil)
	status, code, _, _ := c.refusal(c.adminSession(), c.runBody("explain_failure", c.devRun))
	if status != http.StatusForbidden || code != "assistant_feature_off" || c.fake.calls() != 0 {
		t.Fatalf("status %d code %q calls %d", status, code, c.fake.calls())
	}
	if c.count("SELECT count(*) FROM assistant_requests") != 0 {
		t.Fatal("a stopped feature left a request row")
	}
}

func TestEnvelopeCarriesTheDisabledTools(t *testing.T) {
	c := newChatFixture(t, func(s *store.AssistantSettings) {
		s.Features.CategoriesOff = []string{"approvals_queue"}
		s.Features.ToolsOff = []string{"get_job"}
	}, nil)
	if status, _, _ := c.mustPost(c.adminSession(), c.runBody("explain_failure", c.devRun)); status != http.StatusOK {
		t.Fatalf("status %d", status)
	}
	want := []string{"get_job", "get_queue", "get_run_blockers", "list_approvals", "list_freezes"}
	if got := c.fake.envelope(0).DisabledTools; !reflect.DeepEqual(got, want) {
		t.Fatalf("disabled_tools = %v, want %v", got, want)
	}
}

func (c *chatFixture) serviceBody(service, environment string) map[string]any {
	return map[string]any{"task": "check_deploy", "message": "is it healthy?",
		"context": map[string]any{"page": "service", "service": service, "environment": environment}}
}

func TestChatChecksUseAssistantOnTheContextService(t *testing.T) {
	c := newChatFixture(t, func(s *store.AssistantSettings) { s.Features.CategoriesOff = nil }, nil)
	_, devUser := c.userWithID("dev-user", store.Grant{Action: string(auth.UseAssistant), Label: "dev"})
	devSession := c.newSession(devUser)
	if status, _, _, _ := c.refusal(devSession, c.serviceBody("s1", prodEnvironment)); status != http.StatusForbidden {
		t.Fatalf("prod service with a dev grant: status %d", status)
	}
	if status, _, _ := c.mustPost(devSession, c.serviceBody("s1", devEnvironment)); status != http.StatusOK {
		t.Fatalf("dev service with a dev grant: status %d", status)
	}
	if status, _, _, _ := c.refusal(c.adminSession(), c.serviceBody("nope", prodEnvironment)); status != http.StatusNotFound {
		t.Fatalf("unknown service: status %d", status)
	}
	if status, _, _, _ := c.refusal(c.adminSession(), c.serviceBody("s1", "nowhere")); status != http.StatusNotFound {
		t.Fatalf("unknown environment: status %d", status)
	}
	status, _, _ := c.mustPost(c.adminSession(), c.serviceBody("s1", prodEnvironment))
	if status != http.StatusOK {
		t.Fatalf("admin: status %d", status)
	}
	last := c.fake.envelope(c.fake.calls() - 1)
	if last.Context.Service != "s1" || last.Context.Environment != prodEnvironment || last.Task != assistantproxy.TaskCheckDeploy {
		t.Errorf("envelope = %+v, want check_deploy about s1 in %s", last, prodEnvironment)
	}
}

func TestChatRefusesWhenContextServiceLabelForbidsProvider(t *testing.T) {
	c := newChatFixture(t, func(s *store.AssistantSettings) {
		s.Features.CategoriesOff = nil
		s.Provider = store.ProviderOpenAI
		s.Providers.OpenAI.KeySecret = "assistant-openai"
		s.Policy.Labels = map[string]store.LabelPolicy{"prod": {Send: store.SendBedrockOnly, Redact: true}}
	}, nil)
	status, code, _, _ := c.refusal(c.adminSession(), c.serviceBody("s1", prodEnvironment))
	if status != http.StatusForbidden || code != "data_policy" {
		t.Fatalf("status %d code %q, want 403 data_policy", status, code)
	}
	if c.fake.calls() != 0 {
		t.Fatalf("Chat was called")
	}
}

// Live AWS checks start off, which stops check_deploy until an admin turns the category on.
func TestChatRefusesCheckDeployWhileLiveAWSIsOff(t *testing.T) {
	c := newChatFixture(t, nil, nil)
	status, code, _, _ := c.refusal(c.adminSession(), c.serviceBody("s1", prodEnvironment))
	if status != http.StatusForbidden || code != "assistant_feature_off" || c.fake.calls() != 0 {
		t.Fatalf("status %d code %q calls %d, want 403 assistant_feature_off and no call", status, code, c.fake.calls())
	}
}
