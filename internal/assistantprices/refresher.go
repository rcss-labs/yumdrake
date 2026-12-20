// Package assistantprices keeps the model prices of the assistant: it asks the assistant service what the current
// models cost (the service reads public price lists), stores the answer, and prices the usage that was booked while
// no price was known. An administrator never types a price.
package assistantprices

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/rcss-labs/yumdrake/internal/assistantproxy"
	"github.com/rcss-labs/yumdrake/internal/store"
)

const (
	// RefreshEvery is how old the last check may get before the hourly loop looks the prices up again.
	RefreshEvery = 24 * time.Hour

	tooOldMessage     = "the assistant service is too old to look up prices"
	noAnswerMessage   = "the assistant gave no price for this model"
	lookupMessage     = "the assistant could not look up prices: "
	inlineLookupLimit = 8 * time.Second

	// refreshLockKey makes one orchestrator run the scheduled lookup at a time. It is the ASCII bytes of
	// "ypricing" as a bigint; no other code in this database may use it.
	refreshLockKey int64 = 0x7970726963696e67
	// bookLockKey serialises the merge of a lookup into the stored book. It is "ypricebk".
	bookLockKey int64 = 0x797072696365626b
)

// Pricer is what a lookup needs of the assistant service: assistantproxy.PriceLister.
type Pricer interface {
	Prices(ctx context.Context, req assistantproxy.PricesRequest) (assistantproxy.PricesResult, error)
}

// PricerOf returns client as a Pricer, or nil when it cannot look prices up (a fake, or an older client).
func PricerOf(client assistantproxy.Client) Pricer {
	if lister, ok := client.(assistantproxy.PriceLister); ok {
		return lister
	}
	return nil
}

// Lookup asks the assistant for the prices of the models in the settings' two slots. It returns the rows, or a
// failure in words, never both.
func Lookup(ctx context.Context, pricer Pricer, settings store.AssistantSettings) (rows []assistantproxy.PriceRow, failure string) {
	if pricer == nil {
		return nil, tooOldMessage
	}
	var models []string
	for _, slot := range []string{store.SlotFast, store.SlotDeep} {
		model := settings.SlotModel(slot)
		if model == "" || contains(models, model) {
			continue
		}
		models = append(models, model)
	}
	if len(models) == 0 {
		return nil, ""
	}
	req := assistantproxy.PricesRequest{Provider: settings.Provider, Models: models}
	if settings.Provider == store.ProviderBedrock {
		req.ProviderConfig = map[string]string{"region": settings.Providers.Bedrock.Region}
	}
	result, err := pricer.Prices(ctx, req)
	switch {
	case errors.Is(err, assistantproxy.ErrNotFound):
		return nil, tooOldMessage
	case err != nil:
		return nil, lookupMessage + "it did not answer"
	}
	return result.Prices, ""
}

func contains(list []string, item string) bool {
	for _, have := range list {
		if have == item {
			return true
		}
	}
	return false
}

// Apply merges a lookup into the book and returns the new book; the book passed in is not changed. rows are the
// assistant's answers and failure is why there are none. A found price replaces the entry. Anything else keeps the
// entry's last price and records why, so the last known price stays in use. A book that has never been checked is
// first seeded with the prices an administrator typed in an older version, so cost keeps counting if the first
// lookup fails.
func Apply(book store.AssistantPriceBook, settings store.AssistantSettings, rows []assistantproxy.PriceRow, failure string, now time.Time) store.AssistantPriceBook {
	next := store.AssistantPriceBook{CheckedAt: now, Entries: make(map[string]store.AssistantPriceEntry, len(book.Entries)+2)}
	for key, entry := range book.Entries {
		next.Entries[key] = entry
	}
	if book.CheckedAt.IsZero() && len(book.Entries) == 0 {
		for _, slot := range []string{store.SlotFast, store.SlotDeep} {
			legacy := settings.Prices.Fast
			if slot == store.SlotDeep {
				legacy = settings.Prices.Deep
			}
			if settings.SlotModel(slot) != "" && (legacy.In > 0 || legacy.Out > 0) {
				next.Entries[settings.SlotPriceKey(slot)] = store.AssistantPriceEntry{
					In: legacy.In, Out: legacy.Out, Source: assistantproxy.PriceSourceManual, FetchedAt: now, CheckedAt: now,
				}
			}
		}
	}
	byModel := make(map[string]assistantproxy.PriceRow, len(rows))
	for _, row := range rows {
		byModel[row.Model] = row
	}
	for _, slot := range []string{store.SlotFast, store.SlotDeep} {
		model := settings.SlotModel(slot)
		if model == "" {
			continue
		}
		key := settings.SlotPriceKey(slot)
		entry := next.Entries[key]
		row, answered := byModel[model]
		switch {
		case failure != "":
			entry.Error = failure
		case !answered:
			entry.Error = noAnswerMessage
		case row.Found:
			entry = store.AssistantPriceEntry{In: row.In, Out: row.Out, Source: row.Source, Rate: row.Rate, FetchedAt: now}
		default:
			entry.Error = row.Error
		}
		entry.CheckedAt = now
		next.Entries[key] = entry
	}
	return next
}

// SlotState is the state of the slot's price at now: live, stale, missing or free.
func SlotState(book store.AssistantPriceBook, settings store.AssistantSettings, slot string, now time.Time) string {
	entry, ok := book.Entry(settings, slot)
	if !ok {
		return store.PriceStateMissing
	}
	return entry.State(now)
}

// Refresher looks the prices up and keeps them. Pricer may be nil (the assistant is too old): every price then
// reads missing, with a message that says so.
type Refresher struct {
	Pool   *pgxpool.Pool
	Pricer Pricer
	Now    func() time.Time
	Log    *slog.Logger
}

