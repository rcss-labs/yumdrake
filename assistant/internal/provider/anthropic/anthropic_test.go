package anthropic

import (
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

	"github.com/anthropics/anthropic-sdk-go/v2/option"
	"github.com/rcss-labs/yumdrake/assistant/internal/provider"
)

type replayServer struct {
	*httptest.Server
	mu     sync.Mutex
	bodies [][]byte
}

// newReplayServer answers call n with replies[n] (the last one repeats). A reply is a fixture name, or "status:<code>:<body>".
func newReplayServer(t *testing.T, abortAfterBody bool, replies ...string) *replayServer {
	t.Helper()
	rs := &replayServer{}
	rs.Server = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, _ := io.ReadAll(r.Body)
		rs.mu.Lock()
		rs.bodies = append(rs.bodies, body)
		idx := min(len(rs.bodies)-1, len(replies)-1)
		rs.mu.Unlock()
		reply := replies[idx]
		if rest, ok := strings.CutPrefix(reply, "status:"); ok {
			code, msg, _ := strings.Cut(rest, ":")
			w.Header().Set("Content-Type", "application/json")
			if code == "429" {
				w.Header().Set("retry-after-ms", "1")
			}
			status := map[string]int{"400": 400, "429": 429, "500": 500}[code]
			w.WriteHeader(status)
			_, _ = io.WriteString(w, msg)
			return
		}
		data, err := os.ReadFile(filepath.Join("testdata", reply)) //nolint:gosec // test fixture
		if err != nil {
			t.Errorf("read fixture: %v", err)
			w.WriteHeader(500)
			return
		}
		w.Header().Set("Content-Type", "text/event-stream")
		_, _ = w.Write(data)
		if abortAfterBody {
			w.(http.Flusher).Flush()
			panic(http.ErrAbortHandler)
		}
	}))
	t.Cleanup(rs.Close)
	return rs
}

func (rs *replayServer) body(t *testing.T, n int) map[string]any {
	t.Helper()
	rs.mu.Lock()
	defer rs.mu.Unlock()
	if n >= len(rs.bodies) {
		t.Fatalf("only %d requests received", len(rs.bodies))
	}
	var out map[string]any
	if err := json.Unmarshal(rs.bodies[n], &out); err != nil {
		t.Fatalf("request body: %v", err)
	}
	return out
}

func newProvider(rs *replayServer, opts ...option.RequestOption) provider.Provider {
	return New("test-key-not-real", append([]option.RequestOption{option.WithBaseURL(rs.URL)}, opts...)...)
}

func request() provider.Request {
	return provider.Request{
		Model:     "claude-test",
		System:    "system prompt",
		MaxOutput: 777,
		Tools: []provider.ToolDef{{Name: "get_run", Description: "reads a run",
			Schema: json.RawMessage(`{"type":"object","properties":{"run_id":{"type":"string"}},"required":["run_id"],"additionalProperties":false}`)}},
		Messages: []provider.Message{{Role: provider.RoleUser, Parts: []provider.Part{{Text: "hello"}}}},
	}
}

// drain reads events until a stop, io.EOF or an error.
func drain(t *testing.T, s provider.Stream) ([]provider.Event, error) {
	t.Helper()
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

func run(t *testing.T, p provider.Provider, req provider.Request) ([]provider.Event, error) {
	t.Helper()
	s, err := p.Stream(t.Context(), req)
	if err != nil {
		return nil, err
	}
	defer func() { _ = s.Close() }()
	return drain(t, s)
}

func TestTextStream(t *testing.T) {
	rs := newReplayServer(t, false, "text.sse")
	events, err := run(t, newProvider(rs), request())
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
		t.Errorf("text = %q", text)
	}
	last := events[len(events)-1]
	if last.Kind != provider.EventStop || last.StopReason != provider.StopEnd {
		t.Errorf("last event = %+v", last)
	}
	var usages []provider.Usage
	for _, ev := range events {
		if ev.Kind == provider.EventUsage {
			usages = append(usages, ev.Usage)
		}
	}
	if len(usages) != 1 || usages[0] != (provider.Usage{In: 12, Out: 7}) {
		t.Errorf("usage events = %v, want exactly one {12 7}", usages)
	}
}

