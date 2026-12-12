package audit

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"strings"
	"time"

	"github.com/rcss-labs/yumdrake/internal/store"
)

// GenesisHash is the prev_hash of the first event of the chain (seq 1).
var GenesisHash = strings.Repeat("0", 64)

// ChainedEvent is one sealed audit event: the event, its place in the chain
// and the hashes. It is also what the audit stream sends to every target, one
// JSON object per event.
//
// Hash is the lowercase hex SHA-256 of Canonical: the JSON object of every
// other field, in the order below, with no whitespace and no HTML escaping
// (Go's json.Encoder with SetEscapeHTML(false), without the final newline).
// Detail is the stored JSON document re-encoded the same way (object keys
// sorted, numbers as written), or null, so neither whitespace, key order nor
// escaping in transit changes the hash. A receiver checks an
// event by rebuilding that object and hashing it, and checks the chain by
// comparing each PrevHash with the Hash of the event of seq-1.
type ChainedEvent struct {
	Seq        int64           `json:"seq"`
	PrevHash   string          `json:"prev_hash"`
	ID         int64           `json:"id"`
	At         string          `json:"at"` // FormatAt of the event's time
	ActorID    *int64          `json:"actor_id"`
	Actor      string          `json:"actor"`
	Action     string          `json:"action"`
	TargetType string          `json:"target_type"`
	TargetID   string          `json:"target_id"`
	Detail     json.RawMessage `json:"detail"`
	Hash       string          `json:"hash"`
}

// canonicalEvent is ChainedEvent without Hash; its field order is the order of
// the canonical form.
type canonicalEvent struct {
	Seq        int64           `json:"seq"`
	PrevHash   string          `json:"prev_hash"`
	ID         int64           `json:"id"`
	At         string          `json:"at"`
	ActorID    *int64          `json:"actor_id"`
	Actor      string          `json:"actor"`
	Action     string          `json:"action"`
	TargetType string          `json:"target_type"`
	TargetID   string          `json:"target_id"`
	Detail     json.RawMessage `json:"detail"`
}

// FormatAt is how an event's time is written in the chain: UTC, RFC 3339 with
// as many fractional digits as needed (PostgreSQL keeps microseconds).
func FormatAt(t time.Time) string { return t.UTC().Format(time.RFC3339Nano) }

// NewChainedEvent places e at seq after the event whose hash is prevHash and
// computes its hash. e is an audit_log row as the store reads it.
func NewChainedEvent(seq int64, prevHash string, e store.AuditEntry) (ChainedEvent, error) {
	c := ChainedEvent{
		Seq: seq, PrevHash: prevHash, ID: e.ID, At: FormatAt(e.At),
		ActorID: e.ActorID, Actor: e.Actor, Action: e.Action, TargetType: e.TargetType, TargetID: e.TargetID,
	}
	if len(e.Detail) > 0 {
		c.Detail = e.Detail
	}
	hash, err := c.ComputeHash()
	if err != nil {
		return ChainedEvent{}, err
	}
	c.Hash = hash
	return c, nil
}

// Canonical returns the bytes Hash is computed from.
func (c ChainedEvent) Canonical() ([]byte, error) {
	var detail json.RawMessage
	if len(c.Detail) > 0 {
		var decoded any
		dec := json.NewDecoder(bytes.NewReader(c.Detail))
		dec.UseNumber()
		if err := dec.Decode(&decoded); err != nil {
			return nil, fmt.Errorf("audit chain: detail of event %d: %w", c.ID, err)
		}
		if decoded != nil {
			encoded, err := encodeUnescaped(decoded)
			if err != nil {
				return nil, fmt.Errorf("audit chain: detail of event %d: %w", c.ID, err)
			}
			detail = encoded
		}
	}
	out, err := encodeUnescaped(canonicalEvent{
		Seq: c.Seq, PrevHash: c.PrevHash, ID: c.ID, At: c.At, ActorID: c.ActorID, Actor: c.Actor,
		Action: c.Action, TargetType: c.TargetType, TargetID: c.TargetID, Detail: detail,
	})
	if err != nil {
		return nil, fmt.Errorf("audit chain: canonical form of event %d: %w", c.ID, err)
	}
	return out, nil
}

// encodeUnescaped is json.Marshal without HTML escaping.
func encodeUnescaped(v any) ([]byte, error) {
	var buf bytes.Buffer
	enc := json.NewEncoder(&buf)
	enc.SetEscapeHTML(false)
	if err := enc.Encode(v); err != nil {
		return nil, err
	}
	return bytes.TrimSuffix(buf.Bytes(), []byte("\n")), nil
}

// ComputeHash returns the hash the event should carry; it ignores c.Hash.
func (c ChainedEvent) ComputeHash() (string, error) {
	canonical, err := c.Canonical()
	if err != nil {
		return "", err
	}
	sum := sha256.Sum256(canonical)
	return hex.EncodeToString(sum[:]), nil
}
