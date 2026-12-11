package server

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/rcss-labs/yumdrake/assistant/internal/agent"
	"github.com/rcss-labs/yumdrake/assistant/internal/wire"
)

const validRequestID = "3f2b8c1e-6d4a-4b7e-9a10-5c2d7e8f9a0b"

func envelopeJSON(mutate func(map[string]any)) string {
	m := map[string]any{
		"request_id":      validRequestID,
		"user":            map[string]any{"id": 7, "name": "Ada"},
		"conversation_id": nil,
		"task":            "explain_failure",
		"message":         "why did it fail?",
		"delegated_token": "tok",
		"limits":          map[string]any{"max_units": 1000, "max_tool_calls": 8},
	}
	if mutate != nil {
		mutate(m)
	}
	b, _ := json.Marshal(m)
	return string(b)
}

type frame struct{ name, data string }

func readFrames(t *testing.T, r io.Reader) []frame {
	t.Helper()
	var out []frame
	var cur frame
	sc := bufio.NewScanner(r)
	sc.Buffer(make([]byte, 1<<20), 1<<20)
	for sc.Scan() {
		line := sc.Text()
		switch {
		case line == "":
			if cur.name != "" {
				out = append(out, cur)
			}
			cur = frame{}
		case strings.HasPrefix(line, "event: "):
			cur.name = strings.TrimPrefix(line, "event: ")
		case strings.HasPrefix(line, "data: "):
			cur.data = strings.TrimPrefix(line, "data: ")
		default:
			t.Errorf("unexpected line %q", line)
		}
	}
	return out
}

func postChat(t *testing.T, ts *httptest.Server, body string) *http.Response {
	t.Helper()
	req, _ := http.NewRequest("POST", ts.URL+"/v1/chat", strings.NewReader(body))
	req.Header.Set("Authorization", "Bearer "+testKey)
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	return resp
}

func names(fs []frame) []string {
	var n []string
	for _, f := range fs {
		n = append(n, f.name)
	}
	return n
}

func TestChatValidatesTheEnvelope(t *testing.T) {
	_, ts := newTestServer(t, func(context.Context, wire.Envelope, agent.Emit) error { return nil })
	cases := map[string]string{
		"not json":        "nope",
		"two objects":     envelopeJSON(nil) + envelopeJSON(nil),
		"unknown field":   envelopeJSON(func(m map[string]any) { m["extra"] = 1 }),
		"bad request id":  envelopeJSON(func(m map[string]any) { m["request_id"] = "abc" }),
		"zero user":       envelopeJSON(func(m map[string]any) { m["user"] = map[string]any{"id": 0} }),
		"unknown task":    envelopeJSON(func(m map[string]any) { m["task"] = "write_poetry" }),
		"empty token":     envelopeJSON(func(m map[string]any) { m["delegated_token"] = "" }),
		"zero units":      envelopeJSON(func(m map[string]any) { m["limits"] = map[string]any{"max_units": 0, "max_tool_calls": 8} }),
		"zero tool calls": envelopeJSON(func(m map[string]any) { m["limits"] = map[string]any{"max_units": 5, "max_tool_calls": 0} }),
		"13 tool calls":   envelopeJSON(func(m map[string]any) { m["limits"] = map[string]any{"max_units": 5, "max_tool_calls": 13} }),
		"body over 1 MiB": envelopeJSON(func(m map[string]any) { m["message"] = strings.Repeat("a", 1<<20) }),
	}
	for name, body := range cases {
		resp := postChat(t, ts, body)
		_ = resp.Body.Close()
		if resp.StatusCode != 400 {
			t.Errorf("%s: status %d, want 400", name, resp.StatusCode)
		}
	}
	resp := postChat(t, ts, envelopeJSON(nil))
	defer func() { _ = resp.Body.Close() }()
	if resp.StatusCode != 200 {
		t.Errorf("valid envelope: %d", resp.StatusCode)
	}
}

func TestChatStreamsEventsInOrder(t *testing.T) {
	_, ts := newTestServer(t, func(_ context.Context, _ wire.Envelope, emit agent.Emit) error {
		emit(wire.Event{Name: wire.EventMeta, Data: wire.Meta{ConversationID: "c"}})
		emit(wire.Event{Name: wire.EventTool, Data: wire.ToolLine{Name: "x"}})
		emit(wire.Event{Name: wire.EventText, Data: wire.Text{Delta: "hi\nthere"}})
		emit(wire.Event{Name: wire.EventUsage, Data: wire.Usage{In: 1, Out: 2}})
		emit(wire.Event{Name: wire.EventDone, Data: wire.Done{Reason: wire.DoneComplete}})
		return nil
	})
	resp := postChat(t, ts, envelopeJSON(nil))
	defer func() { _ = resp.Body.Close() }()
	if ct := resp.Header.Get("Content-Type"); ct != "text/event-stream" {
		t.Errorf("content type %q", ct)
	}
	got := names(readFrames(t, resp.Body))
	want := []string{"meta", "tool", "text", "usage", "done"}
	if fmt.Sprint(got) != fmt.Sprint(want) {
		t.Errorf("frames %v, want %v", got, want)
	}
}

