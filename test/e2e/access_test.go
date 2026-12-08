//go:build e2e

package e2e

import (
	"bytes"
	"encoding/json"
	"io"
	"net/http"
	"testing"
	"time"
)

const (
	accessAdminEmail    = "root@access.example.test"
	accessAdminPassword = "access admin passphrase"
	memberEmail         = "member@access.example.test"
	memberPassword      = "member passphrase 123"
	sessionCookie       = "yumdrake_session"
)

// answer is what a call returned. The body is kept for decoding only; it is
// never printed, because it may hold a password or a token.
type answer struct {
	status int
	code   string
	body   []byte
	cookie string
}

// caller sends API requests with one set of credentials: a session cookie
// (sent by hand, the cookie is Secure) or a bearer token, or neither.
type caller struct {
	t       *testing.T
	base    string
	session string
	token   string
}

func (c caller) send(method, path string, body any) answer {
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
		req.AddCookie(&http.Cookie{Name: sessionCookie, Value: c.session})
	}
	if c.token != "" {
		req.Header.Set("Authorization", "Bearer "+c.token)
	}
	// Browsers send the page's Origin on writes; the API checks it against the public URL.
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
	got := answer{status: resp.StatusCode, body: raw}
	var failure struct {
		Error struct {
			Code string `json:"code"`
		} `json:"error"`
	}
	if resp.StatusCode >= 300 && json.Unmarshal(raw, &failure) == nil {
		got.code = failure.Error.Code
	}
	for _, cookie := range resp.Cookies() {
		if cookie.Name == sessionCookie {
			got.cookie = cookie.Value
		}
	}
	return got
}

// expect fails unless the call answered with the status (and, for a refusal,
// the error code). Only the status and code are ever printed.
func (c caller) expect(status int, code, method, path string, body any) answer {
	c.t.Helper()
	got := c.send(method, path, body)
	if got.status != status || got.code != code {
		c.t.Fatalf("%s %s: status %d code %q, want status %d code %q", method, path, got.status, got.code, status, code)
	}
	return got
}

// decode reads a JSON answer into out without printing the body on failure.
func (a answer) decode(t *testing.T, what string, out any) {
	t.Helper()
	if err := json.Unmarshal(a.body, out); err != nil {
		t.Fatalf("decode %s: %v", what, err)
	}
}

// signInAs signs in with email and password and returns a caller holding the session.
func signInAs(t *testing.T, base, email, password string) caller {
	t.Helper()
	anonymous := caller{t: t, base: base}
	got := anonymous.expect(http.StatusOK, "", http.MethodPost, "/api/v1/auth/login",
		map[string]string{"email": email, "password": password})
	if got.cookie == "" {
		t.Fatalf("sign-in of %s set no session cookie", email)
	}
	return caller{t: t, base: base, session: got.cookie}
}
