package store

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"time"

	"github.com/jackc/pgx/v5"
)

const assistantPricesKey = "assistant_prices"

// Slots of the assistant's models, in settings.Models and settings.Prices.
const (
	SlotFast = "fast"
	SlotDeep = "deep"
)

// States of a slot's price.
const (
	PriceStateLive    = "live"    // looked up within the last 48 hours
	PriceStateStale   = "stale"   // the last success is older; that price is still used
	PriceStateMissing = "missing" // never looked up
	PriceStateFree    = "free"    // nothing to pay (the fake provider)
)

// PriceStaleAfter is how old the last successful lookup may be before the price reads stale.
const PriceStaleAfter = 48 * time.Hour

// AssistantPriceEntry is what the installation knows of one model's price, in USD per million tokens. FetchedAt
// is the last success, CheckedAt the last attempt; Error is why the last attempt failed, or "".
type AssistantPriceEntry struct {
	In        float64   `json:"in"`
	Out       float64   `json:"out"`
	Source    string    `json:"source"`
	Rate      string    `json:"rate"`
	FetchedAt time.Time `json:"fetched_at"`
	CheckedAt time.Time `json:"checked_at"`
	Error     string    `json:"error"`
}

// State is live, stale, missing or free at now.
func (e AssistantPriceEntry) State(now time.Time) string {
	switch {
	case e.FetchedAt.IsZero():
		return PriceStateMissing
	case e.Source == "none":
		return PriceStateFree
	case now.Sub(e.FetchedAt) > PriceStaleAfter:
		return PriceStateStale
	default:
		return PriceStateLive
	}
}

// AssistantPriceBook holds the looked-up prices, stored in instance_settings under the key "assistant_prices".
// Entries are keyed by AssistantPriceKey.
type AssistantPriceBook struct {
	CheckedAt time.Time                      `json:"checked_at"`
	Entries   map[string]AssistantPriceEntry `json:"entries"`
}

// AssistantPriceKey names one model's price: provider, Bedrock region (empty for the other providers, whose prices
// do not depend on it) and model id.
func AssistantPriceKey(provider, region, model string) string {
	if provider != ProviderBedrock {
		region = ""
	}
	return provider + "|" + region + "|" + model
}

// SlotModel returns the model of a slot.
func (s AssistantSettings) SlotModel(slot string) string {
	if slot == SlotDeep {
		return s.Models.Deep
	}
	return s.Models.Fast
}

// SlotPriceKey is the book key of the slot's current model.
func (s AssistantSettings) SlotPriceKey(slot string) string {
	return AssistantPriceKey(s.Provider, s.Providers.Bedrock.Region, s.SlotModel(slot))
}

// Entry returns the book's entry for the slot's current model.
func (b AssistantPriceBook) Entry(s AssistantSettings, slot string) (AssistantPriceEntry, bool) {
	entry, ok := b.Entries[s.SlotPriceKey(slot)]
	return entry, ok
}

// EffectivePrice is the price to book a slot's usage at, and whether one is known. A looked-up price counts even
// when stale: the last known price is used until a new one arrives. Before the first lookup of a model, a price an
// administrator typed in an older version (settings.Prices) keeps the cost counting; with neither the price is
// unknown and the usage is booked unpriced.
func (b AssistantPriceBook) EffectivePrice(s AssistantSettings, slot string) (AssistantPrice, bool) {
	if entry, ok := b.Entry(s, slot); ok && !entry.FetchedAt.IsZero() {
		return AssistantPrice{In: entry.In, Out: entry.Out}, true
	}
	legacy := s.Prices.Fast
	if slot == SlotDeep {
		legacy = s.Prices.Deep
	}
	if legacy.In > 0 || legacy.Out > 0 {
		return legacy, true
	}
	return AssistantPrice{}, false
}

// AssistantCostMicros converts units into micro-dollars; prices are USD per million tokens.
func AssistantCostMicros(unitsIn, unitsOut int64, price AssistantPrice) int64 {
	return int64(math.Round(float64(unitsIn)*price.In + float64(unitsOut)*price.Out))
}

// LoadAssistantPriceBook returns the stored price book, or an empty one when none is stored. Entries is never nil.
func LoadAssistantPriceBook(ctx context.Context, db DBTX) (AssistantPriceBook, error) {
	var raw []byte
	err := db.QueryRow(ctx, "SELECT value FROM instance_settings WHERE key = $1", assistantPricesKey).Scan(&raw)
	book := AssistantPriceBook{}
	switch {
	case errors.Is(err, pgx.ErrNoRows):
	case err != nil:
		return AssistantPriceBook{}, fmt.Errorf("load assistant prices: %w", err)
	default:
		if err := json.Unmarshal(raw, &book); err != nil {
			return AssistantPriceBook{}, fmt.Errorf("load assistant prices: decode: %w", err)
		}
	}
	if book.Entries == nil {
		book.Entries = map[string]AssistantPriceEntry{}
	}
	return book, nil
}

// SaveAssistantPriceBook stores or replaces the price book.
func SaveAssistantPriceBook(ctx context.Context, db DBTX, book AssistantPriceBook) error {
	raw, err := json.Marshal(book)
	if err != nil {
		return fmt.Errorf("save assistant prices: %w", err)
	}
	if _, err := db.Exec(ctx, `INSERT INTO instance_settings (key, value) VALUES ($1, $2)
ON CONFLICT (key) DO UPDATE SET value = EXCLUDED.value, updated_at = now()`, assistantPricesKey, raw); err != nil {
		return fmt.Errorf("save assistant prices: %w", err)
	}
	return nil
}
