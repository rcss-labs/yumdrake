//go:build e2e

package e2e

// End-to-end proof of the metrics and trace export. A real orchestrator serves
// /metrics on its extra listener and sends its run spans to a fake OTLP/HTTP
// receiver (httptest); the test runners send their leg spans to the same
// receiver through a tracing.Exporter. Nothing leaves localhost.

import (
	"compress/gzip"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/rcss-labs/yumdrake/internal/store"
	"github.com/rcss-labs/yumdrake/internal/tracing"
	"github.com/rcss-labs/yumdrake/test/e2e/fakegithub"
)

// metricsToken is an obvious fake with the 32 characters the setting needs.
const metricsToken = "test-metrics-token-0123456789abcdef0123"

// ---- /metrics ----

// scrape sends GET /metrics to addr with the bearer token (none when empty).
func scrape(t *testing.T, addr, token string) (status int, body string) {
	t.Helper()
	req, err := http.NewRequestWithContext(context.Background(), http.MethodGet, "http://"+addr+"/metrics", nil)
	if err != nil {
		t.Fatalf("build the scrape request: %v", err)
	}
	if token != "" {
		req.Header.Set("Authorization", "Bearer "+token)
	}
	resp, err := (&http.Client{Timeout: 10 * time.Second}).Do(req)
	if err != nil {
		return 0, ""
	}
	defer func() { _ = resp.Body.Close() }()
	raw, _ := io.ReadAll(resp.Body)
	return resp.StatusCode, string(raw)
}

// hasLine reports whether the exposition holds exactly this line.
func hasLine(body, line string) bool {
	return slices.Contains(strings.Split(body, "\n"), line)
}

// linesWithPrefix returns the lines that start with prefix, in order.
func linesWithPrefix(body, prefix string) []string {
	var out []string
	for _, l := range strings.Split(body, "\n") {
		if strings.HasPrefix(l, prefix) {
			out = append(out, l)
		}
	}
	return out
}

// waitForMetricsListener waits until the token-guarded listener answers 200.
func waitForMetricsListener(t *testing.T, addr string) {
	t.Helper()
	eventually(t, 30*time.Second, "the metrics listener to answer", func() bool {
		status, _ := scrape(t, addr, metricsToken)
		return status == http.StatusOK
	})
}

func metricsEnv(addr string) map[string]string {
	return map[string]string{
		"YUMDRAKE_METRICS":       "prometheus",
		"YUMDRAKE_METRICS_ADDR":  addr,
		"YUMDRAKE_METRICS_TOKEN": metricsToken,
	}
}

const finishedLine = `yumdrake_runs_finished_total{kind="deploy",state="succeeded",environment="env-a"} 1`

