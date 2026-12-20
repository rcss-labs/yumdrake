package server

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"reflect"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/rcss-labs/yumdrake/assistant/internal/convo"
	"github.com/rcss-labs/yumdrake/assistant/internal/redact"
	"github.com/rcss-labs/yumdrake/assistant/internal/wire"
)

type memStore struct {
	mu       sync.Mutex
	convs    map[string]convo.Conversation
	messages map[string][]convo.Message
	entries  map[string][]redact.Entry
}

func newMemStore() *memStore {
	return &memStore{
		convs:    map[string]convo.Conversation{},
		messages: map[string][]convo.Message{},
		entries:  map[string][]redact.Entry{},
	}
}

func (m *memStore) seed(c convo.Conversation, msgs []convo.Message, entries []redact.Entry) {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.convs[c.ID] = c
	m.messages[c.ID] = msgs
	m.entries[c.ID] = entries
}

func (m *memStore) Create(_ context.Context, c convo.Conversation) error {
	m.seed(c, nil, nil)
	return nil
}

func (m *memStore) Get(_ context.Context, userID int64, id string) (convo.Conversation, []convo.Message, []redact.Entry, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	c, ok := m.convs[id]
	if !ok || c.UserID != userID {
		return convo.Conversation{}, nil, nil, convo.ErrNotFound
	}
	return c, m.messages[id], m.entries[id], nil
}

func (m *memStore) List(_ context.Context, userID int64, limit int) ([]convo.Conversation, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	var out []convo.Conversation
	for _, c := range m.convs {
		if c.UserID == userID && len(out) < limit {
			out = append(out, c)
		}
	}
	return out, nil
}

func (m *memStore) Append(context.Context, int64, string, []convo.Message, []redact.Entry, []string, time.Time) error {
	return nil
}

func (m *memStore) FindPlanSummary(context.Context, int64, int64, string) (string, bool, error) {
	return "", false, nil
}

func (m *memStore) Delete(_ context.Context, userID int64, id string) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	c, ok := m.convs[id]
	if !ok || c.UserID != userID {
		return convo.ErrNotFound
	}
	delete(m.convs, id)
	delete(m.messages, id)
	delete(m.entries, id)
	return nil
}

func (m *memStore) DeleteUser(_ context.Context, userID int64) (int64, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	var n int64
	for id, c := range m.convs {
		if c.UserID == userID {
			delete(m.convs, id)
			n++
		}
	}
	return n, nil
}

func (m *memStore) DeleteOlderThan(context.Context, time.Time) (int64, error) { return 0, nil }

type fakeTester struct {
	got    wire.TestRequest
	result wire.TestResult
}

func (f *fakeTester) Test(_ context.Context, req wire.TestRequest) wire.TestResult {
	f.got = req
	return f.result
}

func handlerRoutes(store convo.Store, tester Tester, info wire.Info) http.Handler {
	return New(Deps{SharedKey: testKey, Conversations: store, Tester: tester, Info: info}).Handler()
}

func serve(t *testing.T, h http.Handler, method, target, body string) *httptest.ResponseRecorder {
	t.Helper()
	req := httptest.NewRequest(method, target, strings.NewReader(body))
	req.Header.Set("Authorization", "Bearer "+testKey)
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	return rec
}

func expectStatus(t *testing.T, rec *httptest.ResponseRecorder, want int) {
	t.Helper()
	if rec.Code != want {
		t.Fatalf("status %d, want %d; body %q", rec.Code, want, rec.Body.String())
	}
}

const (
	convoOne   = "11111111-1111-4111-8111-111111111111"
	convoTwo   = "22222222-2222-4222-8222-222222222222"
	convoOther = "33333333-3333-4333-8333-333333333333"
)

func seededConvo(id string, user int64, title string) convo.Conversation {
	now := time.Date(2026, 12, 10, 9, 30, 0, 0, time.UTC)
	return convo.Conversation{
		ID: id, UserID: user, Task: "ask", Title: title,
		Context: json.RawMessage(`{"page":"run","run_id":4812}`), Provider: "anthropic",
		CreatedAt: now, UpdatedAt: now,
	}
}

func TestListNeedsAUser(t *testing.T) {
	h := handlerRoutes(newMemStore(), &fakeTester{}, wire.Info{})
	for _, target := range []string{"/v1/conversations", "/v1/conversations?user=0", "/v1/conversations?user=-3", "/v1/conversations?user=abc"} {
		expectStatus(t, serve(t, h, http.MethodGet, target, ""), http.StatusBadRequest)
	}
}

