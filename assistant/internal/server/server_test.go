package server

import (
	"context"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/rcss-labs/yumdrake/assistant/internal/agent"
	"github.com/rcss-labs/yumdrake/assistant/internal/wire"
)

const testKey = "test-shared-key-0123456789abcdef0123456789"

type runnerFunc func(ctx context.Context, e wire.Envelope, emit agent.Emit) error

func (f runnerFunc) Run(ctx context.Context, e wire.Envelope, emit agent.Emit) error {
	return f(ctx, e, emit)
}

func newTestServer(t *testing.T, run runnerFunc) (*Server, *httptest.Server) {
	t.Helper()
	s := New(Deps{SharedKey: testKey, Runner: run, Conversations: newMemStore(), Tester: &fakeTester{}})
	ts := httptest.NewServer(s.Handler())
	t.Cleanup(ts.Close)
	return s, ts
}

func do(t *testing.T, method, url, auth, body string) (int, string) {
	t.Helper()
	req, err := http.NewRequest(method, url, strings.NewReader(body))
	if err != nil {
		t.Fatal(err)
	}
	if auth != "" {
		req.Header.Set("Authorization", auth)
	}
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = resp.Body.Close() }()
	b, _ := io.ReadAll(resp.Body)
	return resp.StatusCode, string(b)
}

func TestEveryKeyedRouteNeedsTheSharedKey(t *testing.T) {
	_, ts := newTestServer(t, func(context.Context, wire.Envelope, agent.Emit) error { return nil })
	routes := []struct{ method, path string }{
		{"POST", "/v1/chat"},
		{"GET", "/v1/conversations?user=1"},
		{"GET", "/v1/conversations/abc?user=1"},
		{"DELETE", "/v1/conversations/abc?user=1"},
		{"DELETE", "/v1/users/1/conversations"},
		{"POST", "/v1/test"},
		{"POST", "/v1/digest"},
		{"POST", "/v1/palette"},
		{"POST", "/v1/prices"},
		{"GET", "/v1/info"},
	}
	var want string
	for _, r := range routes {
		for _, auth := range []string{"", "Bearer wrong-key", "Basic " + testKey, testKey} {
			status, body := do(t, r.method, ts.URL+r.path, auth, "{}")
			if status != http.StatusUnauthorized {
				t.Errorf("%s %s auth %q: status %d, want 401", r.method, r.path, auth, status)
			}
			if want == "" {
				want = body
			}
			if body != want {
				t.Errorf("%s %s auth %q: body %q differs from %q", r.method, r.path, auth, body, want)
			}
		}
		status, _ := do(t, r.method, ts.URL+r.path, "Bearer "+testKey, "{}")
		if status == http.StatusUnauthorized {
			t.Errorf("%s %s with the right key got 401", r.method, r.path)
		}
	}
	for _, path := range []string{"/healthz", "/readyz"} {
		if status, _ := do(t, "GET", ts.URL+path, "", ""); status != 200 {
			t.Errorf("%s without a key: %d", path, status)
		}
	}
}

func TestReadyzFollowsReady(t *testing.T) {
	s := New(Deps{SharedKey: testKey, Ready: func(context.Context) error { return io.ErrUnexpectedEOF }})
	ts := httptest.NewServer(s.Handler())
	defer ts.Close()
	if status, _ := do(t, "GET", ts.URL+"/readyz", "", ""); status != 503 {
		t.Errorf("readyz = %d, want 503", status)
	}
}
