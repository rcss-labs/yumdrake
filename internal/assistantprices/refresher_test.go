package assistantprices

import (
	"context"
	"errors"
	"fmt"
	"testing"
	"time"

	"github.com/rcss-labs/yumdrake/internal/assistantproxy"
	"github.com/rcss-labs/yumdrake/internal/store"
)

var now = time.Date(2026, 12, 20, 12, 0, 0, 0, time.UTC)

func settingsFor() store.AssistantSettings {
	s := store.DefaultAssistantSettings()
	s.Providers.Bedrock.Region = "eu-central-1"
	s.Models = store.AssistantModels{Fast: "anthropic.claude-haiku-5-5", Deep: "global.anthropic.claude-sonnet-5-5"}
	return s
}

func found(model string, in, out float64, rate string) assistantproxy.PriceRow {
	return assistantproxy.PriceRow{Model: model, In: in, Out: out, Source: assistantproxy.PriceSourceAWS, Rate: rate, Found: true}
}

// scriptedPricer answers like the assistant service, and remembers what it was asked.
type scriptedPricer struct {
	rows []assistantproxy.PriceRow
	err  error
	got  []assistantproxy.PricesRequest
}

func (p *scriptedPricer) Prices(_ context.Context, req assistantproxy.PricesRequest) (assistantproxy.PricesResult, error) {
	p.got = append(p.got, req)
	return assistantproxy.PricesResult{Prices: p.rows}, p.err
}

func TestASuccessStoresThePricesOfBothSlots(t *testing.T) {
	s := settingsFor()
	pricer := &scriptedPricer{rows: []assistantproxy.PriceRow{
		found(s.Models.Fast, 1.1, 5.5, assistantproxy.PriceRateRegional),
		found(s.Models.Deep, 2, 10, assistantproxy.PriceRateGlobal),
	}}
	rows, failure := Lookup(context.Background(), pricer, s)
	book := Apply(store.AssistantPriceBook{Entries: map[string]store.AssistantPriceEntry{}}, s, rows, failure, now)

	fast, _ := book.Entry(s, store.SlotFast)
	deep, _ := book.Entry(s, store.SlotDeep)
	if fast.In != 1.1 || fast.Out != 5.5 || fast.Rate != "regional" || !fast.FetchedAt.Equal(now) || fast.Error != "" {
		t.Errorf("fast = %+v", fast)
	}
	if deep.In != 2 || deep.Out != 10 || deep.Rate != "global" || deep.Source != assistantproxy.PriceSourceAWS {
		t.Errorf("deep = %+v", deep)
	}
	if !book.CheckedAt.Equal(now) {
		t.Errorf("checked at %v, want %v", book.CheckedAt, now)
	}
	if len(pricer.got) != 1 || pricer.got[0].Provider != "bedrock" || pricer.got[0].ProviderConfig["region"] != "eu-central-1" ||
		len(pricer.got[0].Models) != 2 {
		t.Errorf("the assistant was asked %+v", pricer.got)
	}
}

func TestOneModelInBothSlotsIsAskedOnce(t *testing.T) {
	s := settingsFor()
	s.Models.Deep = s.Models.Fast
	pricer := &scriptedPricer{rows: []assistantproxy.PriceRow{found(s.Models.Fast, 1, 5, "regional")}}
	rows, failure := Lookup(context.Background(), pricer, s)
	book := Apply(store.AssistantPriceBook{}, s, rows, failure, now)
	if len(pricer.got[0].Models) != 1 {
		t.Errorf("models asked = %v, want one", pricer.got[0].Models)
	}
	if d, _ := book.Entry(s, store.SlotDeep); d.In != 1 {
		t.Errorf("deep = %+v", d)
	}
}

func TestAFailureKeepsTheOldPricesAndRecordsTheError(t *testing.T) {
	s := settingsFor()
	earlier := now.Add(-30 * time.Hour)
	old := store.AssistantPriceBook{CheckedAt: earlier, Entries: map[string]store.AssistantPriceEntry{
		s.SlotPriceKey(store.SlotFast): {In: 1.1, Out: 5.5, Source: "aws_price_list", FetchedAt: earlier, CheckedAt: earlier},
		s.SlotPriceKey(store.SlotDeep): {In: 2, Out: 10, Source: "aws_price_list", FetchedAt: earlier, CheckedAt: earlier},
	}}
	pricer := &scriptedPricer{err: fmt.Errorf("%w: down", assistantproxy.ErrUnavailable)}
	rows, failure := Lookup(context.Background(), pricer, s)
	book := Apply(old, s, rows, failure, now)

	for _, slot := range []string{store.SlotFast, store.SlotDeep} {
		entry, _ := book.Entry(s, slot)
		if entry.In == 0 || entry.Out == 0 || !entry.FetchedAt.Equal(earlier) {
			t.Errorf("%s lost its last price: %+v", slot, entry)
		}
		if entry.Error == "" || !entry.CheckedAt.Equal(now) {
			t.Errorf("%s: error %q, checked %v; want the error and the new attempt time", slot, entry.Error, entry.CheckedAt)
		}
	}
	if price, known := book.EffectivePrice(s, store.SlotDeep); !known || price.Out != 10 {
		t.Errorf("the last price is not the one in use: %+v, %v", price, known)
	}
}