func TestListReturnsOnlyTheOwnersConversations(t *testing.T) {
	store := newMemStore()
	store.seed(seededConvo(convoOne, 1, "disk alert"), nil, nil)
	store.seed(seededConvo(convoOther, 2, "someone else"), nil, nil)
	h := handlerRoutes(store, &fakeTester{}, wire.Info{})

	rec := serve(t, h, http.MethodGet, "/v1/conversations?user=1", "")
	expectStatus(t, rec, http.StatusOK)
	var body struct {
		Conversations []wire.ConversationSummary `json:"conversations"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &body); err != nil {
		t.Fatal(err)
	}
	if len(body.Conversations) != 1 || body.Conversations[0].ID != convoOne || body.Conversations[0].Title != "disk alert" {
		t.Fatalf("conversations %+v, want only %s", body.Conversations, convoOne)
	}
}

func TestGetRestoresPlaceholdersForTheOwner(t *testing.T) {
	store := newMemStore()
	conv := seededConvo(convoOne, 1, "disk alert")
	msgs := []convo.Message{
		{Seq: 1, Role: "user", Content: json.RawMessage(`{"text":"is host-1 up?"}`)},
		{Seq: 2, Role: "assistant", Content: json.RawMessage(
			`{"text":"host-1 is down","tools":[{"name":"get_run","args":"host-1","status":"ok"}],` +
				`"citations":[{"n":1,"handle":"log:4812:3:77","kind":"log","quote":"host-1 refused"}],"cards":[],"risk":null}`)},
	}
	entries := []redact.Entry{{Placeholder: "host-1", Kind: "host", Value: "db-prod-3.internal.example.com"}}
	store.seed(conv, msgs, entries)
	h := handlerRoutes(store, &fakeTester{}, wire.Info{})

	rec := serve(t, h, http.MethodGet, "/v1/conversations/"+convoOne+"?user=1", "")
	expectStatus(t, rec, http.StatusOK)
	var got wire.Conversation
	if err := json.Unmarshal(rec.Body.Bytes(), &got); err != nil {
		t.Fatal(err)
	}
	if got.Context.Page != "run" || got.Context.RunID != 4812 {
		t.Errorf("context %+v, want page run and run 4812", got.Context)
	}
	if len(got.Messages) != 2 || got.Messages[0].Role != "user" || got.Messages[1].Role != "assistant" {
		t.Fatalf("messages %+v, want a user then an assistant message", got.Messages)
	}
	answer := got.Messages[1]
	if answer.Text != "db-prod-3.internal.example.com is down" {
		t.Errorf("text %q, want the hostname restored", answer.Text)
	}
	if len(answer.Tools) != 1 || answer.Tools[0].Args != "db-prod-3.internal.example.com" {
		t.Errorf("tools %+v, want the argument restored", answer.Tools)
	}
	if len(answer.Citations) != 1 || answer.Citations[0].Quote != "db-prod-3.internal.example.com refused" {
		t.Errorf("citations %+v, want the quote restored", answer.Citations)
	}
}

func TestGetOfAnotherUsersConversationIs404(t *testing.T) {
	store := newMemStore()
	store.seed(seededConvo(convoOne, 1, "disk alert"), nil, nil)
	h := handlerRoutes(store, &fakeTester{}, wire.Info{})
	expectStatus(t, serve(t, h, http.MethodGet, "/v1/conversations/"+convoOne+"?user=2", ""), http.StatusNotFound)
}

func TestDelete(t *testing.T) {
	store := newMemStore()
	store.seed(seededConvo(convoOne, 1, "disk alert"), nil, nil)
	h := handlerRoutes(store, &fakeTester{}, wire.Info{})

	expectStatus(t, serve(t, h, http.MethodDelete, "/v1/conversations/"+convoOne+"?user=2", ""), http.StatusNotFound)
	expectStatus(t, serve(t, h, http.MethodDelete, "/v1/conversations/"+convoOne+"?user=1", ""), http.StatusNoContent)
	expectStatus(t, serve(t, h, http.MethodGet, "/v1/conversations/"+convoOne+"?user=1", ""), http.StatusNotFound)
	expectStatus(t, serve(t, h, http.MethodDelete, "/v1/conversations/"+convoOne+"?user=1", ""), http.StatusNotFound)
}

func TestDeleteUserConversations(t *testing.T) {
	store := newMemStore()
	store.seed(seededConvo(convoOne, 1, "disk alert"), nil, nil)
	store.seed(seededConvo(convoTwo, 1, "deploy"), nil, nil)
	store.seed(seededConvo(convoOther, 2, "someone else"), nil, nil)
	h := handlerRoutes(store, &fakeTester{}, wire.Info{})

	rec := serve(t, h, http.MethodDelete, "/v1/users/1/conversations", "")
	expectStatus(t, rec, http.StatusOK)
	if got := strings.TrimSpace(rec.Body.String()); got != `{"deleted":2}` {
		t.Errorf("body %q, want deleted 2", got)
	}
	expectStatus(t, serve(t, h, http.MethodGet, "/v1/conversations/"+convoOther+"?user=2", ""), http.StatusOK)
}

func TestTestRoute(t *testing.T) {
	tester := &fakeTester{result: wire.TestResult{OK: true, Reply: "pong"}}
	h := handlerRoutes(newMemStore(), tester, wire.Info{})

	body := `{"provider":"anthropic","model":"claude-haiku-5-5","provider_config":{"region":"eu-central-1"}}`
	rec := serve(t, h, http.MethodPost, "/v1/test", body)
	expectStatus(t, rec, http.StatusOK)
	if tester.got.Provider != "anthropic" || tester.got.Model != "claude-haiku-5-5" || tester.got.Config["region"] != "eu-central-1" {
		t.Errorf("tester got %+v, want the request with provider_config", tester.got)
	}
	var result wire.TestResult
	if err := json.Unmarshal(rec.Body.Bytes(), &result); err != nil {
		t.Fatal(err)
	}
	if !result.OK || result.Reply != "pong" {
		t.Errorf("result %+v, want the tester's answer", result)
	}

	tester.got = wire.TestRequest{}
	expectStatus(t, serve(t, h, http.MethodPost, "/v1/test", `{"provider":"anthropic","bogus":1}`), http.StatusBadRequest)
	if tester.got.Provider != "" {
		t.Errorf("tester called for a body with an unknown field")
	}
}

func TestInfo(t *testing.T) {
	want := wire.Info{Version: "test-1", SecretsPrefix: "yumdrake/assistant/", EnvKeys: []string{"openai"}, AllowFake: false}
	h := handlerRoutes(newMemStore(), &fakeTester{}, want)
	rec := serve(t, h, http.MethodGet, "/v1/info", "")
	expectStatus(t, rec, http.StatusOK)
	var got wire.Info
	if err := json.Unmarshal(rec.Body.Bytes(), &got); err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(got, want) {
		t.Errorf("info %+v, want %+v", got, want)
	}
}

// An answer stored before the panel redesign has no request id, model, units or seconds; it still renders, and the
// new fields stay out of its JSON.
func TestGetRendersOldAndNewStoredAnswers(t *testing.T) {
	store := newMemStore()
	msgs := []convo.Message{
		{Seq: 1, Role: "user", Content: json.RawMessage(`{"text":"first"}`)},
		{Seq: 2, Role: "assistant", Content: json.RawMessage(`{"text":"old answer","tools":[],"citations":[],"cards":[],"risk":null}`)},
		{Seq: 3, Role: "user", Content: json.RawMessage(`{"text":"second"}`)},
		{Seq: 4, Role: "assistant", Content: json.RawMessage(
			`{"text":"new answer","tools":[],"citations":[],"cards":[],"risk":null,` +
				`"request_id":"9d7c1f0e-8d4a-4c3b-9a2e-1f0e8d4a4c3b","model":"sonnet","units":18420,"seconds":12}`)},
	}
	store.seed(seededConvo(convoOne, 1, "disk alert"), msgs, nil)
	h := handlerRoutes(store, &fakeTester{}, wire.Info{})

	rec := serve(t, h, http.MethodGet, "/v1/conversations/"+convoOne+"?user=1", "")
	expectStatus(t, rec, http.StatusOK)
	var got wire.Conversation
	if err := json.Unmarshal(rec.Body.Bytes(), &got); err != nil {
		t.Fatal(err)
	}
	old, fresh := got.Messages[1], got.Messages[3]
	if old.Text != "old answer" || old.RequestID != "" || old.Units != 0 {
		t.Errorf("old answer = %+v, want its text and no request fields", old)
	}
	if fresh.RequestID != "9d7c1f0e-8d4a-4c3b-9a2e-1f0e8d4a4c3b" || fresh.Model != "sonnet" || fresh.Units != 18420 || fresh.Seconds != 12 {
		t.Errorf("new answer = %+v, want its request id, model, units and seconds", fresh)
	}
	if strings.Contains(rec.Body.String(), `"request_id":""`) {
		t.Errorf("body has an empty request id: %s", rec.Body.String())
	}
}

// Each row of the list says where the question was asked, so the history can show "Run #4812".
func TestListSummariesCarryTheContext(t *testing.T) {
	store := newMemStore()
	store.seed(seededConvo(convoOne, 1, "disk alert"), nil, nil)
	h := handlerRoutes(store, &fakeTester{}, wire.Info{})

	rec := serve(t, h, http.MethodGet, "/v1/conversations?user=1", "")
	expectStatus(t, rec, http.StatusOK)
	var body struct {
		Conversations []wire.ConversationSummary `json:"conversations"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &body); err != nil {
		t.Fatal(err)
	}
	if got := body.Conversations[0].Context; got.Page != "run" || got.RunID != 4812 {
		t.Fatalf("summary context = %+v, want page run and run 4812", got)
	}
}
