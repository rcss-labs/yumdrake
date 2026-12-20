package gemini

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"

	"google.golang.org/genai"

	"github.com/rcss-labs/yumdrake/assistant/internal/provider"
)

type recorded struct {
	path   string
	header http.Header
	body   []byte
}

// replay serves the named fixtures in order (the last one repeats) and records each request.
type replay struct {
	t        *testing.T
	mu       sync.Mutex
	requests []recorded
	steps    []step
}

type step struct {
	fixture string // file under testdata, or "" to use status/body
	status  int
	body    string
	// cutAfter makes the connection drop after the fixture body (no finish chunk).
	cut bool
}

func newProvider(t *testing.T, steps ...step) (provider.Provider, *replay) {
	t.Helper()
	rp := &replay{t: t, steps: steps}
	srv := httptest.NewServer(rp)
	t.Cleanup(srv.Close)
	p, err := New(context.Background(), "test-key", srv.Client(), srv.URL)
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	return p, rp
}

func (rp *replay) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	body, _ := io.ReadAll(r.Body)
	rp.mu.Lock()
	n := len(rp.requests)
	rp.requests = append(rp.requests, recorded{path: r.URL.Path, header: r.Header.Clone(), body: body})
	s := rp.steps[min(n, len(rp.steps)-1)]
	rp.mu.Unlock()
	if s.status != 0 {
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(s.status)
		_, _ = io.WriteString(w, s.body)
		return
	}
	data, err := os.ReadFile(filepath.Join("testdata", s.fixture))
	if err != nil {
		rp.t.Errorf("fixture: %v", err)
		w.WriteHeader(500)
		return
	}
	w.Header().Set("Content-Type", "text/event-stream")
	_, _ = w.Write(data)
	if s.cut {
		if h, ok := w.(http.Hijacker); ok {
			// Dropping the connection without the terminating chunk breaks the stream mid-body.
			w.(http.Flusher).Flush()
			conn, _, _ := h.Hijack()
			_ = conn.Close()
		}
	}
}

func (rp *replay) count() int {
	rp.mu.Lock()
	defer rp.mu.Unlock()
	return len(rp.requests)
}

func (rp *replay) body(t *testing.T, i int) map[string]any {
	t.Helper()
	rp.mu.Lock()
	defer rp.mu.Unlock()
	var m map[string]any
	if err := json.Unmarshal(rp.requests[i].body, &m); err != nil {
		t.Fatalf("request %d is not JSON: %v", i, err)
	}
	return m
}

func baseRequest() provider.Request {
	return provider.Request{
		Model:  "gemini-any-name",
		System: "You are the assistant.",
		Messages: []provider.Message{
			{Role: provider.RoleUser, Parts: []provider.Part{{Text: "hi"}}},
		},
		Tools: []provider.ToolDef{{
			Name:        "get_run",
			Description: "Read a run",
			Schema:      json.RawMessage(`{"type":"object","properties":{"run_id":{"type":"string"}},"required":["run_id"],"additionalProperties":false}`),
		}},
		MaxOutput: 512,
	}
}

func drain(t *testing.T, p provider.Provider, req provider.Request) ([]provider.Event, error) {
	t.Helper()
	s, err := p.Stream(context.Background(), req)
	if err != nil {
		return nil, err
	}
	defer func() { _ = s.Close() }()
	var evs []provider.Event
	for {
		ev, err := s.Next()
		if errors.Is(err, io.EOF) {
			return evs, nil
		}
		if err != nil {
			return evs, err
		}
		evs = append(evs, ev)
	}
}

func sumUsage(evs []provider.Event) provider.Usage {
	var u provider.Usage
	for _, e := range evs {
		if e.Kind == provider.EventUsage {
			u.In += e.Usage.In
			u.Out += e.Usage.Out
		}
	}
	return u
}

func stopOf(t *testing.T, evs []provider.Event) provider.StopReason {
	t.Helper()
	if len(evs) == 0 || evs[len(evs)-1].Kind != provider.EventStop {
		t.Fatalf("stream does not end with a stop event: %+v", evs)
	}
	return evs[len(evs)-1].StopReason
}

