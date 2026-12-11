//go:build integration

package app

import (
	"bytes"
	"context"
	"fmt"
	"io"
	"log/slog"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"
	valkey "github.com/valkey-io/valkey-go"

	"github.com/rcss-labs/yumdrake/internal/config"
	"github.com/rcss-labs/yumdrake/internal/db"
	"github.com/rcss-labs/yumdrake/internal/store"
	"github.com/rcss-labs/yumdrake/internal/testutil/migrateddb"
	"github.com/rcss-labs/yumdrake/internal/testutil/testdb"
	"github.com/rcss-labs/yumdrake/internal/tracing"
)

const testMetricsToken = "test-metrics-token-0123456789abcdef0123"

// runWithServers starts Run with the given extra servers and returns the main
// address and the channel of its exit code.
func runWithServers(t *testing.T, ctx context.Context, servers ...Server) (string, <-chan int) {
	t.Helper()
	valkeyAddr := os.Getenv("YUMDRAKE_TEST_VALKEY_ADDR")
	if valkeyAddr == "" {
		t.Fatal("YUMDRAKE_TEST_VALKEY_ADDR must be set for integration tests")
	}
	addr := freeAddr(t)
	svc := Service{
		Name: "test",
		Common: config.Common{
			DatabaseURL: testdb.New(t), ValkeyAddr: valkeyAddr, LogLevel: slog.LevelError,
			ShutdownTimeout: 5 * time.Second, StartupTimeout: 20 * time.Second,
		},
		Addr: addr,
		Extend: func(context.Context, *slog.Logger, *pgxpool.Pool, valkey.Client) (Extension, error) {
			return Extension{Servers: servers}, nil
		},
	}
	done := make(chan int, 1)
	go func() { done <- Run(ctx, svc, &bytes.Buffer{}) }()
	return addr, done
}

func getBody(t *testing.T, url string) string {
	t.Helper()
	deadline := time.Now().Add(15 * time.Second)
	for {
		resp, err := http.Get(url) //nolint:gosec,noctx // local test server
		if err == nil {
			defer func() { _ = resp.Body.Close() }()
			raw, _ := io.ReadAll(resp.Body)
			return string(raw)
		}
		if time.Now().After(deadline) {
			t.Fatalf("GET %s: %v", url, err)
		}
		time.Sleep(50 * time.Millisecond)
	}
}

func TestRunServesExtensionServers(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	extraAddr := freeAddr(t)
	extra := Server{Name: "metrics", Addr: extraAddr, Handler: http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		_, _ = io.WriteString(w, "extra listener")
	})}
	addr, done := runWithServers(t, ctx, extra)

	if body := getBody(t, "http://"+extraAddr+"/anything"); body != "extra listener" {
		t.Errorf("extra listener answered %q", body)
	}
	if body := getBody(t, "http://"+addr+"/healthz"); strings.Contains(body, "extra listener") {
		t.Errorf("the main listener answered with the extra handler: %q", body)
	}

	cancel()
	select {
	case code := <-done:
		if code != ExitOK {
			t.Errorf("Run = %d, want %d", code, ExitOK)
		}
	case <-time.After(15 * time.Second):
		t.Fatal("Run did not return")
	}
	for _, a := range []string{addr, extraAddr} {
		ln, err := net.Listen("tcp", a)
		if err != nil {
			t.Errorf("%s is still bound after Run returned: %v", a, err)
			continue
		}
		_ = ln.Close()
	}
}

func TestRunFailsWhenAnExtraListenerCannotBind(t *testing.T) {
	busy, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = busy.Close() }()
	extra := Server{Name: "metrics", Addr: busy.Addr().String(), Handler: okHandler()}

	addr, done := runWithServers(t, context.Background(), extra)
	select {
	case code := <-done:
		if code != ExitFailure {
			t.Errorf("Run = %d, want %d", code, ExitFailure)
		}
	case <-time.After(20 * time.Second):
		t.Fatal("Run did not return on a bind error")
	}
	ln, err := net.Listen("tcp", addr)
	if err != nil {
		t.Fatalf("the main listener is still bound: %v", err)
	}
	_ = ln.Close()
}

