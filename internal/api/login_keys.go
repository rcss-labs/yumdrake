package api

import (
	"crypto/sha256"
	"encoding/hex"
	"net/netip"
	"strings"
	"sync"
)

// unknownSource is the one shared source key of a request whose address cannot
// be read. Sharing it is deliberately conservative: such requests never get a
// bucket of their own that no limit applies to.
const unknownSource = "unknown"

func hashed(s string) string {
	sum := sha256.Sum256([]byte(s))
	return hex.EncodeToString(sum[:])
}

func normalizeEmail(email string) string { return strings.ToLower(strings.TrimSpace(email)) }

// sourceKey is what the sign-in limits count a client address by.
func sourceKey(addr netip.Addr) string {
	if !addr.IsValid() {
		return unknownSource
	}
	return clientKey(addr)
}

// LoginFailureKeys returns the Valkey keys of an email's failed sign-in
// counters under the given key prefix: a glob pattern matching the counter of
// every source, and the backstop counter across all sources. The orchestrator's
// unlock command deletes them, so the way the email is normalised lives here,
// once. Only hashes appear in the keys.
func LoginFailureKeys(prefix, email string) (perSourcePattern, backstop string) {
	h := hashed(normalizeEmail(email))
	return escapeGlob(prefix) + "login-failures:" + h + ":*", prefix + "login-failures-all:" + h
}

func loginFailureKey(prefix, email, source string) string {
	return prefix + "login-failures:" + hashed(normalizeEmail(email)) + ":" + hashed(source)
}

func loginSourceKey(prefix, source string) string { return prefix + "login-ip:" + hashed(source) }

func escapeGlob(s string) string {
	return strings.NewReplacer(`\`, `\\`, `*`, `\*`, `?`, `\?`, `[`, `\[`, `]`, `\]`).Replace(s)
}

// sourceGate lets one password check per source run at a time. Entries exist
// only while a check runs, so the map does not grow with the number of sources.
type sourceGate struct {
	mu     sync.Mutex
	active map[string]struct{}
}

func newSourceGate() *sourceGate { return &sourceGate{active: map[string]struct{}{}} }

// tryAcquire takes the source's place, or reports false when it is taken.
func (g *sourceGate) tryAcquire(source string) (release func(), ok bool) {
	g.mu.Lock()
	defer g.mu.Unlock()
	if _, busy := g.active[source]; busy {
		return nil, false
	}
	g.active[source] = struct{}{}
	return func() {
		g.mu.Lock()
		delete(g.active, source)
		g.mu.Unlock()
	}, true
}

func (g *sourceGate) size() int {
	g.mu.Lock()
	defer g.mu.Unlock()
	return len(g.active)
}
