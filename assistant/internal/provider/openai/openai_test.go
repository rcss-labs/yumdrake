package openai_test

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"sync"
	"testing"

	"github.com/openai/openai-go/v4/option"

	"github.com/rcss-labs/yumdrake/assistant/internal/provider"
	"github.com/rcss-labs/yumdrake/assistant/internal/provider/openai"
)

type replay struct {
	mu     sync.Mutex
	bodies []map[string]any
}

func (r *replay) request(i int) map[string]any {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.bodies[i]
}

// serve answers the n-th request with the n-th fixture (the last one repeats).
func serve(t *testing.T, fixtures ...string) (provider.Provider, *replay) {
	t.Helper()
	rec := &replay{}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		raw, _ := io.ReadAll(r.Body)
		var body map[string]any
		if err := json.Unmarshal(raw, &body); err != nil {
			t.Errorf("request body is not JSON: %v", err)
		}
		rec.mu.Lock()
		n := len(rec.bodies)
		rec.bodies = append(rec.bodies, body)
		rec.mu.Unlock()
		if n >= len(fixtures) {
			n = len(fixtures) - 1
		}
		data, err := os.ReadFile("testdata/" + fixtures[n])
		if err != nil {
			t.Errorf("fixture: %v", err)
		}
		w.Header().Set("Content-Type", "text/event-stream")
		_, _ = w.Write(data)
	}))
	t.Cleanup(srv.Close)
	return openai.New("test-key", option.WithBaseURL(srv.URL), option.WithUnsafeAllowHTTP()), rec
}

func userText(text string) provider.Request {
	return provider.Request{Model: "any-model-typed-by-admin", System: "be brief", Messages: []provider.Message{
		{Role: provider.RoleUser, Parts: []provider.Part{{Text: text}}},
	}}
}

func drain(t *testing.T, p provider.Provider, req provider.Request) ([]provider.Event, error) {
	t.Helper()
	s, err := p.Stream(context.Background(), req)
	if err != nil {
		return nil, err
	}
	defer func() { _ = s.Close() }()
	var events []provider.Event
	for {
		ev, err := s.Next()
		if errors.Is(err, io.EOF) {
			return events, nil
		}
		if err != nil {
			return events, err
		}
		events = append(events, ev)
	}
}

func TestTextStream(t *testing.T) {
	p, _ := serve(t, "text.sse")
	events, err := drain(t, p, userText("hi"))
	if err != nil {
		t.Fatal(err)
	}
	var text string
	for _, ev := range events {
		if ev.Kind == provider.EventTextDelta {
			text += ev.Text
		}
	}
	if text != "Hello, world" {
		t.Fatalf("text = %q", text)
	}
	last := events[len(events)-1]
	if last.Kind != provider.EventStop || last.StopReason != provider.StopEnd {
		t.Fatalf("last event = %+v", last)
	}
}

func TestTwoParallelToolCalls(t *testing.T) {
	p, _ := serve(t, "tools.sse")
	events, err := drain(t, p, userText("go"))
	if err != nil {
		t.Fatal(err)
	}
	var calls []*provider.ToolCall
	for _, ev := range events {
		if ev.Kind == provider.EventToolCall {
			calls = append(calls, ev.ToolCall)
		}
	}
	if len(calls) != 2 {
		t.Fatalf("tool calls = %d", len(calls))
	}
	if calls[0].ID != "call_a" || calls[0].Name != "get_run" || string(calls[0].Args) != `{"id":"r1"}` {
		t.Fatalf("call 0 = %+v args %s", calls[0], calls[0].Args)
	}
	if calls[1].ID != "call_b" || calls[1].Name != "list_runs" || string(calls[1].Args) != `{"limit":5}` {
		t.Fatalf("call 1 = %+v args %s", calls[1], calls[1].Args)
	}
	if last := events[len(events)-1]; last.Kind != provider.EventStop || last.StopReason != provider.StopToolUse {
		t.Fatalf("last event = %+v", last)
	}
}

