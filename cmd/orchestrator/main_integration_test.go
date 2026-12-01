//go:build integration

package main

import (
	"bytes"
	"context"
	"crypto/rand"
	"database/sql"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/stdlib"
	"github.com/pressly/goose/v3/lock"

	"github.com/rcss-labs/yumdrake/internal/config"
	"github.com/rcss-labs/yumdrake/internal/db"
	"github.com/rcss-labs/yumdrake/internal/secrets"
	"github.com/rcss-labs/yumdrake/internal/store"
	"github.com/rcss-labs/yumdrake/internal/testutil/testdb"
	"github.com/rcss-labs/yumdrake/internal/testutil/testroles"
	"github.com/rcss-labs/yumdrake/internal/version"
)

// syncBuffer is a bytes.Buffer safe for concurrent use by the service goroutine and the test.
type syncBuffer struct {
	mu  sync.Mutex
	buf bytes.Buffer
}

func (b *syncBuffer) Write(p []byte) (int, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.buf.Write(p)
}

func (b *syncBuffer) String() string {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.buf.String()
}

func freeAddr(t *testing.T) string {
	t.Helper()
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatalf("reserve port: %v", err)
	}
	defer func() { _ = ln.Close() }()
	return ln.Addr().String()
}

func envFrom(m map[string]string) func(string) string {
	return func(k string) string { return m[k] }
}

func valkeyAddr(t *testing.T) string {
	t.Helper()
	addr := os.Getenv("YUMDRAKE_TEST_VALKEY_ADDR")
	if addr == "" {
		t.Fatal("YUMDRAKE_TEST_VALKEY_ADDR must be set for integration tests")
	}
	return addr
}

type running struct {
	done   chan int // receives run's exit code once
	cancel context.CancelFunc
	stdout *syncBuffer
	stderr *syncBuffer
	once   sync.Once
	code   int
}

// wait returns the exit code of run, or fails the test if it does not return in time.
// It may be called repeatedly (the code is cached).
func (r *running) wait(t *testing.T, within time.Duration) int {
	t.Helper()
	r.once.Do(func() {
		select {
		case r.code = <-r.done:
		case <-time.After(within):
			r.code = -1
		}
	})
	if r.code == -1 {
		t.Fatalf("run did not return within %v", within)
	}
	return r.code
}

func start(t *testing.T, args []string, env map[string]string) *running {
	t.Helper()
	ctx, cancel := context.WithCancel(context.Background())
	r := &running{done: make(chan int, 1), cancel: cancel, stdout: &syncBuffer{}, stderr: &syncBuffer{}}
	go func() { r.done <- run(ctx, args, envFrom(env), nil, r.stdout, r.stderr) }()
	t.Cleanup(func() {
		cancel()
		r.wait(t, 10*time.Second)
	})
	return r
}

func get(addr, path string) (int, string, error) {
	client := &http.Client{Timeout: 2 * time.Second}
	resp, err := client.Get("http://" + addr + path)
	if err != nil {
		return 0, "", err
	}
	defer func() { _ = resp.Body.Close() }()
	body, _ := io.ReadAll(resp.Body)
	return resp.StatusCode, string(body), nil
}

// waitStatus polls path until it returns want or the deadline passes.
func waitStatus(t *testing.T, addr, path string, want int, within time.Duration) string {
	t.Helper()
	deadline := time.Now().Add(within)
	var lastCode int
	var lastBody string
	for time.Now().Before(deadline) {
		code, body, err := get(addr, path)
		if err == nil {
			lastCode, lastBody = code, body
			if code == want {
				return body
			}
		}
		time.Sleep(50 * time.Millisecond)
	}
	t.Fatalf("%s did not reach %d within %v (last %d %q)", path, want, within, lastCode, lastBody)
	return ""
}

// publicURL is the development address cookie requests must come from.
const publicURL = "http://localhost:8080"

// Development only: base64 of a fixed, public 32-byte key. Never use outside tests.
const devSecretKey = "ZGV2LW9ubHktaW5zZWN1cmUta2V5LTMyLWJ5dGVzISE="

