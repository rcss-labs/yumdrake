//go:build e2e && ha

package e2e

// The high-availability chaos test. It starts two orchestrators behind a small
// load balancer and three runners as real processes (the binaries cmd/orchestrator
// and cmd/runner, built by the test), runs jobs on the dev fake steps against a
// fresh database, kills each kind of process with SIGKILL while a run is in
// flight and checks that the runs end in the right state, that no change is
// made twice and that recovery stays within the lease plus a margin.
//
// The fake steps of all three runners share one world directory, so a change a
// killed runner made is visible to the runner that takes its leg over and the
// test can count every change across processes.

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httputil"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"syscall"
	"testing"
	"time"

	"github.com/rcss-labs/yumdrake/internal/config"
	"github.com/rcss-labs/yumdrake/internal/steps/fake"
	"github.com/rcss-labs/yumdrake/internal/store"
	"github.com/rcss-labs/yumdrake/internal/testutil/awsseed"
	"github.com/rcss-labs/yumdrake/internal/testutil/testdb"
	"github.com/rcss-labs/yumdrake/test/e2e/fakegithub"

	"github.com/rcss-labs/yumdrake/internal/db"
)

const (
	haLease     = 4 * time.Second
	haHeartbeat = time.Second
	haStepTime  = 300 * time.Millisecond
	haSlowFor   = 8 * time.Second
	// haTakeover is how long after a kill another runner must hold the leg:
	// the lease, plus the sweep, the queue and the poll, plus a margin for a loaded machine.
	haTakeover = haLease + 3*time.Second
)

// ---- processes ----

type haProc struct {
	name    string
	cmd     *exec.Cmd
	done    chan struct{}
	logPath string
}

// haBinaries builds the orchestrator and runner into a directory of the test. The Go build
// cache makes the repeat builds of the later tests cheap, and no directory outlives its test.
func haBinaries(t *testing.T) (orchestrator, runner string) {
	t.Helper()
	_, here, _, _ := runtime.Caller(0)
	root := filepath.Join(filepath.Dir(here), "..", "..")
	dir := t.TempDir()
	for _, name := range []string{"orchestrator", "runner"} {
		build := exec.Command("go", "build", "-o", filepath.Join(dir, name), "./cmd/"+name) //nolint:gosec // fixed arguments
		build.Dir = root
		if out, err := build.CombinedOutput(); err != nil {
			t.Fatalf("build %s: %v\n%s", name, err, out)
		}
	}
	return filepath.Join(dir, "orchestrator"), filepath.Join(dir, "runner")
}

// startProc runs binary with exactly env (plus PATH and HOME), its output in a file.
func startProc(t *testing.T, logDir, name, binary string, env map[string]string) *haProc {
	t.Helper()
	logPath := filepath.Join(logDir, name+".log")
	logFile, err := os.Create(logPath) //nolint:gosec // a path in the test's temp dir
	if err != nil {
		t.Fatalf("create the log of %s: %v", name, err)
	}
	cmd := exec.Command(binary) //nolint:gosec // the binary this test built
	cmd.Env = []string{"PATH=" + os.Getenv("PATH"), "HOME=" + os.Getenv("HOME")}
	for k, v := range env {
		cmd.Env = append(cmd.Env, k+"="+v)
	}
	cmd.Stdout, cmd.Stderr = logFile, logFile
	if err := cmd.Start(); err != nil {
		t.Fatalf("start %s: %v", name, err)
	}
	p := &haProc{name: name, cmd: cmd, done: make(chan struct{}), logPath: logPath}
	go func() {
		_ = cmd.Wait()
		_ = logFile.Close()
		close(p.done)
	}()
	return p
}

func (p *haProc) alive() bool {
	select {
	case <-p.done:
		return false
	default:
		return true
	}
}

// kill sends SIGKILL and waits for the process to be gone.
func (p *haProc) kill(t *testing.T) {
	t.Helper()
	if !p.alive() {
		t.Fatalf("%s is not running", p.name)
	}
	if err := p.cmd.Process.Signal(syscall.SIGKILL); err != nil {
		t.Fatalf("kill %s: %v", p.name, err)
	}
	<-p.done
}

