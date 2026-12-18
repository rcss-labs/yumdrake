package terraducktel

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"net"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
)

const testKey = "tdt_SECRETKEYVALUE1234"

var _ API = (*Client)(nil)

type seen struct {
	method, path, rawQuery, auth, body string
}

// serve starts a server answering every request with status and body, and
// records the requests it gets.
func serve(t *testing.T, status int, body string) (*Client, *[]seen) {
	t.Helper()
	var mu sync.Mutex
	var got []seen
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var buf bytes.Buffer
		_, _ = buf.ReadFrom(r.Body)
		mu.Lock()
		got = append(got, seen{r.Method, r.URL.EscapedPath(), r.URL.RawQuery, r.Header.Get("Authorization"), buf.String()})
		mu.Unlock()
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(status)
		_, _ = w.Write([]byte(body))
	}))
	t.Cleanup(srv.Close)
	c, err := New(srv.URL, testKey, srv.Client())
	if err != nil {
		t.Fatal(err)
	}
	return c, &got
}

func TestNewValidates(t *testing.T) {
	for _, tc := range []struct{ url, key string }{
		{"http://tdt.example.com", testKey},
		{"https://tdt.example.com", ""},
		{"https://tdt.example.com", "nope_123456"},
		{"https://tdt.example.com", "tdt_with space"},
	} {
		_, err := New(tc.url, tc.key, nil)
		if err == nil {
			t.Errorf("New(%q, %q) = nil error", tc.url, tc.key)
		} else if tc.key != "" && strings.Contains(err.Error(), tc.key) {
			t.Errorf("error echoes key: %v", err)
		}
	}
	if _, err := New("https://tdt.example.com/", testKey, nil); err != nil {
		t.Fatal(err)
	}
}

func TestKeyHint(t *testing.T) {
	if got := KeyHint("tdt_abcdefgh1234"); got != "1234" {
		t.Errorf("got %q", got)
	}
	if got := KeyHint("tdt_123"); got != "" {
		t.Errorf("short key: got %q", got)
	}
}

