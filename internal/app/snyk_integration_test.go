//go:build integration

package app

import (
	"context"
	"errors"
	"io"
	"log/slog"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/rcss-labs/yumdrake/internal/db"
	"github.com/rcss-labs/yumdrake/internal/secrets"
	"github.com/rcss-labs/yumdrake/internal/snyk"
	"github.com/rcss-labs/yumdrake/internal/store"
	"github.com/rcss-labs/yumdrake/internal/testutil/migrateddb"
)

type snykFixture struct {
	t       *testing.T
	pool    *pgxpool.Pool
	cipher  secrets.Cipher
	clients *SnykClients
}

func newSnykFixture(t *testing.T) *snykFixture {
	t.Helper()
	pool, err := db.Open(context.Background(), migrateddb.New(t))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(pool.Close)
	cipher, err := secrets.NewLocal([]byte("0123456789abcdef0123456789abcdef"))
	if err != nil {
		t.Fatal(err)
	}
	return &snykFixture{t: t, pool: pool, cipher: cipher,
		clients: NewSnykClients(pool, cipher, slog.New(slog.NewTextHandler(io.Discard, nil)))}
}

// save stores the connection, encrypting token with cipher (the fixture's
// own when nil); an empty token keeps the stored one.
func (f *snykFixture) save(version int64, region, token string, cipher secrets.Cipher) store.SnykConnection {
	f.t.Helper()
	ctx := context.Background()
	change, hint := store.SecretChange{}, ""
	if token != "" {
		if cipher == nil {
			cipher = f.cipher
		}
		ciphertext, err := cipher.Encrypt(ctx, snyk.TokenPurpose, []byte(token))
		if err != nil {
			f.t.Fatal(err)
		}
		change, hint = store.SecretChange{Set: true, Ciphertext: ciphertext}, snyk.TokenHint(token)
	}
	c, err := store.SaveSnykConnection(ctx, f.pool, store.SnykConnection{Region: region, OrgID: snykTestOrg, TokenHint: hint}, version, change)
	if err != nil {
		f.t.Fatal(err)
	}
	return c
}

func TestSnykClientsAreCachedPerVersion(t *testing.T) {
	f := newSnykFixture(t)
	ctx := context.Background()
	created := f.save(0, "us", snykTestToken, nil)

	first, err := f.clients.Client(ctx)
	if err != nil {
		t.Fatal(err)
	}
	again, err := f.clients.Client(ctx)
	if err != nil || again != first {
		t.Fatalf("second lookup = %v, %v; want the cached client", again, err)
	}
	f.save(created.Version, "eu", snykTestToken, nil)
	refreshed, err := f.clients.Client(ctx)
	if err != nil || refreshed == first {
		t.Fatalf("after an edit = %v, %v; want a new client", refreshed, err)
	}
}

// A connection deleted and created again starts at version 1 again; the old
// client (old token) must not be reused.
func TestSnykClientIsNotReusedForARecreatedConnection(t *testing.T) {
	f := newSnykFixture(t)
	ctx := context.Background()
	old := f.save(0, "us", snykTestToken, nil)
	first, err := f.clients.Client(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if err := store.DeleteSnykConnection(ctx, f.pool, old.Version); err != nil {
		t.Fatal(err)
	}
	recreated := f.save(0, "us", "another-token-1234567", nil)
	if recreated.Version != old.Version {
		t.Fatalf("versions %d and %d; the test needs both to be equal", old.Version, recreated.Version)
	}
	second, err := f.clients.Client(ctx)
	if err != nil || second == first {
		t.Fatalf("recreated connection = %v, %v; want a new client", second, err)
	}
}

func TestSnykClientsWithoutAConnection(t *testing.T) {
	f := newSnykFixture(t)
	ctx := context.Background()
	_, err := f.clients.Client(ctx)
	if !errors.Is(err, store.ErrNotFound) || err.Error() != "no Snyk connection: add it in Admin, Snyk" {
		t.Fatalf("no connection error = %v", err)
	}
	created := f.save(0, "us", snykTestToken, nil)
	if _, err := f.clients.Client(ctx); err != nil {
		t.Fatal(err)
	}
	if err := store.DeleteSnykConnection(ctx, f.pool, created.Version); err != nil {
		t.Fatal(err)
	}
	if _, err := f.clients.Client(ctx); !errors.Is(err, store.ErrNotFound) {
		t.Fatalf("after a delete = %v; want not found, not the cached client", err)
	}
}

func TestSnykClientsUndecryptableTokenGivesAFixedMessage(t *testing.T) {
	f := newSnykFixture(t)
	other, err := secrets.NewLocal([]byte("ffffffffffffffffffffffffffffffff"))
	if err != nil {
		t.Fatal(err)
	}
	f.save(0, "us", snykTestToken, other)
	_, err = f.clients.Client(context.Background())
	if err == nil || strings.Contains(err.Error(), snykTestToken) || !strings.Contains(err.Error(), "secret key") {
		t.Fatalf("undecryptable token error = %v", err)
	}
}