// stop asks the process to end (SIGTERM), then kills it after 30s.
func (p *haProc) stop() {
	if !p.alive() {
		return
	}
	_ = p.cmd.Process.Signal(syscall.SIGTERM)
	select {
	case <-p.done:
	case <-time.After(30 * time.Second):
		_ = p.cmd.Process.Signal(syscall.SIGKILL)
		<-p.done
	}
}

func tail(path string, lines int) string {
	raw, err := os.ReadFile(path) //nolint:gosec // a path in the test's temp dir
	if err != nil {
		return err.Error()
	}
	all := strings.Split(strings.TrimRight(string(raw), "\n"), "\n")
	if len(all) > lines {
		all = all[len(all)-lines:]
	}
	return strings.Join(all, "\n")
}

// ---- the load balancer ----

type haBackend struct {
	name        string
	addr        string
	metricsAddr string
	proc        *haProc

	mu    sync.Mutex
	ready bool
	fails int
}

func (b *haBackend) isReady() bool {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.ready
}

// observe records one health check: ready after a success, down after two failures in a row.
func (b *haBackend) observe(ok bool) {
	b.mu.Lock()
	defer b.mu.Unlock()
	if ok {
		b.ready, b.fails = true, 0
		return
	}
	if b.fails++; b.fails >= 2 {
		b.ready = false
	}
}

// haLB sends requests round robin to the backends whose /readyz answers 200,
// as the production ALB does; with none ready it answers 502.
type haLB struct {
	base     string
	backends []*haBackend
	next     atomic.Uint64
	transp   *http.Transport
}

func startLB(t *testing.T, backends []*haBackend) *haLB {
	t.Helper()
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatalf("listen for the load balancer: %v", err)
	}
	lb := &haLB{base: "http://" + ln.Addr().String(), backends: backends, transp: &http.Transport{DisableKeepAlives: true}}
	proxy := &httputil.ReverseProxy{
		Rewrite: func(r *httputil.ProxyRequest) { r.Out.URL.Scheme = "http"; r.Out.URL.Host = "backend" },
		// The backend is picked per attempt in RoundTrip.
		Transport: lb,
	}
	server := &http.Server{Handler: proxy, ReadHeaderTimeout: 10 * time.Second}
	go func() { _ = server.Serve(ln) }()

	ctx, cancel := context.WithCancel(context.Background())
	var wg sync.WaitGroup
	for _, b := range backends {
		wg.Add(1)
		go func() {
			defer wg.Done()
			ticker := time.NewTicker(200 * time.Millisecond)
			defer ticker.Stop()
			for {
				select {
				case <-ctx.Done():
					return
				case <-ticker.C:
					b.observe(lb.healthy(ctx, b))
				}
			}
		}()
	}
	t.Cleanup(func() {
		cancel()
		wg.Wait()
		_ = server.Close()
	})
	return lb
}

func (lb *haLB) healthy(ctx context.Context, b *haBackend) bool {
	ctx, cancel := context.WithTimeout(ctx, time.Second)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, "http://"+b.addr+"/readyz", nil)
	if err != nil {
		return false
	}
	resp, err := lb.transp.RoundTrip(req)
	if err != nil {
		return false
	}
	defer func() { _ = resp.Body.Close() }()
	_, _ = io.Copy(io.Discard, resp.Body)
	return resp.StatusCode == http.StatusOK
}

// RoundTrip tries the ready backends in round-robin order until one answers, so a
// backend that died between two health checks does not fail the request.
func (lb *haLB) RoundTrip(req *http.Request) (*http.Response, error) {
	var body []byte
	if req.Body != nil {
		var err error
		if body, err = io.ReadAll(req.Body); err != nil {
			return nil, err
		}
		_ = req.Body.Close()
	}
	var ready []*haBackend
	for _, b := range lb.backends {
		if b.isReady() {
			ready = append(ready, b)
		}
	}
	if len(ready) == 0 {
		return nil, fmt.Errorf("no backend is ready")
	}
	start := lb.next.Add(1)
	var lastErr error
	for i := range ready {
		b := ready[(start+uint64(i))%uint64(len(ready))]
		out := req.Clone(req.Context())
		out.URL.Host = b.addr
		out.Body = io.NopCloser(bytes.NewReader(body))
		out.ContentLength = int64(len(body))
		resp, err := lb.transp.RoundTrip(out)
		if err == nil {
			return resp, nil
		}
		lastErr = err
		// Resend only when the connection was never made: a backend that took the request may have acted on it.
		var opErr *net.OpError
		if !errors.As(err, &opErr) || opErr.Op != "dial" {
			return nil, err
		}
	}
	return nil, lastErr
}

