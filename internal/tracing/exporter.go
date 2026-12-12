package tracing

import (
	"bytes"
	"compress/gzip"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"math/rand/v2"
	"net/http"
	"net/url"
	"sort"
	"strconv"
	"sync"
	"sync/atomic"
	"time"

	"github.com/rcss-labs/yumdrake/internal/config"
)

const (
	defaultTimeout    = 10 * time.Second
	defaultQueueSize  = 2048
	defaultBatchSize  = 512
	defaultFlushEvery = 5 * time.Second
	maxTries          = 4
	maxRetryWait      = 30 * time.Second
	dropWarnEvery     = time.Minute
	maxResponseRead   = 1 << 20
)

// Options configures an Exporter.
type Options struct {
	Endpoint    string
	Headers     map[string]string // values are secrets: never logged
	Timeout     time.Duration     // per request; zero: 10s
	Gzip        bool
	SampleRatio float64
	Resource    Resource
	Log         *slog.Logger
	Client      *http.Client  // nil: the exporter's own
	QueueSize   int           // zero: 2048
	BatchSize   int           // zero: 512
	FlushEvery  time.Duration // zero: 5s
	// Encode builds the request body; nil: EncodeRequest, which leaves out a span
	// it cannot encode and the exporter logs how many. Tests pass their own.
	Encode func(Resource, []Span) ([]byte, error)
}

// Exporter batches spans and posts them over OTLP/HTTP. Emit takes spans
// without blocking; Run sends them; Shutdown flushes what is left.
//
// The queue is a buffered channel: a non-blocking send is the whole of Emit,
// so a caller never waits for a lock held across I/O. The mutex only guards the
// closed flag, so Shutdown can stop intake and then drain a queue nobody adds
// to.
type Exporter struct {
	opts   Options
	encode func(Resource, []Span) ([]byte, int, error)
	client *http.Client
	log    *slog.Logger

	queue chan Span
	kick  chan struct{} // a batch is waiting
	done  chan struct{} // closed by Shutdown
	// retryBase is the first backoff; tests shorten it.
	retryBase time.Duration

	mu     sync.RWMutex // guards closed
	closed bool

	sendMu  chan struct{} // one send at a time (Run or Shutdown)
	pending []Span        // a batch Run gave back when it was cut off; guarded by sendMu

	dropped  atomic.Int64
	warnMu   sync.Mutex
	lastWarn time.Time
}

// NewExporter returns an exporter. Run it with Run and stop it with Shutdown.
func NewExporter(o Options) *Exporter {
	if o.Timeout <= 0 {
		o.Timeout = defaultTimeout
	}
	if o.QueueSize <= 0 {
		o.QueueSize = defaultQueueSize
	}
	if o.BatchSize <= 0 {
		o.BatchSize = defaultBatchSize
	}
	if o.FlushEvery <= 0 {
		o.FlushEvery = defaultFlushEvery
	}
	log := o.Log
	if log == nil {
		log = slog.New(slog.DiscardHandler)
	}
	client := o.Client
	if client == nil {
		// The default transport keeps the proxy and TLS behaviour. A redirect
		// is returned as it is: following one would send the headers, which
		// are secrets, to a host the operator never named.
		client = &http.Client{
			Timeout:       o.Timeout,
			CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse },
		}
	}
	encode := encodeRequest
	if o.Encode != nil {
		custom := o.Encode
		encode = func(r Resource, spans []Span) ([]byte, int, error) {
			body, err := custom(r, spans)
			return body, 0, err
		}
	}
	e := &Exporter{
		opts:      o,
		encode:    encode,
		client:    client,
		log:       log,
		queue:     make(chan Span, o.QueueSize),
		kick:      make(chan struct{}, 1),
		done:      make(chan struct{}),
		retryBase: time.Second,
		sendMu:    make(chan struct{}, 1),
	}
	return e
}

// FromConfig returns an exporter for the trace settings of a service.
func FromConfig(c config.Traces, service, version, instanceID string, log *slog.Logger) *Exporter {
	attrs := []Attr{{Key: "service.name", Value: c.ServiceName}}
	if version != "" {
		attrs = append(attrs, Attr{Key: "service.version", Value: version})
	}
	if instanceID != "" {
		attrs = append(attrs, Attr{Key: "service.instance.id", Value: instanceID})
	}
	keys := make([]string, 0, len(c.ResourceAttributes))
	for k := range c.ResourceAttributes {
		if k == "service.name" {
			continue
		}
		keys = append(keys, k)
	}
	sort.Strings(keys)
	for _, k := range keys {
		attrs = append(attrs, Attr{Key: k, Value: c.ResourceAttributes[k]})
	}
	headers := make(map[string]string, len(c.Headers))
	for k, v := range c.Headers {
		headers[k] = v.Reveal()
	}
	return NewExporter(Options{
		Endpoint:    c.Endpoint,
		Headers:     headers,
		Timeout:     c.Timeout,
		Gzip:        c.Gzip,
		SampleRatio: c.SampleRatio,
		Resource:    Resource{Attrs: attrs},
		Log:         log,
	})
}

