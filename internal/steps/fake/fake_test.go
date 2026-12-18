package fake

import (
	"context"
	"encoding/json"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/rcss-labs/yumdrake/internal/manifest"
	"github.com/rcss-labs/yumdrake/internal/queue"
	"github.com/rcss-labs/yumdrake/internal/runner"
	"github.com/rcss-labs/yumdrake/internal/spec"
	"github.com/rcss-labs/yumdrake/internal/store"
)

// recordingEnv is an in-memory runner.Env: Do runs fn once per key like the
// real one, and the lines and checkpoints are kept for assertions.
type recordingEnv struct {
	mu         sync.Mutex
	lines      []string
	ops        map[string]store.Op
	checkpoint []byte
}

func newRecordingEnv() *recordingEnv { return &recordingEnv{ops: map[string]store.Op{}} }

func (e *recordingEnv) Log(level, text string) {
	e.mu.Lock()
	defer e.mu.Unlock()
	e.lines = append(e.lines, level+": "+text)
}
func (e *recordingEnv) Resume(v any) (bool, error) {
	e.mu.Lock()
	defer e.mu.Unlock()
	if e.checkpoint == nil {
		return false, nil
	}
	return true, json.Unmarshal(e.checkpoint, v)
}
func (e *recordingEnv) Checkpoint(_ context.Context, v any) error {
	b, err := json.Marshal(v)
	e.mu.Lock()
	e.checkpoint = b
	e.mu.Unlock()
	return err
}
func (e *recordingEnv) Ops(context.Context) ([]store.Op, error) { return nil, nil }
func (e *recordingEnv) LegResult(context.Context, string, string) ([]byte, bool, error) {
	return nil, false, nil
}
func (e *recordingEnv) LegOutputs(context.Context, string, string) (map[string]string, bool, error) {
	return nil, false, nil
}
func (e *recordingEnv) CancelRequested(context.Context) bool { return false }
func (e *recordingEnv) Do(_ context.Context, name, key string, _ any, fn func() (any, error)) (store.Op, error) {
	e.mu.Lock()
	if op, ok := e.ops[key]; ok && op.State == "done" {
		e.mu.Unlock()
		return op, nil
	}
	e.mu.Unlock()
	result, err := fn()
	if err != nil {
		return store.Op{}, err
	}
	b, _ := json.Marshal(result)
	op := store.Op{Name: name, Key: key, State: "done", Result: b}
	e.mu.Lock()
	e.ops[key] = op
	e.mu.Unlock()
	return op, nil
}

func (e *recordingEnv) text() string {
	e.mu.Lock()
	defer e.mu.Unlock()
	return strings.Join(e.lines, "\n")
}

func registered(t *testing.T, opts Options) map[string]runner.Executor {
	t.Helper()
	executors := map[string]runner.Executor{}
	Register(registrar(func(kind string, e runner.Executor) { executors[kind] = e }), opts)
	return executors
}

type registrar func(kind string, e runner.Executor)

func (r registrar) Register(kind string, e runner.Executor) { r(kind, e) }

func stepClaim(use, version string) queue.Claimed {
	return queue.Claimed{
		Leg:  store.Leg{ID: 7, RunID: 3, Kind: "step", Service: "billing", Version: version},
		Run:  store.Run{ID: 3, Environment: "prod-eu"},
		Step: &store.RunStep{Use: use, Name: "deploy"},
	}
}

func TestRegisterCoversEveryKind(t *testing.T) {
	executors := registered(t, Options{})
	// Every action a job may use has a fake, so a job of any of them runs with the fake runner.
	for _, kind := range append([]string{"resolve", "revalidate"}, append(slices.Clone(spec.Actions), spec.InternalActions...)...) {
		if spec.RunsOnOrchestrator(kind) {
			if executors[kind] != nil {
				t.Errorf("%q is carried out by the orchestrator; no runner executor should exist", kind)
			}
			continue
		}
		if executors[kind] == nil {
			t.Errorf("no executor registered for %q", kind)
		}
	}
}

var versionlessKinds = []string{"ecs-restart", "verify", "ecs-shutdown", "ecs-resume", "s3-action", "run-code", "terragrunt-plan", "terragrunt-apply", "helm-diff", "helm-upgrade", "helm-rollback", "helm-uninstall", "k8s-job", "k8s-restart", "k8s-scale", "k8s-shutdown", "k8s-resume", "k8s-wait", "k8s-apply", "k8s-cronjob", "s3-publish", "restore-publish", "cf-invalidation", "cf-origin", "restore-cf-origin", "ec2-action", "ssm-command", "asg-action", "eks-nodegroup", "eks-addon", "rds-action", "lambda-deploy", "lambda-invoke", "http-request", "restore-lambda", "events-rule", "ecs-scale", "ecs-run-task", "log-check", "github-workflow"}

// versionlessClaim is a step leg of a group that deploys no version: the
// outcome words come from the service name.
func versionlessClaim(use, service string) queue.Claimed {
	claim := stepClaim(use, "")
	claim.Leg.Service = service
	return claim
}

