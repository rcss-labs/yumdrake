//go:build e2e

// Package e2e runs the orchestrator in-process against a fake GitHub and the
// real PostgreSQL and Valkey services.
package e2e

import (
	"bytes"
	"context"
	"crypto/rand"
	"encoding/json"
	"fmt"
	"io"
	"net"
	"net/http"
	"testing"
	"time"

	"github.com/rcss-labs/yumdrake/internal/auth"
	"github.com/rcss-labs/yumdrake/internal/db"
	"github.com/rcss-labs/yumdrake/internal/store"
)

const (
	// Dev-only values; the key is the same fixed public key compose.yaml uses.
	localSecretKey = "ZGV2LW9ubHktaW5zZWN1cmUta2V5LTMyLWJ5dGVzISE="
	githubToken    = "e2e-fake-github-token"

	adminEmail    = "admin@e2e.example.test"
	adminPassword = "e2e admin passphrase"

	repo         = "acme/platform"
	branch       = "main"
	syncInterval = 10 * time.Second
	// Within two intervals, plus a margin for the sync itself.
	deadline = 25 * time.Second
	pollStep = 250 * time.Millisecond
)

type apiTime = *time.Time

type jobView struct {
	ID          int64   `json:"id"`
	JobID       string  `json:"job_id"`
	Runnable    bool    `json:"runnable"`
	Commit      string  `json:"commit"`
	CheckedAt   apiTime `json:"checked_at"`
	SyncError   string  `json:"sync_error"`
	SyncErrorAt apiTime `json:"sync_error_at"`
}

// client talks to the API as a signed-in admin. The session cookie is Secure,
// so it is sent by hand: a plain-http client would not replay it.
type client struct {
	t       *testing.T
	base    string
	session string
}

// signIn creates the first admin directly in the database (the same rows the
// create-admin command writes) and signs in over HTTP. The public URL of the
// orchestrator is its own address, which is what cookie writes must come from.
func signIn(t *testing.T, base, databaseURL string) client {
	t.Helper()
	ctx := context.Background()
	pool, err := db.Open(ctx, databaseURL)
	if err != nil {
		t.Fatalf("open database: %v", err)
	}
	defer pool.Close()
	hash, err := auth.HashPassword(adminPassword)
	if err != nil {
		t.Fatalf("hash password: %v", err)
	}
	user, err := store.CreateLocalUser(ctx, pool, adminEmail, "E2E Admin", "local", hash)
	if err != nil {
		t.Fatalf("create admin: %v", err)
	}
	group, err := store.CreateGroup(ctx, pool, "Administrators", true)
	if err != nil {
		t.Fatalf("create admin group: %v", err)
	}
	if err := store.SetManualMembership(ctx, pool, user.ID, group.ID, true); err != nil {
		t.Fatalf("add admin to group: %v", err)
	}

	c := client{t: t, base: base}
	var me struct {
		Email string `json:"email"`
		Admin bool   `json:"admin"`
	}
	resp := c.do(http.MethodPost, "/api/v1/auth/login", map[string]string{"email": adminEmail, "password": adminPassword}, &me)
	_ = resp.Body.Close()
	for _, cookie := range resp.Cookies() {
		if cookie.Name == "yumdrake_session" {
			c.session = cookie.Value
		}
	}
	if c.session == "" || me.Email != adminEmail || !me.Admin {
		t.Fatalf("sign-in did not give an admin session (cookie set: %v, admin: %v)", c.session != "", me.Admin)
	}
	return c
}

// call sends one API request and decodes a JSON answer into out (when non-nil).
func (c client) call(method, path string, body, out any) {
	c.t.Helper()
	resp := c.do(method, path, body, out)
	_ = resp.Body.Close()
}

// do is call that also returns the response (its body already read). A failure
// reports the status and the API's error code only, never the body: it may
// hold a credential.
func (c client) do(method, path string, body, out any) *http.Response {
	c.t.Helper()
	var reader io.Reader
	if body != nil {
		raw, err := json.Marshal(body)
		if err != nil {
			c.t.Fatalf("encode %s %s: %v", method, path, err)
		}
		reader = bytes.NewReader(raw)
	}
	req, err := http.NewRequest(method, c.base+path, reader)
	if err != nil {
		c.t.Fatalf("build %s %s: %v", method, path, err)
	}
	if c.session != "" {
		req.AddCookie(&http.Cookie{Name: "yumdrake_session", Value: c.session})
	}
	// Browsers send the Origin of the page on writes; the API checks it.
	req.Header.Set("Origin", c.base)
	if body != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	resp, err := (&http.Client{Timeout: 20 * time.Second}).Do(req)
	if err != nil {
		c.t.Fatalf("%s %s: %v", method, path, err)
	}
	defer func() { _ = resp.Body.Close() }()
	raw, _ := io.ReadAll(resp.Body)
	if resp.StatusCode >= 300 {
		var failure struct {
			Error struct {
				Code string `json:"code"`
			} `json:"error"`
		}
		_ = json.Unmarshal(raw, &failure)
		c.t.Fatalf("%s %s: status %d, error code %q", method, path, resp.StatusCode, failure.Error.Code)
	}
	if out != nil {
		if err := json.Unmarshal(raw, out); err != nil {
			c.t.Fatalf("decode %s %s: %v", method, path, err)
		}
	}
	return resp
}

func (c client) job(id int64) jobView {
	c.t.Helper()
	var v jobView
	c.call(http.MethodGet, fmt.Sprintf("/api/v1/jobs/%d", id), nil, &v)
	return v
}

// waitFor polls cond until it holds or the deadline passes.
func waitFor(t *testing.T, what string, cond func() bool) {
	t.Helper()
	end := time.Now().Add(deadline)
	for time.Now().Before(end) {
		if cond() {
			return
		}
		time.Sleep(pollStep)
	}
	t.Fatalf("timed out after %s waiting for %s", deadline, what)
}

// holdsFor fails the test if cond is false at any poll during d.
func holdsFor(t *testing.T, d time.Duration, what string, cond func() bool) {
	t.Helper()
	end := time.Now().Add(d)
	for time.Now().Before(end) {
		if !cond() {
			t.Fatalf("%s did not hold", what)
		}
		time.Sleep(pollStep)
	}
}

func freeAddr(t *testing.T) string {
	t.Helper()
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatalf("find a free port: %v", err)
	}
	addr := ln.Addr().String()
	_ = ln.Close()
	return addr
}

// randomKeyPrefix gives each run its own Valkey key prefix from crypto/rand.
func randomKeyPrefix(t *testing.T) string {
	t.Helper()
	raw := make([]byte, 8)
	if _, err := rand.Read(raw); err != nil {
		t.Fatalf("random key prefix: %v", err)
	}
	return fmt.Sprintf("e2e-%x:", raw)
}
