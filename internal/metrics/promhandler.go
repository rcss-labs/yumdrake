package metrics

import (
	"bytes"
	"context"
	"crypto/sha256"
	"crypto/subtle"
	"log/slog"
	"net/http"
	"strings"
	"sync"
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

// NewPromHandler returns the /metrics handler. It answers GET and HEAD only,
// checks the bearer token (when one is set) before it collects anything, and
// keeps one rendered body for TTL. Concurrent scrapes wait on one collection.
func NewPromHandler(o PromHandlerOptions) http.Handler {
	if o.TTL <= 0 {
		o.TTL = 10 * time.Second
	}
	if o.Timeout <= 0 {
		o.Timeout = 5 * time.Second
	}
	if o.Now == nil {
		o.Now = time.Now
	}
	if o.Log == nil {
		o.Log = slog.Default()
	}
	var tokenDigest [sha256.Size]byte
	if o.Token != "" {
		tokenDigest = sha256.Sum256([]byte(o.Token))
	}

	// mu is held for the whole collection so that scrapes arriving meanwhile
	// find the fresh body instead of collecting again.
	var (
		mu       sync.Mutex
		body     []byte
		cachedAt time.Time
	)

	authorised := func(r *http.Request) bool {
		if o.Token == "" {
			return true
		}
		const scheme = "Bearer "
		header := r.Header.Get("Authorization")
		if len(header) < len(scheme) || !strings.EqualFold(header[:len(scheme)], scheme) {
			return false
		}
		given := sha256.Sum256([]byte(header[len(scheme):]))
		return subtle.ConstantTimeCompare(given[:], tokenDigest[:]) == 1
	}

	// current returns a body no older than TTL, collecting when it must.
	current := func() ([]byte, bool) {
		mu.Lock()
		defer mu.Unlock()
		if body != nil && o.Now().Sub(cachedAt) < o.TTL {
			return body, true
		}
		body = nil
		// The scrape that triggered this may hang up; the next one still
		// wants the result, so the collection does not follow the request.
		ctx, cancel := context.WithTimeout(context.WithoutCancel(context.Background()), o.Timeout)
		defer cancel()
		families, err := o.Collect(ctx)
		var buf bytes.Buffer
		if err == nil {
			err = WriteText(&buf, families)
		}
		if err != nil {
			o.Log.Error("metrics: could not produce the exposition", "error", err)
			return nil, false
		}
		body, cachedAt = buf.Bytes(), o.Now()
		return body, true
	}

	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodGet && r.Method != http.MethodHead {
			w.Header().Set("Allow", "GET, HEAD")
			http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
			return
		}
		if !authorised(r) {
			w.Header().Set("WWW-Authenticate", "Bearer")
			http.Error(w, "unauthorized", http.StatusUnauthorized)
			return
		}
		out, ok := current()
		if !ok {
			http.Error(w, "metrics are unavailable", http.StatusServiceUnavailable)
			return
		}
		w.Header().Set("Content-Type", PromContentType)
		if r.Method == http.MethodGet {
			_, _ = w.Write(out)
		}
	})
}
