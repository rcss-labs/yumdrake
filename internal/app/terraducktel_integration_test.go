//go:build integration

package app

import (
	"context"
	"errors"
	"io"
	"log/slog"
	"strings"
	"testing"
	"time"

	"github.com/rcss-labs/yumdrake/internal/db"
	"github.com/rcss-labs/yumdrake/internal/secrets"
	"github.com/rcss-labs/yumdrake/internal/store"
	tdt "github.com/rcss-labs/yumdrake/internal/terraducktel"
	"github.com/rcss-labs/yumdrake/internal/terraducktel/tdtfake"
	"github.com/rcss-labs/yumdrake/internal/testutil/migrateddb"
)

func TestTerraDuckTelClientsAreCachedPerVersionAndNeverCarryTheKey(t *testing.T) {
	ctx := context.Background()
	pool, err := db.Open(ctx, migrateddb.New(t))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(pool.Close)
	cipher, err := secrets.NewLocal([]byte("0123456789abcdef0123456789abcdef"))
	if err != nil {
		t.Fatal(err)
	}
	const key = "tdt_cachekey1234567"
	srv := tdtfake.New(t, key)
	ciphertext, err := cipher.Encrypt(ctx, tdt.KeyPurpose, []byte(key))
	if err != nil {
		t.Fatal(err)
	}
	created, err := store.CreateTerraDuckTelConnection(ctx, pool, store.TerraDuckTelConnection{Name: "main", URL: srv.URL, KeyHint: tdt.KeyHint(key), AllowedLabels: []string{"prod"}, PlanTimeout: time.Minute, ApprovalTimeout: time.Hour, ApplyTimeout: time.Minute}, ciphertext)
	if err != nil {
		t.Fatal(err)
	}
	clients := NewTerraDuckTelClients(pool, cipher, slog.New(slog.NewTextHandler(io.Discard, nil)))

	first, stored, err := clients.Connection(ctx, "main")
	if err != nil || stored.Name != "main" {
		t.Fatalf("Connection = %v, %+v", err, stored)
	}
	again, _, err := clients.Connection(ctx, "main")
	if err != nil || again != first {
		t.Fatalf("second lookup = %p, %v; want the cached client %p", again, err, first)
	}
	if _, err := store.UpdateTerraDuckTelConnection(ctx, pool, created, created.Version, store.SecretChange{}); err != nil {
		t.Fatal(err)
	}
	refreshed, _, err := clients.Connection(ctx, "main")
	if err != nil || refreshed == first {
		t.Fatalf("after an edit = %p, %v; want a new client", refreshed, err)
	}

	if _, _, err := clients.Connection(ctx, "nobody"); !errors.Is(err, store.ErrNotFound) || !strings.Contains(err.Error(), "nobody") {
		t.Errorf("unknown connection error = %v", err)
	}
	other, err := secrets.NewLocal([]byte("ffffffffffffffffffffffffffffffff"))
	if err != nil {
		t.Fatal(err)
	}
	foreign, err := other.Encrypt(ctx, tdt.KeyPurpose, []byte(key))
	if err != nil {
		t.Fatal(err)
	}
	if _, err := store.CreateTerraDuckTelConnection(ctx, pool, store.TerraDuckTelConnection{Name: "broken", URL: srv.URL, AllowedLabels: []string{"prod"}, PlanTimeout: time.Minute, ApprovalTimeout: time.Hour, ApplyTimeout: time.Minute}, foreign); err != nil {
		t.Fatal(err)
	}
	_, _, err = clients.Connection(ctx, "broken")
	if err == nil || !strings.Contains(err.Error(), `"broken"`) || strings.Contains(err.Error(), key) {
		t.Errorf("undecryptable connection error = %v", err)
	}
}

// A connection deleted and created again under the same name starts at
// version 1 again; its old client (old url, old key) must not be reused.
func TestTerraDuckTelClientIsNotReusedForARecreatedConnection(t *testing.T) {
	ctx := context.Background()
	pool, err := db.Open(ctx, migrateddb.New(t))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(pool.Close)
	cipher, err := secrets.NewLocal([]byte("0123456789abcdef0123456789abcdef"))
	if err != nil {
		t.Fatal(err)
	}
	create := func(key, url string) store.TerraDuckTelConnection {
		t.Helper()
		ciphertext, err := cipher.Encrypt(ctx, tdt.KeyPurpose, []byte(key))
		if err != nil {
			t.Fatal(err)
		}
		c, err := store.CreateTerraDuckTelConnection(ctx, pool, store.TerraDuckTelConnection{Name: "main", URL: url, KeyHint: tdt.KeyHint(key), AllowedLabels: []string{"prod"}, PlanTimeout: time.Minute, ApprovalTimeout: time.Hour, ApplyTimeout: time.Minute}, ciphertext)
		if err != nil {
			t.Fatal(err)
		}
		return c
	}
	clients := NewTerraDuckTelClients(pool, cipher, slog.New(slog.NewTextHandler(io.Discard, nil)))

	old := create("tdt_oldkey123456789", tdtfake.New(t, "tdt_oldkey123456789").URL)
	first, _, err := clients.Connection(ctx, "main")
	if err != nil {
		t.Fatal(err)
	}
	if err := store.DeleteTerraDuckTelConnection(ctx, pool, old.ID, old.Version); err != nil {
		t.Fatal(err)
	}
	recreated := create("tdt_newkey123456789", tdtfake.New(t, "tdt_newkey123456789").URL)
	if recreated.Version != old.Version {
		t.Fatalf("versions %d and %d; the test needs both to be equal", old.Version, recreated.Version)
	}
	second, stored, err := clients.Connection(ctx, "main")
	if err != nil || stored.ID != recreated.ID {
		t.Fatalf("Connection = %v, %+v", err, stored)
	}
	if second == first {
		t.Fatal("the recreated connection got the client of the deleted one")
	}
}