func TestVersionlessFakesSucceedAndApplyOnceWithoutAVersion(t *testing.T) {
	for _, kind := range versionlessKinds {
		t.Run(kind, func(t *testing.T) {
			world := NewWorld()
			exec := registered(t, Options{StepTime: time.Millisecond, World: world})[kind]
			env := newRecordingEnv()
			for range 2 {
				if out := exec.Execute(context.Background(), env, versionlessClaim(kind, "billing")); out.State != "succeeded" {
					t.Fatalf("outcome = %+v, want succeeded", out)
				}
			}
			if got := world.Count(kind + "/billing/"); got != 1 {
				t.Errorf("world count = %d, want 1 (keys %v)", got, world.Keys())
			}
		})
	}
}

func TestVersionlessFakesTakeTheirOutcomeFromTheServiceName(t *testing.T) {
	for _, kind := range versionlessKinds {
		t.Run(kind, func(t *testing.T) {
			exec := registered(t, Options{StepTime: time.Millisecond, SlowFor: 80 * time.Millisecond, World: NewWorld()})[kind]
			if out := exec.Execute(context.Background(), newRecordingEnv(), versionlessClaim(kind, "billing-fail")); out.State != "failed" {
				t.Errorf("a service named *fail* gave %+v, want failed", out)
			}
			if out := exec.Execute(context.Background(), newRecordingEnv(), versionlessClaim(kind, "unknown-billing")); out.State != "unknown" {
				t.Errorf("a service named *unknown* gave %+v, want unknown", out)
			}
			start := time.Now()
			if out := exec.Execute(context.Background(), newRecordingEnv(), versionlessClaim(kind, "slow-billing")); out.State != "succeeded" || time.Since(start) < 80*time.Millisecond {
				t.Errorf("a service named *slow* gave %+v after %v, want a slow success", out, time.Since(start))
			}
		})
	}
}

func TestEcsDeployOutcomeFollowsTheLegsVersion(t *testing.T) {
	type tc struct {
		name        string
		version     string
		opts        Options
		wantState   string
		wantFailure string
		minElapsed  time.Duration
		maxElapsed  time.Duration
		check       func(t *testing.T, world *World, env *recordingEnv)
	}
	cases := []tc{
		{
			name:       "a plain version succeeds after about StepTime and records one change with several log lines",
			version:    "1.2.3",
			opts:       Options{StepTime: 30 * time.Millisecond, SlowFor: time.Hour},
			wantState:  "succeeded",
			minElapsed: 30 * time.Millisecond,
			maxElapsed: 5 * time.Second,
			check: func(t *testing.T, world *World, env *recordingEnv) {
				if got := world.Count("ecs-deploy/billing/1.2.3"); got != 1 {
					t.Errorf("world count = %d, want 1", got)
				}
				if strings.Count(env.text(), "\n") < 2 {
					t.Errorf("want several log lines, got %q", env.text())
				}
			},
		},
		{
			name:        "a version with fail in it fails with health checks",
			version:     "2.0.0-fail",
			opts:        Options{},
			wantState:   "failed",
			wantFailure: "health checks failed",
		},
		{
			name:      "a version with unknown in it returns unknown",
			version:   "unknown-1",
			opts:      Options{},
			wantState: "unknown",
		},
		{
			name:       "a version with slow in it takes SlowFor",
			version:    "slow-1",
			opts:       Options{StepTime: time.Millisecond, SlowFor: 80 * time.Millisecond},
			wantState:  "succeeded",
			minElapsed: 80 * time.Millisecond,
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			world := NewWorld()
			opts := tc.opts
			opts.World = world
			exec := registered(t, opts)["ecs-deploy"]
			env := newRecordingEnv()
			start := time.Now()
			out := exec.Execute(context.Background(), env, stepClaim("ecs-deploy", tc.version))
			elapsed := time.Since(start)
			if out.State != tc.wantState {
				t.Fatalf("outcome = %+v, want %s", out, tc.wantState)
			}
			if tc.wantFailure != "" && out.FailureShort != tc.wantFailure {
				t.Fatalf("outcome = %+v, want failure %q", out, tc.wantFailure)
			}
			if elapsed < tc.minElapsed || (tc.maxElapsed > 0 && elapsed > tc.maxElapsed) {
				t.Errorf("took %v, want between %v and %v", elapsed, tc.minElapsed, tc.maxElapsed)
			}
			if tc.check != nil {
				tc.check(t, world, env)
			}
		})
	}
}