func TestTextStream(t *testing.T) {
	p, _ := newProvider(t, step{fixture: "text.sse"})
	evs, err := drain(t, p, baseRequest())
	if err != nil {
		t.Fatal(err)
	}
	var text string
	for _, e := range evs {
		if e.Kind == provider.EventTextDelta {
			text += e.Text
		}
	}
	if text != "Hello, world" {
		t.Fatalf("text = %q", text)
	}
	if got := stopOf(t, evs); got != provider.StopEnd {
		t.Fatalf("stop = %q", got)
	}
	// Cumulative chunk usage (12/1, 12/3, 12/5) must sum to one call's usage, not three.
	if u := sumUsage(evs); u != (provider.Usage{In: 12, Out: 5}) {
		t.Fatalf("usage = %+v", u)
	}
}

func TestTwoParallelToolCalls(t *testing.T) {
	p, _ := newProvider(t, step{fixture: "two_calls.sse"})
	evs, err := drain(t, p, baseRequest())
	if err != nil {
		t.Fatal(err)
	}
	var calls []*provider.ToolCall
	for _, e := range evs {
		if e.Kind == provider.EventToolCall {
			calls = append(calls, e.ToolCall)
		}
	}
	if len(calls) != 2 {
		t.Fatalf("calls = %d", len(calls))
	}
	if calls[0].ID != "call-1-0" || calls[1].ID != "call-1-1" {
		t.Fatalf("ids = %q %q", calls[0].ID, calls[1].ID)
	}
	if calls[0].Name != "get_run" || string(calls[0].Args) != `{"run_id":"r-1"}` || string(calls[1].Args) != `{"run_id":"r-2"}` {
		t.Fatalf("calls = %+v %+v", calls[0], calls[1])
	}
	if got := stopOf(t, evs); got != provider.StopToolUse {
		t.Fatalf("stop = %q", got)
	}
}

func TestUsage(t *testing.T) {
	p, _ := newProvider(t, step{fixture: "usage_cached.sse"})
	evs, err := drain(t, p, baseRequest())
	if err != nil {
		t.Fatal(err)
	}
	// Input 3210 already includes the 3000 cached tokens; output is 40 + 10 thinking.
	if u := sumUsage(evs); u != (provider.Usage{In: 3210, Out: 50}) {
		t.Fatalf("usage = %+v", u)
	}
}

func TestRefusal(t *testing.T) {
	for _, fixture := range []string{"refusal_finish.sse", "refusal_prompt.sse"} {
		p, _ := newProvider(t, step{fixture: fixture})
		evs, err := drain(t, p, baseRequest())
		if err != nil {
			t.Fatalf("%s: %v", fixture, err)
		}
		if got := stopOf(t, evs); got != provider.StopRefusal {
			t.Fatalf("%s: stop = %q", fixture, got)
		}
	}
}

func TestMaxTokensIsMaxOutput(t *testing.T) {
	p, _ := newProvider(t, step{fixture: "max_tokens.sse"})
	evs, err := drain(t, p, baseRequest())
	if err != nil {
		t.Fatal(err)
	}
	if got := stopOf(t, evs); got != provider.StopMaxOutput {
		t.Fatalf("stop = %q", got)
	}
}

func TestMidStreamError(t *testing.T) {
	p, _ := newProvider(t, step{fixture: "truncated.sse", cut: true})
	evs, err := drain(t, p, baseRequest())
	var pe *provider.Error
	if !errors.As(err, &pe) {
		t.Fatalf("err = %v, want *provider.Error", err)
	}
	var text string
	for _, e := range evs {
		if e.Kind == provider.EventTextDelta {
			text += e.Text
		}
		if e.Kind == provider.EventStop {
			t.Fatalf("a broken stream must not stop cleanly")
		}
	}
	if text != "one two" {
		t.Fatalf("deltas = %q", text)
	}
}

