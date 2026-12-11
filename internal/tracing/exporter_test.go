package tracing

import (
	"bytes"
	"compress/gzip"
	"context"
	"encoding/json"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/rcss-labs/yumdrake/internal/config"
)

const testHeaderValue = "test-metrics-token-0123456789abcdef0123"

// fakeEncode writes the span names as a JSON list.
func fakeEncode(_ Resource, spans []Span) ([]byte, error) {
	names := make([]string, len(spans))
	for i, s := range spans {
		names[i] = s.Name
	}
	return json.Marshal(names)
}

type recordedRequest struct {
	header http.Header
	body   []byte
}

// recorder is a test server that records requests and answers with the next
// status of its script (200 when the script is used up).
type recorder struct {
	mu       sync.Mutex
	requests []recordedRequest
	script   []int
	extra    map[string]string // headers on every response
	srv      *httptest.Server
}

func newRecorder(t *testing.T, script ...int) *recorder {
	t.Helper()
	r := &recorder{script: script}
	r.srv = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
		body, _ := io.ReadAll(req.Body)
		r.mu.Lock()
		r.requests = append(r.requests, recordedRequest{header: req.Header.Clone(), body: body})
		status := http.StatusOK
		if len(r.script) > 0 {
			status, r.script = r.script[0], r.script[1:]
		}
		for k, v := range r.extra {
			w.Header().Set(k, v)
		}
		r.mu.Unlock()
		w.WriteHeader(status)
	}))
	t.Cleanup(r.srv.Close)
	return r
}

func (r *recorder) all() []recordedRequest {
	r.mu.Lock()
	defer r.mu.Unlock()
	return append([]recordedRequest(nil), r.requests...)
}

func (r *recorder) waitFor(t *testing.T, n int) []recordedRequest {
	t.Helper()
	deadline := time.Now().Add(5 * time.Second)
	for time.Now().Before(deadline) {
		if got := r.all(); len(got) >= n {
			return got
		}
		time.Sleep(5 * time.Millisecond)
	}
	t.Fatalf("waited for %d requests, got %d", n, len(r.all()))
	return nil
}

type lockedBuffer struct {
	mu sync.Mutex
	b  bytes.Buffer
}

func (l *lockedBuffer) Write(p []byte) (int, error) {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.b.Write(p)
}

func (l *lockedBuffer) String() string {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.b.String()
}

func testLogger() (*slog.Logger, *lockedBuffer) {
	buf := &lockedBuffer{}
	return slog.New(slog.NewTextHandler(buf, &slog.HandlerOptions{Level: slog.LevelDebug})), buf
}

func testOptions(endpoint string) Options {
	return Options{
		Endpoint:    endpoint,
		SampleRatio: 1,
		FlushEvery:  10 * time.Millisecond,
		Encode:      fakeEncode,
		Timeout:     2 * time.Second,
	}
}

// startExporter runs the exporter and shuts it down when the test ends, so no
// goroutine outlives the test.
func startExporter(t *testing.T, e *Exporter) {
	t.Helper()
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() { defer close(done); e.Run(ctx) }()
	t.Cleanup(func() {
		cancel()
		<-done
		sctx, scancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer scancel()
		_ = e.Shutdown(sctx)
	})
}

func span(name string) Span { return Span{Name: name} }

func decodeNames(t *testing.T, body []byte) []string {
	t.Helper()
	var names []string
	if err := json.Unmarshal(body, &names); err != nil {
		t.Fatalf("body %q is not a JSON list: %v", body, err)
	}
	return names
}

func TestExporterSendsABatch(t *testing.T) {
	rec := newRecorder(t)
	o := testOptions(rec.srv.URL)
	o.Headers = map[string]string{"Authorization": "Bearer " + testHeaderValue}
	o.FlushEvery = time.Hour
	o.BatchSize = 3
	e := NewExporter(o)
	startExporter(t, e)

	for _, n := range []string{"a", "b", "c"} {
		e.Emit(span(n))
	}
	reqs := rec.waitFor(t, 1)
	if len(reqs) != 1 {
		t.Fatalf("requests = %d, want 1", len(reqs))
	}
	if got := reqs[0].header.Get("Content-Type"); got != "application/json" {
		t.Errorf("Content-Type = %q", got)
	}
	if got := reqs[0].header.Get("Authorization"); got != "Bearer "+testHeaderValue {
		t.Errorf("Authorization header not sent")
	}
	if names := decodeNames(t, reqs[0].body); strings.Join(names, ",") != "a,b,c" {
		t.Errorf("names = %v", names)
	}
	if !e.Enabled() {
		t.Error("Enabled = false")
	}
}