// ---- the stack ----

type haStack struct {
	*engineStack
	lb        *haLB
	orchA     *haBackend
	orchB     *haBackend
	runnerIDs []string
	runners   map[string]*haProc
	world     *fake.World
}

func startHAStack(t *testing.T) *haStack {
	t.Helper()
	valkeyAddr := os.Getenv("YUMDRAKE_TEST_VALKEY_ADDR")
	if valkeyAddr == "" {
		t.Fatal("YUMDRAKE_TEST_VALKEY_ADDR must be set for end-to-end tests")
	}
	orchestratorBin, runnerBin := haBinaries(t)
	logDir := t.TempDir()
	var procs []*haProc
	// Registered first, so it runs last: after every process has stopped, on failure,
	// print the end of each process's output.
	t.Cleanup(func() {
		if !t.Failed() {
			return
		}
		for _, p := range procs {
			t.Logf("---- last lines of %s ----\n%s", p.name, tail(p.logPath, 40))
		}
	})
	gh := fakegithub.New(githubToken)
	t.Cleanup(gh.Close)
	if err := gh.LoadDir(repo, engineCommit, writeEngineFixture(t, "service", false)); err != nil {
		t.Fatalf("load fixture: %v", err)
	}
	gh.SetHead(repo, branch, engineCommit)

	databaseURL, keyPrefix := testdb.New(t), randomKeyPrefix(t)
	worldDir := t.TempDir()
	world, err := fake.NewFileWorld(worldDir)
	if err != nil {
		t.Fatalf("open the fake world: %v", err)
	}

	// Registered after the database, the fake GitHub and the world exist, so it runs before they go:
	// the processes stop while the database is still there.
	t.Cleanup(func() {
		var wg sync.WaitGroup
		for _, p := range procs {
			wg.Add(1)
			go func() { defer wg.Done(); p.stop() }()
		}
		wg.Wait()
	})

	orchA := &haBackend{name: "orch-a", addr: freeAddr(t), metricsAddr: freeAddr(t)}
	orchB := &haBackend{name: "orch-b", addr: freeAddr(t), metricsAddr: freeAddr(t)}
	lb := startLB(t, []*haBackend{orchA, orchB})

	startOrchestrator := func(b *haBackend, migrate bool) {
		env := map[string]string{
			"YUMDRAKE_DATABASE_URL":            databaseURL,
			"YUMDRAKE_VALKEY_ADDR":             valkeyAddr,
			"YUMDRAKE_VALKEY_KEY_PREFIX":       keyPrefix,
			"YUMDRAKE_HTTP_ADDR":               b.addr,
			"YUMDRAKE_PUBLIC_URL":              lb.base, // sign-in and the Origin check see the load balancer's address
			"YUMDRAKE_ENV":                     "dev",
			"YUMDRAKE_LOCAL_SECRET_KEY":        localSecretKey,
			"YUMDRAKE_LOCAL_SHARED_SECRET_KEY": config.DemoSharedSecretKey,
			"YUMDRAKE_LOCAL_DEPLOY_PUBLIC_KEY": config.DemoDeployPublicKey,
			"YUMDRAKE_SYNC_INTERVAL":           syncInterval.String(),
			"YUMDRAKE_GITHUB_API_URL":          gh.URL(),
			"YUMDRAKE_LOG_LEVEL":               "warn",
			"YUMDRAKE_SWEEP_INTERVAL":          "300ms",
		}
		for k, v := range metricsEnv(b.metricsAddr) {
			env[k] = v
		}
		if !migrate {
			env["YUMDRAKE_MIGRATE_ON_START"] = "false"
		}
		b.proc = startProc(t, logDir, b.name, orchestratorBin, env)
		procs = append(procs, b.proc)
	}
	startOrchestrator(orchA, true)
	waitFor(t, "orchestrator A to be ready", orchA.waitReady)
	startOrchestrator(orchB, false)
	waitFor(t, "orchestrator B to be ready", orchB.waitReady)
	waitForMetricsListener(t, orchA.metricsAddr)
	waitForMetricsListener(t, orchB.metricsAddr)
	waitFor(t, "the load balancer to see both orchestrators ready", func() bool { return orchA.isReady() && orchB.isReady() })

	api := signIn(t, lb.base, databaseURL)
	pool, err := db.Open(context.Background(), databaseURL)
	if err != nil {
		t.Fatalf("open database: %v", err)
	}
	t.Cleanup(pool.Close)
	awsseed.Connect(t, pool, "111111111111")

	api.call(http.MethodPost, "/api/v1/admin/github-connections", map[string]any{"owner": "acme", "method": "token", "token": githubToken}, nil)
	api.call(http.MethodPut, "/api/v1/admin/inventory-source", map[string]any{"repo": repo, "branch": branch}, nil)
	var job jobView
	api.call(http.MethodPost, "/api/v1/jobs", map[string]any{"repo": repo, "branch": branch, "path": "jobs/deploy-all.yaml"}, &job)
	if !api.job(job.ID).Runnable {
		t.Fatal("the fixture job is not runnable")
	}

	s := &haStack{
		engineStack: &engineStack{t: t, api: api, jobID: job.ID, databaseURL: databaseURL, keyPrefix: keyPrefix, pool: pool},
		lb:          lb, orchA: orchA, orchB: orchB, runners: map[string]*haProc{}, world: world,
	}
	for _, id := range []string{"r1", "r2", "r3"} {
		env := map[string]string{
			"YUMDRAKE_DATABASE_URL":            databaseURL,
			"YUMDRAKE_VALKEY_ADDR":             valkeyAddr,
			"YUMDRAKE_VALKEY_KEY_PREFIX":       keyPrefix,
			"YUMDRAKE_ENV":                     "dev",
			"YUMDRAKE_RUNNER_ID":               id,
			"YUMDRAKE_HEALTH_ADDR":             freeAddr(t),
			"YUMDRAKE_LOCAL_SHARED_SECRET_KEY": config.DemoSharedSecretKey,
			"YUMDRAKE_LOCAL_RUNNER_SECRET_KEY": config.DemoRunnerSecretKey,
			"YUMDRAKE_ARTIFACT_DIR":            t.TempDir(),
			"YUMDRAKE_GITHUB_API_URL":          gh.URL(),
			"YUMDRAKE_LOG_LEVEL":               "warn",
			"YUMDRAKE_FAKE_STEPS":              "true",
			"YUMDRAKE_FAKE_RESOLVE":            "true",
			"YUMDRAKE_FAKE_WORLD_DIR":          worldDir,
			"YUMDRAKE_FAKE_STEP_TIME":          haStepTime.String(),
			"YUMDRAKE_FAKE_SLOW_FOR":           haSlowFor.String(),
			"YUMDRAKE_LEASE":                   haLease.String(),
			"YUMDRAKE_HEARTBEAT":               haHeartbeat.String(),
			"YUMDRAKE_RUNNER_POLL":             "200ms",
		}
		p := startProc(t, logDir, id, runnerBin, env)
		procs = append(procs, p)
		s.runners[id] = p
		s.runnerIDs = append(s.runnerIDs, id)
	}
	return s
}