func TestConcurrentEmitsDoNotInterleave(t *testing.T) {
	_, ts := newTestServer(t, func(_ context.Context, _ wire.Envelope, emit agent.Emit) error {
		var wg sync.WaitGroup
		for i := 0; i < 100; i++ {
			wg.Add(1)
			go func() {
				defer wg.Done()
				emit(wire.Event{Name: wire.EventText, Data: wire.Text{Delta: strings.Repeat("x", 500)}})
			}()
		}
		wg.Wait()
		emit(wire.Event{Name: wire.EventDone, Data: wire.Done{Reason: wire.DoneComplete}})
		return nil
	})
	resp := postChat(t, ts, envelopeJSON(nil))
	defer func() { _ = resp.Body.Close() }()
	fs := readFrames(t, resp.Body)
	if len(fs) != 101 {
		t.Fatalf("got %d frames, want 101", len(fs))
	}
	for _, f := range fs {
		var v map[string]any
		if err := json.Unmarshal([]byte(f.data), &v); err != nil {
			t.Fatalf("frame %q does not parse: %v", f.name, err)
		}
	}
}

func lastTwo(t *testing.T, fs []frame) {
	t.Helper()
	if len(fs) < 2 {
		t.Fatalf("frames %v", names(fs))
	}
	e, d := fs[len(fs)-2], fs[len(fs)-1]
	if e.name != "error" || !strings.Contains(e.data, `"code":"internal"`) ||
		!strings.Contains(e.data, "The assistant failed while answering.") {
		t.Errorf("error frame %+v", e)
	}
	if d.name != "done" || !strings.Contains(d.data, `"reason":"error"`) {
		t.Errorf("done frame %+v", d)
	}
}

func TestRunnerErrorBecomesAnErrorEvent(t *testing.T) {
	_, ts := newTestServer(t, func(_ context.Context, _ wire.Envelope, emit agent.Emit) error {
		emit(wire.Event{Name: wire.EventText, Data: wire.Text{Delta: "a"}})
		return errors.New("boom secret detail")
	})
	resp := postChat(t, ts, envelopeJSON(nil))
	defer func() { _ = resp.Body.Close() }()
	b, _ := io.ReadAll(resp.Body)
	if strings.Contains(string(b), "boom") {
		t.Error("the Go error text reached the stream")
	}
	lastTwo(t, readFrames(t, bytes.NewReader(b)))
}

func TestRunnerPanicBecomesAnErrorEvent(t *testing.T) {
	_, ts := newTestServer(t, func(context.Context, wire.Envelope, agent.Emit) error { panic("kaboom") })
	resp := postChat(t, ts, envelopeJSON(nil))
	defer func() { _ = resp.Body.Close() }()
	b, _ := io.ReadAll(resp.Body)
	if strings.Contains(string(b), "kaboom") {
		t.Error("the panic text reached the stream")
	}
	lastTwo(t, readFrames(t, bytes.NewReader(b)))
}

func TestNothingAfterDone(t *testing.T) {
	_, ts := newTestServer(t, func(_ context.Context, _ wire.Envelope, emit agent.Emit) error {
		emit(wire.Event{Name: wire.EventDone, Data: wire.Done{Reason: wire.DoneComplete}})
		emit(wire.Event{Name: wire.EventText, Data: wire.Text{Delta: "late"}})
		return errors.New("late failure")
	})
	resp := postChat(t, ts, envelopeJSON(nil))
	defer func() { _ = resp.Body.Close() }()
	got := names(readFrames(t, resp.Body))
	if fmt.Sprint(got) != "[done]" {
		t.Errorf("frames %v, want only done", got)
	}
}

func TestChatCancelsTheRunnerWhenTheClientGoes(t *testing.T) {
	started := make(chan struct{})
	cancelled := make(chan struct{})
	_, ts := newTestServer(t, func(ctx context.Context, _ wire.Envelope, emit agent.Emit) error {
		emit(wire.Event{Name: wire.EventText, Data: wire.Text{Delta: "a"}})
		close(started)
		<-ctx.Done()
		close(cancelled)
		return ctx.Err()
	})
	ctx, cancel := context.WithCancel(context.Background())
	req, _ := http.NewRequestWithContext(ctx, "POST", ts.URL+"/v1/chat", strings.NewReader(envelopeJSON(nil)))
	req.Header.Set("Authorization", "Bearer "+testKey)
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = resp.Body.Close() }()
	<-started
	cancel()
	select {
	case <-cancelled:
	case <-time.After(5 * time.Second):
		t.Fatal("runner context was not cancelled")
	}
}

