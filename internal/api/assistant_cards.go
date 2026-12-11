package api

import (
	"context"
	"net/http"

	"github.com/rcss-labs/yumdrake/internal/auth"
	"github.com/rcss-labs/yumdrake/internal/engine"
	"github.com/rcss-labs/yumdrake/internal/store"
)

// assistantCardHeader names the card a person confirmed in the web app.
const assistantCardHeader = "X-Yumdrake-Assistant-Card"

// cardVia decides how an action is labelled. For a session principal with a
// usable card of this kind and target (O3) it returns via "assistant", a
// context carrying the card for the engine's audit detail, and a settle that
// marks the card used when the action succeeded. In every other case, a wrong
// card included, it returns viaOf(p), the request's context and a no-op: the
// header never grants anything and never blocks the action.
func (s *server) cardVia(r *http.Request, p auth.Principal, kind string, runID, jobID *int64) (ctx context.Context, via string, settle func(succeeded bool)) {
	ctx, via, settle = r.Context(), viaOf(p), func(bool) {}
	cardID := r.Header.Get(assistantCardHeader)
	if cardID == "" || p.Via != viaSession {
		return ctx, via, settle
	}
	usable, err := store.AssistantCardUsable(ctx, s.Pool, cardID, p.UserID, kind, runID, jobID, s.Now())
	if err != nil {
		s.Log.Warn("check assistant card", "error", err)
		return ctx, via, settle
	}
	if !usable {
		return ctx, via, settle
	}
	return engine.WithAssistantCard(ctx, cardID), "assistant", func(succeeded bool) {
		if !succeeded {
			return
		}
		if err := store.MarkAssistantCardUsed(context.WithoutCancel(ctx), s.Pool, cardID, s.Now()); err != nil {
			s.Log.Warn("mark assistant card used", "error", err)
		}
	}
}
