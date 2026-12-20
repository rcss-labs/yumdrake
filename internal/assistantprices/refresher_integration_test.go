//go:build integration

package assistantprices

import (
	"context"
	"io"
	"log/slog"
	"sync"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/rcss-labs/yumdrake/internal/assistantproxy"
	"github.com/rcss-labs/yumdrake/internal/db"
	"github.com/rcss-labs/yumdrake/internal/store"
	"github.com/rcss-labs/yumdrake/internal/testutil/migrateddb"
)

func newPool(t *testing.T) *pgxpool.Pool {
	t.Helper()
	pool, err := db.Open(context.Background(), migrateddb.New(t))
	if err != nil {
		t.Fatalf("open: %v", err)
	}
	t.Cleanup(pool.Close)
	return pool
}

func newRefresher(pool *pgxpool.Pool, pricer Pricer, at time.Time) *Refresher {
	return &Refresher{Pool: pool, Pricer: pricer, Now: func() time.Time { return at }, Log: slog.New(slog.NewTextHandler(io.Discard, nil))}
}

func saveSettings(t *testing.T, pool *pgxpool.Pool, change func(*store.AssistantSettings)) store.AssistantSettings {
	t.Helper()
	s := settingsFor()
	s.Enabled = true
	if change != nil {
		change(&s)
	}
	if err := store.SaveAssistantSettings(context.Background(), pool, s); err != nil {
		t.Fatal(err)
	}
	return s
}

// A turn booked while no price was known has cost 0 and priced false; once a lookup succeeds the refresh fills in the
// cost of the month's turns of that model, and leaves the other models' and the other months' turns alone.
func TestRefreshPricesTheMonthsUnpricedTurns(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	pool := newPool(t)
	s := saveSettings(t, pool, nil)
	at := time.Now().UTC()

	insert := func(id, model string, started time.Time) {
		t.Helper()
		if err := store.InsertAssistantRequest(ctx, pool, store.AssistantRequest{
			ID: id, UserID: 1, StartedAt: started, Task: "ask", Provider: s.Provider, Model: model, Outcome: store.OutcomeDone,
		}); err != nil {
			t.Fatal(err)
		}
		if err := store.AddAssistantUsage(ctx, pool, id, 10000, 2000, 0, false); err != nil {
			t.Fatal(err)
		}
	}
	const thisMonth, otherModel, lastYear = "00000000-0000-4000-8000-0000000000a1", "00000000-0000-4000-8000-0000000000a2", "00000000-0000-4000-8000-0000000000a3"
	insert(thisMonth, s.Models.Deep, at)
	insert(otherModel, "some-other-model", at)
	insert(lastYear, s.Models.Deep, at.AddDate(-1, 0, 0))

	pricer := &scriptedPricer{rows: []assistantproxy.PriceRow{
		found(s.Models.Fast, 1, 5, "regional"), found(s.Models.Deep, 3, 15, "global"),
	}}
	if _, err := newRefresher(pool, pricer, at).Refresh(ctx); err != nil {
		t.Fatalf("Refresh: %v", err)
	}

	got, _ := store.AssistantRequestByID(ctx, pool, thisMonth)
	if !got.Priced || got.CostMicros != store.AssistantCostMicros(10000, 2000, store.AssistantPrice{In: 3, Out: 15}) {
		t.Errorf("this month's turn = priced %v, cost %d; want priced at 3 / 15", got.Priced, got.CostMicros)
	}
	if other, _ := store.AssistantRequestByID(ctx, pool, otherModel); other.Priced || other.CostMicros != 0 {
		t.Errorf("another model's turn was priced: %+v", other)
	}
	if old, _ := store.AssistantRequestByID(ctx, pool, lastYear); old.Priced || old.CostMicros != 0 {
		t.Errorf("last year's turn was priced: %+v", old)
	}
	cost, _ := store.AssistantCostSince(ctx, pool, at.AddDate(0, 0, -40))
	if cost != got.CostMicros {
		t.Errorf("the month's cost = %d, want %d", cost, got.CostMicros)
	}
}

