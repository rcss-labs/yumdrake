package fake

import (
	"encoding/json"
	"errors"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/rcss-labs/yumdrake/assistant/internal/provider"
)

func userRequest(text string) provider.Request {
	return provider.Request{Messages: []provider.Message{{
		Role:  provider.RoleUser,
		Parts: []provider.Part{{Text: text}},
	}}}
}

func drain(t *testing.T, s provider.Stream) []provider.Event {
	t.Helper()
	var events []provider.Event
	for {
		ev, err := s.Next()
		if errors.Is(err, io.EOF) {
			break
		}
		if err != nil {
			t.Fatalf("Next: %v", err)
		}
		events = append(events, ev)
	}
	if err := s.Close(); err != nil {
		t.Fatalf("Close: %v", err)
	}
	return events
}

func textEvent(text string) provider.Event {
	return provider.Event{Kind: provider.EventTextDelta, Text: text}
}

func TestScriptedCallsInOrder(t *testing.T) {
	toolCall := provider.Event{Kind: provider.EventToolCall, ToolCall: &provider.ToolCall{
		ID: "call-1", Name: "lookup", Args: json.RawMessage(`{"id":1}`),
	}}
	scripts := Scripts{Default: [][]provider.Event{
		{toolCall},
		{textEvent("done"), {Kind: provider.EventUsage, Usage: provider.Usage{In: 3, Out: 4}}, {Kind: provider.EventStop, StopReason: provider.StopEnd}},
	}}
	p := New(scripts, "")

	first, err := p.Stream(t.Context(), userRequest("start"))
	if err != nil {
		t.Fatalf("first Stream: %v", err)
	}
	gotFirst := drain(t, first)
	if len(gotFirst) != 1 || gotFirst[0].Kind != provider.EventToolCall || gotFirst[0].ToolCall.Name != "lookup" {
		t.Fatalf("first call events = %+v, want one tool call to lookup", gotFirst)
	}

	second := provider.Request{Messages: []provider.Message{
		{Role: provider.RoleUser, Parts: []provider.Part{{Text: "start"}}},
		{Role: provider.RoleAssistant, Parts: []provider.Part{{ToolCall: &provider.ToolCall{ID: "call-1", Name: "lookup"}}}},
		{Role: provider.RoleUser, Parts: []provider.Part{{ToolResult: &provider.ToolResult{CallID: "call-1", Content: "ok"}}}},
	}}
	s2, err := p.Stream(t.Context(), second)
	if err != nil {
		t.Fatalf("second Stream: %v", err)
	}
	gotSecond := drain(t, s2)
	if len(gotSecond) != 3 || gotSecond[0].Text != "done" || gotSecond[1].Usage.Out != 4 || gotSecond[2].Kind != provider.EventStop {
		t.Fatalf("second call events = %+v, want text, usage, stop", gotSecond)
	}
}

func TestMatchAndDefault(t *testing.T) {
	scripts := Scripts{
		Scripts: []Script{{Match: "refund", Calls: [][]provider.Event{{textEvent("refund answer")}}}},
		Default: [][]provider.Event{{textEvent("default answer")}},
	}
	p := New(scripts, "")

	matched, err := p.Stream(t.Context(), userRequest("please refund order 7"))
	if err != nil {
		t.Fatalf("matched Stream: %v", err)
	}
	if got := drain(t, matched); len(got) != 1 || got[0].Text != "refund answer" {
		t.Fatalf("matched events = %+v, want refund answer", got)
	}

	fallback, err := p.Stream(t.Context(), userRequest("hello"))
	if err != nil {
		t.Fatalf("fallback Stream: %v", err)
	}
	if got := drain(t, fallback); len(got) != 1 || got[0].Text != "default answer" {
		t.Fatalf("fallback events = %+v, want default answer", got)
	}
}

func TestMissingCall(t *testing.T) {
	p := New(Scripts{Default: [][]provider.Event{{textEvent("only call")}}}, "")

	req := provider.Request{Messages: []provider.Message{
		{Role: provider.RoleUser, Parts: []provider.Part{{Text: "start"}}},
		{Role: provider.RoleAssistant, Parts: []provider.Part{{Text: "first"}}},
	}}
	s, err := p.Stream(t.Context(), req)
	if err != nil {
		t.Fatalf("Stream: %v", err)
	}
	got := drain(t, s)
	if len(got) != 3 {
		t.Fatalf("events = %+v, want text, usage and stop", got)
	}
	if got[0].Kind != provider.EventTextDelta || got[0].Text != "(fake provider: no script for this call)" {
		t.Errorf("text event = %+v", got[0])
	}
	if got[1].Kind != provider.EventUsage || got[1].Usage != (provider.Usage{In: 1, Out: 1}) {
		t.Errorf("usage event = %+v, want {1 1}", got[1])
	}
	if got[2].Kind != provider.EventStop {
		t.Errorf("last event = %+v, want stop", got[2])
	}
}

func TestRecordsRequests(t *testing.T) {
	recordPath := filepath.Join(t.TempDir(), "requests.jsonl")
	p := New(Scripts{Default: [][]provider.Event{{textEvent("a")}, {textEvent("b")}}}, recordPath)

	for _, text := range []string{"first request", "second request"} {
		s, err := p.Stream(t.Context(), userRequest(text))
		if err != nil {
			t.Fatalf("Stream(%q): %v", text, err)
		}
		drain(t, s)
	}

	reqs := p.Requests()
	if len(reqs) != 2 || reqs[0].Messages[0].Parts[0].Text != "first request" || reqs[1].Messages[0].Parts[0].Text != "second request" {
		t.Fatalf("Requests() = %+v, want both requests in order", reqs)
	}

	info, err := os.Stat(recordPath)
	if err != nil {
		t.Fatalf("stat record file: %v", err)
	}
	if info.Mode().Perm() != 0o600 {
		t.Errorf("record file mode = %v, want 0600", info.Mode().Perm())
	}
	data, err := os.ReadFile(recordPath) //nolint:gosec // a file this test created in its temp dir
	if err != nil {
		t.Fatalf("read record file: %v", err)
	}
	lines := strings.Split(strings.TrimSpace(string(data)), "\n")
	if len(lines) != 2 {
		t.Fatalf("record file has %d lines, want 2", len(lines))
	}
	for i, line := range lines {
		if !json.Valid([]byte(line)) {
			t.Errorf("line %d is not valid JSON: %s", i, line)
		}
	}
}

func TestLoadScripts(t *testing.T) {
	dir := t.TempDir()

	bad := filepath.Join(dir, "bad.json")
	if err := os.WriteFile(bad, []byte("{not json"), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := LoadScripts(bad); err == nil {
		t.Error("LoadScripts on bad JSON returned no error")
	}

	good := filepath.Join(dir, "good.json")
	content := `{"scripts":[{"match":"refund","calls":[[{"Kind":1,"Text":"hi"}]]}],"default":[[{"Kind":5,"StopReason":"end"}]]}`
	if err := os.WriteFile(good, []byte(content), 0o600); err != nil {
		t.Fatal(err)
	}
	loaded, err := LoadScripts(good)
	if err != nil {
		t.Fatalf("LoadScripts on valid JSON: %v", err)
	}
	if len(loaded.Scripts) != 1 || loaded.Scripts[0].Match != "refund" || loaded.Default[0][0].Kind != provider.EventStop {
		t.Errorf("loaded = %+v", loaded)
	}
}