func baseEnv(t *testing.T, databaseURL, httpAddr string) map[string]string {
	t.Helper()
	return map[string]string{
		"YUMDRAKE_DATABASE_URL":            databaseURL,
		"YUMDRAKE_VALKEY_ADDR":             valkeyAddr(t),
		"YUMDRAKE_LOCAL_SECRET_KEY":        devSecretKey,
		"YUMDRAKE_LOCAL_SHARED_SECRET_KEY": config.DemoSharedSecretKey,
		"YUMDRAKE_LOCAL_DEPLOY_PUBLIC_KEY": config.DemoDeployPublicKey,
		"YUMDRAKE_ENV":                     "dev", // the keys are public, which only dev accepts
		"YUMDRAKE_HTTP_ADDR":               httpAddr,
		"YUMDRAKE_PUBLIC_URL":              publicURL,
		"YUMDRAKE_VALKEY_KEY_PREFIX":       uniquePrefix(t),
		"YUMDRAKE_SHUTDOWN_TIMEOUT":        "5s",
		"YUMDRAKE_STARTUP_TIMEOUT":         "20s",
	}
}

func TestRunVersionPrintsVersion(t *testing.T) {
	var stdout, stderr bytes.Buffer
	code := run(context.Background(), []string{"yumdrake-orchestrator", "version"}, envFrom(nil), nil, &stdout, &stderr)
	if code != 0 {
		t.Fatalf("run() = %d, want 0", code)
	}
	if want := version.String() + "\n"; stdout.String() != want {
		t.Errorf("stdout = %q, want %q", stdout.String(), want)
	}
}

func TestRunUnknownSubcommandReturns2(t *testing.T) {
	var stdout, stderr bytes.Buffer
	code := run(context.Background(), []string{"yumdrake-orchestrator", "bogus"}, envFrom(nil), nil, &stdout, &stderr)
	if code != 2 {
		t.Fatalf("run() = %d, want 2", code)
	}
	if !strings.Contains(stderr.String(), "usage") {
		t.Errorf("stderr = %q, want usage text", stderr.String())
	}
}

func TestRunWithBadConfigReturns2AndNamesVariable(t *testing.T) {
	var stdout, stderr bytes.Buffer
	code := run(context.Background(), []string{"yumdrake-orchestrator"}, envFrom(nil), nil, &stdout, &stderr)
	if code != 2 {
		t.Fatalf("run() = %d, want 2", code)
	}
	if !strings.Contains(stderr.String(), "YUMDRAKE_DATABASE_URL") {
		t.Errorf("stderr = %q, want it to name YUMDRAKE_DATABASE_URL", stderr.String())
	}
}

func TestRunMigratesThenBecomesReady(t *testing.T) {
	dbURL := testdb.New(t)
	addr := freeAddr(t)
	r := start(t, []string{"yumdrake-orchestrator"}, baseEnv(t, dbURL, addr))

	waitStatus(t, addr, "/readyz", http.StatusOK, 10*time.Second)

	ctx := context.Background()
	pool, err := db.Open(ctx, dbURL)
	if err != nil {
		t.Fatalf("db.Open: %v", err)
	}
	defer pool.Close()
	got, err := db.SchemaVersion(ctx, pool)
	if err != nil {
		t.Fatalf("SchemaVersion: %v", err)
	}
	if got != db.LatestVersion() {
		t.Errorf("schema version = %d, want %d", got, db.LatestVersion())
	}

	r.cancel()
	if code := r.wait(t, 10*time.Second); code != 0 {
		t.Errorf("run() = %d after cancel, want 0; stdout: %s", code, r.stdout.String())
	}
	if !strings.Contains(r.stdout.String(), `"msg":"stopped"`) {
		t.Errorf("stdout lacks a stopped line: %s", r.stdout.String())
	}
}

func request(t *testing.T, method, addr, path, token string) int {
	t.Helper()
	req, err := http.NewRequest(method, "http://"+addr+path, nil)
	if err != nil {
		t.Fatalf("build request: %v", err)
	}
	if token != "" {
		req.Header.Set("Authorization", "Bearer "+token)
	}
	resp, err := (&http.Client{Timeout: 2 * time.Second}).Do(req)
	if err != nil {
		t.Fatalf("%s %s: %v", method, path, err)
	}
	_ = resp.Body.Close()
	return resp.StatusCode
}