func TestUsage(t *testing.T) {
	p, _ := serve(t, "text.sse")
	events, err := drain(t, p, userText("hi"))
	if err != nil {
		t.Fatal(err)
	}
	var usages []provider.Usage
	for _, ev := range events {
		if ev.Kind == provider.EventUsage {
			usages = append(usages, ev.Usage)
		}
	}
	// 100 prompt tokens already include the 40 cached; 30 completion tokens already include the 20 reasoning.
	if len(usages) != 1 || usages[0] != (provider.Usage{In: 100, Out: 30}) {
		t.Fatalf("usages = %+v", usages)
	}
}

func TestRefusal(t *testing.T) {
	for _, fixture := range []string{"refusal.sse", "content_filter.sse"} {
		t.Run(fixture, func(t *testing.T) {
			p, _ := serve(t, fixture)
			events, err := drain(t, p, userText("hi"))
			if err != nil {
				t.Fatal(err)
			}
			if last := events[len(events)-1]; last.Kind != provider.EventStop || last.StopReason != provider.StopRefusal {
				t.Fatalf("last event = %+v", last)
			}
		})
	}
}

func TestLengthIsMaxOutput(t *testing.T) {
	p, _ := serve(t, "length.sse")
	events, err := drain(t, p, userText("hi"))
	if err != nil {
		t.Fatal(err)
	}
	if last := events[len(events)-1]; last.StopReason != provider.StopMaxOutput {
		t.Fatalf("last event = %+v", last)
	}
}

func TestMidStreamError(t *testing.T) {
	p, _ := serve(t, "midstream_error.sse")
	events, err := drain(t, p, userText("hi"))
	if len(events) != 1 || events[0].Text != "Partial" {
		t.Fatalf("events before the error = %+v", events)
	}
	var perr *provider.Error
	if !errors.As(err, &perr) || perr.Provider != "openai" {
		t.Fatalf("err = %v", err)
	}
	if strings.Contains(err.Error(), "SECRET-BODY") {
		t.Fatalf("error carries the stream's text: %v", err)
	}
}

func TestRequestShape(t *testing.T) {
	p, rec := serve(t, "text.sse")
	req := userText("hi")
	req.MaxOutput = 512
	req.Tools = []provider.ToolDef{{Name: "get_run", Description: "Read a run.", Schema: json.RawMessage(`{"type":"object","properties":{"id":{"type":"string"}},"required":["id"],"additionalProperties":false}`)}}
	if _, err := drain(t, p, req); err != nil {
		t.Fatal(err)
	}
	body := rec.request(0)
	for _, key := range []string{"temperature", "top_p", "top_k", "frequency_penalty", "presence_penalty", "seed", "tool_choice", "reasoning_effort"} {
		if _, ok := body[key]; ok {
			t.Errorf("request carries sampling or choice key %q", key)
		}
	}
	if body["model"] != "any-model-typed-by-admin" || body["stream"] != true {
		t.Errorf("model/stream = %v/%v", body["model"], body["stream"])
	}
	if opts, _ := body["stream_options"].(map[string]any); opts["include_usage"] != true {
		t.Errorf("stream_options = %v", body["stream_options"])
	}
	if body["max_completion_tokens"] != float64(512) {
		t.Errorf("max_completion_tokens = %v", body["max_completion_tokens"])
	}
	messages := body["messages"].([]any)
	first := messages[0].(map[string]any)
	if first["role"] != "system" || first["content"] != "be brief" {
		t.Errorf("first message = %v", first)
	}
	if len(messages) != 2 || messages[1].(map[string]any)["role"] != "user" {
		t.Errorf("messages = %v", messages)
	}
	tools := body["tools"].([]any)
	fn := tools[0].(map[string]any)["function"].(map[string]any)
	if tools[0].(map[string]any)["type"] != "function" || fn["name"] != "get_run" || fn["description"] != "Read a run." {
		t.Errorf("tool = %v", tools[0])
	}
	params := fn["parameters"].(map[string]any)
	if params["additionalProperties"] != false {
		t.Errorf("parameters = %v", params)
	}
}

