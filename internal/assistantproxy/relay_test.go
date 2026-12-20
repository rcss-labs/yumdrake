package assistantproxy

import (
	"context"
	"errors"
	"io"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/rcss-labs/yumdrake/internal/store"
)

// sink collects what Relay sends downstream.
type sink struct {
	mu     sync.Mutex
	frames []string
	fail   bool
}

func (s *sink) send(b []byte) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.fail {
		return errors.New("gone")
	}
	s.frames = append(s.frames, string(b))
	return nil
}

func (s *sink) all() []string {
	s.mu.Lock()
	defer s.mu.Unlock()
	return append([]string(nil), s.frames...)
}

func (s *sink) names() []string {
	var out []string
	for _, f := range s.all() {
		if strings.HasPrefix(f, "event: ") {
			out = append(out, strings.SplitN(strings.TrimPrefix(f, "event: "), "\n", 2)[0])
		}
	}
	return out
}

func (s *sink) comments() int {
	n := 0
	for _, f := range s.all() {
		if strings.HasPrefix(f, ":") {
			n++
		}
	}
	return n
}

func frames(parts ...string) io.Reader {
	var b strings.Builder
	for _, p := range parts {
		b.WriteString(p)
	}
	return strings.NewReader(b.String())
}

func ev(name, data string) string { return "event: " + name + "\ndata: " + data + "\n\n" }

func TestRelayDropsUnknownEvents(t *testing.T) {
	s := &sink{}
	out := Relay(context.Background(), frames(
		ev("meta", `{"conversation_id":"c"}`), ev("debug", `{"x":1}`), ev("text", `{"delta":"a"}`), ev("done", `{"reason":"stop"}`),
	), s.send, time.Hour, Hooks{})
	if out != store.OutcomeDone {
		t.Fatalf("outcome %s", out)
	}
	if got := strings.Join(s.names(), ","); got != "meta,text,done" {
		t.Fatalf("names %s", got)
	}
}

func TestRelaySumsUsageThroughTheHook(t *testing.T) {
	var got []Usage
	s := &sink{}
	Relay(context.Background(), frames(
		ev("usage", `{"in":100,"out":20}`), ev("usage", `{"in":300,"out":50}`), ev("done", `{"reason":"stop"}`),
	), s.send, time.Hour, Hooks{OnUsage: func(u Usage) bool { got = append(got, u); return false }})
	if len(got) != 2 || got[0] != (Usage{100, 20}) || got[1] != (Usage{300, 50}) {
		t.Fatalf("usage %v", got)
	}
	if strings.Join(s.names(), ",") != "usage,usage,done" {
		t.Fatalf("names %v", s.names())
	}
}

func TestRelayEndsWhenAllowanceIsSpent(t *testing.T) {
	calls := 0
	s := &sink{}
	out := Relay(context.Background(), frames(
		ev("usage", `{"in":1,"out":1}`), ev("usage", `{"in":2,"out":2}`), ev("text", `{"delta":"late"}`), ev("done", `{}`),
	), s.send, time.Hour, Hooks{OnUsage: func(Usage) bool { calls++; return calls == 2 }})
	if out != store.OutcomeBudget {
		t.Fatalf("outcome %s", out)
	}
	if strings.Join(s.names(), ",") != "usage,usage,error,done" {
		t.Fatalf("names %v", s.names())
	}
	all := strings.Join(s.all(), "")
	if !strings.Contains(all, `"code":"assistant_budget"`) ||
		!strings.Contains(all, "This answer used up your allowance.") ||
		!strings.Contains(all, `"reason":"limit_units"`) || strings.Contains(all, "late") {
		t.Fatalf("frames %q", all)
	}
}

func TestRelayCardHook(t *testing.T) {
	s := &sink{}
	n := 0
	Relay(context.Background(), frames(
		ev("card", `{"kind":"approve","params":{},"reason":"r1"}`),
		ev("card", `{"kind":"rerun_failed","run_id":5,"params":{},"reason":"r2"}`),
		ev("done", `{}`),
	), s.send, time.Hour, Hooks{OnCard: func(c CardEvent) (CardEvent, bool) {
		n++
		if c.Kind == "approve" {
			return c, false
		}
		c.ID = "card-1"
		return c, true
	}})
	all := strings.Join(s.all(), "")
	if n != 2 || strings.Contains(all, "r1") || !strings.Contains(all, `"id":"card-1"`) || !strings.Contains(all, `"run_id":5`) {
		t.Fatalf("frames %q", all)
	}
}

func TestRelayCardWithoutHookIsDropped(t *testing.T) {
	s := &sink{}
	Relay(context.Background(), frames(ev("card", `{"kind":"run","params":{},"reason":"r"}`), ev("done", `{}`)), s.send, time.Hour, Hooks{})
	if strings.Join(s.names(), ",") != "done" {
		t.Fatalf("names %v", s.names())
	}
}

