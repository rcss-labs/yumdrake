package store

import (
	"testing"
	"time"
)

func TestAssistantPriceKeyUsesTheRegionOnlyForBedrock(t *testing.T) {
	if got := AssistantPriceKey(ProviderBedrock, "eu-central-1", "global.anthropic.claude-sonnet-5-5"); got != "bedrock|eu-central-1|global.anthropic.claude-sonnet-5-5" {
		t.Errorf("bedrock key = %q", got)
	}
	if got := AssistantPriceKey(ProviderAnthropic, "eu-central-1", "claude-sonnet-5-5"); got != "anthropic||claude-sonnet-5-5" {
		t.Errorf("anthropic key = %q, want the region left out", got)
	}
}

func TestAssistantPriceEntryState(t *testing.T) {
	now := time.Date(2026, 12, 20, 12, 0, 0, 0, time.UTC)
	tests := []struct {
		name  string
		entry AssistantPriceEntry
		want  string
	}{
		{"never fetched", AssistantPriceEntry{CheckedAt: now, Error: "boom"}, PriceStateMissing},
		{"just fetched", AssistantPriceEntry{In: 2, Out: 10, Source: "aws_price_list", FetchedAt: now}, PriceStateLive},
		{"47 hours old", AssistantPriceEntry{In: 2, Out: 10, FetchedAt: now.Add(-47 * time.Hour)}, PriceStateLive},
		{"49 hours old", AssistantPriceEntry{In: 2, Out: 10, FetchedAt: now.Add(-49 * time.Hour)}, PriceStateStale},
		{"the fake provider is free", AssistantPriceEntry{Source: "none", FetchedAt: now.Add(-100 * time.Hour)}, PriceStateFree},
	}
	for _, tc := range tests {
		if got := tc.entry.State(now); got != tc.want {
			t.Errorf("%s: state = %q, want %q", tc.name, got, tc.want)
		}
	}
}

func bedrockSettings() AssistantSettings {
	s := DefaultAssistantSettings()
	s.Providers.Bedrock.Region = "eu-central-1"
	s.Models = AssistantModels{Fast: "anthropic.claude-haiku-5-5", Deep: "global.anthropic.claude-sonnet-5-5"}
	return s
}

func TestEffectivePriceReadsTheBookBySlot(t *testing.T) {
	s := bedrockSettings()
	now := time.Now()
	book := AssistantPriceBook{Entries: map[string]AssistantPriceEntry{
		AssistantPriceKey(ProviderBedrock, "eu-central-1", s.Models.Fast): {In: 1.1, Out: 5.5, FetchedAt: now},
		AssistantPriceKey(ProviderBedrock, "eu-central-1", s.Models.Deep): {In: 2, Out: 10, FetchedAt: now.Add(-100 * time.Hour)},
	}}
	fast, known := book.EffectivePrice(s, SlotFast)
	if !known || fast != (AssistantPrice{In: 1.1, Out: 5.5}) {
		t.Errorf("fast = %+v, %v", fast, known)
	}
	deep, known := book.EffectivePrice(s, SlotDeep)
	if !known || deep != (AssistantPrice{In: 2, Out: 10}) {
		t.Errorf("a stale price is still the last price: deep = %+v, %v", deep, known)
	}
}

func TestEffectivePriceIsUnknownWithoutAFetchedPrice(t *testing.T) {
	s := bedrockSettings()
	book := AssistantPriceBook{Entries: map[string]AssistantPriceEntry{
		AssistantPriceKey(ProviderBedrock, "eu-central-1", s.Models.Fast): {CheckedAt: time.Now(), Error: "no price found"},
	}}
	if price, known := book.EffectivePrice(s, SlotFast); known || price != (AssistantPrice{}) {
		t.Errorf("a failed lookup gave %+v, %v; want unknown", price, known)
	}
	if price, known := (AssistantPriceBook{}).EffectivePrice(s, SlotDeep); known || price != (AssistantPrice{}) {
		t.Errorf("an empty book gave %+v, %v; want unknown", price, known)
	}
}

func TestEffectivePriceKeepsCountingWithTheLegacyTypedPriceUntilOneIsFetched(t *testing.T) {
	s := bedrockSettings()
	s.Prices = AssistantPrices{Fast: AssistantPrice{In: 1, Out: 5}}
	price, known := (AssistantPriceBook{}).EffectivePrice(s, SlotFast)
	if !known || price != (AssistantPrice{In: 1, Out: 5}) {
		t.Errorf("legacy fast = %+v, %v", price, known)
	}
	if _, known := (AssistantPriceBook{}).EffectivePrice(s, SlotDeep); known {
		t.Error("a slot with no legacy price and no book entry is known")
	}
}

func TestAssistantCostMicros(t *testing.T) {
	if got := AssistantCostMicros(10000, 2000, AssistantPrice{In: 3, Out: 15}); got != 60000 {
		t.Errorf("cost = %d, want 60000", got)
	}
}