func TestMetricsServer(t *testing.T) {
	ctx := context.Background()
	pool, err := db.Open(ctx, migrateddb.New(t))
	if err != nil {
		t.Fatalf("Open: %v", err)
	}
	defer pool.Close()

	if _, ok := metricsServer(config.Orchestrator{MetricsAddr: ":9464"}, pool, discardLogger()); ok {
		t.Error("metricsServer returned a server without prometheus")
	}
	if _, ok := metricsServer(config.Orchestrator{Metrics: config.MetricsExport{EMF: true}, MetricsAddr: ":9464"}, pool, discardLogger()); ok {
		t.Error("metricsServer returned a server with only emf")
	}

	cfg := config.Orchestrator{Metrics: config.MetricsExport{Prometheus: true}, MetricsAddr: "127.0.0.1:9464", MetricsToken: config.Secret(testMetricsToken)}
	srv, ok := metricsServer(cfg, pool, discardLogger())
	if !ok || srv.Addr != "127.0.0.1:9464" || srv.Name == "" {
		t.Fatalf("metricsServer = %+v, %v", srv, ok)
	}
	get := func(path, auth string) (int, string) {
		req := httptest.NewRequest(http.MethodGet, path, nil)
		if auth != "" {
			req.Header.Set("Authorization", auth)
		}
		rec := httptest.NewRecorder()
		srv.Handler.ServeHTTP(rec, req)
		return rec.Code, rec.Body.String()
	}
	if code, _ := get("/metrics", ""); code != http.StatusUnauthorized {
		t.Errorf("/metrics without the token = %d, want 401", code)
	}
	if code, _ := get("/", "Bearer "+testMetricsToken); code != http.StatusNotFound {
		t.Errorf("/ = %d, want 404", code)
	}
	code, body := get("/metrics", "Bearer "+testMetricsToken)
	if code != http.StatusOK || !strings.Contains(body, "yumdrake_build_info") {
		t.Errorf("/metrics with the token = %d, body lacks yumdrake_build_info: %.200q", code, body)
	}
}

type runFixture struct {
	pool *pgxpool.Pool
	run  store.Run
}

// finishedRun inserts a succeeded run with a resolve leg, a step leg and a
// decided approval.
func finishedRun(t *testing.T) runFixture {
	t.Helper()
	ctx := context.Background()
	pool, err := db.Open(ctx, migrateddb.New(t))
	if err != nil {
		t.Fatalf("Open: %v", err)
	}
	t.Cleanup(pool.Close)
	stamp := time.Now().UnixNano()
	user, err := store.CreateLocalUser(ctx, pool, fmt.Sprintf("trace-%d@example.com", stamp), "Requester", "local", "")
	if err != nil {
		t.Fatalf("CreateLocalUser: %v", err)
	}
	folder, err := store.CreateFolder(ctx, pool, fmt.Sprintf("folder-%d", stamp))
	if err != nil {
		t.Fatalf("CreateFolder: %v", err)
	}
	source, err := store.CreateJobSource(ctx, pool, store.JobSource{FolderID: folder.ID, Repo: "acme/jobs", Branch: "main", Path: "deploy.yaml"})
	if err != nil {
		t.Fatalf("CreateJobSource: %v", err)
	}
	snapshot, err := store.ActivateSnapshot(ctx, pool, fmt.Sprintf("inv-%d", stamp), []byte(`{}`), nil, time.Now())
	if err != nil {
		t.Fatalf("ActivateSnapshot: %v", err)
	}
	run, err := store.InsertRun(ctx, pool, store.Run{
		Kind: "deploy", JobSourceID: source.ID, JobID: "deploy-api", JobSnapshot: []byte(`{"id":"deploy-api"}`),
		InventoryCommit: "inv1", JobCommit: "job1", InventorySnapshotID: snapshot.ID, LockResources: []string{"arn:svc/a"},
		Environment: "prod-eu", Label: "prod", AWSAccount: "111122223333", FolderID: folder.ID,
		Selection: []byte(`{"services":["a"]}`), State: "succeeded", ApprovalRequired: true, RequestedBy: user.ID, Via: "web",
	}, nil, nil)
	if err != nil {
		t.Fatalf("InsertRun: %v", err)
	}
	base := time.Now().Add(-time.Minute).UTC().Truncate(time.Millisecond)
	for i, kind := range []string{"resolve", "revalidate"} {
		queued, started, finished := base.Add(time.Duration(i)*time.Second), base.Add(time.Duration(i)*time.Second+100*time.Millisecond), base.Add(time.Duration(i)*time.Second+900*time.Millisecond)
		if _, err := store.InsertLeg(ctx, pool, store.Leg{RunID: run.ID, Kind: kind, State: "succeeded", Generation: int64(i + 1),
			QueuedAt: &queued, StartedAt: &started, FinishedAt: &finished}); err != nil {
			t.Fatalf("InsertLeg: %v", err)
		}
	}
	approval, err := store.RequestApproval(ctx, pool, store.Approval{RunID: run.ID, ManifestID: "m1", RequestedBy: user.ID, ExpiresAt: time.Now().Add(time.Hour)})
	if err != nil {
		t.Fatalf("RequestApproval: %v", err)
	}
	if err := store.DecideApproval(ctx, pool, approval.ID, "approved", &user.ID, "ok", time.Now()); err != nil {
		t.Fatalf("DecideApproval: %v", err)
	}
	run, err = store.GetRun(ctx, pool, run.ID)
	if err != nil {
		t.Fatalf("GetRun: %v", err)
	}
	return runFixture{pool: pool, run: run}
}

