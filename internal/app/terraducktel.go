package app

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"sync"

	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/rcss-labs/yumdrake/internal/secrets"
	"github.com/rcss-labs/yumdrake/internal/store"
	"github.com/rcss-labs/yumdrake/internal/terraducktel"
)

// TerraDuckTelClients builds TerraDuckTel API clients from stored connections,
// one cached client per connection name, rebuilt when the row's version
// changes. Its errors are shown to users and written to run logs, so each
// failure maps to a fixed message that names the connection and never the key.
type TerraDuckTelClients struct {
	pool   *pgxpool.Pool
	cipher secrets.Cipher
	log    *slog.Logger

	mu      sync.Mutex
	clients map[string]cachedTerraDuckTelClient
}

type cachedTerraDuckTelClient struct {
	client  *terraducktel.Client
	version int64
}

// NewTerraDuckTelClients returns an empty cache over the connections in pool.
func NewTerraDuckTelClients(pool *pgxpool.Pool, cipher secrets.Cipher, log *slog.Logger) *TerraDuckTelClients {
	return &TerraDuckTelClients{pool: pool, cipher: cipher, log: log, clients: map[string]cachedTerraDuckTelClient{}}
}

// Client returns the API client of the named connection.
func (c *TerraDuckTelClients) Client(ctx context.Context, name string) (terraducktel.API, error) {
	client, _, err := c.Connection(ctx, name)
	if err != nil {
		return nil, err
	}
	return client, nil
}

// Connection returns the client and the stored row (without its key). A
// missing connection is an error that wraps store.ErrNotFound.
func (c *TerraDuckTelClients) Connection(ctx context.Context, name string) (*terraducktel.Client, store.TerraDuckTelConnection, error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	stored, ciphertext, err := store.TerraDuckTelConnectionByName(ctx, c.pool, name)
	if errors.Is(err, store.ErrNotFound) {
		delete(c.clients, name)
		return nil, store.TerraDuckTelConnection{}, fmt.Errorf("no TerraDuckTel connection named %q: %w", name, store.ErrNotFound)
	}
	if err != nil {
		c.log.Warn("could not load TerraDuckTel connection", "connection", name, "error", err.Error())
		return nil, store.TerraDuckTelConnection{}, fmt.Errorf("cannot load the TerraDuckTel connection %q", name)
	}
	if cached, ok := c.clients[name]; ok && cached.version == stored.Version {
		return cached.client, stored, nil
	}
	key, err := c.cipher.Decrypt(ctx, terraducktel.KeyPurpose, ciphertext)
	if err != nil {
		return nil, store.TerraDuckTelConnection{}, fmt.Errorf("cannot decrypt the key of TerraDuckTel connection %q; check that the secret key is the one it was stored with", name)
	}
	client, err := terraducktel.New(stored.URL, string(key), nil)
	if err != nil {
		c.log.Warn("stored TerraDuckTel connection is unusable", "connection", name)
		return nil, store.TerraDuckTelConnection{}, fmt.Errorf("the stored TerraDuckTel connection %q is unusable", name)
	}
	c.clients[name] = cachedTerraDuckTelClient{client: client, version: stored.Version}
	return client, stored, nil
}

// TerraDuckTelProbe answers the test button of an admin connection: the
// server's version and how many workspaces the key can see.
func TerraDuckTelProbe(ctx context.Context, url, key string) (string, int, error) {
	client, err := terraducktel.New(url, key, nil)
	if err != nil {
		return "", 0, err
	}
	info, err := client.ServerInfo(ctx)
	if err != nil {
		return "", 0, err
	}
	workspaces, err := client.Workspaces(ctx, nil)
	if err != nil {
		return "", 0, err
	}
	return info.Version, len(workspaces), nil
}
