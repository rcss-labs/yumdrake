package session

import (
	"crypto/hkdf"
	"crypto/hmac"
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"strings"
	"sync"
)

// Records kept in Valkey that decide who someone is (sessions, device sign-in
// states) are stored as "v1.<hex HMAC-SHA256>.<JSON>". The MAC covers the
// Valkey key as well as the JSON, so a valid record copied under another key
// is refused, and it uses a key only the orchestrator holds, so someone who
// can write Valkey keys cannot make one. A record with no MAC or a wrong one
// is treated as absent.

const (
	recordVersion  = "v1"
	recordMACLabel = "yumdrake valkey record mac v1"
	recordKeySize  = 32
)

// DeriveRecordKey derives the key that authenticates Valkey records from an
// orchestrator-only secret, bound to this purpose so the secret's other uses
// never share it.
func DeriveRecordKey(secret []byte) ([]byte, error) {
	return hkdf.Key(sha256.New, secret, nil, recordMACLabel, recordKeySize)
}

// processRecordKey is used by a Manager given no key: random for this process
// only, so records it writes are unreadable to anything else. Production passes
// a key (WithRecordKey), shared by every orchestrator replica.
var processRecordKey = sync.OnceValue(func() []byte {
	key := make([]byte, recordKeySize)
	if _, err := rand.Read(key); err != nil {
		panic("session: no randomness for the record key")
	}
	return key
})

// WithRecordKey sets the key (from DeriveRecordKey) that authenticates the
// records the Manager stores.
func WithRecordKey(key []byte) Option { return func(m *Manager) { m.recordKey = key } }

func (m *Manager) mac(key string, doc []byte) []byte {
	h := hmac.New(sha256.New, m.recordKey)
	h.Write([]byte(key))
	h.Write([]byte{0})
	h.Write(doc)
	return h.Sum(nil)
}

// SealRecord returns the value to store under the Valkey key (the full key,
// prefix included) for the JSON document doc.
func (m *Manager) SealRecord(key string, doc []byte) string {
	return recordVersion + "." + hex.EncodeToString(m.mac(key, doc)) + "." + string(doc)
}

// OpenRecord returns the JSON document of a stored value when its MAC is valid
// for key; ok is false for anything else.
func (m *Manager) OpenRecord(key, stored string) (doc []byte, ok bool) {
	version, rest, found := strings.Cut(stored, ".")
	if !found || version != recordVersion {
		return nil, false
	}
	macHex, body, found := strings.Cut(rest, ".")
	if !found {
		return nil, false
	}
	got, err := hex.DecodeString(macHex)
	if err != nil {
		return nil, false
	}
	if !hmac.Equal(got, m.mac(key, []byte(body))) {
		return nil, false
	}
	return []byte(body), true
}