func TestTwoParallelToolCalls(t *testing.T) {
	rs := newReplayServer(t, false, "tools.sse")
	events, err := run(t, newProvider(rs), request())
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
		t.Fatalf("tool calls = %d, want 2", len(calls))
	}
	want := []struct{ id, name, arg, val string }{{"toolu_a", "get_run", "run_id", "r-1"}, {"toolu_b", "get_run_log", "run_id", "r-2"}}
	for i, w := range want {
		if calls[i].ID != w.id || calls[i].Name != w.name {
			t.Errorf("call %d = %s/%s", i, calls[i].ID, calls[i].Name)
		}
		var args map[string]any
		if err := json.Unmarshal(calls[i].Args, &args); err != nil || args[w.arg] != w.val {
			t.Errorf("call %d args = %s (%v)", i, calls[i].Args, err)
		}
	}
	var args map[string]any
	_ = json.Unmarshal(calls[1].Args, &args)
	if args["tail"] != float64(5) {
		t.Errorf("second call tail = %v", args["tail"])
	}
	if last := events[len(events)-1]; last.StopReason != provider.StopToolUse {
		t.Errorf("stop = %v", last.StopReason)
	}
}

func TestUsageIncludesCachedInput(t *testing.T) {
	rs := newReplayServer(t, false, "usage.sse")
	events, err := run(t, newProvider(rs), request())
	if err != nil {
		t.Fatal(err)
	}
	var got []provider.Usage
	for _, ev := range events {
		if ev.Kind == provider.EventUsage {
			got = append(got, ev.Usage)
		}
	}
	if len(got) != 1 || got[0] != (provider.Usage{In: 3210, Out: 50}) {
		t.Errorf("usage = %v, want [{3210 50}]", got)
	}
}

func TestRefusal(t *testing.T) {
	rs := newReplayServer(t, false, "refusal.sse")
	events, err := run(t, newProvider(rs), request())
	if err != nil {
		t.Fatal(err)
	}
	if last := events[len(events)-1]; last.Kind != provider.EventStop || last.StopReason != provider.StopRefusal {
		t.Errorf("last = %+v", last)
	}
}

func TestMidStreamError(t *testing.T) {
	rs := newReplayServer(t, true, "midstream.sse")
	events, err := run(t, newProvider(rs), request())
	var text string
	for _, ev := range events {
		if ev.Kind == provider.EventTextDelta {
			text += ev.Text
		}
	}
	if text != "Partial answer" {
		t.Errorf("deltas before the break = %q", text)
	}
	var perr *provider.Error
	if !errors.As(err, &perr) || perr.Provider != "anthropic" {
		t.Fatalf("err = %v, want *provider.Error for anthropic", err)
	}
}

func TestStreamKeepsFailingAfterAnError(t *testing.T) {
	rs := newReplayServer(t, true, "midstream.sse")
	s, err := newProvider(rs).Stream(t.Context(), request())
	if err != nil {
		t.Fatal(err)
	}
	if _, err := drain(t, s); err == nil {
		t.Fatal("want an error")
	}
	if _, err := s.Next(); err == nil {
		t.Error("Next after an error must keep failing")
	}
}

func Test429IsRetryable(t *testing.T) {
	rs := newReplayServer(t, false, "status:429:{}")
	_, err := run(t, newProvider(rs, option.WithMaxRetries(0)), request())
	var perr *provider.Error
	if !errors.As(err, &perr) || perr.Status != 429 || !perr.Retryable {
		t.Fatalf("err = %#v, want retryable 429", err)
	}
}

func TestDefaultRetriesRecoverFrom429(t *testing.T) {
	rs := newReplayServer(t, false, "status:429:{}", "text.sse")
	events, err := run(t, newProvider(rs), request())
	if err != nil || len(events) == 0 {
		t.Fatalf("events=%d err=%v", len(events), err)
	}
	if n := len(rs.bodies); n != 2 {
		t.Errorf("requests = %d, want 2", n)
	}
}

