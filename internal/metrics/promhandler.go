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

// failureTTL is how long a failed collection is remembered.
const failureTTL = time.Second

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
// keeps one rendered body for TTL. Concurrent scrapes share one collection, and
// a failed one is remembered for a second.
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

	// One collection runs at a time; scrapes arriving meanwhile wait for its
	// result, success or failure. A failure is remembered for failureTTL so a
	// database outage does not turn every scrape into a 5 s retry.
	type collection struct {
		done chan struct{}
		body []byte // nil: the collection failed
	}
	var (
		mu       sync.Mutex
		body     []byte
		cachedAt time.Time
		failedAt time.Time
		inflight *collection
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

	// current returns a body no older than TTL, collecting when it must. It
	// never returns an old body after a failed collection.
	current := func() ([]byte, bool) {
		mu.Lock()
		if body != nil && o.Now().Sub(cachedAt) < o.TTL {
			defer mu.Unlock()
			return body, true
		}
		if !failedAt.IsZero() && o.Now().Sub(failedAt) < failureTTL {
			mu.Unlock()
			return nil, false
		}
		if c := inflight; c != nil {
			mu.Unlock()
			<-c.done
			return c.body, c.body != nil
		}
		c := &collection{done: make(chan struct{})}
		inflight = c
		body = nil
		mu.Unlock()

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
		}

		mu.Lock()
		if err == nil {
			c.body = buf.Bytes()
			body, cachedAt, failedAt = c.body, o.Now(), time.Time{}
		} else {
			failedAt = o.Now()
		}
		inflight = nil
		mu.Unlock()
		close(c.done)
		return c.body, c.body != nil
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