func TestToolResultsGoBackWithTheRightIDs(t *testing.T) {
	p, rec := serve(t, "text.sse")
	req := userText("go")
	req.Messages = append(req.Messages,
		provider.Message{Role: provider.RoleAssistant, Parts: []provider.Part{
			{Text: "Checking."},
			{ToolCall: &provider.ToolCall{ID: "call_a", Name: "get_run", Args: json.RawMessage(`{"id":"r1"}`)}},
			{ToolCall: &provider.ToolCall{ID: "call_b", Name: "list_runs", Args: json.RawMessage(`{"limit":5}`)}},
		}},
		provider.Message{Role: provider.RoleUser, Parts: []provider.Part{
			{ToolResult: &provider.ToolResult{CallID: "call_a", Content: "run r1 ok"}},
			{ToolResult: &provider.ToolResult{CallID: "call_b", Content: "boom", IsError: true}},
		}},
	)
	if _, err := drain(t, p, req); err != nil {
		t.Fatal(err)
	}
	messages := rec.request(0)["messages"].([]any)
	if len(messages) != 5 {
		t.Fatalf("messages = %d: %v", len(messages), messages)
	}
	asst := messages[2].(map[string]any)
	calls := asst["tool_calls"].([]any)
	if asst["role"] != "assistant" || asst["content"] != "Checking." || len(calls) != 2 {
		t.Fatalf("assistant = %v", asst)
	}
	call := calls[1].(map[string]any)
	if call["id"] != "call_b" || call["function"].(map[string]any)["arguments"] != `{"limit":5}` {
		t.Fatalf("call = %v", call)
	}
	for i, want := range []struct{ id, content string }{{"call_a", "run r1 ok"}, {"call_b", "boom"}} {
		m := messages[3+i].(map[string]any)
		if m["role"] != "tool" || m["tool_call_id"] != want.id || m["content"] != want.content {
			t.Errorf("tool message %d = %v", i, m)
		}
	}
}

func TestErrorHasNoBody(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusUnauthorized)
		_, _ = w.Write([]byte(`{"error":{"message":"SECRET-BODY bad key sk-test","type":"invalid_request_error"}}`))
	}))
	defer srv.Close()
	p := openai.New("sk-test", option.WithBaseURL(srv.URL), option.WithUnsafeAllowHTTP())
	_, err := drain(t, p, userText("hi"))
	var perr *provider.Error
	if !errors.As(err, &perr) {
		t.Fatalf("err = %v", err)
	}
	if perr.Status != http.StatusUnauthorized || perr.Retryable || perr.Provider != "openai" {
		t.Fatalf("error = %+v", perr)
	}
	for _, leak := range []string{"SECRET-BODY", "sk-test"} {
		if strings.Contains(err.Error(), leak) {
			t.Fatalf("error leaks %q: %v", leak, err)
		}
	}
	if !strings.Contains(perr.Detail, "bad key") || strings.Contains(perr.Detail, "sk-test") {
		t.Errorf("Detail = %q, want the reason without the key", perr.Detail)
	}
}

func TestRequestForcesTheNamedTool(t *testing.T) {
	p, rec := serve(t, "text.sse")
	req := userText("fill the form")
	req.Tools = []provider.ToolDef{{Name: "fill_run_form", Description: "Fill the run form.", Schema: json.RawMessage(`{"type":"object","properties":{},"additionalProperties":false}`)}}
	req.ToolChoice = "fill_run_form"
	if _, err := drain(t, p, req); err != nil {
		t.Fatal(err)
	}
	choice, _ := rec.request(0)["tool_choice"].(map[string]any)
	fn, _ := choice["function"].(map[string]any)
	if choice["type"] != "function" || fn["name"] != "fill_run_form" {
		t.Errorf("tool_choice = %v, want the named function fill_run_form", rec.request(0)["tool_choice"])
	}
}

func TestRequestLeavesToolChoiceUnsetByDefault(t *testing.T) {
	p, rec := serve(t, "text.sse")
	req := userText("hi")
	req.Tools = []provider.ToolDef{{Name: "get_run", Description: "Read a run.", Schema: json.RawMessage(`{"type":"object","properties":{},"additionalProperties":false}`)}}
	if _, err := drain(t, p, req); err != nil {
		t.Fatal(err)
	}
	if _, ok := rec.request(0)["tool_choice"]; ok {
		t.Errorf("request carries tool_choice without a named tool: %v", rec.request(0)["tool_choice"])
	}
}
