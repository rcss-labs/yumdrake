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
// card of this kind and target (O3) it claims the card, once, before the action
// and returns via "assistant", a context carrying the card for the engine's
// audit detail, and a settle that gives the card back when the action failed.
// The target is the run, or for a run card the job and the environment the card
// proposed (empty for the other kinds). In every other case, a wrong card
// included, it returns viaOf(p), the request's context and a no-op: the header
// never grants anything and never blocks the action.
func (s *server) cardVia(r *http.Request, p auth.Principal, kind string, runID, jobID *int64, environment string) (ctx context.Context, via string, settle func(succeeded bool)) {
	ctx, via, settle = r.Context(), viaOf(p), func(bool) {}
	cardID := r.Header.Get(assistantCardHeader)
	if cardID == "" || p.Via != viaSession {
		return ctx, via, settle
	}
	claimedAt := s.Now()
	claimed, err := store.ClaimAssistantCard(ctx, s.Pool, cardID, p.UserID, kind, runID, jobID, environment, claimedAt)
	if err != nil {
		s.Log.Warn("claim assistant card", "error", err)
		return ctx, via, settle
	}
	if !claimed {
		return ctx, via, settle
	}
	return engine.WithAssistantCard(ctx, cardID), "assistant", func(succeeded bool) {
		if succeeded {
			return
		}
		if err := store.ReleaseAssistantCard(context.WithoutCancel(ctx), s.Pool, cardID, claimedAt); err != nil {
			s.Log.Warn("release assistant card", "error", err)
		}
	}
}
