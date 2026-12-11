package app

import (
	"bytes"
	"context"
	"errors"
	"io"
	"log/slog"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/rcss-labs/yumdrake/internal/config"
	"github.com/rcss-labs/yumdrake/internal/health"
	"github.com/rcss-labs/yumdrake/internal/metrics"
)

func discardLogger() *slog.Logger {
	return slog.New(slog.NewTextHandler(io.Discard, nil))
}

// freeAddr returns a 127.0.0.1 address whose port was free a moment ago.
func freeAddr(t *testing.T) string {
	t.Helper()
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatalf("reserve port: %v", err)
	}
	defer func() { _ = ln.Close() }()
	return ln.Addr().String()
}

// startServe runs Serve in a goroutine and returns the channel of its result.
func startServe(ctx context.Context, timeout time.Duration, servers ...*http.Server) <-chan error {
	done := make(chan error, 1)
	go func() { done <- Serve(ctx, discardLogger(), timeout, servers...) }()
	return done
}

// waitListening polls until addr accepts connections.
func waitListening(t *testing.T, addr string) {
	t.Helper()
	deadline := time.Now().Add(3 * time.Second)
	for time.Now().Before(deadline) {
		conn, err := net.DialTimeout("tcp", addr, 100*time.Millisecond)
		if err == nil {
			_ = conn.Close()
			return
		}
		time.Sleep(10 * time.Millisecond)
	}
	t.Fatalf("nothing listening on %s", addr)
}

func testServer(addr string, handler http.Handler) *http.Server {
	return &http.Server{Addr: addr, Handler: handler, ReadHeaderTimeout: 5 * time.Second}
}

func okHandler() http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(http.StatusOK) })
}

func TestServeReturnsNilOnCancel(t *testing.T) {
	addr := freeAddr(t)
	ctx, cancel := context.WithCancel(context.Background())
	done := startServe(ctx, 2*time.Second, testServer(addr, okHandler()))
	waitListening(t, addr)

	cancel()
	select {
	case err := <-done:
		if err != nil {
			t.Fatalf("Serve() = %v, want nil", err)
		}
	case <-time.After(3 * time.Second):
		t.Fatal("Serve did not return after cancel")
	}
}

func TestServeLetsInFlightRequestFinish(t *testing.T) {
	addr := freeAddr(t)
	handler := http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		time.Sleep(300 * time.Millisecond)
		w.WriteHeader(http.StatusOK)
	})
	ctx, cancel := context.WithCancel(context.Background())
	done := startServe(ctx, 3*time.Second, testServer(addr, handler))
	waitListening(t, addr)

	status := make(chan int, 1)
	go func() {
		resp, err := http.Get("http://" + addr + "/")
		if err != nil {
			status <- -1
			return
		}
		_ = resp.Body.Close()
		status <- resp.StatusCode
	}()
	time.Sleep(50 * time.Millisecond)
	cancel()

	if got := <-status; got != http.StatusOK {
		t.Errorf("in-flight request status = %d, want 200", got)
	}
	select {
	case err := <-done:
		if err != nil {
			t.Fatalf("Serve() = %v, want nil", err)
		}
	case <-time.After(3 * time.Second):
		t.Fatal("Serve did not return")
	}
}

func TestServeReportsListenError(t *testing.T) {
	addr := freeAddr(t)
	done := startServe(context.Background(), time.Second,
		testServer(addr, okHandler()),
		testServer(addr, okHandler()),
	)
	select {
	case err := <-done:
		if err == nil {
			t.Fatal("Serve() = nil, want a listen error")
		}
	case <-time.After(3 * time.Second):
		t.Fatal("Serve hung on a listen error")
	}
}

func TestServeErrorsWhenShutdownExceedsTimeout(t *testing.T) {
	addr := freeAddr(t)
	handler := http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		time.Sleep(2 * time.Second)
		w.WriteHeader(http.StatusOK)
	})
	ctx, cancel := context.WithCancel(context.Background())
	done := startServe(ctx, 100*time.Millisecond, testServer(addr, handler))
	waitListening(t, addr)

	go func() {
		resp, err := http.Get("http://" + addr + "/")
		if err == nil {
			_ = resp.Body.Close()
		}
	}()
	time.Sleep(50 * time.Millisecond)
	started := time.Now()
	cancel()

	select {
	case err := <-done:
		if err == nil {
			t.Fatal("Serve() = nil, want a shutdown timeout error")
		}
		if elapsed := time.Since(started); elapsed > time.Second {
			t.Errorf("Serve took %v to give up, want about 100ms", elapsed)
		}
	case <-time.After(3 * time.Second):
		t.Fatal("Serve did not return")
	}
}