func TestAnUnknownModelKeepsItsOldPriceAndSaysWhy(t *testing.T) {
	s := settingsFor()
	earlier := now.Add(-time.Hour)
	old := store.AssistantPriceBook{Entries: map[string]store.AssistantPriceEntry{
		s.SlotPriceKey(store.SlotFast): {In: 1, Out: 5, FetchedAt: earlier},
	}}
	rows := []assistantproxy.PriceRow{
		{Model: s.Models.Fast, Source: assistantproxy.PriceSourceAWS, Error: "no price found for this model"},
		found(s.Models.Deep, 2, 10, "global"),
	}
	book := Apply(old, s, rows, "", now)
	fast, _ := book.Entry(s, store.SlotFast)
	if fast.In != 1 || fast.Error != "no price found for this model" {
		t.Errorf("fast = %+v", fast)
	}
	if deep, _ := book.Entry(s, store.SlotDeep); deep.In != 2 || deep.Error != "" {
		t.Errorf("deep = %+v", deep)
	}
}

func TestAnOlderAssistantGivesMissingWithAPlainMessage(t *testing.T) {
	s := settingsFor()
	pricer := &scriptedPricer{err: assistantproxy.ErrNotFound}
	rows, failure := Lookup(context.Background(), pricer, s)
	book := Apply(store.AssistantPriceBook{}, s, rows, failure, now)
	entry, ok := book.Entry(s, store.SlotFast)
	if !ok || entry.State(now) != store.PriceStateMissing || entry.Error != "the assistant service is too old to look up prices" {
		t.Errorf("entry = %+v (state %q)", entry, entry.State(now))
	}
}

func TestNoPricerIsTheSameAsAnAssistantTooOld(t *testing.T) {
	s := settingsFor()
	_, failure := Lookup(context.Background(), nil, s)
	if failure != "the assistant service is too old to look up prices" {
		t.Errorf("failure = %q", failure)
	}
}

func TestAnUnreachableAssistantSaysSo(t *testing.T) {
	s := settingsFor()
	_, failure := Lookup(context.Background(), &scriptedPricer{err: errors.New("dial tcp: refused")}, s)
	if failure == "" || failure == "the assistant service is too old to look up prices" {
		t.Errorf("failure = %q", failure)
	}
}

func TestAnEmptyBookIsSeededFromTheLegacyTypedPricesSoCostKeepsCounting(t *testing.T) {
	s := settingsFor()
	s.Prices = store.AssistantPrices{Fast: store.AssistantPrice{In: 1, Out: 5}, Deep: store.AssistantPrice{In: 3, Out: 15}}
	rows, failure := Lookup(context.Background(), &scriptedPricer{err: assistantproxy.ErrUnavailable}, s)
	book := Apply(store.AssistantPriceBook{}, s, rows, failure, now)
	fast, _ := book.Entry(s, store.SlotFast)
	if fast.In != 1 || fast.Out != 5 || fast.Source != assistantproxy.PriceSourceManual || !fast.FetchedAt.Equal(now) {
		t.Errorf("fast was not seeded from the typed price: %+v", fast)
	}
	if price, known := book.EffectivePrice(s, store.SlotDeep); !known || price.In != 3 {
		t.Errorf("deep price = %+v, %v", price, known)
	}
}

func TestASeedNeverOverwritesALookedUpPrice(t *testing.T) {
	s := settingsFor()
	s.Prices = store.AssistantPrices{Fast: store.AssistantPrice{In: 9, Out: 9}, Deep: store.AssistantPrice{In: 9, Out: 9}}
	rows := []assistantproxy.PriceRow{found(s.Models.Fast, 1.1, 5.5, "regional"), found(s.Models.Deep, 2, 10, "global")}
	book := Apply(store.AssistantPriceBook{}, s, rows, "", now)
	if fast, _ := book.Entry(s, store.SlotFast); fast.In != 1.1 || fast.Source != assistantproxy.PriceSourceAWS {
		t.Errorf("fast = %+v, want the looked-up price", fast)
	}
	// A book that already has a check is never seeded again.
	again := Apply(store.AssistantPriceBook{CheckedAt: now.Add(-time.Hour), Entries: map[string]store.AssistantPriceEntry{}}, s, nil, "boom", now)
	if fast, _ := again.Entry(s, store.SlotFast); fast.FetchedAt.IsZero() == false {
		t.Errorf("a checked book was seeded: %+v", fast)
	}
}

func TestTheFakeProviderIsFree(t *testing.T) {
	s := store.DefaultAssistantSettings()
	s.Provider = store.ProviderFake
	s.Models = store.AssistantModels{Fast: "scripted", Deep: "scripted"}
	rows := []assistantproxy.PriceRow{{Model: "scripted", Source: assistantproxy.PriceSourceNone, Found: true}}
	book := Apply(store.AssistantPriceBook{}, s, rows, "", now)
	entry, _ := book.Entry(s, store.SlotFast)
	if entry.State(now) != store.PriceStateFree {
		t.Errorf("state = %q, want free", entry.State(now))
	}
}

func TestPriceViewSlotsAreReadFromTheBook(t *testing.T) {
	s := settingsFor()
	book := Apply(store.AssistantPriceBook{}, s, []assistantproxy.PriceRow{found(s.Models.Fast, 1.1, 5.5, "regional")}, "", now)
	fast := SlotState(book, s, store.SlotFast, now)
	deep := SlotState(book, s, store.SlotDeep, now)
	if fast != store.PriceStateLive {
		t.Errorf("fast state = %q", fast)
	}
	if deep != store.PriceStateMissing {
		t.Errorf("deep state = %q, want missing (no row for it)", deep)
	}
}