// roleEnv is baseEnv for a database that was migrated by its owner: the
// service connects as the orchestrator role and does not migrate.
func roleEnv(t *testing.T, httpAddr string) map[string]string {
	t.Helper()
	_, orchestratorURL, _ := testroles.New(t)
	env := baseEnv(t, orchestratorURL, httpAddr)
	env["YUMDRAKE_MIGRATE_ON_START"] = "false"
	return env
}

func TestRunStartsWithoutInventorySource(t *testing.T) {
	addr := freeAddr(t)
	r := start(t, []string{"yumdrake-orchestrator"}, roleEnv(t, addr))

	waitStatus(t, addr, "/readyz", http.StatusOK, 10*time.Second)
	if got := request(t, "GET", addr, "/api/v1/inventory", ""); got != http.StatusUnauthorized {
		t.Errorf("GET /api/v1/inventory without credentials = %d, want 401", got)
	}
	out := r.stdout.String()
	if !strings.Contains(out, "sync loop started") {
		t.Errorf("stdout lacks the sync loop start line: %s", out)
	}
	r.cancel()
	if code := r.wait(t, 10*time.Second); code != 0 {
		t.Errorf("run() = %d after cancel, want 0", code)
	}
	if !strings.Contains(r.stdout.String(), "sync loop stopped") {
		t.Errorf("stdout lacks the sync loop stop line: %s", r.stdout.String())
	}
}

// TestRunServesAPIBehindSignIn creates the first admin with create-admin and
// signs in as that admin over HTTP.
func TestRunServesAPIBehindSignIn(t *testing.T) {
	const password = "orchestrator test password"
	addr := freeAddr(t)
	env := roleEnv(t, addr)
	r := start(t, []string{"yumdrake-orchestrator"}, env)
	waitStatus(t, addr, "/readyz", http.StatusOK, 10*time.Second)

	email := uniqueEmail(t)
	var stdout, stderr bytes.Buffer
	args := []string{"yumdrake-orchestrator", "create-admin", "--email", email, "--name", "Ada"}
	if code := run(context.Background(), args, envFrom(env), strings.NewReader(password+"\n"), &stdout, &stderr); code != 0 {
		t.Fatalf("create-admin = %d (stderr %q)", code, stderr.String())
	}

	if got := request(t, "GET", addr, "/api/v1/folders", ""); got != http.StatusUnauthorized {
		t.Errorf("without credentials = %d, want 401", got)
	}
	login, err := http.NewRequest("POST", "http://"+addr+"/api/v1/auth/login",
		strings.NewReader(`{"email":"`+email+`","password":"`+password+`"}`))
	if err != nil {
		t.Fatalf("build login request: %v", err)
	}
	login.Header.Set("Origin", publicURL)
	resp, err := (&http.Client{Timeout: 10 * time.Second}).Do(login)
	if err != nil {
		t.Fatalf("login: %v", err)
	}
	_ = resp.Body.Close()
	var cookie *http.Cookie
	for _, c := range resp.Cookies() {
		if c.Name == "yumdrake_session" {
			cookie = c
		}
	}
	if resp.StatusCode != http.StatusOK || cookie == nil {
		t.Fatalf("login = %d with cookie %v, want 200 and a session cookie", resp.StatusCode, cookie != nil)
	}
	// The cookie is Secure, so a plain-http client will not replay it by itself.
	folders, _ := http.NewRequest("GET", "http://"+addr+"/api/v1/folders", nil)
	folders.AddCookie(&http.Cookie{Name: cookie.Name, Value: cookie.Value})
	got, err := (&http.Client{Timeout: 10 * time.Second}).Do(folders)
	if err != nil {
		t.Fatalf("GET folders: %v", err)
	}
	_ = got.Body.Close()
	if got.StatusCode != http.StatusOK {
		t.Errorf("GET /api/v1/folders with the session = %d, want 200", got.StatusCode)
	}
	if strings.Contains(r.stdout.String(), password) || strings.Contains(r.stdout.String(), cookie.Value) {
		t.Errorf("a password or session id appears in the logs")
	}
}