func TestObservabilityMetricsEndToEnd(t *testing.T) {
	addr := freeAddr(t)
	s := startEngine(t, engineOpts{runners: 1, orchestratorEnv: metricsEnv(addr)})
	waitForMetricsListener(t, addr)
	// The in-process test runner has no registry loop, so it writes the row
	// cmd/runner's registry would: one runner seen just now.
	now := time.Now()
	if err := store.UpsertRunner(context.Background(), s.pool, store.RunnerInfo{
		ID: "runner-a", Version: "e2e", Concurrency: 8, StartedAt: now, LastSeenAt: now,
	}); err != nil {
		t.Fatalf("register the runner: %v", err)
	}

	if status, _ := scrape(t, addr, ""); status != http.StatusUnauthorized {
		t.Errorf("scrape without a token: status %d, want 401", status)
	}
	if status, _ := scrape(t, addr, metricsToken+"x"); status != http.StatusUnauthorized {
		t.Errorf("scrape with a wrong token: status %d, want 401", status)
	}

	// The exposition is not served on the API port, with or without a token.
	req, err := http.NewRequestWithContext(context.Background(), http.MethodGet, s.api.base+"/metrics", nil)
	if err != nil {
		t.Fatal(err)
	}
	req.Header.Set("Authorization", "Bearer "+metricsToken)
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatalf("GET /metrics on the API port: %v", err)
	}
	apiBody, _ := io.ReadAll(resp.Body)
	_ = resp.Body.Close()
	if strings.Contains(string(apiBody), "# TYPE yumdrake_") || strings.Contains(string(apiBody), "yumdrake_build_info") {
		t.Errorf("the API port served the exposition (status %d)", resp.StatusCode)
	}

	// Before any run: the families are there and no run has finished.
	status, before := scrape(t, addr, metricsToken)
	if status != http.StatusOK {
		t.Fatalf("scrape with the token: status %d, want 200", status)
	}
	for _, family := range []string{
		"yumdrake_build_info", "yumdrake_legs", "yumdrake_runs", "yumdrake_runners_active",
		"yumdrake_run_duration_seconds",
	} {
		if !strings.Contains(before, "# TYPE "+family+" ") {
			t.Errorf("the exposition has no family %s", family)
		}
	}
	if hasLine(before, finishedLine) {
		t.Errorf("a run is counted as finished before any run was made:\n%s", before)
	}

	id := s.createRun("env-a", selection("v1.0.0", "m1", "m2"), true)
	s.waitRun(id, "succeeded")

	// The body is cached for 10 s, so the first scrape may still be the old one.
	var after string
	eventually(t, 30*time.Second, "the finished run to show in /metrics", func() bool {
		_, after = scrape(t, addr, metricsToken)
		return hasLine(after, finishedLine)
	})
	for _, want := range []string{
		`yumdrake_run_duration_seconds_count{kind="deploy"} 1`,
		`yumdrake_runners_active 1`,
		`yumdrake_legs{state="queued"} 0`,
	} {
		if !hasLine(after, want) {
			t.Errorf("the exposition lacks the line %q:\n%s", want, after)
		}
	}
}

func TestObservabilityTwoReplicasReportTheSameCounters(t *testing.T) {
	addrA, addrB := freeAddr(t), freeAddr(t)
	s := startEngine(t, engineOpts{runners: 1, orchestratorEnv: metricsEnv(addrA)})

	// A second replica on the same database and Valkey, with its own listener.
	gh := fakegithub.New(githubToken)
	t.Cleanup(gh.Close)
	if err := gh.LoadDir(repo, engineCommit, writeEngineFixture(t, "service", false)); err != nil {
		t.Fatalf("load fixture: %v", err)
	}
	gh.SetHead(repo, branch, engineCommit)
	startEngineOrchestrator(t, s.databaseURL, s.keyPrefix, os.Getenv("YUMDRAKE_TEST_VALKEY_ADDR"), gh.URL(), false, metricsEnv(addrB))
	waitForMetricsListener(t, addrA)
	waitForMetricsListener(t, addrB)

	// No scrape yet, so neither listener holds an older body once the run ends.
	id := s.createRun("env-a", selection("v1.0.0", "m1", "m2"), true)
	s.waitRun(id, "succeeded")

	counters := func(addr string) string {
		_, body := scrape(t, addr, metricsToken)
		return body
	}
	var bodyA, bodyB string
	eventually(t, 30*time.Second, "both replicas to count the finished run", func() bool {
		bodyA, bodyB = counters(addrA), counters(addrB)
		return hasLine(bodyA, finishedLine) && hasLine(bodyB, finishedLine)
	})
	for _, prefix := range []string{"yumdrake_runs_finished_total", "yumdrake_run_duration_seconds"} {
		a, b := linesWithPrefix(bodyA, prefix), linesWithPrefix(bodyB, prefix)
		if len(a) == 0 || !slices.Equal(a, b) {
			t.Errorf("the replicas disagree on %s:\nA: %v\nB: %v", prefix, a, b)
		}
	}
}

// ---- traces ----