func TestTraceRunFinalEmitsTheRunSpan(t *testing.T) {
	f := finishedRun(t)
	ctx := context.Background()
	legs, err := store.LegsOfRun(ctx, f.pool, f.run.ID)
	if err != nil || len(legs) != 2 {
		t.Fatalf("LegsOfRun = %d legs, %v", len(legs), err)
	}
	approval, ok, err := store.LatestApproval(ctx, f.pool, f.run.ID)
	if err != nil || !ok {
		t.Fatalf("LatestApproval = %v, %v", ok, err)
	}
	want := tracing.RunSpan(tracing.RunSpanInput{Run: f.run, Legs: legs, Approval: &approval})

	recorder := &tracing.Recorder{}
	traceRunFinal(f.pool, recorder, discardLogger())(ctx, f.run.ID)

	spans := recorder.Spans()
	if len(spans) != 1 {
		t.Fatalf("emitted %d spans, want 1", len(spans))
	}
	if !reflect.DeepEqual(spans[0], want) {
		t.Errorf("span = %+v\nwant   %+v", spans[0], want)
	}
}

// droppingTracer records spans and says no trace is sampled.
type droppingTracer struct{ tracing.Recorder }

func (*droppingTracer) Sampled(tracing.TraceID) bool { return false }

func TestTraceRunFinalReadsOnlyTheRunForAnUnsampledTrace(t *testing.T) {
	f := finishedRun(t)
	acquires := func(tracer tracing.Tracer) int64 {
		before := f.pool.Stat().AcquireCount()
		traceRunFinal(f.pool, tracer, discardLogger())(context.Background(), f.run.ID)
		return f.pool.Stat().AcquireCount() - before
	}

	unsampled := &droppingTracer{}
	if n := acquires(unsampled); n != 1 {
		t.Errorf("an unsampled run took %d database reads, want 1 (the run)", n)
	}
	if n := len(unsampled.Spans()); n != 0 {
		t.Errorf("emitted %d spans for an unsampled run", n)
	}
	// The same run with a tracer that keeps it reads the legs and the approval too.
	if n := acquires(&tracing.Recorder{}); n < 3 {
		t.Errorf("a sampled run took %d database reads, want at least 3", n)
	}
}

func TestTraceRunFinalSurvivesAMissingRun(t *testing.T) {
	f := finishedRun(t)
	var logs bytes.Buffer
	log := slog.New(slog.NewTextHandler(&logs, nil))
	recorder := &tracing.Recorder{}

	traceRunFinal(f.pool, recorder, log)(context.Background(), f.run.ID+1000)

	if n := len(recorder.Spans()); n != 0 {
		t.Errorf("emitted %d spans for an unknown run, want none", n)
	}
	if n := strings.Count(logs.String(), "level=WARN"); n != 1 {
		t.Errorf("logged %d warnings, want 1: %q", n, logs.String())
	}
}

