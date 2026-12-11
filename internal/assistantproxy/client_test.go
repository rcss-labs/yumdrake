package assistantproxy

import (
	"context"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"
)

const testKey = "s3cret-shared-key"

func TestClientSendsTheSharedKeyAndPaths(t *testing.T) {
	var mu sync.Mutex
	var seen []string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") != "Bearer "+testKey {
			t.Errorf("bad auth header on %s %s", r.Method, r.URL)
		}
		mu.Lock()
		seen = append(seen, r.Method+" "+r.URL.Path+"?"+r.URL.RawQuery)
		mu.Unlock()
		switch r.URL.Path {
		case "/v1/chat":
			w.Header().Set("Content-Type", "text/event-stream")
			_, _ = io.WriteString(w, "event: done\ndata: {}\n\n")
		case "/v1/info":
			_, _ = io.WriteString(w, `{"version":"1","secrets_prefix":"p","env_keys":["K"],"allow_fake":true}`)
		case "/v1/test":
			_, _ = io.WriteString(w, `{"ok":true,"reply":"hi","error":""}`)
		case "/v1/conversations", "/v1/conversations/abc":
			if r.Method == http.MethodDelete {
				w.WriteHeader(http.StatusNoContent)
				return
			}
			_, _ = io.WriteString(w, `[]`)
		default:
			w.WriteHeader(http.StatusNoContent)
		}
	}))
	defer srv.Close()
	c, err := New(srv.URL, testKey, nil)
	if err != nil {
		t.Fatal(err)
	}
	ctx := context.Background()
	body, err := c.Chat(ctx, Envelope{RequestID: "r"})
	if err != nil {
		t.Fatal(err)
	}
	_, _ = io.Copy(io.Discard, body)
	_ = body.Close()
	if _, err := c.Conversations(ctx, 7); err != nil {
		t.Fatal(err)
	}
	if _, err := c.Conversation(ctx, 7, "abc"); err != nil {
		t.Fatal(err)
	}
	if err := c.DeleteConversation(ctx, 7, "abc"); err != nil {
		t.Fatal(err)
	}
	if err := c.DeleteUserConversations(ctx, 7); err != nil {
		t.Fatal(err)
	}
	if res, err := c.Test(ctx, "openai", "m", map[string]string{"k": "v"}); err != nil || !res.OK {
		t.Fatalf("test: %+v %v", res, err)
	}
	if info, err := c.Info(ctx); err != nil || info.Version != "1" || !info.AllowFake {
		t.Fatalf("info: %+v %v", info, err)
	}
	want := []string{
		"POST /v1/chat?",
		"GET /v1/conversations?user=7",
		"GET /v1/conversations/abc?user=7",
		"DELETE /v1/conversations/abc?user=7",
		"DELETE /v1/users/7/conversations?",
		"POST /v1/test?",
		"GET /v1/info?",
	}
	mu.Lock()
	defer mu.Unlock()
	if strings.Join(seen, "|") != strings.Join(want, "|") {
		t.Fatalf("calls\n got %v\nwant %v", seen, want)
	}
}

func TestClientErrorsNeverHoldTheKey(t *testing.T) {
	redirected := false
	other := httptest.NewServer(http.HandlerFunc(func(http.ResponseWriter, *http.Request) { redirected = true }))
	defer other.Close()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/v1/info":
			http.Redirect(w, r, other.URL, http.StatusFound)
		default:
			http.Error(w, "boom "+testKey, http.StatusInternalServerError)
		}
	}))
	defer srv.Close()
	ctx := context.Background()

	dead := httptest.NewServer(http.NotFoundHandler())
	deadURL := dead.URL
	dead.Close()
	refused, _ := New(deadURL, testKey, nil)
	_, err := refused.Info(ctx)
	if !errors.Is(err, ErrUnavailable) || strings.Contains(err.Error(), testKey) {
		t.Fatalf("refused: %v", err)
	}
	_, err = refused.Chat(ctx, Envelope{})
	if !errors.Is(err, ErrUnavailable) || strings.Contains(err.Error(), testKey) {
		t.Fatalf("refused chat: %v", err)
	}

	c, _ := New(srv.URL, testKey, nil)
	_, err = c.Conversations(ctx, 1)
	if err == nil || strings.Contains(err.Error(), testKey) || !strings.Contains(err.Error(), "500") {
		t.Fatalf("500: %v", err)
	}
	_, err = c.Info(ctx)
	if err == nil || strings.Contains(err.Error(), testKey) || redirected {
		t.Fatalf("redirect: err=%v followed=%v", err, redirected)
	}
}

func TestClientNotFound(t *testing.T) {
	srv := httptest.NewServer(http.NotFoundHandler())
	defer srv.Close()
	c, _ := New(srv.URL, testKey, nil)
	if _, err := c.Conversation(context.Background(), 1, "x"); !errors.Is(err, ErrNotFound) {
		t.Fatalf("got %v", err)
	}
}

func TestClientChatHeadersMustArriveInTime(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		select {
		case <-r.Context().Done():
		case <-time.After(2 * time.Second):
		}
	}))
	defer srv.Close()
	c, _ := New(srv.URL, testKey, nil)
	c.headerTimeout = 50 * time.Millisecond
	_, err := c.Chat(context.Background(), Envelope{})
	if !errors.Is(err, ErrUnavailable) {
		t.Fatalf("got %v", err)
	}
}

func TestNewRejectsBadArguments(t *testing.T) {
	if _, err := New("", testKey, nil); err == nil {
		t.Fatal("empty url accepted")
	}
	if _, err := New("http://x", "", nil); err == nil {
		t.Fatal("empty key accepted")
	}
}