func TestExporterDropsUnsampledSpans(t *testing.T) {
	rec := newRecorder(t)
	o := testOptions(rec.srv.URL)
	o.SampleRatio = 0
	e := NewExporter(o)
	startExporter(t, e)

	for i := 0; i < 10; i++ {
		e.Emit(span("x"))
	}
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	if err := e.Shutdown(ctx); err != nil {
		t.Fatal(err)
	}
	if got := len(rec.all()); got != 0 {
		t.Fatalf("requests = %d, want 0", got)
	}
}

func TestExporterNeverBlocksWhenFull(t *testing.T) {
	release := make(chan struct{})
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		<-release
	}))
	defer srv.Close()
	defer close(release)

	log, buf := testLogger()
	o := testOptions(srv.URL)
	o.QueueSize = 4
	o.BatchSize = 2
	o.Timeout = 200 * time.Millisecond
	o.Log = log
	e := NewExporter(o)
	startExporter(t, e)

	start := time.Now()
	for i := 0; i < 10000; i++ {
		e.Emit(span("x"))
	}
	if d := time.Since(start); d > time.Second {
		t.Fatalf("10000 Emit calls took %v", d)
	}
	if n := strings.Count(buf.String(), "queue is full"); n != 1 {
		t.Fatalf("drop warnings = %d, want 1\n%s", n, buf.String())
	}
}

func TestExporterRetriesThenSucceeds(t *testing.T) {
	rec := newRecorder(t, 503, 503, 200)
	o := testOptions(rec.srv.URL)
	o.FlushEvery = time.Hour
	o.BatchSize = 1
	e := NewExporter(o)
	e.retryBase = time.Millisecond
	startExporter(t, e)

	e.Emit(span("a"))
	reqs := rec.waitFor(t, 3)
	time.Sleep(50 * time.Millisecond)
	if got := len(rec.all()); got != len(reqs) || got != 3 {
		t.Fatalf("requests = %d, want 3", got)
	}
	for _, r := range reqs {
		if names := decodeNames(t, r.body); len(names) != 1 || names[0] != "a" {
			t.Errorf("names = %v", names)
		}
	}
}

func TestExporterGivesUpAfterFourTries(t *testing.T) {
	rec := newRecorder(t, 503, 503, 503, 503, 503)
	o := testOptions(rec.srv.URL)
	o.FlushEvery = time.Hour
	o.BatchSize = 1
	e := NewExporter(o)
	e.retryBase = time.Millisecond
	startExporter(t, e)

	e.Emit(span("a"))
	rec.waitFor(t, 4)
	time.Sleep(100 * time.Millisecond)
	if got := len(rec.all()); got != 4 {
		t.Fatalf("requests = %d, want 4", got)
	}
}

func TestExporterGivesUpOnAClientError(t *testing.T) {
	rec := newRecorder(t, 400)
	log, buf := testLogger()
	o := testOptions(rec.srv.URL)
	o.FlushEvery = time.Hour
	o.BatchSize = 1
	o.Log = log
	e := NewExporter(o)
	e.retryBase = time.Millisecond
	startExporter(t, e)

	e.Emit(span("a"))
	rec.waitFor(t, 1)
	time.Sleep(100 * time.Millisecond)
	if got := len(rec.all()); got != 1 {
		t.Fatalf("requests = %d, want 1", got)
	}
	if !strings.Contains(buf.String(), "400") {
		t.Errorf("no warning with the status:\n%s", buf.String())
	}
}

func TestExporterHonoursRetryAfter(t *testing.T) {
	rec := newRecorder(t, 429, 200)
	rec.extra = map[string]string{"Retry-After": "1"}
	o := testOptions(rec.srv.URL)
	o.FlushEvery = time.Hour
	o.BatchSize = 1
	e := NewExporter(o)
	e.retryBase = time.Millisecond
	startExporter(t, e)

	start := time.Now()
	e.Emit(span("a"))
	rec.waitFor(t, 2)
	if d := time.Since(start); d < 900*time.Millisecond || d > 3*time.Second {
		t.Fatalf("retry came after %v, want about 1s", d)
	}
}

func TestRetryDelayCapsAnOverflowingRetryAfter(t *testing.T) {
	for _, header := range []string{"9999999999", "9223372036854775807", "9223372037"} {
		if got := retryDelay(1, header, time.Second); got != maxRetryWait {
			t.Errorf("Retry-After %s gave %v, want %v", header, got, maxRetryWait)
		}
	}
}

