package runner

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

// fakeProtector records every call and can be told to fail.
type fakeProtector struct {
	mu    sync.Mutex
	calls []bool
	fail  atomic.Bool
}

func (f *fakeProtector) SetProtection(_ context.Context, enabled bool, _ time.Duration) error {
	if f.fail.Load() {
		return errors.New("agent unavailable")
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	f.calls = append(f.calls, enabled)
	return nil
}

func (f *fakeProtector) snapshot() []bool {
	f.mu.Lock()
	defer f.mu.Unlock()
	return append([]bool{}, f.calls...)
}

func waitUntil(t *testing.T, what string, cond func() bool) {
	t.Helper()
	deadline := time.Now().Add(3 * time.Second)
	for !cond() {
		if time.Now().After(deadline) {
			t.Fatalf("timed out waiting for %s", what)
		}
		time.Sleep(5 * time.Millisecond)
	}
}

func startProtection(t *testing.T, p Protector, busy *atomic.Int64, refresh time.Duration) chan<- struct{} {
	t.Helper()
	nudge := make(chan struct{}, 1)
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	pr := &protection{p: p, check: 10 * time.Millisecond, refresh: refresh, expires: time.Hour, log: slog.New(slog.DiscardHandler)}
	go func() { defer close(done); pr.loop(ctx, func() int { return int(busy.Load()) }, nudge) }()
	t.Cleanup(func() { cancel(); <-done })
	return nudge
}

func TestProtectionFollowsTheBusyCount(t *testing.T) {
	t.Parallel()
	fp := &fakeProtector{}
	var busy atomic.Int64
	nudge := startProtection(t, fp, &busy, time.Hour)

	time.Sleep(50 * time.Millisecond)
	if got := fp.snapshot(); len(got) != 0 {
		t.Fatalf("an idle runner set protection %v, want no calls", got)
	}

	busy.Store(2)
	nudge <- struct{}{}
	waitUntil(t, "protection on", func() bool { got := fp.snapshot(); return len(got) == 1 && got[0] })

	time.Sleep(50 * time.Millisecond)
	if got := fp.snapshot(); len(got) != 1 {
		t.Fatalf("calls while busy before the refresh = %v, want only the first", got)
	}

	busy.Store(0)
	waitUntil(t, "protection off", func() bool { got := fp.snapshot(); return len(got) == 2 && !got[1] })
}

func TestProtectionIsRefreshedWhileBusy(t *testing.T) {
	t.Parallel()
	fp := &fakeProtector{}
	var busy atomic.Int64
	busy.Store(1)
	startProtection(t, fp, &busy, 30*time.Millisecond)
	waitUntil(t, "a refresh", func() bool {
		got := fp.snapshot()
		return len(got) >= 3 && got[0] && got[1] && got[2]
	})
}

func TestProtectionRetriesAfterAFailure(t *testing.T) {
	t.Parallel()
	fp := &fakeProtector{}
	fp.fail.Store(true)
	var busy atomic.Int64
	busy.Store(1)
	startProtection(t, fp, &busy, time.Hour)
	time.Sleep(50 * time.Millisecond)
	fp.fail.Store(false)
	waitUntil(t, "protection on after the agent recovers", func() bool { got := fp.snapshot(); return len(got) == 1 && got[0] })
}

func TestECSProtectorCallsTheAgent(t *testing.T) {
	t.Parallel()
	var gotMethod, gotPath string
	var gotBody map[string]any
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		gotMethod, gotPath = r.Method, r.URL.Path
		b, _ := io.ReadAll(r.Body)
		gotBody = nil
		_ = json.Unmarshal(b, &gotBody)
		_, _ = w.Write([]byte(`{"protection":{"ProtectionEnabled":true}}`))
	}))
	defer srv.Close()

	p := ECSProtector{AgentURI: srv.URL, Client: srv.Client()}
	if err := p.SetProtection(context.Background(), true, 60*time.Minute); err != nil {
		t.Fatalf("SetProtection: %v", err)
	}
	if gotMethod != http.MethodPut || gotPath != "/task-protection/v1/state" {
		t.Errorf("request = %s %s, want PUT /task-protection/v1/state", gotMethod, gotPath)
	}
	if gotBody["ProtectionEnabled"] != true || gotBody["ExpiresInMinutes"] != float64(60) {
		t.Errorf("body = %v, want ProtectionEnabled true and ExpiresInMinutes 60", gotBody)
	}

	if err := p.SetProtection(context.Background(), false, 0); err != nil {
		t.Fatalf("SetProtection off: %v", err)
	}
	if gotBody["ProtectionEnabled"] != false || gotBody["ExpiresInMinutes"] != nil {
		t.Errorf("body = %v, want ProtectionEnabled false and no expiry", gotBody)
	}
}

func TestECSProtectorReportsAgentFailures(t *testing.T) {
	t.Parallel()
	for name, h := range map[string]http.HandlerFunc{
		"status": func(w http.ResponseWriter, _ *http.Request) { http.Error(w, "nope", http.StatusBadRequest) },
		"failure": func(w http.ResponseWriter, _ *http.Request) {
			_, _ = w.Write([]byte(`{"failure":{"Reason":"TASK_NOT_VALID","Detail":"bad"}}`))
		},
	} {
		t.Run(name, func(t *testing.T) {
			srv := httptest.NewServer(h)
			defer srv.Close()
			p := ECSProtector{AgentURI: srv.URL, Client: srv.Client()}
			if err := p.SetProtection(context.Background(), true, time.Hour); err == nil {
				t.Fatal("SetProtection returned nil, want the agent's failure")
			}
		})
	}
}