func (b *haBackend) waitReady() bool {
	resp, err := http.Get("http://" + b.addr + "/readyz") //nolint:gosec,noctx // local test server
	if err != nil {
		return false
	}
	_ = resp.Body.Close()
	return resp.StatusCode == http.StatusOK
}

// ---- helpers ----

// legByStep finds a leg of the run by step and service, without failing when it is not there yet.
func haLegByStep(r runInfo, step, service string) (legInfo, bool) {
	for _, l := range r.Legs {
		if l.Kind == "step" && l.Step == step && l.Service == service {
			return l, true
		}
	}
	return legInfo{}, false
}

func (s *haStack) storedLeg(id int64) store.Leg {
	s.t.Helper()
	l, err := store.GetLeg(context.Background(), s.pool, id)
	if err != nil {
		s.t.Fatalf("read leg %d: %v", id, err)
	}
	return l
}

// waitLegInWait waits for the step's leg of the service to be running with its change
// already counted in the world and recorded done (a "-wait" version) and returns it.
func (s *haStack) waitLegInWait(runID int64, step, service, key string) legInfo {
	s.t.Helper()
	var leg legInfo
	eventually(s.t, runWait, fmt.Sprintf("%s of run %d to run with %s counted", step, runID, key), func() bool {
		l, ok := haLegByStep(s.run(runID), step, service)
		if !ok || l.State != "running" || s.world.Count(key) != 1 {
			return false
		}
		// The change is counted before Env.Do records it done; the takeover must find it recorded.
		ops, err := store.OpsOfLeg(context.Background(), s.pool, l.ID)
		if err != nil {
			s.t.Fatalf("read ops: %v", err)
		}
		if len(ops) == 1 && ops[0].State == "done" {
			leg = l
			return true
		}
		return false
	})
	return leg
}

