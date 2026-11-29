//go:build integration

package app

import (
	"context"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/rcss-labs/yumdrake/internal/db"
	"github.com/rcss-labs/yumdrake/internal/github"
	"github.com/rcss-labs/yumdrake/internal/secrets"
	"github.com/rcss-labs/yumdrake/internal/store"
	"github.com/rcss-labs/yumdrake/internal/testutil/testdb"
)

func newSources(t *testing.T) (*githubSources, secrets.Cipher, store.DBTX) {
	t.Helper()
	ctx := context.Background()
	url := testdb.New(t)
	if err := db.Migrate(ctx, url); err != nil {
		t.Fatalf("Migrate: %v", err)
	}
	pool, err := db.Open(ctx, url)
	if err != nil {
		t.Fatalf("open pool: %v", err)
	}
	t.Cleanup(pool.Close)
	cipher, err := secrets.NewLocal([]byte("0123456789abcdef0123456789abcdef"))
	if err != nil {
		t.Fatalf("NewLocal: %v", err)
	}
	log := slog.New(slog.NewTextHandler(io.Discard, nil))
	return newGitHubSources(pool, cipher, "https://api.github.test", log), cipher, pool
}

func TestSourceForBuildsOneCachedClientPerOwnerIgnoringCase(t *testing.T) {
	sources, cipher, pool := newSources(t)
	ctx := context.Background()
	ciphertext, err := cipher.Encrypt(ctx, "github-connection", []byte("tok-123"))
	if err != nil {
		t.Fatalf("Encrypt: %v", err)
	}
	if _, err := store.CreateConnection(ctx, pool, store.Connection{Owner: "acme", Method: "token"}, ciphertext); err != nil {
		t.Fatalf("CreateConnection: %v", err)
	}

	first, err := sources.For(ctx, "Acme")
	if err != nil {
		t.Fatalf("For(Acme): %v", err)
	}
	if _, ok := first.(*github.Client); !ok {
		t.Fatalf("source is %T, want *github.Client", first)
	}
	second, err := sources.For(ctx, "ACME")
	if err != nil || second != first {
		t.Fatalf("For(ACME) = %v, %v; want the cached client", second, err)
	}
	sources.Forget("acme")
	third, err := sources.For(ctx, "acme")
	if err != nil || third == first {
		t.Fatalf("after Forget For = %v, %v; want a new client", third, err)
	}
}

func TestSourceForErrorsNeverCarryCredentials(t *testing.T) {
	sources, cipher, pool := newSources(t)
	ctx := context.Background()

	if _, err := sources.For(ctx, "nobody"); err == nil || !strings.Contains(err.Error(), "nobody") {
		t.Errorf("unknown owner error = %v, want it to name the owner", err)
	}

	const secret = "tok-must-not-leak"
	other, err := secrets.NewLocal([]byte("ffffffffffffffffffffffffffffffff"))
	if err != nil {
		t.Fatalf("NewLocal: %v", err)
	}
	foreign, err := other.Encrypt(ctx, "github-connection", []byte(secret))
	if err != nil {
		t.Fatalf("Encrypt: %v", err)
	}
	if _, err := store.CreateConnection(ctx, pool, store.Connection{Owner: "wrongkey", Method: "token"}, foreign); err != nil {
		t.Fatalf("CreateConnection: %v", err)
	}
	_, err = sources.For(ctx, "wrongkey")
	if err == nil || !strings.Contains(err.Error(), "cannot decrypt") {
		t.Fatalf("wrong-key error = %v, want a fixed decrypt message", err)
	}

	// A decryptable secret that is not a usable App key is reported without it.
	badKey, err := cipher.Encrypt(ctx, "github-connection", []byte("not a pem "+secret))
	if err != nil {
		t.Fatalf("Encrypt: %v", err)
	}
	if _, err := store.CreateConnection(ctx, pool, store.Connection{Owner: "badkey", Method: "app", AppID: 1, InstallationID: 2}, badKey); err != nil {
		t.Fatalf("CreateConnection: %v", err)
	}
	_, err = sources.For(ctx, "badkey")
	if err == nil || strings.Contains(err.Error(), secret) {
		t.Fatalf("bad-key error = %v, want an error without the key material", err)
	}
}

// Every process builds its own client cache, so an edit made through the
// orchestrator's API must reach the others (the runner) without a message: the
// connection's version, read on each lookup, tells a cached client it is stale.
func TestSourceForRebuildsTheClientAfterTheConnectionIsEdited(t *testing.T) {
	sources, cipher, pool := newSources(t)
	ctx := context.Background()
	var seen []string
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		seen = append(seen, r.Header.Get("Authorization"))
		w.WriteHeader(http.StatusInternalServerError)
	}))
	t.Cleanup(server.Close)
	sources.apiURL = server.URL

	seal := func(token string) []byte {
		sealed, err := cipher.Encrypt(ctx, "github-connection", []byte(token))
		if err != nil {
			t.Fatalf("Encrypt: %v", err)
		}
		return sealed
	}
	created, err := store.CreateConnection(ctx, pool, store.Connection{Owner: "acme", Method: "token"}, seal("old-token"))
	if err != nil {
		t.Fatalf("CreateConnection: %v", err)
	}
	authorizationOf := func() string {
		t.Helper()
		seen = nil
		client, err := sources.client(ctx, "acme")
		if err != nil {
			t.Fatalf("client: %v", err)
		}
		_, _ = client.HeadCommit(ctx, "acme/repo", "main")
		if len(seen) == 0 {
			t.Fatal("the client sent no request")
		}
		return seen[0]
	}
	if got := authorizationOf(); !strings.Contains(got, "old-token") {
		t.Fatalf("first client authorization = %q, want the old token", got)
	}

	// Edited behind this process's back (no Forget), as when the runner's cache
	// is out of reach of the API.
	if _, err := store.UpdateConnection(ctx, pool, created, created.Version, store.SecretChange{Set: true, Ciphertext: seal("new-token")}); err != nil {
		t.Fatalf("UpdateConnection: %v", err)
	}
	if got := authorizationOf(); !strings.Contains(got, "new-token") {
		t.Errorf("client after the edit authorization = %q, want the new token", got)
	}

	// A connection that is gone is an error, not a cached client.
	if _, err := pool.Exec(ctx, "DELETE FROM github_connections WHERE owner = 'acme'"); err != nil {
		t.Fatal(err)
	}
	if _, err := sources.client(ctx, "acme"); err == nil {
		t.Error("client for a deleted connection = nil error, want one")
	}
}