func TestRequests(t *testing.T) {
	ctx := context.Background()
	cases := []struct {
		name       string
		body       string
		call       func(c *Client) error
		wantMethod string
		wantPath   string
		wantQuery  string
		wantBody   string
	}{
		{"server-info", `{"version":"1.2"}`, func(c *Client) error { _, err := c.ServerInfo(ctx); return err },
			"GET", "/api/v1/server-info", "", ""},
		{"workspaces", `[]`, func(c *Client) error {
			_, err := c.Workspaces(ctx, map[string]string{"team": "pay", "owner": "", "a": "b"})
			return err
		}, "GET", "/api/v1/workspaces", "tag=a%3Db&tag=owner&tag=team%3Dpay", ""},
		{"workspaces-no-tags", `[]`, func(c *Client) error { _, err := c.Workspaces(ctx, nil); return err },
			"GET", "/api/v1/workspaces", "", ""},
		{"workspace", `{"id":"w/1"}`, func(c *Client) error { _, err := c.Workspace(ctx, "w/1"); return err },
			"GET", "/api/v1/workspaces/w%2F1", "", ""},
		{"state-lock", `{"held":true,"run_id":"r1"}`, func(c *Client) error { _, err := c.StateLock(ctx, "w1"); return err },
			"GET", "/api/v1/workspaces/w1/state-lock", "", ""},
		{"active-runs", `[]`, func(c *Client) error { _, err := c.ActiveRuns(ctx, "w1"); return err },
			"GET", "/api/v1/runs", "status=pending%2Crunning%2Cplanning%2Cawaiting_approval%2Capplying&workspace_id=w1", ""},
		{"create-run", `{"id":"r1"}`, func(c *Client) error {
			_, err := c.CreateRun(ctx, "w1", RunRequest{Command: CommandApply, Variables: []Variable{{Key: "k", Value: "v", IsSecret: true}}})
			return err
		}, "POST", "/api/v1/workspaces/w1/runs", "", `{"command":"apply","variables":[{"key":"k","value":"v","is_secret":true,"is_hcl":false}]}`},
		{"run", `{"id":"r 1"}`, func(c *Client) error { _, err := c.Run(ctx, "r 1"); return err },
			"GET", "/api/v1/runs/r%201", "", ""},
		{"steps", `[]`, func(c *Client) error { _, err := c.Steps(ctx, "r1", 3); return err },
			"GET", "/api/v1/runs/r1/steps", "include_output=false&since=3", ""},
		{"graph", `{"nodes":[],"edges":[],"summary":{"add":1}}`, func(c *Client) error { _, err := c.Graph(ctx, "r1"); return err },
			"GET", "/api/v1/runs/r1/graph", "", ""},
		{"approve", `{}`, func(c *Client) error { return c.Approve(ctx, "r1", "ok") },
			"POST", "/api/v1/runs/r1/approve", "", `{"comment":"ok"}`},
		{"reject", `{}`, func(c *Client) error { return c.Reject(ctx, "r1", "") },
			"POST", "/api/v1/runs/r1/reject", "", `{}`},
		{"cancel", `{}`, func(c *Client) error { return c.Cancel(ctx, "r1") },
			"POST", "/api/v1/runs/r1/cancel", "", ""},
		{"drift", `{"workspace_id":"w1","has_drift":true}`, func(c *Client) error { _, err := c.Drift(ctx, "w1"); return err },
			"GET", "/api/v1/drift/w1", "", ""},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			c, got := serve(t, 200, tc.body)
			if err := tc.call(c); err != nil {
				t.Fatal(err)
			}
			if len(*got) != 1 {
				t.Fatalf("requests = %d", len(*got))
			}
			g := (*got)[0]
			if g.method != tc.wantMethod || g.path != tc.wantPath || g.rawQuery != tc.wantQuery {
				t.Errorf("got %s %s?%s, want %s %s?%s", g.method, g.path, g.rawQuery, tc.wantMethod, tc.wantPath, tc.wantQuery)
			}
			if g.auth != "Bearer "+testKey {
				t.Errorf("Authorization = %q", g.auth)
			}
			if g.body != tc.wantBody {
				t.Errorf("body = %q, want %q", g.body, tc.wantBody)
			}
		})
	}
}

func TestDecodesResponses(t *testing.T) {
	ctx := context.Background()
	c, _ := serve(t, 200, `{"nodes":[{"address":"a.b","change":"create"}],"edges":[],"summary":{"add":2,"change":1,"destroy":3,"no_op":9}}`)
	g, err := c.Graph(ctx, "r1")
	if err != nil || len(g.Nodes) != 1 || g.Summary != (GraphSummary{Add: 2, Change: 1, Destroy: 3}) {
		t.Fatalf("graph = %+v, %v", g, err)
	}
	c, _ = serve(t, 200, `{"held":true,"run_id":"r9"}`)
	l, err := c.StateLock(ctx, "w1")
	if err != nil || !l.Held || l.RunID != "r9" {
		t.Fatalf("lock = %+v, %v", l, err)
	}
	c, _ = serve(t, 200, `{not json`)
	if _, err := c.Run(ctx, "r1"); err == nil {
		t.Fatal("want decode error")
	}
}

func TestSubPathBase(t *testing.T) {
	var path string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		path = r.URL.Path
		_, _ = w.Write([]byte(`{"version":"1"}`))
	}))
	defer srv.Close()
	c, err := New(srv.URL+"/tdt/", testKey, nil)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := c.ServerInfo(context.Background()); err != nil {
		t.Fatal(err)
	}
	if path != "/tdt/api/v1/server-info" {
		t.Errorf("path = %q", path)
	}
	if got := c.RunURL("r 1"); got != srv.URL+"/tdt/runs/r%201" {
		t.Errorf("RunURL = %q", got)
	}
}