func TestRequestShape(t *testing.T) {
	p, rp := newProvider(t, step{fixture: "text.sse"})
	if _, err := drain(t, p, baseRequest()); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(rp.requests[0].path, "gemini-any-name:streamGenerateContent") {
		t.Fatalf("path = %q", rp.requests[0].path)
	}
	if rp.requests[0].header.Get("x-goog-api-key") != "test-key" {
		t.Fatal("api key header missing")
	}
	body := rp.body(t, 0)
	raw := string(rp.requests[0].body)
	for _, banned := range []string{"temperature", "topP", "topK", "toolConfig", "thinkingConfig"} {
		if strings.Contains(raw, banned) {
			t.Errorf("request carries %q: %s", banned, raw)
		}
	}
	sys, _ := json.Marshal(body["systemInstruction"])
	if !strings.Contains(string(sys), "You are the assistant.") {
		t.Errorf("system instruction = %s", sys)
	}
	if !strings.Contains(raw, `"functionDeclarations"`) || !strings.Contains(raw, `"get_run"`) {
		t.Errorf("tools missing: %s", raw)
	}
	gc, _ := body["generationConfig"].(map[string]any)
	if gc["maxOutputTokens"] != float64(512) {
		t.Errorf("generationConfig = %v", gc)
	}
	// The system prompt goes in systemInstruction only.
	contents, _ := json.Marshal(body["contents"])
	if strings.Contains(string(contents), "You are the assistant.") {
		t.Errorf("system text leaked into contents: %s", contents)
	}
}

func TestToolResultsGoBackWithTheRightIDs(t *testing.T) {
	p, rp := newProvider(t, step{fixture: "two_calls.sse"}, step{fixture: "final_text.sse"})
	req := baseRequest()
	evs, err := drain(t, p, req)
	if err != nil {
		t.Fatal(err)
	}
	var assistant provider.Message
	assistant.Role = provider.RoleAssistant
	for _, e := range evs {
		switch e.Kind {
		case provider.EventOpaque:
			assistant.Parts = append(assistant.Parts, provider.Part{Opaque: e.Opaque})
		case provider.EventToolCall:
			assistant.Parts = append(assistant.Parts, provider.Part{ToolCall: e.ToolCall})
		}
	}
	// Results arrive in the opposite order: they must still be matched by id.
	req.Messages = append(req.Messages, assistant, provider.Message{Role: provider.RoleUser, Parts: []provider.Part{
		{ToolResult: &provider.ToolResult{CallID: "call-1-1", Content: "second result"}},
		{ToolResult: &provider.ToolResult{CallID: "call-1-0", Content: "first result", IsError: true}},
	}})
	if _, err := drain(t, p, req); err != nil {
		t.Fatal(err)
	}
	type fcPart struct {
		FunctionCall *struct {
			Name string
			Args map[string]any
		}
		FunctionResponse *struct {
			Name     string
			Response map[string]any
		}
		ThoughtSignature string
	}
	var second struct {
		Contents []struct {
			Role  string
			Parts []fcPart
		}
	}
	if err := json.Unmarshal(rp.requests[1].body, &second); err != nil {
		t.Fatal(err)
	}
	if len(second.Contents) != 3 {
		t.Fatalf("contents = %d: %s", len(second.Contents), rp.requests[1].body)
	}
	model, user := second.Contents[1], second.Contents[2]
	if model.Role != "model" || len(model.Parts) != 2 || model.Parts[0].FunctionCall == nil || model.Parts[1].FunctionCall == nil {
		t.Fatalf("model turn = %+v", model)
	}
	if model.Parts[0].ThoughtSignature != "c2lnLW9uZQ==" {
		t.Errorf("thought signature not replayed: %+v", model.Parts[0])
	}
	if user.Role != "user" || len(user.Parts) != 2 {
		t.Fatalf("results are not returned together in one turn: %+v", user)
	}
	// Order is the call order (r-1 then r-2), each result matched by id.
	if got := user.Parts[0].FunctionResponse.Response["error"]; got != "first result" {
		t.Errorf("first response = %v", user.Parts[0].FunctionResponse.Response)
	}
	if got := user.Parts[1].FunctionResponse.Response["output"]; got != "second result" {
		t.Errorf("second response = %v", user.Parts[1].FunctionResponse.Response)
	}
	if user.Parts[0].FunctionResponse.Name != "get_run" {
		t.Errorf("response name = %q", user.Parts[0].FunctionResponse.Name)
	}
}