func TestExporterDeliversTheGoodSpansOfABatchWithABadOne(t *testing.T) {
	rec := newRecorder(t)
	log, buf := testLogger()
	o := testOptions(rec.srv.URL)
	o.Encode = nil // the real encoder
	o.Log = log
	o.FlushEvery = time.Hour
	o.BatchSize = 3
	e := NewExporter(o)
	startExporter(t, e)

	good := func(name string) Span {
		return Span{TraceID: TraceID{1}, SpanID: SpanID{1}, Name: name, Start: time.Unix(1700000000, 0), End: time.Unix(1700000001, 0)}
	}
	inverted := good("inverted")
	inverted.End = inverted.Start.Add(-time.Second)
	e.Emit(good("a"))
	e.Emit(inverted)
	e.Emit(good("b"))

	reqs := rec.waitFor(t, 1)
	if got := strings.Join(encodedSpanNames(t, reqs[0].body), ","); got != "a,b" {
		t.Errorf("delivered spans = %q, want a,b", got)
	}
	if !strings.Contains(buf.String(), "skipped=1") {
		t.Errorf("no log of the skipped count:\n%s", buf.String())
	}
	if strings.Contains(buf.String(), "inverted") {
		t.Errorf("the log names a span:\n%s", buf.String())
	}
}

func TestRetryDelayIsCapped(t *testing.T) {
	if got := retryDelay(1, "3600", time.Second); got != maxRetryWait {
		t.Errorf("Retry-After 3600 gave %v, want %v", got, maxRetryWait)
	}
	if got := retryDelay(1, "2", time.Second); got != 2*time.Second {
		t.Errorf("Retry-After 2 gave %v", got)
	}
	for attempt, base := range map[int]time.Duration{1: time.Second, 2: 2 * time.Second, 3: 4 * time.Second} {
		got := retryDelay(attempt, "", time.Second)
		if got < base/2 || got > base*3/2 {
			t.Errorf("attempt %d delay %v not near %v", attempt, got, base)
		}
	}
	// A header that is not a number of seconds falls back to the backoff.
	if got := retryDelay(1, "Wed, 21 Oct 2026 07:28:00 GMT", time.Second); got > 2*time.Second {
		t.Errorf("date Retry-After gave %v", got)
	}
}

func TestExporterCompresses(t *testing.T) {
	rec := newRecorder(t)
	o := testOptions(rec.srv.URL)
	o.Gzip = true
	o.FlushEvery = time.Hour
	o.BatchSize = 2
	e := NewExporter(o)
	startExporter(t, e)

	e.Emit(span("a"))
	e.Emit(span("b"))
	reqs := rec.waitFor(t, 1)
	if got := reqs[0].header.Get("Content-Encoding"); got != "gzip" {
		t.Fatalf("Content-Encoding = %q", got)
	}
	zr, err := gzip.NewReader(bytes.NewReader(reqs[0].body))
	if err != nil {
		t.Fatal(err)
	}
	plain, err := io.ReadAll(zr)
	if err != nil {
		t.Fatal(err)
	}
	if names := decodeNames(t, plain); strings.Join(names, ",") != "a,b" {
		t.Errorf("names = %v", names)
	}
}

func TestExporterDoesNotFollowRedirects(t *testing.T) {
	var hits atomic.Int32
	second := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		hits.Add(1)
	}))
	defer second.Close()
	rec := newRecorder(t, 307)
	rec.extra = map[string]string{"Location": second.URL}
	o := testOptions(rec.srv.URL)
	o.Headers = map[string]string{"Authorization": testHeaderValue}
	o.FlushEvery = time.Hour
	o.BatchSize = 1
	e := NewExporter(o)
	e.retryBase = time.Millisecond
	startExporter(t, e)

	e.Emit(span("a"))
	rec.waitFor(t, 1)
	time.Sleep(100 * time.Millisecond)
	if got := hits.Load(); got != 0 {
		t.Fatalf("redirect target got %d requests", got)
	}
	if got := len(rec.all()); got != 1 {
		t.Fatalf("first server got %d requests, want 1", got)
	}
}