func TestAPIErrorDetail(t *testing.T) {
	ctx := context.Background()
	long := strings.Repeat("x", 500)
	for _, tc := range []struct {
		name, body, wantDetail string
		status                 int
	}{
		{"string", `{"detail":"workspace not found"}`, "workspace not found", 404},
		{"list", `{"detail":[{"msg":"bad"}]}`, `[{"msg":"bad"}]`, 422},
		{"object", `{"detail":{"blockers":["a"]}}`, `{"blockers":["a"]}`, 409},
		{"cut", `{"detail":"` + long + `"}`, strings.Repeat("x", 300), 400},
		{"not-json", `plain failure`, "plain failure", 502},
		{"empty", ``, "", 500},
	} {
		t.Run(tc.name, func(t *testing.T) {
			c, _ := serve(t, tc.status, tc.body)
			_, err := c.Run(ctx, "r1")
			var ae *APIError
			if !errors.As(err, &ae) {
				t.Fatalf("err = %v", err)
			}
			if ae.Status != tc.status || ae.Detail != tc.wantDetail || ae.Method != "GET" || ae.Path != "/runs/r1" {
				t.Errorf("got %+v", ae)
			}
			if StatusOf(err) != tc.status {
				t.Errorf("StatusOf = %d", StatusOf(err))
			}
		})
	}
}

func TestActionsReturnAPIErrorOn4xx(t *testing.T) {
	c, _ := serve(t, 409, `{"detail":"run is not awaiting approval"}`)
	err := c.Approve(context.Background(), "r1", "")
	if StatusOf(err) != 409 || !strings.Contains(err.Error(), "not awaiting approval") {
		t.Fatalf("err = %v", err)
	}
}

func TestRedirectNotFollowedAndKeyNotSentThere(t *testing.T) {
	var targetAuth string
	var targetHit bool
	target := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		targetHit = true
		targetAuth = r.Header.Get("Authorization")
	}))
	defer target.Close()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		http.Redirect(w, r, target.URL+"/steal", http.StatusFound)
	}))
	defer srv.Close()
	// A caller-supplied client that would follow redirects must not do so.
	c, err := New(srv.URL, testKey, &http.Client{})
	if err != nil {
		t.Fatal(err)
	}
	_, err = c.Run(context.Background(), "r1")
	if StatusOf(err) != 302 {
		t.Fatalf("err = %v, want APIError 302", err)
	}
	if targetHit || targetAuth != "" {
		t.Errorf("redirect target was contacted (hit=%v auth=%q)", targetHit, targetAuth)
	}
	if strings.Contains(err.Error(), testKey) {
		t.Errorf("error holds key: %v", err)
	}
}

func TestBodyCap(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = w.Write([]byte(`{"version":"`))
		_, _ = w.Write(bytes.Repeat([]byte("a"), maxBody+10))
		_, _ = w.Write([]byte(`"}`))
	}))
	defer srv.Close()
	c, _ := New(srv.URL, testKey, nil)
	if _, err := c.ServerInfo(context.Background()); err == nil {
		t.Fatal("want error for oversized body")
	}
}

func TestContextCancelStaysDetectable(t *testing.T) {
	c, _ := serve(t, 200, `{}`)
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	_, err := c.Run(ctx, "r1")
	if !errors.Is(err, context.Canceled) {
		t.Fatalf("err = %v", err)
	}
}

// Key hygiene.

func TestKeyNeverInFormattedClient(t *testing.T) {
	c, err := New("https://tdt.example.com", testKey, nil)
	if err != nil {
		t.Fatal(err)
	}
	type holder struct {
		C  *Client
		cv Client
	}
	h := holder{C: c, cv: *c}
	for _, s := range []string{
		fmt.Sprintf("%v", c), fmt.Sprintf("%+v", c), fmt.Sprintf("%#v", c), fmt.Sprintf("%s", c),
		fmt.Sprintf("%v", *c), fmt.Sprintf("%+v", *c), fmt.Sprintf("%#v", *c),
		fmt.Sprintf("%v", h), fmt.Sprintf("%+v", h), fmt.Sprintf("%#v", h),
		fmt.Sprint(c), c.String(), c.GoString(),
	} {
		if strings.Contains(s, "SECRETKEYVALUE") || strings.Contains(s, testKey) {
			t.Errorf("formatted client holds key: %q", s)
		}
	}
}

