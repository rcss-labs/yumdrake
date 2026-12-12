package audit

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"strings"
	"testing"
	"time"

	"github.com/rcss-labs/yumdrake/internal/store"
)

func sampleEntry() store.AuditEntry {
	actor := int64(7)
	return store.AuditEntry{
		ID: 42, At: time.Date(2026, 12, 12, 10, 4, 5, 123456000, time.FixedZone("x", 2*3600)),
		ActorID: &actor, Actor: "ada@example.com", Action: "user.create", TargetType: "user", TargetID: "9",
		// As PostgreSQL prints jsonb: spaces after ':' and ','.
		// Big integers and decimals must keep their exact digits; float64 would not.
		Detail: json.RawMessage(`{"a": "<b>&", "big": 12345678901234567890, "dec": 1.0, "n": 1}`),
	}
}

// The canonical form is part of the contract with external verifiers (docs);
// changing it breaks every chain already written.
func TestCanonicalFormIsFixed(t *testing.T) {
	e, err := NewChainedEvent(3, strings.Repeat("a", 64), sampleEntry())
	if err != nil {
		t.Fatalf("NewChainedEvent: %v", err)
	}
	got, err := e.Canonical()
	if err != nil {
		t.Fatalf("Canonical: %v", err)
	}
	want := `{"seq":3,"prev_hash":"` + strings.Repeat("a", 64) + `","id":42,"at":"2026-12-12T08:04:05.123456Z",` +
		`"actor_id":7,"actor":"ada@example.com","action":"user.create","target_type":"user","target_id":"9",` +
		`"detail":{"a":"<b>&","big":12345678901234567890,"dec":1.0,"n":1}}`
	if string(got) != want {
		t.Fatalf("canonical =\n%s\nwant\n%s", got, want)
	}
	sum := sha256.Sum256([]byte(want))
	if e.Hash != hex.EncodeToString(sum[:]) {
		t.Fatalf("hash = %s, want the SHA-256 of the canonical form", e.Hash)
	}
	if h, _ := e.ComputeHash(); h != e.Hash {
		t.Fatalf("ComputeHash = %s, NewChainedEvent set %s", h, e.Hash)
	}
}

func TestCanonicalFormOfSystemEventWithoutDetail(t *testing.T) {
	entry := sampleEntry()
	entry.ActorID, entry.Actor, entry.Detail = nil, "system", nil
	e, err := NewChainedEvent(1, GenesisHash, entry)
	if err != nil {
		t.Fatalf("NewChainedEvent: %v", err)
	}
	got, _ := e.Canonical()
	if !strings.Contains(string(got), `"actor_id":null,"actor":"system"`) || !strings.HasSuffix(string(got), `"detail":null}`) {
		t.Fatalf("canonical = %s; want a null actor_id and a null detail", got)
	}
}

func TestHashCoversEveryField(t *testing.T) {
	base, err := NewChainedEvent(5, GenesisHash, sampleEntry())
	if err != nil {
		t.Fatalf("NewChainedEvent: %v", err)
	}
	other := int64(8)
	changes := map[string]func(*ChainedEvent){
		"seq":         func(e *ChainedEvent) { e.Seq++ },
		"prev_hash":   func(e *ChainedEvent) { e.PrevHash = strings.Repeat("1", 64) },
		"id":          func(e *ChainedEvent) { e.ID++ },
		"at":          func(e *ChainedEvent) { e.At = "2026-12-12T08:04:05.123457Z" },
		"actor_id":    func(e *ChainedEvent) { e.ActorID = &other },
		"actor":       func(e *ChainedEvent) { e.Actor = "eve@example.com" },
		"action":      func(e *ChainedEvent) { e.Action = "user.delete" },
		"target_type": func(e *ChainedEvent) { e.TargetType = "group" },
		"target_id":   func(e *ChainedEvent) { e.TargetID = "10" },
		"detail": func(e *ChainedEvent) {
			e.Detail = json.RawMessage(`{"a":"<b>&","big":12345678901234567890,"dec":1.0,"n":2}`)
		},
	}
	for field, change := range changes {
		e := base
		change(&e)
		h, err := e.ComputeHash()
		if err != nil {
			t.Fatalf("%s: ComputeHash: %v", field, err)
		}
		if h == base.Hash {
			t.Errorf("changing %s did not change the hash", field)
		}
	}
	// Whitespace, key order and escaping of the detail are not part of the event.
	for _, same := range []string{`{"a":"<b>&","big":12345678901234567890,"dec":1.0,"n":1}`, `{"n": 1, "dec": 1.0, "big": 12345678901234567890, "a": "<b>&"}`} {
		e := base
		e.Detail = json.RawMessage(same)
		if h, _ := e.ComputeHash(); h != base.Hash {
			t.Errorf("detail %s changed the hash", same)
		}
	}
}

func TestChainedEventJSONCarriesTheHash(t *testing.T) {
	e, err := NewChainedEvent(2, GenesisHash, sampleEntry())
	if err != nil {
		t.Fatalf("NewChainedEvent: %v", err)
	}
	raw, err := json.Marshal(e)
	if err != nil {
		t.Fatalf("Marshal: %v", err)
	}
	var back ChainedEvent
	if err := json.Unmarshal(raw, &back); err != nil {
		t.Fatalf("Unmarshal: %v", err)
	}
	if back.Hash != e.Hash {
		t.Fatalf("hash lost in JSON: %s", raw)
	}
	if h, _ := back.ComputeHash(); h != e.Hash {
		t.Fatalf("a receiver recomputes %s from the JSON, want %s", h, e.Hash)
	}
}