// TestRunSyncLoopReadsGitHubWithStoredConnection stores an encrypted
// connection and an inventory source before start-up and expects the loop's
// first round to call GitHub with the decrypted token.
func TestRunSyncLoopReadsGitHubWithStoredConnection(t *testing.T) {
	dbURL := testdb.New(t)
	ctx := context.Background()
	if err := db.Migrate(ctx, dbURL); err != nil {
		t.Fatalf("Migrate: %v", err)
	}
	pool, err := db.Open(ctx, dbURL)
	if err != nil {
		t.Fatalf("db.Open: %v", err)
	}
	defer pool.Close()
	// A GitHub connection is sealed with the key both services share.
	key, err := base64.StdEncoding.DecodeString(config.DemoSharedSecretKey)
	if err != nil {
		t.Fatalf("decode dev key: %v", err)
	}
	cipher, err := secrets.NewLocal(key)
	if err != nil {
		t.Fatalf("NewLocal: %v", err)
	}
	ciphertext, err := cipher.Encrypt(ctx, "github-connection", []byte("stored-token"))
	if err != nil {
		t.Fatalf("Encrypt: %v", err)
	}
	if _, err := store.CreateConnection(ctx, pool, store.Connection{Owner: "acme", Method: "token"}, ciphertext); err != nil {
		t.Fatalf("CreateConnection: %v", err)
	}
	if err := store.SetInventorySource(ctx, pool, store.InventorySource{Repo: "acme/inventory", Branch: "main", Path: "inv"}); err != nil {
		t.Fatalf("SetInventorySource: %v", err)
	}

	authorizations := make(chan string, 16)
	github := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
		select {
		case authorizations <- req.Header.Get("Authorization"):
		default:
		}
		http.Error(w, "unavailable", http.StatusServiceUnavailable)
	}))
	defer github.Close()

	env := baseEnv(t, dbURL, freeAddr(t))
	env["YUMDRAKE_GITHUB_API_URL"] = github.URL
	start(t, []string{"yumdrake-orchestrator"}, env)

	select {
	case got := <-authorizations:
		if got != "Bearer stored-token" {
			t.Errorf("GitHub saw Authorization %q, want the decrypted stored token", got)
		}
	case <-time.After(15 * time.Second):
		t.Fatal("the sync loop never called GitHub")
	}
}

func TestRunStaysLiveButNotReadyWhenValkeyIsDown(t *testing.T) {
	dbURL := testdb.New(t)
	addr := freeAddr(t)
	env := baseEnv(t, dbURL, addr)
	env["YUMDRAKE_VALKEY_ADDR"] = "127.0.0.1:1"
	r := start(t, []string{"yumdrake-orchestrator"}, env)

	waitStatus(t, addr, "/healthz", http.StatusOK, 10*time.Second)
	body := waitStatus(t, addr, "/readyz", http.StatusServiceUnavailable, 10*time.Second)
	var parsed struct {
		Checks map[string]string `json:"checks"`
	}
	if err := json.Unmarshal([]byte(body), &parsed); err != nil {
		t.Fatalf("decode /readyz body %q: %v", body, err)
	}
	if parsed.Checks["valkey"] != "failed" {
		t.Errorf("checks.valkey = %q, want failed (body %s)", parsed.Checks["valkey"], body)
	}

	select {
	case code := <-r.done:
		t.Fatalf("run returned %d while Valkey is down; it must keep serving", code)
	case <-time.After(3 * time.Second):
	}
	// The failing check must be logged (password scrubbing is covered in internal/app).
	if !strings.Contains(r.stdout.String(), "readiness check failed") {
		t.Errorf("expected a logged readiness failure: %s", r.stdout.String())
	}
}