func TestSystemAndToolsAreByteStable(t *testing.T) {
	p, rp := newProvider(t, step{fixture: "text.sse"})
	for range 2 {
		if _, err := drain(t, p, baseRequest()); err != nil {
			t.Fatal(err)
		}
	}
	a, b := rp.body(t, 0), rp.body(t, 1)
	for _, k := range []string{"systemInstruction", "tools"} {
		x, _ := json.Marshal(a[k])
		y, _ := json.Marshal(b[k])
		if string(x) != string(y) || len(x) == 0 || string(x) == "null" {
			t.Errorf("%s differs: %s vs %s", k, x, y)
		}
	}
}

func TestErrorHasNoBody(t *testing.T) {
	p, _ := newProvider(t, step{status: 400, body: `{"error":{"code":400,"message":"sk-leak bad key","status":"INVALID_ARGUMENT"}}`})
	_, err := drain(t, p, baseRequest())
	var pe *provider.Error
	if !errors.As(err, &pe) {
		t.Fatalf("err = %v", err)
	}
	if strings.Contains(err.Error(), "sk-leak") || strings.Contains(pe.Err.Error(), "sk-leak") {
		t.Fatalf("error leaks the body: %v", err)
	}
	if pe.Status != 400 || pe.Retryable || pe.Provider != "gemini" {
		t.Fatalf("error = %+v", pe)
	}
	if !strings.Contains(pe.Detail, "bad key") || strings.Contains(pe.Detail, "sk-leak") {
		t.Errorf("Detail = %q, want the reason without the secret", pe.Detail)
	}
}

func Test429IsRetryable(t *testing.T) {
	p, rp := newProvider(t, step{status: 429, body: `{"error":{"code":429,"message":"slow down","status":"RESOURCE_EXHAUSTED"}}`})
	_, err := drain(t, p, baseRequest())
	var pe *provider.Error
	if !errors.As(err, &pe) || pe.Status != 429 || !pe.Retryable {
		t.Fatalf("err = %v", err)
	}
	// The client retries at most once itself so the call still fits the turn.
	if n := rp.count(); n > 2 {
		t.Fatalf("requests = %d, want at most 2", n)
	}
}

func TestRequestTimeoutIs100Seconds(t *testing.T) {
	p, rp := newProvider(t, step{fixture: "text.sse"})
	if _, err := drain(t, p, baseRequest()); err != nil {
		t.Fatal(err)
	}
	if got := rp.requests[0].header.Get("x-server-timeout"); got != "100" {
		t.Fatalf("x-server-timeout = %q", got)
	}
}

func TestBuildConfigForcesTheNamedTool(t *testing.T) {
	req := baseRequest()
	req.ToolChoice = "get_run"
	cfg, err := buildConfig(req)
	if err != nil {
		t.Fatal(err)
	}
	if cfg.ToolConfig == nil {
		t.Fatal("tool config is unset, want the named tool forced")
	}
	calling := cfg.ToolConfig.FunctionCallingConfig
	if calling == nil || calling.Mode != genai.FunctionCallingConfigModeAny || len(calling.AllowedFunctionNames) != 1 || calling.AllowedFunctionNames[0] != "get_run" {
		t.Errorf("tool config = %+v, want mode ANY allowing only get_run", cfg.ToolConfig)
	}
}

func TestBuildConfigLeavesToolConfigUnsetByDefault(t *testing.T) {
	cfg, err := buildConfig(baseRequest())
	if err != nil {
		t.Fatal(err)
	}
	if cfg.ToolConfig != nil {
		t.Errorf("tool config is set without a named tool: %+v", cfg.ToolConfig)
	}
}
