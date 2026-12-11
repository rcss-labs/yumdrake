package metrics

import (
	"context"
	"log/slog"
	"net/http"
	"time"
)

// PromHandlerOptions configures the /metrics handler.
type PromHandlerOptions struct {
	Collect func(context.Context) ([]Family, error)
	Token   string        // empty: no authentication
	TTL     time.Duration // zero: 10s
	Timeout time.Duration // zero: 5s
	Log     *slog.Logger
	Now     func() time.Time
}

// NewPromHandler returns the /metrics handler. Not written yet: it answers 501.
func NewPromHandler(o PromHandlerOptions) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		http.Error(w, "not implemented", http.StatusNotImplemented)
	})
}