func TestKeyNeverInSlogOutput(t *testing.T) {
	c, _ := New("https://tdt.example.com", testKey, nil)
	var buf bytes.Buffer
	log := slog.New(slog.NewJSONHandler(&buf, nil))
	log.Info("connected", "client", c, "value", *c, slog.Any("c2", c))
	log.With("client", c).Info("again")
	out := buf.String()
	if strings.Contains(out, "SECRETKEYVALUE") {
		t.Fatalf("slog output holds key: %s", out)
	}
	var rec map[string]any
	if err := json.Unmarshal([]byte(strings.SplitN(out, "\n", 2)[0]), &rec); err != nil {
		t.Fatal(err)
	}
	if rec["client"] != "https://tdt.example.com" {
		t.Errorf("client logged as %v", rec["client"])
	}
}

func TestKeyNeverInErrors(t *testing.T) {
	ctx := context.Background()
	check := func(t *testing.T, err error) {
		t.Helper()
		if err == nil {
			t.Fatal("want error")
		}
		for e := error(err); e != nil; e = errors.Unwrap(e) {
			if strings.Contains(e.Error(), "SECRETKEYVALUE") {
				t.Errorf("error holds key: %q", e.Error())
			}
		}
		if s := fmt.Sprintf("%v %+v %#v", err, err, err); strings.Contains(s, "SECRETKEYVALUE") {
			t.Errorf("formatted error holds key: %q", s)
		}
	}
	t.Run("server echoes key in string detail", func(t *testing.T) {
		c, _ := serve(t, 401, `{"detail":"bad credentials `+testKey+` rejected"}`)
		_, err := c.Run(ctx, "r1")
		check(t, err)
		if !strings.Contains(err.Error(), "[key]") {
			t.Errorf("want [key] marker: %v", err)
		}
	})
	t.Run("server echoes key in structured detail", func(t *testing.T) {
		c, _ := serve(t, 422, `{"detail":[{"input":"`+testKey+`"}]}`)
		_, err := c.Run(ctx, "r1")
		check(t, err)
	})
	t.Run("server echoes key in non-json body", func(t *testing.T) {
		c, _ := serve(t, 500, "Authorization: Bearer "+testKey)
		_, err := c.Run(ctx, "r1")
		check(t, err)
	})
	t.Run("connection refused", func(t *testing.T) {
		ln, err := net.Listen("tcp", "127.0.0.1:0")
		if err != nil {
			t.Fatal(err)
		}
		addr := ln.Addr().String()
		_ = ln.Close()
		c, err := New("http://"+addr, testKey, nil)
		if err != nil {
			t.Fatal(err)
		}
		_, err = c.Run(ctx, "r1")
		check(t, err)
		if StatusOf(err) != 0 {
			t.Errorf("transport error has status %d", StatusOf(err))
		}
	})
	t.Run("transport error that carries the key", func(t *testing.T) {
		hc := &http.Client{Transport: roundTripFunc(func(*http.Request) (*http.Response, error) {
			return nil, errors.New("proxy said no to " + testKey)
		})}
		c, _ := New("https://tdt.example.com", testKey, hc)
		_, err := c.Run(ctx, "r1")
		check(t, err)
	})
	t.Run("undecodable body", func(t *testing.T) {
		c, _ := serve(t, 200, testKey)
		_, err := c.Run(ctx, "r1")
		check(t, err)
	})
}

type roundTripFunc func(*http.Request) (*http.Response, error)

func (f roundTripFunc) RoundTrip(r *http.Request) (*http.Response, error) { return f(r) }
