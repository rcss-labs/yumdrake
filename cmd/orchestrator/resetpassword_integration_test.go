//go:build integration

package main

import (
	"bytes"
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/rcss-labs/yumdrake/internal/api"
	"github.com/rcss-labs/yumdrake/internal/auth"
	"github.com/rcss-labs/yumdrake/internal/cache"
	"github.com/rcss-labs/yumdrake/internal/db"
	runengine "github.com/rcss-labs/yumdrake/internal/engine"
	"github.com/rcss-labs/yumdrake/internal/logs"
	"github.com/rcss-labs/yumdrake/internal/session"
	"github.com/rcss-labs/yumdrake/internal/store"
)

func runResetPassword(t *testing.T, env map[string]string, args ...string) adminRun {
	t.Helper()
	var stdout, stderr bytes.Buffer
	code := run(context.Background(), append([]string{"yumdrake-orchestrator", "reset-password"}, args...), envFrom(env), nil, &stdout, &stderr)
	return adminRun{code, stdout.String(), stderr.String()}
}

func TestResetPasswordCommand(t *testing.T) {
	env, dbURL := adminEnv(t)
	email := uniqueEmail(t)
	if got := runCreateAdmin(t, env, strings.NewReader(adminPassword+"\n"), "--email", email, "--name", "Ada"); got.code != 0 {
		t.Fatalf("create-admin = %d (stderr %q)", got.code, got.stderr)
	}

	got := runResetPassword(t, env, "--email", "  "+strings.ToUpper(email)+" ")
	if got.code != 0 || got.stderr != "" {
		t.Fatalf("reset-password = %d, stderr %q; want 0", got.code, got.stderr)
	}
	lines := strings.Split(strings.TrimSuffix(got.stdout, "\n"), "\n")
	if len(lines) != 2 || !strings.HasPrefix(lines[0], "reset link: "+publicURL+"/reset-password#") || !strings.HasPrefix(lines[1], "expires: ") {
		t.Fatalf("stdout = %q; want a reset link line and an expires line", got.stdout)
	}
	link := strings.TrimPrefix(lines[0], "reset link: ")
	_, token, _ := strings.Cut(link, "#")
	expires, err := time.Parse(time.RFC3339, strings.TrimPrefix(lines[1], "expires: "))
	if err != nil || time.Until(expires) < 23*time.Hour || time.Until(expires) > 25*time.Hour {
		t.Errorf("expires line %q is not about 24h away (%v)", lines[1], err)
	}

	// The link works through the API.
	ctx := context.Background()
	pool, err := db.Open(ctx, dbURL)
	if err != nil {
		t.Fatalf("db.Open: %v", err)
	}
	t.Cleanup(pool.Close)
	client, err := cache.Open(cache.Options{Addr: valkeyAddr(t)})
	if err != nil {
		t.Fatalf("cache.Open: %v", err)
	}
	t.Cleanup(client.Close)
	prefix := env["YUMDRAKE_VALKEY_KEY_PREFIX"]
	handler := api.New(api.Deps{
		Pool: pool, Sessions: session.NewManager(client, time.Now, session.TestRecordKey(), session.WithKeyPrefix(prefix)), Valkey: client,
		KeyPrefix: prefix, PublicURL: publicURL,
		Runs: runengine.New(runengine.Deps{DB: pool}), Logs: logs.NewReader(pool, nil),
	})
	const newPassword = "a brand new passphrase"
	body, _ := json.Marshal(map[string]string{"token": token, "new_password": newPassword})
	req := httptest.NewRequest("POST", "/api/v1/auth/password-reset", bytes.NewReader(body))
	req.Header.Set("Origin", publicURL)
	rec := httptest.NewRecorder()
	handler.ServeHTTP(rec, req)
	if rec.Code != http.StatusNoContent {
		t.Fatalf("redeem = %d %s, want 204", rec.Code, rec.Body.String())
	}
	user, err := store.UserByEmail(ctx, pool, email)
	if err != nil {
		t.Fatal(err)
	}
	hash, err := store.PasswordHash(ctx, pool, user.ID)
	if err != nil {
		t.Fatal(err)
	}
	if ok, err := auth.VerifyPassword(hash, newPassword); err != nil || !ok {
		t.Errorf("the new password does not verify: %v", err)
	}

	var created *store.AuditEntry
	entries, err := store.ListAudit(ctx, pool, store.AuditFilter{Limit: 20})
	if err != nil {
		t.Fatal(err)
	}
	for i, e := range entries {
		if e.Action == "user.password_reset_create" {
			created = &entries[i]
		}
	}
	if created == nil {
		t.Fatalf("no user.password_reset_create audit entry: %+v", entries)
	}
	var detail map[string]any
	if err := json.Unmarshal(created.Detail, &detail); err != nil || detail["via"] != "cli" || detail["email"] != email {
		t.Errorf("create detail = %s, want via cli and the email", created.Detail)
	}
	if created.Actor != "system" || strings.Contains(string(created.Detail), token) {
		t.Errorf("create entry actor %q or detail holds the token", created.Actor)
	}
}

func TestResetPasswordCommandRefusesSAML(t *testing.T) {
	env, dbURL := adminEnv(t)
	ctx := context.Background()
	saml, err := store.UpsertSAMLUser(ctx, openPool(t, dbURL), uniqueEmail(t), "Saml", time.Now())
	if err != nil {
		t.Fatalf("UpsertSAMLUser: %v", err)
	}
	got := runResetPassword(t, env, "--email", saml.Email)
	if got.code != 1 || got.stdout != "" || !strings.Contains(got.stderr, "identity provider") {
		t.Errorf("reset-password of a SAML user = %d, stdout %q, stderr %q; want 1 and the identity provider message", got.code, got.stdout, got.stderr)
	}
	got = runResetPassword(t, env, "--email", "nobody@example.test")
	if got.code != 1 || got.stdout != "" || !strings.Contains(got.stderr, "no user") {
		t.Errorf("reset-password of an unknown email = %d, stdout %q, stderr %q; want 1 and \"no user\"", got.code, got.stdout, got.stderr)
	}
	var n int
	if err := openPool(t, dbURL).QueryRow(ctx, `SELECT count(*) FROM password_resets`).Scan(&n); err != nil || n != 0 {
		t.Errorf("password_resets rows = %d, %v; want 0", n, err)
	}
}

func TestResetPasswordCommandNeedsPublicURL(t *testing.T) {
	env, _ := adminEnv(t)
	email := uniqueEmail(t)
	if got := runCreateAdmin(t, env, strings.NewReader(adminPassword+"\n"), "--email", email, "--name", "Ada"); got.code != 0 {
		t.Fatalf("create-admin = %d (stderr %q)", got.code, got.stderr)
	}
	delete(env, "YUMDRAKE_PUBLIC_URL")
	got := runResetPassword(t, env, "--email", email)
	if got.code != 2 || got.stdout != "" || !strings.Contains(got.stderr, "YUMDRAKE_PUBLIC_URL") {
		t.Errorf("reset-password without a public URL = %d, stdout %q, stderr %q; want 2 naming YUMDRAKE_PUBLIC_URL", got.code, got.stdout, got.stderr)
	}
	for name, args := range map[string][]string{
		"no email": {}, "empty email": {"--email", " "}, "stray argument": {"--email", "a@example.test", "extra"},
	} {
		if got := runResetPassword(t, env, args...); got.code != 2 || !strings.Contains(got.stderr, "usage") {
			t.Errorf("%s: exit %d, stderr %q; want 2 and usage text", name, got.code, got.stderr)
		}
	}
}