// Sampled decides by trace id whether the trace is kept; the two ends of the
// range need no hashing.
func (e *Exporter) Sampled(id TraceID) bool {
	switch {
	case e.opts.SampleRatio >= 1:
		return true
	case e.opts.SampleRatio <= 0:
		return false
	}
	return Sampled(id, e.opts.SampleRatio)
}

// Emit queues a span. It never blocks, never fails and is safe from any
// goroutine: an unsampled span, a full queue and a stopped exporter all drop
// the span.
func (e *Exporter) Emit(s Span) {
	if e == nil || !e.Sampled(s.TraceID) {
		return
	}
	e.mu.RLock()
	defer e.mu.RUnlock()
	if e.closed {
		return
	}
	select {
	case e.queue <- s:
		if len(e.queue) >= e.opts.BatchSize {
			select {
			case e.kick <- struct{}{}:
			default:
			}
		}
	default:
		e.noteDrop()
	}
}

// noteDrop counts a dropped span and warns at most once a minute.
func (e *Exporter) noteDrop() {
	e.dropped.Add(1)
	e.warnMu.Lock()
	now := time.Now()
	if !e.lastWarn.IsZero() && now.Sub(e.lastWarn) < dropWarnEvery {
		e.warnMu.Unlock()
		return
	}
	e.lastWarn = now
	n := e.dropped.Swap(0)
	e.warnMu.Unlock()
	e.log.Warn("trace export queue is full; spans dropped", "dropped", n)
}

// Enabled is true: this exporter sends spans.
func (e *Exporter) Enabled() bool { return true }

// Run sends queued spans every FlushEvery, and at once when BatchSize spans
// wait, until ctx ends or Shutdown is called. It does not flush on the way
// out; Shutdown does.
func (e *Exporter) Run(ctx context.Context) {
	ctx, cancel := context.WithCancel(ctx)
	defer cancel()
	go func() {
		select {
		case <-e.done:
			cancel()
		case <-ctx.Done():
		}
	}()

	ticker := time.NewTicker(e.opts.FlushEvery)
	defer ticker.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
		case <-e.kick:
		}
		e.flush(ctx)
	}
}

// flush sends the queue in batches. If ctx ends mid-send the batch is kept for
// Shutdown.
func (e *Exporter) flush(ctx context.Context) {
	select {
	case e.sendMu <- struct{}{}:
	case <-ctx.Done():
		return
	}
	defer func() { <-e.sendMu }()
	for ctx.Err() == nil {
		batch := e.takeBatch()
		if len(batch) == 0 {
			return
		}
		if err := e.send(ctx, batch); err != nil && ctx.Err() != nil {
			e.pending = append(batch, e.pending...)
			return
		}
	}
}

// takeBatch returns the kept batch, or up to BatchSize queued spans.
func (e *Exporter) takeBatch() []Span {
	if len(e.pending) > 0 {
		n := min(len(e.pending), e.opts.BatchSize)
		batch := e.pending[:n:n]
		e.pending = e.pending[n:]
		return batch
	}
	var batch []Span
	for len(batch) < e.opts.BatchSize {
		select {
		case s := <-e.queue:
			batch = append(batch, s)
		default:
			return batch
		}
	}
	return batch
}

// Shutdown stops taking spans and sends what is queued, within ctx. It returns
// the last send error. A second call returns nil at once.
func (e *Exporter) Shutdown(ctx context.Context) error {
	e.mu.Lock()
	if e.closed {
		e.mu.Unlock()
		return nil
	}
	e.closed = true
	close(e.done)
	e.mu.Unlock()

	select {
	case e.sendMu <- struct{}{}:
	case <-ctx.Done():
		return ctx.Err()
	}
	defer func() { <-e.sendMu }()

	var last error
	for {
		batch := e.takeBatch()
		if len(batch) == 0 {
			return last
		}
		if err := e.send(ctx, batch); err != nil {
			last = err
			if ctx.Err() != nil {
				return last
			}
		}
	}
}