func TestShutdownFlushesWhatIsQueued(t *testing.T) {
	rec := newRecorder(t)
	o := testOptions(rec.srv.URL)
	o.FlushEvery = time.Hour
	o.BatchSize = 100
	e := NewExporter(o) // Run is not started: only Shutdown sends.

	for _, n := range []string{"a", "b", "c"} {
		e.Emit(span(n))
	}
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	if err := e.Shutdown(ctx); err != nil {
		t.Fatal(err)
	}
	reqs := rec.all()
	if len(reqs) != 1 {
		t.Fatalf("requests = %d, want 1", len(reqs))
	}
	if names := decodeNames(t, reqs[0].body); strings.Join(names, ",") != "a,b,c" {
		t.Errorf("names = %v", names)
	}
}

func TestShutdownReturnsWithinItsDeadline(t *testing.T) {
	release := make(chan struct{})
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		select {
		case <-release:
		case <-r.Context().Done():
		}
	}))
	defer srv.Close()
	defer close(release)
	o := testOptions(srv.URL)
	o.Timeout = 30 * time.Second
	e := NewExporter(o)
	e.Emit(span("a"))

	ctx, cancel := context.WithTimeout(context.Background(), 200*time.Millisecond)
	defer cancel()
	start := time.Now()
	if err := e.Shutdown(ctx); err == nil {
		t.Error("Shutdown returned nil though the send was cut off")
	}
	if d := time.Since(start); d > 2*time.Second {
		t.Fatalf("Shutdown took %v with a 200ms deadline", d)
	}
}

func TestExporterReadsOnlyTheStartOfAResponse(t *testing.T) {
	small := `{"partialSuccess":{"rejectedSpans":"5"}}`
	// The report sits past the 1 MiB the exporter reads, so it is never seen.
	huge := `{"padding":"` + strings.Repeat("x", 2*maxResponseRead) + `","partialSuccess":{"rejectedSpans":"5"}}`
	for name, tc := range map[string]struct {
		body    string
		wantLog bool
	}{"small body is read": {small, true}, "huge body is cut at the limit": {huge, false}} {
		t.Run(name, func(t *testing.T) {
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				_, _ = io.Copy(io.Discard, r.Body)
				_, _ = io.WriteString(w, tc.body)
			}))
			defer srv.Close()
			log, buf := testLogger()
			o := testOptions(srv.URL)
			o.Log = log
			e := NewExporter(o)
			e.Emit(span("a"))
			ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
			defer cancel()
			if err := e.Shutdown(ctx); err != nil {
				t.Fatal(err)
			}
			if got := strings.Contains(buf.String(), "rejected"); got != tc.wantLog {
				t.Fatalf("rejected spans logged = %v, want %v:\n%s", got, tc.wantLog, buf.String())
			}
		})
	}
}

func TestShutdownSendsABatchRunWasCutOffFrom(t *testing.T) {
	var (
		mu        sync.Mutex
		delivered []string
		calls     int
	)
	firstSeen := make(chan struct{})
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, _ := io.ReadAll(r.Body) // the server notices a closed connection once the body is read
		mu.Lock()
		calls++
		first := calls == 1
		mu.Unlock()
		if first {
			// Hold the first request until the exporter gives up on it.
			close(firstSeen)
			<-r.Context().Done()
			return
		}
		var names []string
		_ = json.Unmarshal(body, &names)
		mu.Lock()
		delivered = append(delivered, names...)
		mu.Unlock()
	}))
	defer srv.Close()

	o := testOptions(srv.URL)
	o.Timeout = 30 * time.Second
	o.BatchSize = 2
	o.FlushEvery = time.Hour
	e := NewExporter(o)
	runDone := make(chan struct{})
	go func() { defer close(runDone); e.Run(context.Background()) }()

	e.Emit(span("a"))
	e.Emit(span("b"))
	select {
	case <-firstSeen:
	case <-time.After(5 * time.Second):
		t.Fatal("the first request never arrived")
	}
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	if err := e.Shutdown(ctx); err != nil {
		t.Fatalf("Shutdown: %v", err)
	}
	<-runDone
	mu.Lock()
	defer mu.Unlock()
	if strings.Join(delivered, ",") != "a,b" {
		t.Fatalf("delivered = %v (calls %d), want the interrupted batch a,b", delivered, calls)
	}
}

func TestEmitAfterShutdownIsDropped(t *testing.T) {
	rec := newRecorder(t)
	log, buf := testLogger()
	o := testOptions(rec.srv.URL)
	o.Log = log
	e := NewExporter(o)
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	if err := e.Shutdown(ctx); err != nil {
		t.Fatal(err)
	}
	for i := 0; i < 5; i++ {
		e.Emit(span("late"))
	}
	if err := e.Shutdown(ctx); err != nil {
		t.Fatal(err)
	}
	if got := len(rec.all()); got != 0 {
		t.Fatalf("requests = %d, want 0", got)
	}
	if buf.String() != "" {
		t.Errorf("Emit after Shutdown logged:\n%s", buf.String())
	}
}