func TestRelayKeepAlive(t *testing.T) {
	pr, pw := io.Pipe()
	s := &sink{}
	go func() {
		time.Sleep(70 * time.Millisecond)
		_, _ = io.WriteString(pw, ev("done", `{}`))
		_ = pw.Close()
	}()
	Relay(context.Background(), pr, s.send, 20*time.Millisecond, Hooks{})
	if s.comments() < 2 {
		t.Fatalf("comments %d: %q", s.comments(), s.all())
	}
	if !strings.Contains(s.all()[0], ": keep-alive") {
		t.Fatalf("first %q", s.all()[0])
	}
}

func TestRelayUpstreamEndsWithoutDone(t *testing.T) {
	s := &sink{}
	out := Relay(context.Background(), frames(ev("text", `{"delta":"a"}`)), s.send, time.Hour, Hooks{})
	if out != store.OutcomeError || strings.Join(s.names(), ",") != "text,error,done" {
		t.Fatalf("out %s names %v", out, s.names())
	}
	all := strings.Join(s.all(), "")
	if !strings.Contains(all, `"code":"stream_lost"`) || !strings.Contains(all, `"reason":"error"`) {
		t.Fatalf("frames %q", all)
	}
}

func TestRelayUpstreamErrorThenDone(t *testing.T) {
	s := &sink{}
	out := Relay(context.Background(), frames(ev("error", `{"code":"x","message":"m"}`), ev("done", `{"reason":"error"}`)), s.send, time.Hour, Hooks{})
	if out != store.OutcomeError || strings.Join(s.names(), ",") != "error,done" {
		t.Fatalf("out %s names %v", out, s.names())
	}
}

func TestRelayNothingAfterDone(t *testing.T) {
	s := &sink{}
	out := Relay(context.Background(), frames(ev("done", `{}`), ev("text", `{"delta":"x"}`)), s.send, time.Hour, Hooks{})
	if out != store.OutcomeDone || strings.Join(s.names(), ",") != "done" {
		t.Fatalf("out %s names %v", out, s.names())
	}
}

func TestRelayContextCancelled(t *testing.T) {
	pr, pw := io.Pipe()
	defer func() { _ = pw.Close() }()
	ctx, cancel := context.WithCancel(context.Background())
	s := &sink{}
	go func() {
		_, _ = io.WriteString(pw, ev("text", `{"delta":"a"}`))
		time.Sleep(30 * time.Millisecond)
		cancel()
	}()
	out := Relay(ctx, pr, s.send, time.Hour, Hooks{})
	if out != store.OutcomeCancelled || strings.Join(s.names(), ",") != "text" {
		t.Fatalf("out %s names %v", out, s.names())
	}
}

func TestRelaySendFailureIsCancelled(t *testing.T) {
	s := &sink{fail: true}
	out := Relay(context.Background(), frames(ev("text", `{"delta":"a"}`), ev("done", `{}`)), s.send, time.Hour, Hooks{})
	if out != store.OutcomeCancelled || len(s.all()) != 0 {
		t.Fatalf("out %s frames %v", out, s.all())
	}
}

func TestRelayDeadline(t *testing.T) {
	pr, pw := io.Pipe()
	defer func() { _ = pw.Close() }()
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Millisecond)
	defer cancel()
	s := &sink{}
	out := Relay(ctx, pr, s.send, time.Hour, Hooks{})
	if out != store.OutcomeTimeout || strings.Join(s.names(), ",") != "error,done" {
		t.Fatalf("out %s names %v", out, s.names())
	}
	all := strings.Join(s.all(), "")
	if !strings.Contains(all, `"code":"timeout"`) || !strings.Contains(all, `"reason":"limit_time"`) {
		t.Fatalf("frames %q", all)
	}
}

// The web rates an answer by its request id, which only the orchestrator is sure of; the meta event carries it.
func TestRelayPutsTheRequestIDOnTheMetaEvent(t *testing.T) {
	s := &sink{}
	Relay(context.Background(), frames(
		ev("meta", `{"conversation_id":"c1","provider":"fake","model":"m"}`),
		ev("done", `{"reason":"complete"}`),
	), s.send, time.Second, Hooks{RequestID: "9d7c1f0e-8d4a-4c3b-9a2e-1f0e8d4a4c3b"})
	frames := s.all()
	if len(frames) == 0 || !strings.Contains(frames[0], `"request_id":"9d7c1f0e-8d4a-4c3b-9a2e-1f0e8d4a4c3b"`) {
		t.Fatalf("the meta frame = %q, want it to carry the request id", frames)
	}
	if !strings.Contains(frames[0], `"conversation_id":"c1"`) {
		t.Errorf("the meta frame = %q lost the conversation id", frames[0])
	}
}