// TestPostgresCheckFailureNeverLeaksPassword covers the readiness path: the
// health handler logs check errors verbatim, so the check must scrub the
// password from the driver's message. The fake ping returns an error whose text
// contains the password and the full URL, so a plain %w would fail this test.
func TestPostgresCheckFailureNeverLeaksPassword(t *testing.T) {
	const password = "s3cr3t-pw-xyz"
	databaseURL := "postgres://u:" + password + "@127.0.0.1:1/d"
	ping := func(context.Context) error {
		return errors.New("failed to connect to " + databaseURL + " with password=" + password + ": connection refused")
	}

	var logs bytes.Buffer
	handler := health.Handler([]health.Check{postgresCheck(ping, databaseURL)},
		health.WithLogger(slog.New(slog.NewJSONHandler(&logs, nil))))
	rec := httptest.NewRecorder()
	handler.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/readyz", nil))

	if rec.Code != http.StatusServiceUnavailable {
		t.Fatalf("/readyz status = %d, want 503", rec.Code)
	}
	if !strings.Contains(logs.String(), "readiness check failed") || !strings.Contains(logs.String(), "connection refused") {
		t.Fatalf("expected the failure and the driver reason to be logged, got %q", logs.String())
	}
	if strings.Contains(logs.String(), password) || strings.Contains(rec.Body.String(), password) {
		t.Errorf("password leaked: logs=%q body=%q", logs.String(), rec.Body.String())
	}
}

func TestNewHTTPServerSetsTimeouts(t *testing.T) {
	handler := okHandler()
	srv := newHTTPServer("127.0.0.1:0", handler)
	if srv.Addr != "127.0.0.1:0" || srv.Handler == nil {
		t.Errorf("addr/handler not carried over: %q %v", srv.Addr, srv.Handler)
	}
	if srv.ReadHeaderTimeout != 5*time.Second {
		t.Errorf("ReadHeaderTimeout = %v, want 5s", srv.ReadHeaderTimeout)
	}
	if srv.ReadTimeout != 30*time.Second {
		t.Errorf("ReadTimeout = %v, want 30s", srv.ReadTimeout)
	}
	if srv.IdleTimeout != 120*time.Second {
		t.Errorf("IdleTimeout = %v, want 120s", srv.IdleTimeout)
	}
	if srv.WriteTimeout != 0 {
		t.Errorf("WriteTimeout = %v, want 0 (Server-Sent Events must not be cut off)", srv.WriteTimeout)
	}
}

func TestShutdownContextFirstSignalCancelsSecondForcesExit(t *testing.T) {
	signals := make(chan os.Signal, 2)
	exitCodes := make(chan int, 1)
	ctx, stop := ShutdownContext(context.Background(), signals, func(code int) { exitCodes <- code })
	defer stop()

	signals <- os.Interrupt
	select {
	case <-ctx.Done():
	case <-time.After(2 * time.Second):
		t.Fatal("context not cancelled by the first signal")
	}
	select {
	case code := <-exitCodes:
		t.Fatalf("exit(%d) called after only one signal", code)
	case <-time.After(100 * time.Millisecond):
	}

	signals <- os.Interrupt
	select {
	case code := <-exitCodes:
		if code != ExitForced {
			t.Errorf("exit code = %d, want %d", code, ExitForced)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("second signal did not force an exit")
	}
}

func TestShutdownContextStopReleasesWatcherWithoutExiting(t *testing.T) {
	signals := make(chan os.Signal, 2)
	exitCodes := make(chan int, 1)
	ctx, stop := ShutdownContext(context.Background(), signals, func(code int) { exitCodes <- code })

	signals <- os.Interrupt
	<-ctx.Done()
	stop()
	signals <- os.Interrupt
	select {
	case code := <-exitCodes:
		t.Fatalf("exit(%d) called after stop", code)
	case <-time.After(100 * time.Millisecond):
	}
}

// /metrics is served only by the extra listener: on the main handler it is just
// another path, so it reaches the web application.
func TestMetricsAreNotServedOnTheMainHandler(t *testing.T) {
	web := http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { _, _ = io.WriteString(w, "web application") })
	handler := serviceHandler(okHandler(), Extension{Handlers: map[string]http.Handler{"/api/v1/": okHandler()}}, web)
	rec := httptest.NewRecorder()
	handler.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/metrics", nil))
	if body := rec.Body.String(); body != "web application" {
		t.Errorf("GET /metrics on the main handler = %q, want the web application", body)
	}
	if strings.Contains(rec.Body.String(), "yumdrake_") {
		t.Error("the main handler served an exposition")
	}
}