func TestShutdownLetsStreamsFinishThenCancels(t *testing.T) {
	t.Run("lets a stream finish", func(t *testing.T) {
		release := make(chan struct{})
		started := make(chan struct{})
		s, ts := newTestServer(t, func(_ context.Context, _ wire.Envelope, emit agent.Emit) error {
			close(started)
			<-release
			emit(wire.Event{Name: wire.EventDone, Data: wire.Done{Reason: wire.DoneComplete}})
			return nil
		})
		resp := postChat(t, ts, envelopeJSON(nil))
		defer func() { _ = resp.Body.Close() }()
		<-started
		shutDone := make(chan struct{})
		go func() { s.Shutdown(context.Background()); close(shutDone) }()
		deadline := time.Now().Add(5 * time.Second)
		for {
			r := postChat(t, ts, envelopeJSON(nil))
			_ = r.Body.Close()
			if r.StatusCode == 503 {
				break
			}
			if time.Now().After(deadline) {
				t.Fatal("new chats were not refused during shutdown")
			}
			time.Sleep(5 * time.Millisecond)
		}
		select {
		case <-shutDone:
			t.Fatal("Shutdown returned while a stream was open")
		case <-time.After(50 * time.Millisecond):
		}
		close(release)
		got := names(readFrames(t, resp.Body))
		if fmt.Sprint(got) != "[done]" {
			t.Errorf("frames %v", got)
		}
		<-shutDone
	})
	t.Run("cancels at the deadline", func(t *testing.T) {
		started := make(chan struct{})
		s, ts := newTestServer(t, func(ctx context.Context, _ wire.Envelope, _ agent.Emit) error {
			close(started)
			<-ctx.Done()
			return ctx.Err()
		})
		resp := postChat(t, ts, envelopeJSON(nil))
		defer func() { _ = resp.Body.Close() }()
		<-started
		ctx, cancel := context.WithTimeout(context.Background(), 50*time.Millisecond)
		defer cancel()
		s.Shutdown(ctx)
		fs := readFrames(t, resp.Body)
		if len(fs) != 2 || fs[0].name != "error" || !strings.Contains(fs[0].data, `"code":"shutting_down"`) ||
			fs[1].name != "done" || !strings.Contains(fs[1].data, `"reason":"error"`) {
			t.Errorf("frames %+v", fs)
		}
	})
}

type syncBuffer struct {
	mu sync.Mutex
	b  bytes.Buffer
}

func (s *syncBuffer) Write(p []byte) (int, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.b.Write(p)
}
func (s *syncBuffer) String() string { s.mu.Lock(); defer s.mu.Unlock(); return s.b.String() }

func TestLogsHoldNoMessageTokenOrKey(t *testing.T) {
	var buf syncBuffer
	log := slog.New(slog.NewTextHandler(&buf, &slog.HandlerOptions{Level: slog.LevelDebug}))
	s := New(Deps{SharedKey: testKey, Log: log, Runner: runnerFunc(func(_ context.Context, _ wire.Envelope, emit agent.Emit) error {
		emit(wire.Event{Name: wire.EventText, Data: wire.Text{Delta: "reply-MARKER-text"}})
		return errors.New("failure carrying MSG-MARKER-7")
	})})
	ts := httptest.NewServer(s.Handler())
	defer ts.Close()
	body := envelopeJSON(func(m map[string]any) {
		m["message"] = "MSG-MARKER-7"
		m["delegated_token"] = "TOKEN-MARKER-9"
	})
	resp := postChat(t, ts, body)
	_, _ = io.Copy(io.Discard, resp.Body)
	_ = resp.Body.Close()
	_, _ = do(t, "GET", ts.URL+"/v1/info", "Bearer "+testKey, "")
	_, _ = do(t, "GET", ts.URL+"/v1/info", "Bearer wrong-KEY-MARKER", "")
	s.Shutdown(context.Background())
	logs := buf.String()
	if logs == "" {
		t.Fatal("nothing was logged")
	}
	for _, secret := range []string{"MSG-MARKER-7", "TOKEN-MARKER-9", testKey, "wrong-KEY-MARKER", "reply-MARKER-text"} {
		if strings.Contains(logs, secret) {
			t.Errorf("log holds %q:\n%s", secret, logs)
		}
	}
	if !strings.Contains(logs, validRequestID) {
		t.Errorf("log lacks the request id:\n%s", logs)
	}
}