func TestShutdownTwiceIsSafe(t *testing.T) {
	rec := newRecorder(t)
	e := NewExporter(testOptions(rec.srv.URL))
	startExporter(t, e)
	e.Emit(span("a"))
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	for i := 0; i < 2; i++ {
		if err := e.Shutdown(ctx); err != nil {
			t.Fatalf("Shutdown #%d: %v", i+1, err)
		}
	}
	if got := len(rec.all()); got != 1 {
		t.Fatalf("requests = %d, want 1", got)
	}
}

func TestExporterConcurrentEmitAndShutdownIsRaceFree(t *testing.T) {
	rec := newRecorder(t)
	o := testOptions(rec.srv.URL)
	o.QueueSize = 16
	o.BatchSize = 4
	e := NewExporter(o)
	startExporter(t, e)
	var wg sync.WaitGroup
	for g := 0; g < 8; g++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for i := 0; i < 500; i++ {
				e.Emit(span("x"))
			}
		}()
	}
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	_ = e.Shutdown(ctx)
	wg.Wait()
}

func TestExporterLogsNoHeaderValue(t *testing.T) {
	rec := newRecorder(t, 500, 502, 502, 502, 502)
	log, buf := testLogger()
	o := testOptions(rec.srv.URL)
	o.Headers = map[string]string{"Authorization": "Bearer " + testHeaderValue}
	o.FlushEvery = time.Hour
	o.BatchSize = 1
	o.Log = log
	e := NewExporter(o)
	e.retryBase = time.Millisecond
	startExporter(t, e)

	e.Emit(span("a"))
	rec.waitFor(t, 1)
	time.Sleep(100 * time.Millisecond)
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	_ = e.Shutdown(ctx)

	// Also a transport failure, whose error text contains the URL.
	bad := testOptions("http://127.0.0.1:1/v1/traces")
	bad.Headers = o.Headers
	bad.Log = log
	e2 := NewExporter(bad)
	e2.retryBase = time.Millisecond
	e2.Emit(span("a"))
	_ = e2.Shutdown(ctx)

	if buf.String() == "" {
		t.Fatal("nothing was logged, the test proves nothing")
	}
	if strings.Contains(buf.String(), testHeaderValue) {
		t.Fatalf("log holds a header value:\n%s", buf.String())
	}
}

func TestFromConfigBuildsTheResource(t *testing.T) {
	c := config.Traces{
		Enabled:     true,
		Endpoint:    "https://collector.example.test/v1/traces",
		Headers:     map[string]config.Secret{"Authorization": config.Secret(testHeaderValue)},
		Timeout:     3 * time.Second,
		Gzip:        true,
		SampleRatio: 1,
		ServiceName: "yumdrake-orchestrator",
		ResourceAttributes: map[string]string{
			"deployment.environment": "prod",
			"service.name":           "evil",
		},
	}
	e := FromConfig(c, "orchestrator", "v1.2.3", "pod-7", nil)
	if e == nil || !e.Enabled() {
		t.Fatal("FromConfig returned no exporter")
	}
	got := map[string]any{}
	var order []string
	for _, a := range e.opts.Resource.Attrs {
		got[a.Key] = a.Value
		order = append(order, a.Key)
	}
	want := map[string]any{
		"service.name":           "yumdrake-orchestrator",
		"service.version":        "v1.2.3",
		"service.instance.id":    "pod-7",
		"deployment.environment": "prod",
	}
	if len(got) != len(want) {
		t.Fatalf("attrs = %v", e.opts.Resource.Attrs)
	}
	for k, v := range want {
		if got[k] != v {
			t.Errorf("%s = %v, want %v", k, got[k], v)
		}
	}
	if strings.Join(order[:3], ",") != "service.name,service.version,service.instance.id" {
		t.Errorf("order = %v", order)
	}
	if e.opts.Headers["Authorization"] != testHeaderValue || !e.opts.Gzip || e.opts.Timeout != 3*time.Second || e.opts.Endpoint != c.Endpoint {
		t.Errorf("options not copied: %+v", e.opts)
	}

	noInstance := FromConfig(c, "orchestrator", "v1", "", nil)
	for _, a := range noInstance.opts.Resource.Attrs {
		if a.Key == "service.instance.id" {
			t.Error("empty instance id was added")
		}
	}
}