func TestErrorHasNoBody(t *testing.T) {
	rs := newReplayServer(t, false, `status:400:{"type":"error","error":{"type":"invalid_request_error","message":"bad key sk-leak"}}`)
	_, err := run(t, newProvider(rs), request())
	var perr *provider.Error
	if !errors.As(err, &perr) || perr.Status != 400 || perr.Retryable {
		t.Fatalf("err = %#v", err)
	}
	if strings.Contains(err.Error(), "sk-leak") || strings.Contains(strings.ToLower(err.Error()), "invalid_request") {
		t.Errorf("error text leaks the body: %v", err)
	}
	var unwrapped error = perr
	for unwrapped != nil {
		if strings.Contains(unwrapped.Error(), "sk-leak") {
			t.Errorf("wrapped error leaks the body: %v", unwrapped)
		}
		unwrapped = errors.Unwrap(unwrapped)
	}
	if !strings.Contains(perr.Detail, "bad key") || strings.Contains(perr.Detail, "sk-leak") {
		t.Errorf("Detail = %q, want the reason without the secret", perr.Detail)
	}
}

func TestRequestShape(t *testing.T) {
	rs := newReplayServer(t, false, "text.sse")
	if _, err := run(t, newProvider(rs), request()); err != nil {
		t.Fatal(err)
	}
	body := rs.body(t, 0)
	for _, key := range []string{"temperature", "top_p", "top_k", "tool_choice", "thinking"} {
		if _, ok := body[key]; ok {
			t.Errorf("request carries %q", key)
		}
	}
	if body["max_tokens"] != float64(777) || body["stream"] != true || body["model"] != "claude-test" {
		t.Errorf("max_tokens/stream/model = %v/%v/%v", body["max_tokens"], body["stream"], body["model"])
	}
	system := body["system"].([]any)[0].(map[string]any)
	if system["cache_control"] == nil {
		t.Error("system has no cache_control")
	}
}

func TestSystemAndToolsAreByteStable(t *testing.T) {
	rs := newReplayServer(t, false, "text.sse")
	p := newProvider(rs)
	for range 2 {
		if _, err := run(t, p, request()); err != nil {
			t.Fatal(err)
		}
	}
	for _, key := range []string{"system", "tools"} {
		a, _ := json.Marshal(rs.body(t, 0)[key])
		b, _ := json.Marshal(rs.body(t, 1)[key])
		if string(a) != string(b) || len(a) < 10 {
			t.Errorf("%s differs between calls:\n%s\n%s", key, a, b)
		}
	}
	rs.mu.Lock()
	defer rs.mu.Unlock()
	if sa, sb := extractRaw(rs.bodies[0], `"system"`), extractRaw(rs.bodies[1], `"system"`); sa != sb {
		t.Errorf("raw system bytes differ")
	}
}

// extractRaw returns the raw text from key to the end of the body, enough to compare byte order across calls.
func extractRaw(body []byte, key string) string {
	_, rest, _ := strings.Cut(string(body), key)
	return rest
}

func TestOpaqueRoundTrip(t *testing.T) {
	rs := newReplayServer(t, false, "thinking.sse", "text.sse")
	p := newProvider(rs)
	first := request()
	events, err := run(t, p, first)
	if err != nil {
		t.Fatal(err)
	}
	var opaque []*provider.Opaque
	var text string
	for _, ev := range events {
		switch ev.Kind {
		case provider.EventOpaque:
			opaque = append(opaque, ev.Opaque)
		case provider.EventTextDelta:
			text += ev.Text
		}
	}
	if len(opaque) != 2 || opaque[0].Provider != "anthropic" {
		t.Fatalf("opaque events = %+v", opaque)
	}
	assistant := provider.Message{Role: provider.RoleAssistant}
	for _, o := range opaque {
		assistant.Parts = append(assistant.Parts, provider.Part{Opaque: o})
	}
	assistant.Parts = append(assistant.Parts, provider.Part{Text: text})
	second := first
	second.Messages = append(append([]provider.Message(nil), first.Messages...), assistant,
		provider.Message{Role: provider.RoleUser, Parts: []provider.Part{{Text: "go on"}}})
	if _, err := run(t, p, second); err != nil {
		t.Fatal(err)
	}
	content := rs.body(t, 1)["messages"].([]any)[1].(map[string]any)["content"].([]any)
	got0, _ := json.Marshal(content[0])
	got1, _ := json.Marshal(content[1])
	if string(got0) != `{"signature":"sig-abc==","thinking":"Let me think.","type":"thinking"}` {
		t.Errorf("thinking block = %s", got0)
	}
	if string(got1) != `{"data":"cmVkYWN0ZWQ=","type":"redacted_thinking"}` {
		t.Errorf("redacted block = %s", got1)
	}
	if content[2].(map[string]any)["text"] != "Done." {
		t.Errorf("text block = %v", content[2])
	}
}
