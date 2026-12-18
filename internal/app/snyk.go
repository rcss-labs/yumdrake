package app

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"sync"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/rcss-labs/yumdrake/internal/secrets"
	"github.com/rcss-labs/yumdrake/internal/snyk"
	"github.com/rcss-labs/yumdrake/internal/store"
)

// noSnykConnectionError is what Client returns when nothing is set up. It
// wraps store.ErrNotFound so callers can tell it from a failure, and its text
// tells a person where to fix it.
type noSnykConnectionError struct{}

func (noSnykConnectionError) Error() string { return "no Snyk connection: add it in Admin, Snyk" }
func (noSnykConnectionError) Unwrap() error { return store.ErrNotFound }

// SnykClients builds the Snyk API client from the stored connection and
// caches it until the row changes. Its errors are shown to users and written
// to run logs, so each failure maps to a fixed message that never holds the
// token.
type SnykClients struct {
	pool   *pgxpool.Pool
	cipher secrets.Cipher
	log    *slog.Logger

	mu     sync.Mutex
	cached *cachedSnykClient
}

type cachedSnykClient struct {
	client  *snyk.Client
	version int64
	// The singleton row restarts at version 1 when deleted and created again,
	// so the creation time tells such a row from the one the client was built for.
	createdAt time.Time
}

// NewSnykClients returns an empty cache over the connection in pool.
func NewSnykClients(pool *pgxpool.Pool, cipher secrets.Cipher, log *slog.Logger) *SnykClients {
	return &SnykClients{pool: pool, cipher: cipher, log: log}
}

func (c *cachedSnykClient) matches(stored store.SnykConnection) bool {
	return c != nil && c.version == stored.Version && c.createdAt.Equal(stored.CreatedAt)
}

// Client returns the Snyk API client of the connection. A missing connection
// is an error that wraps store.ErrNotFound.
func (c *SnykClients) Client(ctx context.Context) (snyk.API, error) {
	// The lock covers the cache only, never the database or the decryption.
	stored, err := store.GetSnykConnection(ctx, c.pool)
	if errors.Is(err, store.ErrNotFound) {
		c.mu.Lock()
		c.cached = nil
		c.mu.Unlock()
		return nil, noSnykConnectionError{}
	}
	if err != nil {
		c.log.Warn("could not load the Snyk connection", "error", err.Error())
		return nil, errors.New("cannot load the Snyk connection")
	}
	c.mu.Lock()
	cached := c.cached
	c.mu.Unlock()
	if cached.matches(stored) {
		return cached.client, nil
	}

	stored, ciphertext, err := store.GetSnykConnectionWithToken(ctx, c.pool)
	if errors.Is(err, store.ErrNotFound) {
		return nil, noSnykConnectionError{}
	}
	if err != nil {
		c.log.Warn("could not load the Snyk connection", "error", err.Error())
		return nil, errors.New("cannot load the Snyk connection")
	}
	token, err := c.cipher.Decrypt(ctx, snyk.TokenPurpose, ciphertext)
	if err != nil {
		return nil, errors.New("cannot decrypt the Snyk token; check that the secret key is the one it was stored with")
	}
	client, err := snyk.New(stored.Region, stored.OrgID, string(token), nil)
	if err != nil {
		c.log.Warn("the stored Snyk connection is unusable")
		return nil, errors.New("the stored Snyk connection is unusable: set it up again in Admin, Snyk")
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.cached.matches(stored) {
		return c.cached.client, nil // another caller built it meanwhile: keep one client per version
	}
	c.cached = &cachedSnykClient{client: client, version: stored.Version, createdAt: stored.CreatedAt}
	return client, nil
}

// SnykProbe answers the test button of the admin connection: the name of the
// organization the token can read. The error keeps snyk.StatusOf working and
// never holds the token.
func SnykProbe(ctx context.Context, region, orgID, token string) (string, error) {
	base, err := snyk.BaseURL(region)
	if err != nil {
		return "", err
	}
	return snykProbeAt(ctx, base, orgID, token)
}

func snykProbeAt(ctx context.Context, base, orgID, token string) (string, error) {
	client, err := snyk.NewWithBase(base, orgID, token, nil)
	if err != nil {
		return "", err
	}
	org, err := client.Org(ctx)
	if err != nil {
		return "", fmt.Errorf("read the organization: %w", err)
	}
	return org.Name, nil
}
