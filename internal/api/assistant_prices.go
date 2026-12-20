package api

import (
	"context"
	"net/http"
	"time"

	"github.com/rcss-labs/yumdrake/internal/assistantprices"
	"github.com/rcss-labs/yumdrake/internal/store"
)

// assistantPriceSlotView is one slot's price in the admin view: what the model costs, in US dollars per million
// tokens, where that came from and how fresh it is.
type assistantPriceSlotView struct {
	Model     string     `json:"model"`
	In        float64    `json:"in"`
	Out       float64    `json:"out"`
	Source    string     `json:"source"`
	Rate      string     `json:"rate"`
	State     string     `json:"state"` // live, stale, missing or free
	FetchedAt *time.Time `json:"fetched_at"`
	Error     string     `json:"error"`
}

// assistantPricesView is the "prices" block of GET /api/v1/admin/assistant.
type assistantPricesView struct {
	CheckedAt *time.Time             `json:"checked_at"`
	Fast      assistantPriceSlotView `json:"fast"`
	Deep      assistantPriceSlotView `json:"deep"`
}

func newAssistantPricesView(book store.AssistantPriceBook, settings store.AssistantSettings, now time.Time) assistantPricesView {
	view := assistantPricesView{
		Fast: assistantPriceSlotViewOf(book, settings, store.SlotFast, now),
		Deep: assistantPriceSlotViewOf(book, settings, store.SlotDeep, now),
	}
	if !book.CheckedAt.IsZero() {
		checked := book.CheckedAt
		view.CheckedAt = &checked
	}
	return view
}

func assistantPriceSlotViewOf(book store.AssistantPriceBook, settings store.AssistantSettings, slot string, now time.Time) assistantPriceSlotView {
	view := assistantPriceSlotView{Model: settings.SlotModel(slot), State: store.PriceStateMissing}
	entry, ok := book.Entry(settings, slot)
	if !ok {
		return view
	}
	view.In, view.Out, view.Source, view.Rate, view.Error = entry.In, entry.Out, entry.Source, entry.Rate, entry.Error
	view.State = entry.State(now)
	if !entry.FetchedAt.IsZero() {
		fetched := entry.FetchedAt
		view.FetchedAt = &fetched
	}
	return view
}

// assistantSlotPrice is the price to book a turn of the slot at, and whether one is known. When none is known the
// turn still runs and its usage is booked unpriced; the price refresh fills the cost in later.
func (s *server) assistantSlotPrice(ctx context.Context, settings store.AssistantSettings, slot string) (store.AssistantPrice, bool, error) {
	book, err := store.LoadAssistantPriceBook(ctx, s.Pool)
	if err != nil {
		return store.AssistantPrice{}, false, err
	}
	price, known := book.EffectivePrice(settings, slot)
	return price, known, nil
}

// assistantRefresher is the price refresh as this server uses it, after a save and on "Check now".
func (s *server) assistantRefresher() *assistantprices.Refresher {
	return &assistantprices.Refresher{Pool: s.Pool, Pricer: assistantprices.PricerOf(s.Assistant), Now: s.Now, Log: s.Log}
}

// refreshAssistantPrices is POST /api/v1/admin/assistant/prices/refresh: look the prices of the current models up
// now. A lookup that fails still answers 200: the view says why in each slot's error.
func (s *server) refreshAssistantPrices(w http.ResponseWriter, r *http.Request) {
	if !s.requireAssistantAdmin(w, r) {
		return
	}
	book, err := s.assistantRefresher().Refresh(r.Context())
	if err != nil {
		s.internalError(w, r, err)
		return
	}
	settings, err := store.LoadAssistantSettings(r.Context(), s.Pool)
	if err != nil {
		s.internalError(w, r, err)
		return
	}
	writeJSON(w, http.StatusOK, newAssistantPricesView(book, settings, s.Now()))
}