func TestRefreshStoresTheBookAndAFailedRefreshKeepsIt(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	pool := newPool(t)
	s := saveSettings(t, pool, nil)
	at := time.Now().UTC().Truncate(time.Second)
	good := &scriptedPricer{rows: []assistantproxy.PriceRow{found(s.Models.Fast, 1, 5, "regional"), found(s.Models.Deep, 3, 15, "global")}}
	if _, err := newRefresher(pool, good, at).Refresh(ctx); err != nil {
		t.Fatal(err)
	}
	bad := &scriptedPricer{err: assistantproxy.ErrUnavailable}
	if _, err := newRefresher(pool, bad, at.Add(time.Hour)).Refresh(ctx); err != nil {
		t.Fatalf("a failed lookup is not an error of the refresh: %v", err)
	}
	book, _ := store.LoadAssistantPriceBook(ctx, pool)
	entry, _ := book.Entry(s, store.SlotDeep)
	if entry.In != 3 || entry.Out != 15 || !entry.FetchedAt.Equal(at) || entry.Error == "" || !entry.CheckedAt.Equal(at.Add(time.Hour)) {
		t.Fatalf("deep = %+v", entry)
	}
}

func TestRefreshIfDueOnlyWhenOldOrMissingAndOnlyWhenEnabled(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	pool := newPool(t)
	s := saveSettings(t, pool, func(s *store.AssistantSettings) { s.Enabled = false })
	at := time.Now().UTC()
	pricer := &scriptedPricer{rows: []assistantproxy.PriceRow{found(s.Models.Fast, 1, 5, "regional"), found(s.Models.Deep, 3, 15, "global")}}
	refresher := newRefresher(pool, pricer, at)

	if err := refresher.RefreshIfDue(ctx); err != nil || len(pricer.got) != 0 {
		t.Fatalf("a disabled assistant looked prices up: %v, %d calls", err, len(pricer.got))
	}
	saveSettings(t, pool, nil)
	if err := refresher.RefreshIfDue(ctx); err != nil || len(pricer.got) != 1 {
		t.Fatalf("a never-checked book: %v, %d calls, want 1", err, len(pricer.got))
	}
	if err := refresher.RefreshIfDue(ctx); err != nil || len(pricer.got) != 1 {
		t.Fatalf("a fresh book was looked up again: %v, %d calls", err, len(pricer.got))
	}
	later := newRefresher(pool, pricer, at.Add(25*time.Hour))
	if err := later.RefreshIfDue(ctx); err != nil || len(pricer.got) != 2 {
		t.Fatalf("a day-old book: %v, %d calls, want 2", err, len(pricer.got))
	}
	// A model with no price is due at once, whatever the age of the last check.
	saveSettings(t, pool, func(s *store.AssistantSettings) { s.Models.Fast = "anthropic.claude-new-9" })
	if err := later.RefreshIfDue(ctx); err != nil || len(pricer.got) != 3 {
		t.Fatalf("a new model: %v, %d calls, want 3", err, len(pricer.got))
	}
}

// Two orchestrators running the loop at once look the prices up once: the one that cannot take the lock skips.
func TestRefreshIfDueIsSingleFlightAcrossOrchestrators(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	pool := newPool(t)
	s := saveSettings(t, pool, nil)
	entered := make(chan struct{})
	release := make(chan struct{})
	pricer := &blockingPricer{entered: entered, release: release, rows: []assistantproxy.PriceRow{found(s.Models.Fast, 1, 5, "regional"), found(s.Models.Deep, 3, 15, "global")}}
	at := time.Now().UTC()

	var wg sync.WaitGroup
	wg.Add(1)
	go func() {
		defer wg.Done()
		_ = newRefresher(pool, pricer, at).RefreshIfDue(ctx)
	}()
	<-entered // the first orchestrator holds the lock and waits for the assistant
	if err := newRefresher(pool, pricer, at).RefreshIfDue(ctx); err != nil {
		t.Fatalf("second RefreshIfDue: %v", err)
	}
	close(release)
	wg.Wait()
	if n := pricer.calls(); n != 1 {
		t.Fatalf("the assistant was asked %d times by two orchestrators, want 1", n)
	}
}

type blockingPricer struct {
	entered chan struct{}
	release chan struct{}
	rows    []assistantproxy.PriceRow
	mu      sync.Mutex
	n       int
	once    sync.Once
}

func (p *blockingPricer) Prices(ctx context.Context, _ assistantproxy.PricesRequest) (assistantproxy.PricesResult, error) {
	p.mu.Lock()
	p.n++
	p.mu.Unlock()
	p.once.Do(func() { close(p.entered) })
	select {
	case <-p.release:
	case <-ctx.Done():
	}
	return assistantproxy.PricesResult{Prices: p.rows}, nil
}

func (p *blockingPricer) calls() int {
	p.mu.Lock()
	defer p.mu.Unlock()
	return p.n
}