func (s *haStack) killRunner(id string) time.Time {
	s.t.Helper()
	at := time.Now()
	s.runners[id].kill(s.t)
	return at
}

// waitTakeover waits until another runner than the victim holds the leg at attempt 2 and
// returns how long after killedAt that was.
func (s *haStack) waitTakeover(legID int64, victim string, killedAt time.Time) time.Duration {
	s.t.Helper()
	var took time.Duration
	eventually(s.t, haTakeover, "another runner to take the killed runner's leg", func() bool {
		l := s.storedLeg(legID)
		if l.RunnerID != "" && l.RunnerID != victim && l.State == "running" && l.Attempt == 2 {
			took = time.Since(killedAt)
			return true
		}
		return false
	})
	return took
}

// wantNoAmbiguity fails when the leg's log says the takeover found its change only intended: the
// change was recorded done, so the new runner must not need to check the system.
func (s *haStack) wantNoAmbiguity(runID, legID int64) {
	s.t.Helper()
	const line = "an earlier attempt may have made this change"
	if n := countLines(s.fullLog(runID), legID, line); n != 0 {
		s.t.Errorf("leg %d's log has %d lines saying %q, want none: its change was recorded done", legID, n, line)
	}
}

func (s *haStack) wantChangedOnce(keys ...string) {
	s.t.Helper()
	for _, key := range keys {
		if n := s.world.Count(key); n != 1 {
			s.t.Errorf("%s was applied %d times, want exactly once", key, n)
		}
	}
}

// leaseExpirations reads yumdrake_lease_expirations_total from an orchestrator's /metrics.
func leaseExpirations(t *testing.T, addr string) float64 {
	t.Helper()
	status, body := scrape(t, addr, metricsToken)
	if status != http.StatusOK {
		return -1
	}
	for _, line := range strings.Split(body, "\n") {
		if rest, ok := strings.CutPrefix(line, "yumdrake_lease_expirations_total "); ok {
			v, err := strconv.ParseFloat(strings.TrimSpace(rest), 64)
			if err != nil {
				t.Fatalf("parse %q: %v", line, err)
			}
			return v
		}
	}
	return 0
}

// ---- the tests ----

