package yumdrake

import (
	"context"
	"errors"
	"go/ast"
	"go/parser"
	"go/token"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"strconv"
	"strings"
	"sync"
	"testing"

	"github.com/rcss-labs/yumdrake/assistant/internal/tools"
)

const testToken = "tok-0123456789abcdef0123456789"

const testUserAgent = "yumdrake-assistant-test"

type seenRequest struct {
	Method        string
	Path          string
	RawQuery      string
	Authorization string
	Accept        string
	UserAgent     string
}

type recordingServer struct {
	URL  string
	mu   sync.Mutex
	seen []seenRequest
}

func newRecordingServer(t *testing.T, answer http.HandlerFunc) *recordingServer {
	t.Helper()
	rec := &recordingServer{}
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		rec.mu.Lock()
		rec.seen = append(rec.seen, seenRequest{
			Method:        r.Method,
			Path:          r.URL.Path,
			RawQuery:      r.URL.RawQuery,
			Authorization: r.Header.Get("Authorization"),
			Accept:        r.Header.Get("Accept"),
			UserAgent:     r.Header.Get("User-Agent"),
		})
		rec.mu.Unlock()
		if answer == nil {
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write([]byte(`{}`))
			return
		}
		answer(w, r)
	}))
	t.Cleanup(server.Close)
	rec.URL = server.URL
	return rec
}

func (rec *recordingServer) requests() []seenRequest {
	rec.mu.Lock()
	defer rec.mu.Unlock()
	return append([]seenRequest(nil), rec.seen...)
}

func newTestClient(t *testing.T, baseURL string) *Client {
	t.Helper()
	client, err := New(baseURL, testToken, testUserAgent, nil)
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	return client
}

func TestClientSendsOnlyGet(t *testing.T) {
	srv := newRecordingServer(t, nil)
	client := newTestClient(t, srv.URL)
	paths := []string{"/api/v1/me", "/api/v1/jobs", "/api/v1/runs", "/api/v1/queue", "/api/v1/freezes"}
	for _, path := range paths {
		var answer map[string]any
		if err := client.Get(context.Background(), path, nil, &answer); err != nil {
			t.Fatalf("Get %s: %v", path, err)
		}
	}
	seen := srv.requests()
	if len(seen) != len(paths) {
		t.Fatalf("server saw %d requests, want %d", len(seen), len(paths))
	}
	for _, req := range seen {
		if req.Method != http.MethodGet {
			t.Errorf("method %q, want GET", req.Method)
		}
	}
}

func TestPackageNamesNoOtherMethod(t *testing.T) {
	forbiddenStrings := map[string]bool{"POST": true, "PUT": true, "PATCH": true, "DELETE": true}
	forbiddenIdents := map[string]bool{"MethodPost": true, "MethodPut": true, "MethodPatch": true, "MethodDelete": true}
	entries, err := os.ReadDir(".")
	if err != nil {
		t.Fatalf("ReadDir: %v", err)
	}
	fset := token.NewFileSet()
	for _, entry := range entries {
		name := entry.Name()
		if entry.IsDir() || !strings.HasSuffix(name, ".go") || strings.HasSuffix(name, "_test.go") {
			continue
		}
		file, err := parser.ParseFile(fset, name, nil, parser.ParseComments)
		if err != nil {
			t.Fatalf("parse %s: %v", name, err)
		}
		ast.Inspect(file, func(node ast.Node) bool {
			switch n := node.(type) {
			case *ast.BasicLit:
				if n.Kind == token.STRING {
					value, err := strconv.Unquote(n.Value)
					if err == nil && forbiddenStrings[value] {
						t.Errorf("%s: method string %q", fset.Position(n.Pos()), value)
					}
				}
			case *ast.SelectorExpr:
				if ident, ok := n.X.(*ast.Ident); ok && ident.Name == "http" && forbiddenIdents[n.Sel.Name] {
					t.Errorf("%s: http.%s", fset.Position(n.Pos()), n.Sel.Name)
				}
			}
			return true
		})
	}
}

func TestBearerAndQuery(t *testing.T) {
	srv := newRecordingServer(t, nil)
	client := newTestClient(t, srv.URL)
	query := url.Values{"state": {"failed", "running"}, "limit": {"5"}}
	var answer map[string]any
	if err := client.Get(context.Background(), "/api/v1/runs", query, &answer); err != nil {
		t.Fatalf("Get: %v", err)
	}
	seen := srv.requests()
	if len(seen) != 1 {
		t.Fatalf("server saw %d requests, want 1", len(seen))
	}
	req := seen[0]
	if req.Path != "/api/v1/runs" {
		t.Errorf("path %q, want /api/v1/runs", req.Path)
	}
	if req.RawQuery != query.Encode() {
		t.Errorf("query %q, want %q", req.RawQuery, query.Encode())
	}
	if req.Authorization != "Bearer "+testToken {
		t.Errorf("Authorization header is not the bearer token")
	}
	if req.Accept != "application/json" {
		t.Errorf("Accept %q, want application/json", req.Accept)
	}
	if req.UserAgent != testUserAgent {
		t.Errorf("User-Agent %q, want %q", req.UserAgent, testUserAgent)
	}
}