func TestTraceRunFinalNeverPanicsOnANilPool(t *testing.T) {
	var logs bytes.Buffer
	log := slog.New(slog.NewTextHandler(&logs, nil))
	traceRunFinal(nil, &tracing.Recorder{}, log)(context.Background(), 1)
	if !strings.Contains(logs.String(), "level=WARN") {
		t.Errorf("no warning logged: %q", logs.String())
	}
}

// /metrics is served only by the extra listener: on the main listener of the
// real orchestrator it is just another path, so it reaches the web application.
func TestMetricsAreNotServedOnTheMainListener(t *testing.T) {
	metricsAddr := freeAddr(t)
	mainAddr := freeAddr(t)
	env := map[string]string{
		"YUMDRAKE_DATABASE_URL":     migrateddb.New(t),
		"YUMDRAKE_VALKEY_ADDR":      os.Getenv("YUMDRAKE_TEST_VALKEY_ADDR"),
		"YUMDRAKE_HTTP_ADDR":        mainAddr,
		"YUMDRAKE_LOCAL_SECRET_KEY": appSecretKey,
		"YUMDRAKE_ENV":              "dev", // the keys are public, which only dev accepts
		"YUMDRAKE_PUBLIC_URL":       "http://" + mainAddr,
		"YUMDRAKE_MIGRATE_ON_START": "false",
		"YUMDRAKE_LOG_LEVEL":        "error",
		"YUMDRAKE_METRICS":          "prometheus",
		"YUMDRAKE_METRICS_ADDR":     metricsAddr,
		"YUMDRAKE_METRICS_TOKEN":    testMetricsToken,

		"YUMDRAKE_LOCAL_SHARED_SECRET_KEY": config.DemoSharedSecretKey,
		"YUMDRAKE_LOCAL_DEPLOY_PUBLIC_KEY": config.DemoDeployPublicKey,
	}
	cfg, err := config.LoadOrchestrator(func(k string) string { return env[k] })
	if err != nil {
		t.Fatalf("LoadOrchestrator: %v", err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	exited := make(chan int, 1)
	go func() { exited <- Run(ctx, NewOrchestratorService(cfg), io.Discard) }()
	defer func() {
		cancel()
		select {
		case <-exited:
		case <-time.After(30 * time.Second):
			t.Error("orchestrator did not stop within 30s")
		}
	}()

	// The extra listener answers with the exposition once the service is up.
	req, err := http.NewRequest(http.MethodGet, "http://"+metricsAddr+"/metrics", nil) //nolint:noctx // local test server
	if err != nil {
		t.Fatal(err)
	}
	req.Header.Set("Authorization", "Bearer "+testMetricsToken)
	deadline := time.Now().Add(20 * time.Second)
	for {
		resp, err := http.DefaultClient.Do(req) //nolint:gosec // local test server
		if err == nil {
			raw, _ := io.ReadAll(resp.Body)
			_ = resp.Body.Close()
			if resp.StatusCode == http.StatusOK && strings.Contains(string(raw), "yumdrake_build_info") {
				break
			}
		}
		if time.Now().After(deadline) {
			t.Fatalf("the metrics listener never served the exposition (last error %v)", err)
		}
		time.Sleep(50 * time.Millisecond)
	}

	main, err := http.NewRequest(http.MethodGet, "http://"+mainAddr+"/metrics", nil) //nolint:noctx // local test server
	if err != nil {
		t.Fatal(err)
	}
	main.Header.Set("Authorization", "Bearer "+testMetricsToken)
	resp, err := http.DefaultClient.Do(main) //nolint:gosec // local test server
	if err != nil {
		t.Fatalf("GET /metrics on the main listener: %v", err)
	}
	defer func() { _ = resp.Body.Close() }()
	raw, _ := io.ReadAll(resp.Body)
	if strings.Contains(string(raw), "yumdrake_") && strings.Contains(string(raw), "# TYPE") {
		t.Errorf("the main listener served an exposition: %.200s", raw)
	}
}