func TestRunExits1WhenDatabaseNeverAppears(t *testing.T) {
	const password = "pw-never-log-me"
	env := map[string]string{
		"YUMDRAKE_DATABASE_URL":            "postgres://yumdrake:" + password + "@127.0.0.1:1/yumdrake?sslmode=disable",
		"YUMDRAKE_VALKEY_ADDR":             "127.0.0.1:1",
		"YUMDRAKE_HTTP_ADDR":               freeAddr(t),
		"YUMDRAKE_STARTUP_TIMEOUT":         "2s",
		"YUMDRAKE_PUBLIC_URL":              publicURL,
		"YUMDRAKE_LOCAL_SECRET_KEY":        devSecretKey,
		"YUMDRAKE_LOCAL_SHARED_SECRET_KEY": config.DemoSharedSecretKey,
		"YUMDRAKE_LOCAL_DEPLOY_PUBLIC_KEY": config.DemoDeployPublicKey,
		"YUMDRAKE_ENV":                     "dev", // the keys are public, which only dev accepts
	}
	var stdout, stderr syncBuffer
	done := make(chan int, 1)
	go func() {
		done <- run(context.Background(), []string{"yumdrake-orchestrator"}, envFrom(env), nil, &stdout, &stderr)
	}()
	select {
	case code := <-done:
		if code != 1 {
			t.Fatalf("run() = %d, want 1", code)
		}
	case <-time.After(10 * time.Second):
		t.Fatal("run did not give up within 10s of a 2s start-up timeout")
	}
	if strings.Contains(stdout.String(), password) || strings.Contains(stderr.String(), password) {
		t.Errorf("password leaked: stdout=%q stderr=%q", stdout.String(), stderr.String())
	}
	if !strings.Contains(stdout.String(), "REDACTED") {
		t.Errorf("stdout should show the redacted URL: %s", stdout.String())
	}
}

func TestHealthcheckSubcommand(t *testing.T) {
	dbURL := testdb.New(t)
	addr := freeAddr(t)
	env := baseEnv(t, dbURL, addr)
	r := start(t, []string{"yumdrake-orchestrator"}, env)
	waitStatus(t, addr, "/healthz", http.StatusOK, 10*time.Second)

	var stdout, stderr bytes.Buffer
	if code := run(context.Background(), []string{"yumdrake-orchestrator", "healthcheck"}, envFrom(env), nil, &stdout, &stderr); code != 0 {
		t.Errorf("healthcheck against a live instance = %d, want 0 (stderr %q)", code, stderr.String())
	}

	r.cancel()
	r.wait(t, 10*time.Second)
	stderr.Reset()
	if code := run(context.Background(), []string{"yumdrake-orchestrator", "healthcheck"}, envFrom(env), nil, &stdout, &stderr); code != 1 {
		t.Errorf("healthcheck with nothing listening = %d, want 1", code)
	}

	bad := map[string]string{"YUMDRAKE_HTTP_ADDR": "not-an-address"}
	stderr.Reset()
	if code := run(context.Background(), []string{"yumdrake-orchestrator", "healthcheck"}, envFrom(bad), nil, &stdout, &stderr); code != 2 {
		t.Errorf("healthcheck with invalid address = %d, want 2", code)
	}
}

// TestRunMigrationOutlivesStartupTimeout holds the migration lock for longer
// than YUMDRAKE_STARTUP_TIMEOUT, so the migration can only finish if it is
// bounded by YUMDRAKE_MIGRATE_TIMEOUT instead.
func TestRunMigrationOutlivesStartupTimeout(t *testing.T) {
	dbURL := testdb.New(t)
	addr := freeAddr(t)

	connConfig, err := pgx.ParseConfig(dbURL)
	if err != nil {
		t.Fatalf("parse database URL: %v", err)
	}
	holder := stdlib.OpenDB(*connConfig)
	defer func() { _ = holder.Close() }()
	ctx := context.Background()
	conn, err := holder.Conn(ctx)
	if err != nil {
		t.Fatalf("open lock connection: %v", err)
	}
	defer func() { _ = conn.Close() }()
	locker, err := lock.NewPostgresSessionLocker()
	if err != nil {
		t.Fatalf("create locker: %v", err)
	}
	if err := locker.SessionLock(ctx, conn); err != nil {
		t.Fatalf("hold migration lock: %v", err)
	}
	released := false
	release := func(c *sql.Conn) {
		if !released {
			released = true
			if err := locker.SessionUnlock(ctx, c); err != nil {
				t.Errorf("release migration lock: %v", err)
			}
		}
	}
	defer release(conn)

	env := baseEnv(t, dbURL, addr)
	env["YUMDRAKE_STARTUP_TIMEOUT"] = "1s"
	env["YUMDRAKE_MIGRATE_TIMEOUT"] = "30s"
	r := start(t, []string{"yumdrake-orchestrator"}, env)

	// The migration is now blocked on the lock; outlast the start-up timeout.
	select {
	case code := <-r.done:
		t.Fatalf("run returned %d while the migration was waiting; stdout: %s", code, r.stdout.String())
	case <-time.After(2500 * time.Millisecond):
	}
	release(conn)

	waitStatus(t, addr, "/readyz", http.StatusOK, 15*time.Second)
}