func TestOnRunFinalKeepsTheWorkspaceCleanup(t *testing.T) {
	var calls []string
	cleanup := func(context.Context, int64) { calls = append(calls, "cleanup") }
	trace := func(context.Context, int64) { calls = append(calls, "trace") }

	chainRunFinal(trace, cleanup)(context.Background(), 1)
	if got := strings.Join(calls, ","); got != "trace,cleanup" {
		t.Errorf("with tracing on, calls = %q, want the span before the (slow) cleanup", got)
	}

	// The cleanup is not skipped when the span step panics.
	calls = nil
	panicking := func(context.Context, int64) { calls = append(calls, "trace"); panic("span step failed") }
	func() {
		defer func() { _ = recover() }()
		chainRunFinal(panicking, cleanup)(context.Background(), 1)
	}()
	if got := strings.Join(calls, ","); got != "trace,cleanup" {
		t.Errorf("when the span step panics, calls = %q, want the cleanup to still run", got)
	}

	calls = nil
	chainRunFinal(nil, cleanup)(context.Background(), 1)
	if got := strings.Join(calls, ","); got != "cleanup" {
		t.Errorf("with tracing off, calls = %q, want cleanup only", got)
	}

	calls = nil
	chainRunFinal(trace, nil)(context.Background(), 1)
	if got := strings.Join(calls, ","); got != "trace" {
		t.Errorf("without a workspace, calls = %q, want trace only", got)
	}

	if chainRunFinal(nil, nil) != nil {
		t.Error("with neither hook the engine must get nil (no goroutine per run)")
	}
}

func TestNewTracerIsNoopWhenOff(t *testing.T) {
	tracer, loops, shutdown := NewTracer(config.Traces{}, "svc", "id", discardLogger())
	if tracer.Enabled() || len(loops) != 0 {
		t.Errorf("off: Enabled=%v loops=%d, want a Noop and no loops", tracer.Enabled(), len(loops))
	}
	shutdown(context.Background()) // must be safe
}

func TestNewTracerStartsAnExporterWhenOn(t *testing.T) {
	var logs bytes.Buffer
	log := slog.New(slog.NewTextHandler(&logs, nil))
	traces := config.Traces{Enabled: true, Endpoint: "https://collector.example.com:4318/v1/traces?token=hunter2", SampleRatio: 0.5,
		ServiceName: "svc", Timeout: time.Second}
	tracer, loops, shutdown := NewTracer(traces, "svc", "id", log)
	if !tracer.Enabled() || len(loops) != 1 {
		t.Fatalf("on: Enabled=%v loops=%d, want an exporter and one loop", tracer.Enabled(), len(loops))
	}
	shutdown(context.Background())
	out := logs.String()
	if !strings.Contains(out, "collector.example.com:4318") || !strings.Contains(out, "https") {
		t.Errorf("log line lacks scheme and host: %q", out)
	}
	if strings.Contains(out, "hunter2") || strings.Contains(out, "/v1/traces") {
		t.Errorf("log line leaks more than scheme and host: %q", out)
	}
}

func TestMetricsHandlerServesOnlyTheMetricsPath(t *testing.T) {
	collect := func(context.Context) ([]metrics.Family, error) {
		return []metrics.Family{{Name: "yumdrake_build_info", Help: "h", Kind: metrics.PromGauge,
			Series: []metrics.Series{{Labels: []metrics.Label{{Name: "version", Value: "test"}}, Value: 1}}}}, nil
	}
	handler := newMetricsHandler(collect, "test-metrics-token-0123456789abcdef0123", discardLogger())
	get := func(path, auth string) *httptest.ResponseRecorder {
		req := httptest.NewRequest(http.MethodGet, path, nil)
		if auth != "" {
			req.Header.Set("Authorization", auth)
		}
		rec := httptest.NewRecorder()
		handler.ServeHTTP(rec, req)
		return rec
	}
	const bearer = "Bearer test-metrics-token-0123456789abcdef0123"
	if rec := get("/metrics", bearer); rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), "yumdrake_build_info") {
		t.Errorf("/metrics = %d %q, want 200 with yumdrake_build_info", rec.Code, rec.Body.String())
	}
	if rec := get("/metrics", ""); rec.Code != http.StatusUnauthorized {
		t.Errorf("/metrics without a token = %d, want 401", rec.Code)
	}
	for _, path := range []string{"/", "/healthz", "/api/v1/runs", "/metrics/", "/metrics/x"} {
		if rec := get(path, bearer); rec.Code != http.StatusNotFound {
			t.Errorf("%s = %d, want 404", path, rec.Code)
		}
	}
}

// Shutdown waits for a run-final hook that is still building its span, but only
// until the deadline.
func TestRunFinalsInFlightWaitsForRunningHooks(t *testing.T) {
	finals := &runFinalsInFlight{}
	release := make(chan struct{})
	started := make(chan struct{})
	hook := finals.track(func(context.Context, int64) { close(started); <-release })
	go hook(context.Background(), 1)
	<-started

	short, cancel := context.WithTimeout(context.Background(), 100*time.Millisecond)
	defer cancel()
	begun := time.Now()
	finals.wait(short)
	if time.Since(begun) < 90*time.Millisecond {
		t.Error("wait returned while a hook was running")
	}

	close(release)
	long, cancelLong := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancelLong()
	begun = time.Now()
	finals.wait(long)
	if time.Since(begun) > time.Second {
		t.Error("wait did not return once the hook finished")
	}
	if finals.track(nil) != nil {
		t.Error("track(nil) must stay nil")
	}
}