func TestHARunnerKilledWhileWaitingIsResumedAndChangesOnce(t *testing.T) {
	s := startHAStack(t)
	const version = "v1.0.0-wait"
	configKey, rollKey := "copy-config/m1/"+version, "ecs-deploy/m1/"+version
	beforeA, beforeB := leaseExpirations(t, s.orchA.metricsAddr), leaseExpirations(t, s.orchB.metricsAddr)
	if beforeA < 0 || beforeB < 0 {
		t.Fatalf("a metrics listener did not answer before the run: A %v, B %v", beforeA, beforeB)
	}

	id := s.createRun("env-a", selection("v1.0.0", "m1="+version), true)
	leg := s.waitLegInWait(id, "roll-micro", "m1", rollKey)
	victim := s.storedLeg(leg.ID).RunnerID
	if _, ok := s.runners[victim]; !ok {
		t.Fatalf("leg %d is held by %q, not one of our runners", leg.ID, victim)
	}
	killedAt := s.killRunner(victim)

	took := s.waitTakeover(leg.ID, victim, killedAt)
	t.Logf("another runner held the leg %s after the kill (lease %s)", took.Round(10*time.Millisecond), haLease)

	done := s.waitRun(id, "succeeded")
	resumed, _ := haLegByStep(done, "roll-micro", "m1")
	if resumed.State != "succeeded" || resumed.Attempt != 2 {
		t.Errorf("the leg is %s at attempt %d, want succeeded at attempt 2", resumed.State, resumed.Attempt)
	}
	if l := s.storedLeg(leg.ID); l.LeaseExpiries != 1 || l.RunnerID == victim {
		t.Errorf("the leg finished on %q after %d lease expiries, want another runner after 1", l.RunnerID, l.LeaseExpiries)
	}
	s.wantChangedOnce(configKey, rollKey)
	s.wantNoAmbiguity(id, leg.ID)

	for name, addr := range map[string]string{"A": s.orchA.metricsAddr, "B": s.orchB.metricsAddr} {
		before := beforeA
		if name == "B" {
			before = beforeB
		}
		// The metrics body is cached for 10 s, so allow for that.
		eventually(t, 30*time.Second, "yumdrake_lease_expirations_total to rise on orchestrator "+name, func() bool {
			return leaseExpirations(t, addr) >= before+1
		})
	}
}

func TestHARunnerKilledMidChangeEndsUnknownAndIsNotRepeated(t *testing.T) {
	s := startHAStack(t)
	const version = "v1.0.0-slow"
	configKey := "copy-config/m1/" + version

	id := s.createRun("env-a", selection("v1.0.0", "m1="+version), true)
	// A runner is inside the slow change with the operation recorded as intended.
	var legID int64
	eventually(t, runWait, "a runner to hold the slow leg with its change intended", func() bool {
		l, ok := haLegByStep(s.run(id), "config-micro", "m1")
		if !ok || l.State != "running" {
			return false
		}
		ops, err := store.OpsOfLeg(context.Background(), s.pool, l.ID)
		if err != nil {
			t.Fatalf("read ops: %v", err)
		}
		if len(ops) == 1 && ops[0].State == "intended" {
			legID = l.ID
			return true
		}
		return false
	})
	if n := s.world.Count(configKey); n != 0 {
		t.Fatalf("the change was already made (%d times) when the runner was killed; the test needs it in flight", n)
	}
	victim := s.storedLeg(legID).RunnerID
	killedAt := s.killRunner(victim)

	var settled time.Duration
	eventually(t, haTakeover, "the leg to end unknown and the run to need reconciliation", func() bool {
		r := s.run(id)
		l, _ := haLegByStep(r, "config-micro", "m1")
		if l.State == "unknown" && r.State == "needs_reconciliation" {
			settled = time.Since(killedAt)
			return true
		}
		return false
	})
	t.Logf("the leg ended unknown %s after the kill (lease %s)", settled.Round(10*time.Millisecond), haLease)

	// Stays there: nobody guesses, nobody repeats the change.
	holdsFor(t, 3*time.Second, "the run staying in needs_reconciliation", func() bool {
		return s.run(id).State == "needs_reconciliation"
	})
	if n := s.world.Count(configKey); n != 0 {
		t.Errorf("%s was applied %d times, want 0 (never sent twice, never guessed)", configKey, n)
	}
	if keys := s.world.Keys(); len(keys) != 0 {
		t.Errorf("the world holds changes %v, want none", keys)
	}
}

