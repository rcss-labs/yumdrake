//go:build integration

package store

import (
	"context"
	"testing"
	"time"
)

func TestAssistantPriceBookRoundTrips(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	pool := newPool(t)

	empty, err := LoadAssistantPriceBook(ctx, pool)
	if err != nil || len(empty.Entries) != 0 || !empty.CheckedAt.IsZero() {
		t.Fatalf("a fresh install has the book %+v, %v; want an empty one", empty, err)
	}
	if empty.Entries == nil {
		t.Error("Entries is nil; callers write into it")
	}

	at := time.Date(2026, 12, 20, 10, 0, 0, 0, time.UTC)
	book := AssistantPriceBook{CheckedAt: at, Entries: map[string]AssistantPriceEntry{
		"bedrock|eu-central-1|global.anthropic.claude-sonnet-5-5": {In: 2, Out: 10, Source: "aws_price_list", Rate: "global", FetchedAt: at, CheckedAt: at},
	}}
	if err := SaveAssistantPriceBook(ctx, pool, book); err != nil {
		t.Fatalf("save: %v", err)
	}
	got, err := LoadAssistantPriceBook(ctx, pool)
	if err != nil {
		t.Fatalf("load: %v", err)
	}
	entry := got.Entries["bedrock|eu-central-1|global.anthropic.claude-sonnet-5-5"]
	if !got.CheckedAt.Equal(at) || entry.In != 2 || entry.Out != 10 || entry.Rate != "global" || !entry.FetchedAt.Equal(at) {
		t.Fatalf("loaded %+v", got)
	}
}

func TestUnpricedUsageIsBookedAtZeroAndMarkedThenBackfilled(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	pool := newPool(t)
	started := time.Now().UTC()
	for _, r := range []AssistantRequest{
		ledgerRequest(ledgerReqA, 1, started, 0, 0, 0),                   // unpriced turn of the model
		ledgerRequest(ledgerReqB, 1, started, 0, 0, 0),                   // a priced turn of the model
		ledgerRequest(ledgerReqC, 1, started, 0, 0, 0),                   // an unpriced turn of another model
		ledgerRequest(ledgerReqD, 1, started.AddDate(0, -2, 0), 0, 0, 0), // an unpriced turn before the month
	} {
		r.Model = "m-1"
		if r.ID == ledgerReqC {
			r.Model = "other"
		}
		if err := InsertAssistantRequest(ctx, pool, r); err != nil {
			t.Fatal(err)
		}
	}
	for _, id := range []string{ledgerReqA, ledgerReqC, ledgerReqD} {
		if err := AddAssistantUsage(ctx, pool, id, 10000, 2000, 0, false); err != nil {
			t.Fatal(err)
		}
	}
	if err := AddAssistantUsage(ctx, pool, ledgerReqB, 10000, 2000, 60000, true); err != nil {
		t.Fatal(err)
	}
	a, _ := AssistantRequestByID(ctx, pool, ledgerReqA)
	if a.Priced || a.CostMicros != 0 {
		t.Fatalf("unpriced turn = priced %v, cost %d; want false, 0", a.Priced, a.CostMicros)
	}
	b, _ := AssistantRequestByID(ctx, pool, ledgerReqB)
	if !b.Priced || b.CostMicros != 60000 {
		t.Fatalf("priced turn = priced %v, cost %d; want true, 60000", b.Priced, b.CostMicros)
	}

	month := started.AddDate(0, 0, -1)
	n, err := BackfillAssistantRequestCosts(ctx, pool, ProviderFake, "m-1", month, AssistantPrice{In: 3, Out: 15})
	if err != nil || n != 1 {
		t.Fatalf("backfill = %d, %v; want 1 row", n, err)
	}
	a, _ = AssistantRequestByID(ctx, pool, ledgerReqA)
	if !a.Priced || a.CostMicros != 60000 {
		t.Errorf("after the backfill the turn = priced %v, cost %d; want true, 60000", a.Priced, a.CostMicros)
	}
	if c, _ := AssistantRequestByID(ctx, pool, ledgerReqC); c.Priced || c.CostMicros != 0 {
		t.Errorf("another model's turn was touched: %+v", c)
	}
	if d, _ := AssistantRequestByID(ctx, pool, ledgerReqD); d.Priced || d.CostMicros != 0 {
		t.Errorf("a turn before the period was touched: %+v", d)
	}
	if again, err := BackfillAssistantRequestCosts(ctx, pool, ProviderFake, "m-1", month, AssistantPrice{In: 9, Out: 9}); err != nil || again != 0 {
		t.Errorf("a second backfill changed %d rows, %v; want 0", again, err)
	}
}

func TestPricedStaysFalseOnceAnyPartOfATurnWasUnpriced(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	pool := newPool(t)
	if err := InsertAssistantRequest(ctx, pool, ledgerRequest(ledgerReqA, 1, time.Now().UTC(), 0, 0, 0)); err != nil {
		t.Fatal(err)
	}
	if err := AddAssistantUsage(ctx, pool, ledgerReqA, 100, 10, 0, false); err != nil {
		t.Fatal(err)
	}
	if err := AddAssistantUsage(ctx, pool, ledgerReqA, 100, 10, 500, true); err != nil {
		t.Fatal(err)
	}
	got, _ := AssistantRequestByID(ctx, pool, ledgerReqA)
	if got.Priced {
		t.Fatal("a turn with an unpriced part reads as priced; the backfill would skip it")
	}
}