func TestRefusesBadPaths(t *testing.T) {
	paths := []string{
		"/api/v2/x",
		"/api/v1/../admin",
		"/api/v1/runs?x=1",
		"/api/v1/runs#frag",
		"http://evil/api/v1/me",
		"//evil/api/v1/me",
	}
	for _, path := range paths {
		t.Run(path, func(t *testing.T) {
			srv := newRecordingServer(t, nil)
			client := newTestClient(t, srv.URL)
			var answer map[string]any
			if err := client.Get(context.Background(), path, nil, &answer); err == nil {
				t.Fatalf("Get %q: want an error", path)
			}
			if n := len(srv.requests()); n != 0 {
				t.Errorf("server saw %d requests, want none", n)
			}
		})
	}
}

func TestNoRedirects(t *testing.T) {
	other := newRecordingServer(t, nil)
	redirector := newRecordingServer(t, func(w http.ResponseWriter, r *http.Request) {
		http.Redirect(w, r, other.URL+"/api/v1/me", http.StatusFound)
	})
	client := newTestClient(t, redirector.URL)
	var answer map[string]any
	err := client.Get(context.Background(), "/api/v1/me", nil, &answer)
	if err == nil || !strings.Contains(err.Error(), "unexpected redirect") {
		t.Fatalf("Get error %v, want one containing %q", err, "unexpected redirect")
	}
	if n := len(other.requests()); n != 0 {
		t.Errorf("redirect target saw %d requests, want none", n)
	}
}

func TestErrorBody(t *testing.T) {
	tests := []struct {
		name        string
		status      int
		contentType string
		body        string
		wantCode    string
		wantMessage string
	}{
		{
			name:        "yumdrake error body",
			status:      http.StatusForbidden,
			contentType: "application/json",
			body:        `{"error":{"code":"data_policy","message":"m"}}`,
			wantCode:    "data_policy",
			wantMessage: "m",
		},
		{
			name:        "html error page",
			status:      http.StatusBadGateway,
			contentType: "text/html",
			body:        `<html><body>bad gateway</body></html>`,
			wantCode:    "http_502",
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			srv := newRecordingServer(t, func(w http.ResponseWriter, r *http.Request) {
				w.Header().Set("Content-Type", tt.contentType)
				w.WriteHeader(tt.status)
				_, _ = w.Write([]byte(tt.body))
			})
			client := newTestClient(t, srv.URL)
			var answer map[string]any
			err := client.Get(context.Background(), "/api/v1/me", nil, &answer)
			var apiErr *tools.APIError
			if !errors.As(err, &apiErr) {
				t.Fatalf("Get error %v, want *tools.APIError", err)
			}
			if apiErr.Status != tt.status || apiErr.Code != tt.wantCode || apiErr.Message != tt.wantMessage {
				t.Errorf("APIError = {%d %q %q}, want {%d %q %q}",
					apiErr.Status, apiErr.Code, apiErr.Message, tt.status, tt.wantCode, tt.wantMessage)
			}
		})
	}
}

func TestTooLarge(t *testing.T) {
	const limit = 4 << 20
	srv := newRecordingServer(t, func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(strings.Repeat("a", limit+1)))
	})
	client := newTestClient(t, srv.URL)
	var answer map[string]any
	err := client.Get(context.Background(), "/api/v1/me", nil, &answer)
	if err == nil || !strings.Contains(err.Error(), "answer too large") {
		t.Fatalf("Get error %v, want one containing %q", err, "answer too large")
	}
}

func TestErrorsNeverHoldTheToken(t *testing.T) {
	ctx := context.Background()
	var errs []error

	bad := newTestClient(t, newRecordingServer(t, nil).URL)
	errs = append(errs, bad.Get(ctx, "/api/v2/x", nil, nil))

	forbidden := newRecordingServer(t, func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusForbidden)
		_, _ = w.Write([]byte(`{"error":{"code":"forbidden","message":"no"}}`))
	})
	var answer map[string]any
	errs = append(errs, newTestClient(t, forbidden.URL).Get(ctx, "/api/v1/me", nil, &answer))

	other := newRecordingServer(t, nil)
	redirector := newRecordingServer(t, func(w http.ResponseWriter, r *http.Request) {
		http.Redirect(w, r, other.URL+"/api/v1/me", http.StatusFound)
	})
	errs = append(errs, newTestClient(t, redirector.URL).Get(ctx, "/api/v1/me", nil, &answer))

	closedServer := httptest.NewServer(http.NotFoundHandler())
	closedServer.Close()
	errs = append(errs, newTestClient(t, closedServer.URL).Get(ctx, "/api/v1/me", nil, &answer))

	for i, err := range errs {
		if err == nil {
			t.Fatalf("case %d: want an error", i)
		}
		if strings.Contains(err.Error(), testToken) {
			t.Errorf("case %d: error text holds the token: %v", i, err)
		}
	}
}