// flakyProxy forwards TCP connections to upstream until cut is called, which
// closes every open connection and makes new ones fail at once. restore lets
// new connections through again. The listener stays up throughout, so the
// address never changes and nothing else can claim the port.
type flakyProxy struct {
	ln       net.Listener
	upstream string

	mu    sync.Mutex
	up    bool
	conns map[net.Conn]struct{}
}

func newFlakyProxy(t *testing.T, upstream string) *flakyProxy {
	t.Helper()
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatalf("listen for proxy: %v", err)
	}
	p := &flakyProxy{ln: ln, upstream: upstream, up: true, conns: map[net.Conn]struct{}{}}
	go p.acceptLoop()
	t.Cleanup(func() {
		_ = ln.Close()
		p.closeAll()
	})
	return p
}

func (p *flakyProxy) addr() string { return p.ln.Addr().String() }

func (p *flakyProxy) acceptLoop() {
	for {
		client, err := p.ln.Accept()
		if err != nil {
			return
		}
		p.mu.Lock()
		up := p.up
		p.mu.Unlock()
		if !up {
			_ = client.Close()
			continue
		}
		go p.forward(client)
	}
}

func (p *flakyProxy) forward(client net.Conn) {
	server, err := net.DialTimeout("tcp", p.upstream, 2*time.Second)
	if err != nil {
		_ = client.Close()
		return
	}
	p.mu.Lock()
	if !p.up { // cut between accept and now
		p.mu.Unlock()
		_ = client.Close()
		_ = server.Close()
		return
	}
	p.conns[client] = struct{}{}
	p.conns[server] = struct{}{}
	p.mu.Unlock()

	go func() { _, _ = io.Copy(server, client); _ = server.Close(); _ = client.Close() }()
	_, _ = io.Copy(client, server)
	_ = client.Close()
	_ = server.Close()
}

func (p *flakyProxy) closeAll() {
	p.mu.Lock()
	defer p.mu.Unlock()
	for c := range p.conns {
		_ = c.Close()
	}
	p.conns = map[net.Conn]struct{}{}
}

func (p *flakyProxy) cut() {
	p.mu.Lock()
	p.up = false
	p.mu.Unlock()
	p.closeAll()
}

func (p *flakyProxy) restore() {
	p.mu.Lock()
	p.up = true
	p.mu.Unlock()
}

func TestRunSurvivesValkeyDroppingMidRun(t *testing.T) {
	dbURL := testdb.New(t)
	addr := freeAddr(t)
	proxy := newFlakyProxy(t, valkeyAddr(t))
	env := baseEnv(t, dbURL, addr)
	env["YUMDRAKE_VALKEY_ADDR"] = proxy.addr()
	r := start(t, []string{"yumdrake-orchestrator"}, env)

	waitStatus(t, addr, "/readyz", http.StatusOK, 15*time.Second)

	proxy.cut()
	body := waitStatus(t, addr, "/readyz", http.StatusServiceUnavailable, 15*time.Second)
	var parsed struct {
		Checks map[string]string `json:"checks"`
	}
	if err := json.Unmarshal([]byte(body), &parsed); err != nil {
		t.Fatalf("decode /readyz body %q: %v", body, err)
	}
	if parsed.Checks["valkey"] != "failed" || parsed.Checks["postgres"] != "ok" {
		t.Errorf("checks = %v, want valkey failed and postgres ok (body %s)", parsed.Checks, body)
	}
	if code, _, err := get(addr, "/healthz"); err != nil || code != http.StatusOK {
		t.Errorf("/healthz while Valkey is cut = %d, %v; want 200", code, err)
	}
	select {
	case code := <-r.done:
		t.Fatalf("run returned %d while Valkey is cut; it must keep serving", code)
	default:
	}

	proxy.restore()
	waitStatus(t, addr, "/readyz", http.StatusOK, 15*time.Second)
}

// uniquePrefix keeps this test's sessions and sign-in counters apart from those
// of other runs that share the Valkey (every test database numbers users from 1).
func uniquePrefix(t *testing.T) string {
	t.Helper()
	raw := make([]byte, 8)
	if _, err := rand.Read(raw); err != nil {
		t.Fatalf("random: %v", err)
	}
	return fmt.Sprintf("test-%x:", raw)
}