func TestHAOrchestratorKilledMidRunLeavesTheRunsToTheOther(t *testing.T) {
	s := startHAStack(t)
	envs := []string{"env-a", "env-b", "env-c"}
	versions := map[string]string{}
	runs := map[string]int64{}
	for _, env := range envs {
		versions[env] = "v1.0.0-" + env + "-wait"
		runs[env] = s.createRun(env, selection("v1.0.0", "m1="+versions[env]), true)
	}
	// Every run is in its first step's wait (config-micro), so that step settles after the kill.
	for _, env := range envs {
		s.waitLegInWait(runs[env], "config-micro", "m1", "copy-config/m1/"+versions[env])
	}

	killedAt := time.Now()
	s.orchA.proc.kill(t)
	eventually(t, 5*time.Second, "the load balancer to mark orchestrator A down", func() bool { return !s.orchA.isReady() })
	t.Logf("the load balancer marked A down %s after the kill", time.Since(killedAt).Round(10*time.Millisecond))
	if !s.orchB.isReady() {
		t.Fatal("orchestrator B is not ready")
	}

	// A run created through the load balancer now (another service, so it does not wait for the others).
	const lateVersion = "v2.0.0-late-wait"
	late := s.createRun("env-a", selection("v1.0.0", "m2="+lateVersion), true)

	// The orchestrator that is left must move every run from its first step to its second as soon as
	// the first settles: measure the gap between a leg settling and the next one starting.
	var worstGap time.Duration
	for _, env := range envs {
		done := s.waitRun(runs[env], "succeeded")
		config, _ := haLegByStep(done, "config-micro", "m1")
		roll, _ := haLegByStep(done, "roll-micro", "m1")
		if config.FinishedAt == nil || roll.StartedAt == nil {
			t.Fatalf("run %d: config finished %v, roll started %v", runs[env], config.FinishedAt, roll.StartedAt)
		}
		if config.FinishedAt.Before(killedAt) {
			t.Fatalf("run %d: the first step settled before the kill; the test needs it to settle after", runs[env])
		}
		if gap := roll.StartedAt.Sub(*config.FinishedAt); gap > worstGap {
			worstGap = gap
		}
	}
	t.Logf("the next leg started at most %s after the previous settled, with orchestrator A dead", worstGap.Round(10*time.Millisecond))
	if limit := 3*time.Second + haStepTime; worstGap > limit {
		t.Errorf("the next leg started %s after the previous settled, want within %s", worstGap, limit)
	}
	s.waitRun(late, "succeeded")

	keys := s.world.Keys()
	if len(keys) != 8 { // 4 runs x 2 steps
		t.Errorf("%d distinct changes were made, want 8: %v", len(keys), keys)
	}
	for _, key := range keys {
		s.wantChangedOnce(key)
	}
	for _, env := range envs {
		if done := s.run(runs[env]); len(done.Locks) != 0 {
			t.Errorf("run %d still holds locks %v", done.ID, done.Locks)
		}
	}
}

func TestHAOrchestratorAndRunnerKilledTogether(t *testing.T) {
	s := startHAStack(t)
	const version = "v1.0.0-wait"
	configKey, rollKey := "copy-config/m1/"+version, "ecs-deploy/m1/"+version

	id := s.createRun("env-a", selection("v1.0.0", "m1="+version), true)
	leg := s.waitLegInWait(id, "roll-micro", "m1", rollKey)
	victim := s.storedLeg(leg.ID).RunnerID
	if _, ok := s.runners[victim]; !ok {
		t.Fatalf("leg %d is held by %q, not one of our runners", leg.ID, victim)
	}

	killedAt := time.Now()
	s.orchA.proc.kill(t)
	s.runners[victim].kill(t)

	took := s.waitTakeover(leg.ID, victim, killedAt)
	t.Logf("another runner held the leg %s after both kills (lease %s)", took.Round(10*time.Millisecond), haLease)
	done := s.waitRun(id, "succeeded")
	if len(done.Locks) != 0 {
		t.Errorf("the run still holds locks %v", done.Locks)
	}
	s.wantChangedOnce(configKey, rollKey)
	s.wantNoAmbiguity(id, leg.ID)
	if !s.orchB.isReady() || s.orchA.isReady() {
		t.Errorf("load balancer view: A ready=%v, B ready=%v, want A down and B ready", s.orchA.isReady(), s.orchB.isReady())
	}
}