// Refresh looks the current models' prices up now, stores the result and prices the usage of the current month that
// was booked without a price. A failed lookup is not an error: it is stored as the reason, and the last prices
// stay in use. The error returned is a database error. It waits at most inlineLookupLimit for the assistant.
func (r *Refresher) Refresh(ctx context.Context) (store.AssistantPriceBook, error) {
	settings, err := store.LoadAssistantSettings(ctx, r.Pool)
	if err != nil {
		return store.AssistantPriceBook{}, err
	}
	lookupCtx, cancel := context.WithTimeout(ctx, inlineLookupLimit)
	defer cancel()
	rows, failure := Lookup(lookupCtx, r.Pricer, settings)

	now := r.Now()
	book, err := r.merge(ctx, settings, rows, failure, now)
	if err != nil {
		return store.AssistantPriceBook{}, err
	}
	if err := r.backfill(ctx, settings, book, now); err != nil {
		r.Log.Error("price back-fill failed", "error", err.Error())
	}
	return book, nil
}

// merge applies a lookup to the stored book under a lock, so two lookups never lose each other's entries.
func (r *Refresher) merge(ctx context.Context, settings store.AssistantSettings, rows []assistantproxy.PriceRow, failure string, now time.Time) (store.AssistantPriceBook, error) {
	tx, err := r.Pool.Begin(ctx)
	if err != nil {
		return store.AssistantPriceBook{}, fmt.Errorf("begin: %w", err)
	}
	defer func() { _ = tx.Rollback(context.WithoutCancel(ctx)) }()
	if _, err := tx.Exec(ctx, "SELECT pg_advisory_xact_lock($1)", bookLockKey); err != nil {
		return store.AssistantPriceBook{}, fmt.Errorf("lock the price book: %w", err)
	}
	book, err := store.LoadAssistantPriceBook(ctx, tx)
	if err != nil {
		return store.AssistantPriceBook{}, err
	}
	book = Apply(book, settings, rows, failure, now)
	if err := store.SaveAssistantPriceBook(ctx, tx, book); err != nil {
		return store.AssistantPriceBook{}, err
	}
	if err := tx.Commit(ctx); err != nil {
		return store.AssistantPriceBook{}, fmt.Errorf("commit: %w", err)
	}
	return book, nil
}

// backfill gives the requests of this month that were booked unpriced their cost, now that a price is known.
func (r *Refresher) backfill(ctx context.Context, settings store.AssistantSettings, book store.AssistantPriceBook, now time.Time) error {
	general, err := store.LoadGeneralSettings(ctx, r.Pool)
	if err != nil {
		return err
	}
	location, err := time.LoadLocation(general.DefaultTimezone)
	if err != nil {
		return err
	}
	local := now.In(location)
	month := time.Date(local.Year(), local.Month(), 1, 0, 0, 0, 0, location)
	for _, slot := range []string{store.SlotFast, store.SlotDeep} {
		price, known := book.EffectivePrice(settings, slot)
		if !known || settings.SlotModel(slot) == "" {
			continue
		}
		if _, err := store.BackfillAssistantRequestCosts(ctx, r.Pool, settings.Provider, settings.SlotModel(slot), month, price); err != nil {
			return err
		}
	}
	return nil
}

// RefreshIfDue is one round of the hourly loop. When the assistant is on and the prices were last checked more than
// RefreshEvery ago, or a current model has no price, it refreshes them. Only one orchestrator does so at a time: a
// round that cannot take the lock does nothing.
func (r *Refresher) RefreshIfDue(ctx context.Context) error {
	conn, err := r.Pool.Acquire(ctx)
	if err != nil {
		return fmt.Errorf("acquire a connection: %w", err)
	}
	defer conn.Release()
	var locked bool
	if err := conn.QueryRow(ctx, "SELECT pg_try_advisory_lock($1)", refreshLockKey).Scan(&locked); err != nil {
		return fmt.Errorf("take the price lock: %w", err)
	}
	if !locked {
		return nil
	}
	defer func() {
		// A failed unlock would keep the lock for the life of the connection; closing it drops the lock.
		if _, err := conn.Exec(context.WithoutCancel(ctx), "SELECT pg_advisory_unlock($1)", refreshLockKey); err != nil {
			_ = conn.Conn().Close(context.WithoutCancel(ctx))
		}
	}()

	settings, err := store.LoadAssistantSettings(ctx, conn)
	if err != nil {
		return err
	}
	if !settings.Enabled {
		return nil
	}
	book, err := store.LoadAssistantPriceBook(ctx, conn)
	if err != nil {
		return err
	}
	if !r.due(book, settings) {
		return nil
	}
	_, err = r.Refresh(ctx)
	return err
}

// due reports whether the prices should be looked up now.
func (r *Refresher) due(book store.AssistantPriceBook, settings store.AssistantSettings) bool {
	now := r.Now()
	if book.CheckedAt.IsZero() || now.Sub(book.CheckedAt) > RefreshEvery {
		return true
	}
	for _, slot := range []string{store.SlotFast, store.SlotDeep} {
		if settings.SlotModel(slot) == "" {
			continue
		}
		if entry, ok := book.Entry(settings, slot); !ok || entry.FetchedAt.IsZero() {
			return true
		}
	}
	return false
}

// Run looks the prices up when due, at once and then every interval, until ctx ends. A failed round is logged.
func (r *Refresher) Run(ctx context.Context, interval time.Duration) {
	for {
		if err := r.RefreshIfDue(ctx); err != nil && ctx.Err() == nil {
			r.Log.Error("assistant price refresh failed", "error", err.Error())
		}
		timer := time.NewTimer(interval)
		select {
		case <-ctx.Done():
			timer.Stop()
			return
		case <-timer.C:
		}
	}
}