// prodSecretKey and prodSharedKey are base64 of 32 bytes that are not the
// public development keys, so the orchestrator accepts them with
// YUMDRAKE_ENV=prod.
const (
	prodSecretKey = "MDEyMzQ1Njc4OWFiY2RlZjAxMjM0NTY3ODlhYmNkZWY="
	prodSharedKey = "YWJjZGVmZ2hpamtsbW5vcHFyc3R1dnd4eXowMTIzNDU="
	// prodRunnerKey is only the secret behind prodDeployPublicKey.
	prodRunnerKey = "ZmVkY2JhOTg3NjU0MzIxMGZlZGNiYTk4NzY1NDMyMTA="
)

// setProdSecrets gives the environment three keys that are not public.
func setProdSecrets(t *testing.T, env map[string]string) {
	t.Helper()
	runnerKey, err := base64.StdEncoding.DecodeString(prodRunnerKey)
	if err != nil {
		t.Fatal(err)
	}
	public, err := secrets.DeployPublicKey(runnerKey)
	if err != nil {
		t.Fatal(err)
	}
	// Required outside dev. The test Valkey has no password, which accepts any.
	env["YUMDRAKE_VALKEY_PASSWORD"] = "test-valkey-password"
	env["YUMDRAKE_LOCAL_SECRET_KEY"] = prodSecretKey
	env["YUMDRAKE_LOCAL_SHARED_SECRET_KEY"] = prodSharedKey
	env["YUMDRAKE_LOCAL_DEPLOY_PUBLIC_KEY"] = base64.StdEncoding.EncodeToString(public)
}

func TestRunMigratesWithTheOwnerConnectionAndServesAsItsRole(t *testing.T) {
	ownerURL := testdb.New(t)
	// The roles exist and can log in only after "migrate" has run once.
	migrateEnv := baseEnv(t, ownerURL, freeAddr(t))
	migrateEnv["YUMDRAKE_ORCHESTRATOR_DATABASE_PASSWORD"] = testroles.Password
	migrateEnv["YUMDRAKE_RUNNER_DATABASE_PASSWORD"] = testroles.Password
	if got := runMigrate(t, migrateEnv); got.code != 0 {
		t.Fatalf("migrate = %d (stderr %q)", got.code, got.stderr)
	}

	parsed, err := url.Parse(ownerURL)
	if err != nil {
		t.Fatal(err)
	}
	ownerPassword, _ := parsed.User.Password()
	parsed.User = url.UserPassword(db.OrchestratorRole, testroles.Password)
	addr := freeAddr(t)
	env := baseEnv(t, parsed.String(), addr)
	env["YUMDRAKE_ENV"] = "prod"
	setProdSecrets(t, env)
	env["YUMDRAKE_MIGRATE_DATABASE_URL"] = strings.Replace(ownerURL, ":"+ownerPassword+"@", ":@", 1)
	env["YUMDRAKE_MIGRATE_DATABASE_PASSWORD"] = ownerPassword
	r := start(t, []string{"yumdrake-orchestrator"}, env)
	waitStatus(t, addr, "/readyz", http.StatusOK, 15*time.Second)
	// The test cluster's owner password equals its user name, so look for it in URL form.
	if strings.Contains(r.stdout.String(), ":"+ownerPassword+"@") || strings.Contains(r.stdout.String(), testroles.Password) {
		t.Error("the log contains the owner password")
	}
}

func TestRunRefusesTheOwnerConnectionOutsideDev(t *testing.T) {
	ownerURL, _, _ := testroles.New(t)
	env := baseEnv(t, ownerURL, freeAddr(t))
	env["YUMDRAKE_ENV"] = "prod"
	setProdSecrets(t, env)

	r := start(t, []string{"yumdrake-orchestrator"}, env)
	if code := r.wait(t, 15*time.Second); code != 1 {
		t.Fatalf("run() = %d, want 1; stdout: %s", code, r.stdout.String())
	}
	if !strings.Contains(r.stdout.String(), "orchestrator migrate") {
		t.Errorf("the log does not name the migrate subcommand: %s", r.stdout.String())
	}
}