// send posts one batch with bounded retries. The error says what failed and
// never holds a header, a body or the endpoint.
func (e *Exporter) send(ctx context.Context, batch []Span) error {
	body, skipped, err := e.encode(e.opts.Resource, batch)
	if err != nil {
		e.log.Warn("trace export dropped a batch: encoding failed", "spans", len(batch))
		return errors.New("tracing: encoding failed")
	}
	if skipped > 0 {
		e.log.Warn("trace export left out spans it could not encode", "skipped", skipped, "spans", len(batch))
		if skipped >= len(batch) {
			return nil
		}
	}
	if e.opts.Gzip {
		var buf bytes.Buffer
		zw := gzip.NewWriter(&buf)
		_, werr := zw.Write(body)
		if cerr := zw.Close(); werr == nil {
			werr = cerr
		}
		if werr != nil {
			e.log.Warn("trace export dropped a batch: compression failed", "spans", len(batch))
			return errors.New("tracing: compression failed")
		}
		body = buf.Bytes()
	}

	var lastErr error
	for attempt := 1; attempt <= maxTries; attempt++ {
		status, retryAfter, err := e.post(ctx, body, len(batch))
		switch {
		case err == nil:
			return nil
		case status != 0 && !retryableStatus(status):
			e.log.Warn("trace export dropped a batch", "status", status, "spans", len(batch))
			return err
		}
		lastErr = err
		if attempt == maxTries || ctx.Err() != nil {
			break
		}
		timer := time.NewTimer(retryDelay(attempt, retryAfter, e.retryBase))
		select {
		case <-timer.C:
		case <-ctx.Done():
			timer.Stop()
			return lastErr
		}
	}
	if ctx.Err() == nil {
		e.log.Warn("trace export dropped a batch after retries", "tries", maxTries, "spans", len(batch))
	}
	return lastErr
}

func retryableStatus(code int) bool {
	switch code {
	case http.StatusTooManyRequests, http.StatusBadGateway, http.StatusServiceUnavailable, http.StatusGatewayTimeout:
		return true
	}
	return false
}

// retryDelay is the wait before try attempt+1: the Retry-After seconds when the
// server gave them, else base doubled each attempt with jitter. Never more than
// maxRetryWait.
func retryDelay(attempt int, retryAfter string, base time.Duration) time.Duration {
	if secs, err := strconv.Atoi(retryAfter); err == nil && secs >= 0 {
		if secs >= int(maxRetryWait/time.Second) { // before multiplying: no overflow
			return maxRetryWait
		}
		return time.Duration(secs) * time.Second
	}
	d := base << (attempt - 1)
	jitter := 0.75 + rand.Float64()*0.5 //nolint:gosec // backoff jitter, not a secret
	return min(time.Duration(float64(d)*jitter), maxRetryWait)
}

// post makes one request. It returns the status (zero for a transport error)
// and the Retry-After header of the response.
func (e *Exporter) post(ctx context.Context, body []byte, spans int) (int, string, error) {
	ctx, cancel := context.WithTimeout(ctx, e.opts.Timeout)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, e.opts.Endpoint, bytes.NewReader(body))
	if err != nil {
		return 0, "", errors.New("tracing: invalid endpoint")
	}
	for k, v := range e.opts.Headers {
		req.Header.Set(k, v)
	}
	req.Header.Set("Content-Type", "application/json")
	if e.opts.Gzip {
		req.Header.Set("Content-Encoding", "gzip")
	}
	resp, err := e.client.Do(req)
	if err != nil {
		// The text of a *url.Error holds the URL; keep only the cause.
		var ue *url.Error
		if errors.As(err, &ue) {
			err = ue.Err
		}
		return 0, "", fmt.Errorf("tracing: transport error: %w", err)
	}
	defer func() { _ = resp.Body.Close() }()
	data, _ := io.ReadAll(io.LimitReader(resp.Body, maxResponseRead))
	if resp.StatusCode/100 != 2 {
		return resp.StatusCode, resp.Header.Get("Retry-After"), fmt.Errorf("tracing: export returned status %d", resp.StatusCode)
	}
	var ok struct {
		PartialSuccess struct {
			RejectedSpans json.Number `json:"rejectedSpans"`
		} `json:"partialSuccess"`
	}
	if json.Unmarshal(data, &ok) == nil {
		if n, err := ok.PartialSuccess.RejectedSpans.Int64(); err == nil && n > 0 {
			e.log.Warn("trace export: some spans were rejected", "rejected", n, "spans", spans)
		}
	}
	return resp.StatusCode, "", nil
}