func TestResolveReturnsManifestListingTheSelection(t *testing.T) {
	exec := registered(t, Options{})["resolve"]
	claim := queue.Claimed{
		Leg: store.Leg{ID: 1, RunID: 3, Kind: "resolve"},
		Run: store.Run{ID: 3, Selection: []byte(`{"web":{"Version":"1.2.3","Services":{"billing":"","search":"1.2.4"}}}`)},
	}
	out := exec.Execute(context.Background(), newRecordingEnv(), claim)
	if out.State != "succeeded" {
		t.Fatalf("outcome = %+v", out)
	}
	var plan manifest.Manifest
	if err := json.Unmarshal(out.Result, &plan); err != nil {
		t.Fatalf("Result %s is not JSON: %v", out.Result, err)
	}
	// The engine takes only a plan that is this run's own, with its identity.
	if plan.RunID != 3 || plan.ID == "" || plan.ID != manifest.Identity(plan) {
		t.Errorf("manifest run %d, id %q: want run 3 and its own identity", plan.RunID, plan.ID)
	}
	got := map[string]string{}
	for _, s := range plan.Services {
		got[s.Name] = s.Version
		if s.PreviousTaskDefinition == "" {
			t.Errorf("service %s has no previous task definition, so the service page could offer no restore", s.Name)
		}
	}
	if len(got) != 2 || got["billing"] != "1.2.3" || got["search"] != "1.2.4" {
		t.Errorf("manifest services = %v, want billing 1.2.3 and search 1.2.4", got)
	}
}

func TestRevalidateFailsForStaleEnvironment(t *testing.T) {
	exec := registered(t, Options{})["revalidate"]
	ok := exec.Execute(context.Background(), newRecordingEnv(), queue.Claimed{Leg: store.Leg{Kind: "revalidate"}, Run: store.Run{Environment: "prod-eu"}})
	if ok.State != "succeeded" {
		t.Errorf("fresh environment: outcome = %+v, want succeeded", ok)
	}
	stale := exec.Execute(context.Background(), newRecordingEnv(), queue.Claimed{Leg: store.Leg{Kind: "revalidate"}, Run: store.Run{Environment: "stale-eu"}})
	if stale.State != "failed" || stale.FailureShort == "" {
		t.Errorf("stale environment: outcome = %+v, want failed with a reason", stale)
	}
}

func TestFileWorldIsSharedBetweenInstances(t *testing.T) {
	dir := t.TempDir()
	first, err := NewFileWorld(dir)
	if err != nil {
		t.Fatalf("NewFileWorld: %v", err)
	}
	second, err := NewFileWorld(dir)
	if err != nil {
		t.Fatalf("NewFileWorld on the same directory: %v", err)
	}
	first.Apply("a")
	second.Apply("a")
	second.Apply("b")
	for name, w := range map[string]*World{"first": first, "second": second} {
		if got := w.Count("a"); got != 2 {
			t.Errorf("%s: Count(a) = %d, want 2", name, got)
		}
		if got := w.Count("b"); got != 1 {
			t.Errorf("%s: Count(b) = %d, want 1", name, got)
		}
		if got := w.Keys(); !slices.Equal(got, []string{"a", "b"}) {
			t.Errorf("%s: Keys() = %v, want [a b]", name, got)
		}
	}
}

func TestNewFileWorldRefusesARelativeOrEmptyDir(t *testing.T) {
	for _, dir := range []string{"", "rel/dir"} {
		if w, err := NewFileWorld(dir); err == nil {
			t.Errorf("NewFileWorld(%q) = %v, want an error", dir, w)
		}
	}
}

func TestWaitVersionMakesTheChangeBeforeTheWait(t *testing.T) {
	world := NewWorld()
	exec := registered(t, Options{StepTime: 0, SlowFor: 5 * time.Second, World: world})["ecs-deploy"]
	key := "ecs-deploy/billing/v1-wait"
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	outcome := make(chan queue.Outcome, 1)
	go func() {
		outcome <- exec.Execute(ctx, newRecordingEnv(), stepClaim("ecs-deploy", "v1-wait"))
	}()
	deadline := time.Now().Add(3 * time.Second)
	for world.Count(key) != 1 {
		if time.Now().After(deadline) {
			t.Fatalf("the change was not made within 3s; keys %v", world.Keys())
		}
		time.Sleep(5 * time.Millisecond)
	}
	cancel()
	select {
	case out := <-outcome:
		if out.State != "unknown" || out.FailureShort != "runner stopped" {
			t.Errorf("outcome = %+v, want unknown with runner stopped", out)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("the step did not stop within 2s of cancel; it should be waiting for the settle")
	}
	if got := world.Count(key); got != 1 {
		t.Errorf("world count = %d after cancel, want 1", got)
	}
}

func TestWaitVersionTakenOverDoesNotChangeAgain(t *testing.T) {
	world := NewWorld()
	exec := registered(t, Options{SlowFor: 10 * time.Millisecond, World: world})["ecs-deploy"]
	key := "ecs-deploy/billing/v1-wait"
	env := newRecordingEnv()
	env.ops[key] = store.Op{Name: "ecs-deploy", Key: key, State: "done"}
	start := time.Now()
	out := exec.Execute(context.Background(), env, stepClaim("ecs-deploy", "v1-wait"))
	elapsed := time.Since(start)
	if out.State != "succeeded" {
		t.Fatalf("outcome = %+v, want succeeded", out)
	}
	if got := world.Count(key); got != 0 {
		t.Errorf("world count = %d, want 0: the change was already done", got)
	}
	if elapsed < 10*time.Millisecond {
		t.Errorf("took %v, want the settle wait of SlowFor (10ms) even when the change is skipped", elapsed)
	}
}