// receivedSpan is one span a fake OTLP receiver decoded.
type receivedSpan struct {
	Name     string
	TraceID  string
	SpanID   string
	ParentID string
	Links    []receivedLink
	Attrs    map[string]string // every value as text
}

type receivedLink struct{ TraceID, SpanID string }

// otlpReceiver is a fake OTLP/HTTP collector: it keeps every span it decodes
// and counts every request.
type otlpReceiver struct {
	srv *httptest.Server

	mu       sync.Mutex
	requests int
	spans    []receivedSpan
	resource []string // every resource attribute value
}

func newOTLPReceiver(t *testing.T) *otlpReceiver {
	t.Helper()
	r := &otlpReceiver{}
	r.srv = httptest.NewServer(http.HandlerFunc(r.serve))
	t.Cleanup(r.srv.Close)
	return r
}

func (r *otlpReceiver) serve(w http.ResponseWriter, req *http.Request) {
	r.mu.Lock()
	r.requests++
	r.mu.Unlock()
	var in io.Reader = req.Body
	if req.Header.Get("Content-Encoding") == "gzip" {
		zr, err := gzip.NewReader(req.Body)
		if err != nil {
			http.Error(w, "bad gzip", http.StatusBadRequest)
			return
		}
		in = zr
	}
	raw, _ := io.ReadAll(in)
	var export struct {
		ResourceSpans []struct {
			Resource struct {
				Attributes []otlpKeyValue `json:"attributes"`
			} `json:"resource"`
			ScopeSpans []struct {
				Spans []struct {
					TraceID      string         `json:"traceId"`
					SpanID       string         `json:"spanId"`
					ParentSpanID string         `json:"parentSpanId"`
					Name         string         `json:"name"`
					Attributes   []otlpKeyValue `json:"attributes"`
					Links        []struct {
						TraceID string `json:"traceId"`
						SpanID  string `json:"spanId"`
					} `json:"links"`
				} `json:"spans"`
			} `json:"scopeSpans"`
		} `json:"resourceSpans"`
	}
	if err := json.Unmarshal(raw, &export); err != nil {
		http.Error(w, "bad json", http.StatusBadRequest)
		return
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	for _, rs := range export.ResourceSpans {
		for _, kv := range rs.Resource.Attributes {
			r.resource = append(r.resource, kv.text())
		}
		for _, ss := range rs.ScopeSpans {
			for _, s := range ss.Spans {
				got := receivedSpan{Name: s.Name, TraceID: s.TraceID, SpanID: s.SpanID, ParentID: s.ParentSpanID, Attrs: map[string]string{}}
				for _, kv := range s.Attributes {
					got.Attrs[kv.Key] = kv.text()
				}
				for _, l := range s.Links {
					got.Links = append(got.Links, receivedLink{TraceID: l.TraceID, SpanID: l.SpanID})
				}
				r.spans = append(r.spans, got)
			}
		}
	}
	w.Header().Set("Content-Type", "application/json")
	_, _ = w.Write([]byte("{}"))
}

type otlpKeyValue struct {
	Key   string `json:"key"`
	Value struct {
		StringValue *string `json:"stringValue"`
		IntValue    *string `json:"intValue"`
		BoolValue   *bool   `json:"boolValue"`
	} `json:"value"`
}

func (kv otlpKeyValue) text() string {
	switch {
	case kv.Value.StringValue != nil:
		return *kv.Value.StringValue
	case kv.Value.IntValue != nil:
		return *kv.Value.IntValue
	case kv.Value.BoolValue != nil:
		return fmt.Sprint(*kv.Value.BoolValue)
	}
	return ""
}

func (r *otlpReceiver) requestCount() int {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.requests
}

func (r *otlpReceiver) snapshot() []receivedSpan {
	r.mu.Lock()
	defer r.mu.Unlock()
	return append([]receivedSpan(nil), r.spans...)
}

// testRunnerTracer builds the exporter the test runners send their leg spans
// with, pointed at the receiver and flushing every 100 ms. It is stopped (and
// flushed) after the engine stops, because cleanups run last-in first-out.
func testRunnerTracer(t *testing.T, receiver *otlpReceiver) tracing.Tracer {
	t.Helper()
	exporter := tracing.NewExporter(tracing.Options{
		Endpoint:    receiver.srv.URL + "/v1/traces",
		SampleRatio: 1,
		FlushEvery:  100 * time.Millisecond,
		Resource:    tracing.Resource{Attrs: []tracing.Attr{{Key: "service.name", Value: "yumdrake-runner"}}},
	})
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() {
		defer close(done)
		exporter.Run(ctx)
	}()
	t.Cleanup(func() {
		cancel()
		<-done
		stop, release := context.WithTimeout(context.Background(), 5*time.Second)
		defer release()
		_ = exporter.Shutdown(stop)
	})
	return exporter
}

// lastHex16 is the low eight bytes of a trace id, which both traces of a run share.
func lastHex16(traceID string) string {
	if len(traceID) < 16 {
		return traceID
	}
	return traceID[len(traceID)-16:]
}

func TestObservabilityTracesEndToEnd(t *testing.T) {
	const sentinel = "v7.7.7-sentinel"
	receiver := newOTLPReceiver(t)
	s := startEngine(t, engineOpts{
		runners:      1,
		runnerTracer: testRunnerTracer(t, receiver),
		orchestratorEnv: map[string]string{
			"YUMDRAKE_TRACES":             "otlp",
			"OTEL_EXPORTER_OTLP_ENDPOINT": receiver.srv.URL,
		},
	})
	id := s.createRun("env-a", selection(sentinel, "m1", "m2"), true)
	done := s.waitRun(id, "succeeded")

	// The orchestrator flushes every 5 s, the runner every 100 ms.
	var spans []receivedSpan
	eventually(t, 30*time.Second, "the run span and every leg span to arrive", func() bool {
		spans = receiver.snapshot()
		runSpans, legSpans := 0, 0
		for _, sp := range spans {
			switch {
			case sp.Name == "yumdrake.run":
				runSpans++
			case strings.HasPrefix(sp.Name, "yumdrake.leg "):
				legSpans++
			}
		}
		return runSpans >= 1 && legSpans >= len(done.Legs)
	})
	// Longer than the orchestrator's 5 s flush: a late duplicate run span would
	// arrive within it.
	holdsFor(t, 7*time.Second, "exactly one yumdrake.run span", func() bool {
		n := 0
		for _, sp := range receiver.snapshot() {
			if sp.Name == "yumdrake.run" {
				n++
			}
		}
		return n == 1
	})
	spans = receiver.snapshot()

	var runSpan receivedSpan
	runSpans := 0
	for _, sp := range spans {
		if sp.Name == "yumdrake.run" {
			runSpan = sp
			runSpans++
		}
	}
	if runSpans != 1 {
		t.Fatalf("%d yumdrake.run spans arrived, want exactly 1", runSpans)
	}
	if got := runSpan.Attrs[tracing.AttrRunID]; got != fmt.Sprint(id) {
		t.Errorf("the run span is for run %q, want %d", got, id)
	}
	if runSpan.ParentID != "" {
		t.Errorf("the run span has parent %q, want none", runSpan.ParentID)
	}

	var children, resolves []receivedSpan
	for _, sp := range spans {
		if !strings.HasPrefix(sp.Name, "yumdrake.leg ") {
			continue
		}
		if sp.Attrs[tracing.AttrLegKind] == "resolve" {
			resolves = append(resolves, sp)
		} else {
			children = append(children, sp)
		}
	}
	// Every step and revalidate leg is in the execution trace under the run span.
	wantChildren := 0
	for _, l := range done.Legs {
		if l.Kind != "resolve" {
			wantChildren++
		}
	}
	if len(children) != wantChildren || wantChildren < 2 {
		t.Errorf("%d step and revalidate leg spans arrived, want %d", len(children), wantChildren)
	}
	for _, sp := range children {
		if sp.TraceID != runSpan.TraceID || sp.ParentID != runSpan.SpanID {
			t.Errorf("leg span %q (%s) is in trace %s under parent %q, want trace %s under the run span %s",
				sp.Name, sp.Attrs[tracing.AttrLegKind], sp.TraceID, sp.ParentID, runSpan.TraceID, runSpan.SpanID)
		}
	}
	// The resolve leg is a root of the plan trace, and the run span links to it.
	if len(resolves) == 0 {
		t.Fatal("no resolve leg span arrived")
	}
	linked := false
	for _, sp := range resolves {
		if sp.TraceID == runSpan.TraceID {
			t.Errorf("the resolve leg span is in the execution trace %s, want the plan trace", sp.TraceID)
		}
		if sp.ParentID != "" {
			t.Errorf("the resolve leg span has parent %q, want none", sp.ParentID)
		}
		if lastHex16(sp.TraceID) != lastHex16(runSpan.TraceID) {
			t.Errorf("plan trace %s and execution trace %s do not share their last 16 hex digits", sp.TraceID, runSpan.TraceID)
		}
		for _, link := range runSpan.Links {
			if link.TraceID == sp.TraceID && link.SpanID == sp.SpanID {
				linked = true
			}
		}
	}
	if !linked {
		t.Errorf("the run span's links %v do not point at a resolve leg span", runSpan.Links)
	}

	// Only allow-listed keys, and the version text only under yumdrake.version.
	allowed := map[string]bool{}
	for _, key := range tracing.AttributeKeys {
		allowed[key] = true
	}
	sawVersion := false
	for _, sp := range spans {
		if strings.Contains(sp.Name, sentinel) {
			t.Errorf("span name %q carries the version text", sp.Name)
		}
		for key, value := range sp.Attrs {
			if !allowed[key] {
				t.Errorf("span %q carries the attribute %q, which is not in tracing.AttributeKeys", sp.Name, key)
			}
			if strings.Contains(value, sentinel) {
				if key != tracing.AttrVersion {
					t.Errorf("span %q carries the version text in %q", sp.Name, key)
				}
				sawVersion = true
			}
		}
	}
	if !sawVersion {
		t.Errorf("no span carries the version %q in %s", sentinel, tracing.AttrVersion)
	}
	receiver.mu.Lock()
	defer receiver.mu.Unlock()
	for _, value := range receiver.resource {
		if strings.Contains(value, sentinel) {
			t.Errorf("a resource attribute carries the version text: %q", value)
		}
	}
}

func TestObservabilityOffSendsAndListensOnNothing(t *testing.T) {
	// Metrics off listens on the default address of /metrics; skip when another
	// program on this machine already holds that port.
	probe, err := net.Listen("tcp", "127.0.0.1:9464")
	if err != nil {
		t.Skipf("127.0.0.1:9464 is in use, so a missing listener cannot be shown: %v", err)
	}
	_ = probe.Close()

	receiver := newOTLPReceiver(t)
	s := startEngine(t, engineOpts{
		runners: 1,
		orchestratorEnv: map[string]string{
			// The endpoint is set, but YUMDRAKE_TRACES is not.
			"OTEL_EXPORTER_OTLP_ENDPOINT": receiver.srv.URL,
		},
	})
	id := s.createRun("env-a", selection("v1.0.0", "m1", "m2"), true)
	s.waitRun(id, "succeeded")

	// Longer than the exporters' 5 s flush, so a queued span would have gone out.
	holdsFor(t, 7*time.Second, "no OTLP request, no listener on :9464", func() bool {
		if conn, err := net.DialTimeout("tcp", "127.0.0.1:9464", time.Second); err == nil {
			_ = conn.Close()
			return false
		}
		return receiver.requestCount() == 0
	})
	if n := len(receiver.snapshot()); n != 0 {
		t.Errorf("the receiver decoded %d spans, want none", n)
	}
}
