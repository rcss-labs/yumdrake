//go:build integration

package queue

import (
	"context"
	"errors"
	"fmt"
	"reflect"
	"sort"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/rcss-labs/yumdrake/internal/db"
	"github.com/rcss-labs/yumdrake/internal/store"
	"github.com/rcss-labs/yumdrake/internal/testutil/testroles"
)

const testLease = 30 * time.Second

// fakeClock is a settable clock shared by the queue under test and the test.
type fakeClock struct{ nanos atomic.Int64 }

func newFakeClock() *fakeClock {
	c := &fakeClock{}
	c.nanos.Store(time.Date(2026, 11, 28, 12, 0, 0, 0, time.UTC).UnixNano())
	return c
}
func (c *fakeClock) Now() time.Time          { return time.Unix(0, c.nanos.Load()).UTC() }
func (c *fakeClock) Advance(d time.Duration) { c.nanos.Add(int64(d)) }

type env struct {
	t    *testing.T
	pool *pgxpool.Pool // the owner, for seeding and inspection
	// runnerPool connects as the runner role.
	runnerPool *pgxpool.Pool
	clock      *fakeClock
	q          *Queue
	runID      int64
	userID     int64
}

func newEnv(t *testing.T) *env {
	t.Helper()
	ctx := context.Background()
	// pool is the owner connection, used to seed and inspect; the queue under
	// test connects as the runner role, as the runner does.
	url, _, runnerURL := testroles.New(t)
	pool, err := db.Open(ctx, url)
	if err != nil {
		t.Fatalf("Open: %v", err)
	}
	t.Cleanup(pool.Close)
	runnerPool, err := db.Open(ctx, runnerURL)
	if err != nil {
		t.Fatalf("Open as runner: %v", err)
	}
	t.Cleanup(runnerPool.Close)

	user, err := store.CreateLocalUser(ctx, pool, "queue@example.com", "Queue", "local", "")
	if err != nil {
		t.Fatalf("CreateLocalUser: %v", err)
	}
	folder, err := store.CreateFolder(ctx, pool, "queue-folder")
	if err != nil {
		t.Fatalf("CreateFolder: %v", err)
	}
	source, err := store.CreateJobSource(ctx, pool, store.JobSource{FolderID: folder.ID, Repo: "acme/jobs", Branch: "main", Path: "deploy.yaml"})
	if err != nil {
		t.Fatalf("CreateJobSource: %v", err)
	}
	snapshot, err := store.ActivateSnapshot(ctx, pool, "queue-inventory", []byte(`{}`), nil, time.Now())
	if err != nil {
		t.Fatalf("ActivateSnapshot: %v", err)
	}
	run, err := store.InsertRun(ctx, pool, store.Run{
		Kind: "deploy", InventorySnapshotID: snapshot.ID, JobSourceID: source.ID, JobID: "deploy-api", JobSnapshot: []byte(`{"id":"deploy-api"}`),
		Environment: "prod-eu", AWSAccount: "111122223333", FolderID: folder.ID, Selection: []byte(`{}`),
		State: "running", RequestedBy: user.ID, Via: "web",
	}, []store.RunStep{{Name: "deploy", Use: "ecs-deploy", Position: 0, Needs: []byte(`[]`)}}, nil)
	if err != nil {
		t.Fatalf("InsertRun: %v", err)
	}
	clock := newFakeClock()
	return &env{t: t, pool: pool, runnerPool: runnerPool, clock: clock, q: New(runnerPool, testLease, clock.Now), runID: run.ID, userID: user.ID}
}

// addLeg inserts a queued step leg for the env's run, queued at the given time.
func (e *env) addLeg(service string, queuedAt time.Time) store.Leg {
	e.t.Helper()
	steps, err := store.StepsOfRun(context.Background(), e.pool, e.runID)
	if err != nil || len(steps) == 0 {
		e.t.Fatalf("StepsOfRun: %v", err)
	}
	l, err := store.InsertLeg(context.Background(), e.pool, store.Leg{
		RunID: e.runID, StepID: &steps[0].ID, Kind: "step", Service: service, Version: "1.0",
		State: "queued", QueuedAt: &queuedAt,
	})
	if err != nil {
		e.t.Fatalf("InsertLeg: %v", err)
	}
	return l
}

func (e *env) get(legID int64) store.Leg {
	e.t.Helper()
	l, err := store.GetLeg(context.Background(), e.pool, legID)
	if err != nil {
		e.t.Fatalf("GetLeg: %v", err)
	}
	return l
}

func (e *env) claim(runner string) *Claimed {
	e.t.Helper()
	c, err := e.q.Claim(context.Background(), runner)
	if err != nil || c == nil {
		e.t.Fatalf("Claim(%s) = %v, %v", runner, c, err)
	}
	return c
}

// reclaimed leaves a leg that runner "old" claimed (generation 1), whose lease
// expired, was swept back to the queue and claimed again by "new" (generation 2).
func (e *env) reclaimed() (staleGen, currentGen, legID int64) {
	e.t.Helper()
	e.addLeg("svc", e.clock.Now())
	first := e.claim("old")
	e.clock.Advance(testLease + time.Second)
	if requeued, unknown, err := e.q.Sweep(context.Background()); err != nil || requeued != 1 || unknown != 0 {
		e.t.Fatalf("Sweep = %d, %d, %v", requeued, unknown, err)
	}
	second := e.claim("new")
	if second.Leg.ID != first.Leg.ID || second.Leg.Generation != first.Leg.Generation+1 {
		e.t.Fatalf("reclaim got leg %d gen %d, want leg %d gen %d", second.Leg.ID, second.Leg.Generation, first.Leg.ID, first.Leg.Generation+1)
	}
	return first.Leg.Generation, second.Leg.Generation, first.Leg.ID
}

func TestClaimOrderAndFields(t *testing.T) {
	t.Parallel()
	e := newEnv(t)
	base := e.clock.Now()
	// Inserted newest first so id order differs from queued_at order; the two
	// legs queued at the same instant must come out by id.
	late := e.addLeg("late", base.Add(2*time.Second))
	tieB := e.addLeg("tie-b", base.Add(time.Second))
	tieC := e.addLeg("tie-c", base.Add(time.Second))
	early := e.addLeg("early", base)

	var order []int64
	for i, runner := range []string{"r1", "r2", "r3", "r4"} {
		c := e.claim(runner)
		order = append(order, c.Leg.ID)
		if c.Leg.State != "claimed" || c.Leg.Generation != 1 || c.Leg.Attempt != 1 || c.Leg.RunnerID != runner {
			t.Fatalf("claim %d: leg = %+v", i, c.Leg)
		}
		wantLease := e.clock.Now().Add(testLease)
		if c.Leg.LeaseUntil == nil || !c.Leg.LeaseUntil.Equal(wantLease) {
			t.Fatalf("claim %d: lease = %v, want %v", i, c.Leg.LeaseUntil, wantLease)
		}
		if c.Run.ID != e.runID || c.Run.JobID != "deploy-api" {
			t.Fatalf("claim %d: run = %+v", i, c.Run)
		}
		if c.Step == nil || c.Step.Use != "ecs-deploy" {
			t.Fatalf("claim %d: step = %+v", i, c.Step)
		}
	}
	want := []int64{early.ID, tieB.ID, tieC.ID, late.ID}
	for i := range want {
		if order[i] != want[i] {
			t.Fatalf("claim order = %v, want %v", order, want)
		}
	}
}

// A resolve leg changes nothing, so an older one never goes ahead of a step
// leg of a run that is already executing: a flood of new runs cannot delay
// legs that are deploying.
func TestClaimServesStepLegsBeforeResolveLegs(t *testing.T) {
	t.Parallel()
	e := newEnv(t)
	base := e.clock.Now()
	resolve, err := store.InsertLeg(context.Background(), e.pool, store.Leg{
		RunID: e.runID, Kind: "resolve", State: "queued", QueuedAt: &base,
	})
	if err != nil {
		t.Fatalf("InsertLeg: %v", err)
	}
	step := e.addLeg("later-step", base.Add(time.Second))
	if got := e.claim("r1").Leg.ID; got != step.ID {
		t.Fatalf("first claim = leg %d, want the step leg %d before the older resolve leg", got, step.ID)
	}
	if got := e.claim("r2").Leg.ID; got != resolve.ID {
		t.Fatalf("second claim = leg %d, want the resolve leg %d", got, resolve.ID)
	}
}

// Resolve legs go last only while they are fresh: one that has waited past the
// bound competes in plain queued_at order, so steady step load cannot keep
// anyone from planning a run.
func TestClaimServesAnAgedResolveLegBeforeNewerStepLegs(t *testing.T) {
	t.Parallel()
	e := newEnv(t)
	now := e.clock.Now()
	aged := now.Add(-2 * time.Minute)
	resolve, err := store.InsertLeg(context.Background(), e.pool, store.Leg{
		RunID: e.runID, Kind: "resolve", State: "queued", QueuedAt: &aged,
	})
	if err != nil {
		t.Fatalf("InsertLeg: %v", err)
	}
	step := e.addLeg("newer-step", now.Add(-time.Minute))
	if got := e.claim("r1").Leg.ID; got != resolve.ID {
		t.Fatalf("first claim = leg %d, want the aged resolve leg %d", got, resolve.ID)
	}
	if got := e.claim("r2").Leg.ID; got != step.ID {
		t.Fatalf("second claim = leg %d, want the step leg %d", got, step.ID)
	}
}

func TestClaimWithoutStepReturnsNilStep(t *testing.T) {
	t.Parallel()
	e := newEnv(t)
	now := e.clock.Now()
	if _, err := store.InsertLeg(context.Background(), e.pool, store.Leg{RunID: e.runID, Kind: "revalidate", State: "queued", QueuedAt: &now}); err != nil {
		t.Fatalf("InsertLeg: %v", err)
	}
	if c := e.claim("r"); c.Step != nil || c.Leg.Kind != "revalidate" {
		t.Fatalf("claimed = %+v, want revalidate leg without a step", c)
	}
}

func TestClaimReturnsNilWhenEmpty(t *testing.T) {
	t.Parallel()
	e := newEnv(t)
	got, err := e.q.Claim(context.Background(), "r")
	if err != nil || got != nil {
		t.Fatalf("Claim on empty queue = %v, %v; want nil, nil", got, err)
	}
	// A claimed leg is not claimable again.
	e.addLeg("a", e.clock.Now())
	e.claim("r")
	if got, err := e.q.Claim(context.Background(), "r2"); err != nil || got != nil {
		t.Fatalf("second Claim = %v, %v; want nil, nil", got, err)
	}
}

func TestConcurrentClaimsNeverShareALeg(t *testing.T) {
	t.Parallel()
	const legs, claimers = 200, 50
	e := newEnv(t)
	for i := 0; i < legs; i++ {
		e.addLeg(fmt.Sprintf("svc-%d", i), e.clock.Now())
	}

	var total atomic.Int64
	var mu sync.Mutex
	claimedBy := map[int64][]string{}
	var wg sync.WaitGroup
	errs := make(chan error, claimers)
	for i := 0; i < claimers; i++ {
		runner := fmt.Sprintf("runner-%d", i)
		wg.Add(1)
		go func() {
			defer wg.Done()
			for total.Add(1) <= 2*legs { // bounded: a broken queue must fail, not loop
				c, err := e.q.Claim(context.Background(), runner)
				if err != nil {
					errs <- err
					return
				}
				if c == nil {
					return
				}
				if c.Leg.Generation != 1 || c.Leg.Attempt != 1 {
					errs <- fmt.Errorf("leg %d generation %d attempt %d, want 1, 1", c.Leg.ID, c.Leg.Generation, c.Leg.Attempt)
				}
				mu.Lock()
				claimedBy[c.Leg.ID] = append(claimedBy[c.Leg.ID], runner)
				mu.Unlock()
			}
		}()
	}
	wg.Wait()
	close(errs)
	for err := range errs {
		t.Errorf("claimer: %v", err)
	}
	if len(claimedBy) != legs {
		t.Fatalf("%d distinct legs claimed, want %d", len(claimedBy), legs)
	}
	for id, runners := range claimedBy {
		if len(runners) != 1 {
			t.Errorf("leg %d claimed %d times: %v", id, len(runners), runners)
		}
	}
}

// Claimers must not wait for each other: a leg another transaction has locked
// is skipped, not waited for (FOR UPDATE SKIP LOCKED).
func TestClaimSkipsLegLockedByAnotherTransaction(t *testing.T) {
	t.Parallel()
	e := newEnv(t)
	base := e.clock.Now()
	first := e.addLeg("first", base)
	second := e.addLeg("second", base.Add(time.Second))

	tx, err := e.pool.Begin(context.Background())
	if err != nil {
		t.Fatalf("Begin: %v", err)
	}
	defer func() { _ = tx.Rollback(context.Background()) }()
	if _, err := tx.Exec(context.Background(), "SELECT id FROM legs WHERE id = $1 FOR UPDATE", first.ID); err != nil {
		t.Fatalf("lock leg: %v", err)
	}

	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()
	c, err := e.q.Claim(ctx, "r")
	if err != nil || c == nil || c.Leg.ID != second.ID {
		t.Fatalf("Claim with the oldest leg locked = %+v, %v; want the next leg (%d) without waiting", c, err, second.ID)
	}
}

func TestHeartbeatExtendsLease(t *testing.T) {
	t.Parallel()
	e := newEnv(t)
	e.addLeg("a", e.clock.Now())
	c := e.claim("r")
	e.clock.Advance(20 * time.Second)
	if err := e.q.Heartbeat(context.Background(), c.Leg.ID, c.Leg.Generation); err != nil {
		t.Fatalf("Heartbeat: %v", err)
	}
	got := e.get(c.Leg.ID)
	if want := e.clock.Now().Add(testLease); got.LeaseUntil == nil || !got.LeaseUntil.Equal(want) {
		t.Fatalf("lease = %v, want %v", got.LeaseUntil, want)
	}
	// 40s after the claim the original lease is over but the extended one is not.
	e.clock.Advance(20 * time.Second)
	if requeued, unknown, err := e.q.Sweep(context.Background()); err != nil || requeued != 0 || unknown != 0 {
		t.Fatalf("Sweep = %d, %d, %v; want nothing swept", requeued, unknown, err)
	}
}

func TestMarkRunningAndCheckpoint(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	e := newEnv(t)
	e.addLeg("a", e.clock.Now())
	c := e.claim("r")
	if err := e.q.MarkRunning(ctx, c.Leg.ID, c.Leg.Generation); err != nil {
		t.Fatalf("MarkRunning: %v", err)
	}
	if err := e.q.Checkpoint(ctx, c.Leg.ID, c.Leg.Generation, []byte(`{"phase":2}`)); err != nil {
		t.Fatalf("Checkpoint: %v", err)
	}
	got := e.get(c.Leg.ID)
	if got.State != "running" || got.StartedAt == nil || string(got.Resume) != `{"phase": 2}` {
		t.Fatalf("leg = state %q started %v resume %s", got.State, got.StartedAt, got.Resume)
	}
	// A running leg still accepts writes.
	if err := e.q.Heartbeat(ctx, c.Leg.ID, c.Leg.Generation); err != nil {
		t.Fatalf("Heartbeat while running: %v", err)
	}
}

// legWrites is every method that takes a generation, called with a generation.
func legWrites(q *Queue, legID, opID int64) map[string]func(gen int64) error {
	ctx := context.Background()
	return map[string]func(int64) error{
		"Heartbeat":   func(g int64) error { return q.Heartbeat(ctx, legID, g) },
		"MarkRunning": func(g int64) error { return q.MarkRunning(ctx, legID, g) },
		"Checkpoint":  func(g int64) error { return q.Checkpoint(ctx, legID, g, []byte(`{"stale":true}`)) },
		"Intend": func(g int64) error {
			_, err := q.Intend(ctx, legID, g, "stale-op", "stale-key", []byte(`{}`))
			return err
		},
		"Finish": func(g int64) error { return q.Finish(ctx, legID, g, opID, true, []byte(`{"stale":true}`)) },
		"Complete": func(g int64) error {
			return q.Complete(ctx, legID, g, Outcome{State: "succeeded", Result: []byte(`{"stale":true}`)})
		},
		"Release": func(g int64) error { return q.Release(ctx, legID, g) },
	}
}

func TestStaleGenerationIsRejectedEverywhere(t *testing.T) {
	t.Parallel()
	for _, name := range []string{"Heartbeat", "MarkRunning", "Checkpoint", "Intend", "Finish", "Complete", "Release"} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			e := newEnv(t)
			e.addLeg("svc", e.clock.Now())
			first := e.claim("old")
			// The old holder intended an operation before it lost the lease; Finish
			// must not be able to settle it after the leg moved on.
			op, err := e.q.Intend(context.Background(), first.Leg.ID, first.Leg.Generation, "deploy", "k1", []byte(`{"v":1}`))
			if err != nil {
				t.Fatalf("Intend: %v", err)
			}
			e.clock.Advance(testLease + time.Second)
			if _, _, err := e.q.Sweep(context.Background()); err != nil {
				t.Fatalf("Sweep: %v", err)
			}
			second := e.claim("new")
			before := e.get(second.Leg.ID)
			opsBefore, err := e.q.Ops(context.Background(), second.Leg.ID)
			if err != nil {
				t.Fatalf("Ops: %v", err)
			}

			err = legWrites(e.q, first.Leg.ID, op.ID)[name](first.Leg.Generation)
			if !errors.Is(err, ErrLeaseLost) {
				t.Fatalf("%s with stale generation = %v, want ErrLeaseLost", name, err)
			}

			after := e.get(second.Leg.ID)
			if !reflect.DeepEqual(before, after) {
				t.Fatalf("stale %s changed the leg:\nbefore %+v\nafter  %+v", name, before, after)
			}
			opsAfter, err := e.q.Ops(context.Background(), second.Leg.ID)
			if err != nil {
				t.Fatalf("Ops: %v", err)
			}
			if !reflect.DeepEqual(opsBefore, opsAfter) {
				t.Fatalf("stale %s changed the operations:\nbefore %+v\nafter  %+v", name, opsBefore, opsAfter)
			}
		})
	}
}

func TestCurrentGenerationIsAcceptedEverywhere(t *testing.T) {
	t.Parallel()
	for _, name := range []string{"Heartbeat", "MarkRunning", "Checkpoint", "Intend", "Finish", "Complete", "Release"} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			e := newEnv(t)
			e.addLeg("svc", e.clock.Now())
			c := e.claim("r")
			op, err := e.q.Intend(context.Background(), c.Leg.ID, c.Leg.Generation, "deploy", "k1", nil)
			if err != nil {
				t.Fatalf("Intend: %v", err)
			}
			if err := legWrites(e.q, c.Leg.ID, op.ID)[name](c.Leg.Generation); err != nil {
				t.Fatalf("%s with the current generation = %v", name, err)
			}
		})
	}
}

func TestSettledLegRejectsFurtherWrites(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	e := newEnv(t)
	e.addLeg("svc", e.clock.Now())
	c := e.claim("r")
	op, err := e.q.Intend(ctx, c.Leg.ID, c.Leg.Generation, "deploy", "k", nil)
	if err != nil {
		t.Fatalf("Intend: %v", err)
	}
	if err := e.q.Complete(ctx, c.Leg.ID, c.Leg.Generation, Outcome{State: "failed", FailureShort: "boom"}); err != nil {
		t.Fatalf("Complete: %v", err)
	}
	for name, call := range legWrites(e.q, c.Leg.ID, op.ID) {
		if err := call(c.Leg.Generation); !errors.Is(err, ErrLeaseLost) {
			t.Errorf("%s after Complete = %v, want ErrLeaseLost", name, err)
		}
	}
	if got := e.get(c.Leg.ID); got.State != "failed" {
		t.Fatalf("state = %q, want failed", got.State)
	}
}

func TestStaleCompleteDoesNotOverwriteNewerResult(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	e := newEnv(t)
	oldGen, newGen, legID := e.reclaimed()

	if err := e.q.Complete(ctx, legID, newGen, Outcome{State: "failed", FailureShort: "new failed", FailureDetail: "detail", Result: []byte(`{"by":"new"}`)}); err != nil {
		t.Fatalf("new holder Complete: %v", err)
	}
	err := e.q.Complete(ctx, legID, oldGen, Outcome{State: "succeeded", Result: []byte(`{"by":"old"}`)})
	if !errors.Is(err, ErrLeaseLost) {
		t.Fatalf("old holder Complete = %v, want ErrLeaseLost", err)
	}
	got := e.get(legID)
	if got.State != "failed" || got.FailureShort != "new failed" || string(got.Result) != `{"by": "new"}` {
		t.Fatalf("leg = state %q short %q result %s; the newer result must stand", got.State, got.FailureShort, got.Result)
	}
}

func TestCompleteStoresOutcomeAndRejectsBadStates(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	e := newEnv(t)
	for _, state := range []string{"succeeded", "failed", "unknown", "cancelled"} {
		e.addLeg(state, e.clock.Now())
		c := e.claim("r")
		if err := e.q.Complete(ctx, c.Leg.ID, c.Leg.Generation, Outcome{State: state, FailureShort: "s", FailureDetail: "d", Result: []byte(`{"x":1}`)}); err != nil {
			t.Fatalf("Complete(%s): %v", state, err)
		}
		got := e.get(c.Leg.ID)
		if got.State != state || got.FinishedAt == nil || !got.FinishedAt.Equal(e.clock.Now()) ||
			got.FailureShort != "s" || got.FailureDetail != "d" || string(got.Result) != `{"x": 1}` {
			t.Fatalf("after Complete(%s): %+v", state, got)
		}
	}
	for _, bad := range []string{"", "queued", "running", "claimed", "pending", "skipped", "bogus"} {
		e.addLeg("bad-"+bad, e.clock.Now())
		c := e.claim("r")
		err := e.q.Complete(ctx, c.Leg.ID, c.Leg.Generation, Outcome{State: bad})
		if !errors.Is(err, store.ErrInvalid) {
			t.Errorf("Complete(%q) = %v, want store.ErrInvalid", bad, err)
		}
		if got := e.get(c.Leg.ID); got.State != "claimed" || got.FinishedAt != nil {
			t.Errorf("Complete(%q) changed the leg: %+v", bad, got)
		}
	}
}

func TestIntendIsIdempotentPerKeyAndSurvivesReclaim(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	e := newEnv(t)
	e.addLeg("svc", e.clock.Now())
	first := e.claim("old")
	op, err := e.q.Intend(ctx, first.Leg.ID, first.Leg.Generation, "register-task-def", "key-1", []byte(`{"image":"v1"}`))
	if err != nil {
		t.Fatalf("Intend: %v", err)
	}
	if op.State != "intended" || op.Name != "register-task-def" || op.Key != "key-1" || op.LegID != first.Leg.ID || string(op.Intent) != `{"image": "v1"}` {
		t.Fatalf("op = %+v", op)
	}
	if other, err := e.q.Intend(ctx, first.Leg.ID, first.Leg.Generation, "update-service", "key-2", nil); err != nil || other.ID == op.ID || other.Seq != op.Seq+1 {
		t.Fatalf("second key = %+v, %v; want a new operation with the next seq", other, err)
	}

	// The runner dies before it finishes the operation; another one takes over.
	e.clock.Advance(testLease + time.Second)
	if _, _, err := e.q.Sweep(ctx); err != nil {
		t.Fatalf("Sweep: %v", err)
	}
	second := e.claim("new")
	ops, err := e.q.Ops(ctx, second.Leg.ID)
	if err != nil || len(ops) != 2 || ops[0].ID != op.ID || ops[0].State != "intended" || ops[1].Key != "key-2" {
		t.Fatalf("Ops after reclaim = %+v, %v; want both intended operations kept in order", ops, err)
	}
	again, err := e.q.Intend(ctx, second.Leg.ID, second.Leg.Generation, "register-task-def", "key-1", []byte(`{"image":"CHANGED"}`))
	if err != nil {
		t.Fatalf("Intend after reclaim: %v", err)
	}
	if again.ID != op.ID || again.State != "intended" || string(again.Intent) != `{"image": "v1"}` {
		t.Fatalf("second Intend = %+v, want the original operation %+v", again, op)
	}
	if ops, _ := e.q.Ops(ctx, second.Leg.ID); len(ops) != 2 {
		t.Fatalf("%d operations, want 2", len(ops))
	}

	// Finish settles it; a later Intend with the same key reports it done.
	if err := e.q.Finish(ctx, second.Leg.ID, second.Leg.Generation, op.ID, true, []byte(`{"arn":"x"}`)); err != nil {
		t.Fatalf("Finish: %v", err)
	}
	done, err := e.q.Intend(ctx, second.Leg.ID, second.Leg.Generation, "register-task-def", "key-1", nil)
	if err != nil || done.ID != op.ID || done.State != "done" || string(done.Result) != `{"arn": "x"}` {
		t.Fatalf("Intend after Finish = %+v, %v; want the done operation", done, err)
	}
}

func TestFinishRecordsFailureAndIgnoresOtherLegsOperations(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	e := newEnv(t)
	e.addLeg("a", e.clock.Now())
	e.addLeg("b", e.clock.Now())
	a, b := e.claim("r"), e.claim("r")
	opA, err := e.q.Intend(ctx, a.Leg.ID, a.Leg.Generation, "n", "k", nil)
	if err != nil {
		t.Fatalf("Intend: %v", err)
	}
	if err := e.q.Finish(ctx, a.Leg.ID, a.Leg.Generation, opA.ID, false, []byte(`{"err":"x"}`)); err != nil {
		t.Fatalf("Finish: %v", err)
	}
	ops, _ := e.q.Ops(ctx, a.Leg.ID)
	if len(ops) != 1 || ops[0].State != "failed" || string(ops[0].Result) != `{"err": "x"}` {
		t.Fatalf("ops = %+v, want one failed operation", ops)
	}
	// b's valid generation must not let it settle a's operation.
	opA2, _ := e.q.Intend(ctx, a.Leg.ID, a.Leg.Generation, "n2", "k2", nil)
	if err := e.q.Finish(ctx, b.Leg.ID, b.Leg.Generation, opA2.ID, true, nil); !errors.Is(err, store.ErrNotFound) {
		t.Fatalf("Finish of another leg's operation = %v, want store.ErrNotFound", err)
	}
	if ops, _ := e.q.Ops(ctx, a.Leg.ID); ops[1].State != "intended" {
		t.Fatalf("a's operation was settled through b: %+v", ops[1])
	}
}

func TestConcurrentIntendWithOneKeyCreatesOneOperation(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	e := newEnv(t)
	e.addLeg("svc", e.clock.Now())
	c := e.claim("r")

	const callers = 20
	ids := make([]int64, callers)
	var wg sync.WaitGroup
	for i := 0; i < callers; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			op, err := e.q.Intend(ctx, c.Leg.ID, c.Leg.Generation, "deploy", "same-key", []byte(`{}`))
			if err != nil {
				t.Errorf("Intend: %v", err)
				return
			}
			ids[i] = op.ID
		}()
	}
	wg.Wait()
	ops, err := e.q.Ops(ctx, c.Leg.ID)
	if err != nil || len(ops) != 1 {
		t.Fatalf("Ops = %+v, %v; want exactly one operation", ops, err)
	}
	for i, id := range ids {
		if id != ops[0].ID {
			t.Errorf("caller %d got operation %d, want %d", i, id, ops[0].ID)
		}
	}
}

func TestConcurrentIntendWithDistinctKeysGivesDistinctSeq(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	e := newEnv(t)
	e.addLeg("svc", e.clock.Now())
	c := e.claim("r")
	const callers = 20
	var wg sync.WaitGroup
	for i := 0; i < callers; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			if _, err := e.q.Intend(ctx, c.Leg.ID, c.Leg.Generation, "n", fmt.Sprintf("key-%d", i), nil); err != nil {
				t.Errorf("Intend key-%d: %v", i, err)
			}
		}()
	}
	wg.Wait()
	ops, err := e.q.Ops(ctx, c.Leg.ID)
	if err != nil || len(ops) != callers {
		t.Fatalf("Ops = %d, %v; want %d", len(ops), err, callers)
	}
	seqs := make([]int, len(ops))
	for i, op := range ops {
		seqs[i] = op.Seq
	}
	if !sort.IntsAreSorted(seqs) || seqs[0] != 1 || seqs[len(seqs)-1] != callers {
		t.Fatalf("seqs = %v, want 1..%d in order", seqs, callers)
	}
}

func TestSweepRequeuesThenMarksUnknownAtFiveAttempts(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	e := newEnv(t)
	leg := e.addLeg("svc", e.clock.Now())
	var opID int64
	for attempt := 1; attempt <= 5; attempt++ {
		c := e.claim(fmt.Sprintf("runner-%d", attempt))
		if c.Leg.Attempt != attempt || c.Leg.Generation != int64(attempt) {
			t.Fatalf("attempt %d: leg attempt %d generation %d", attempt, c.Leg.Attempt, c.Leg.Generation)
		}
		if attempt == 1 {
			if err := e.q.Checkpoint(ctx, leg.ID, c.Leg.Generation, []byte(`{"cp":1}`)); err != nil {
				t.Fatalf("Checkpoint: %v", err)
			}
			op, err := e.q.Intend(ctx, leg.ID, c.Leg.Generation, "n", "k", nil)
			if err != nil {
				t.Fatalf("Intend: %v", err)
			}
			opID = op.ID
		}
		// Not expired yet: a sweep leaves it alone.
		if requeued, unknown, err := e.q.Sweep(ctx); err != nil || requeued+unknown != 0 {
			t.Fatalf("early Sweep = %d, %d, %v", requeued, unknown, err)
		}
		e.clock.Advance(testLease + time.Second)
		requeued, unknown, err := e.q.Sweep(ctx)
		if err != nil {
			t.Fatalf("Sweep: %v", err)
		}
		got := e.get(leg.ID)
		if attempt < 5 {
			if requeued != 1 || unknown != 0 || got.State != "queued" || got.RunnerID != fmt.Sprintf("runner-%d", attempt) || got.LeaseUntil != nil ||
				got.Attempt != attempt || got.LeaseExpiries != attempt || string(got.Resume) != `{"cp": 1}` {
				t.Fatalf("attempt %d: sweep = %d, %d; leg %+v", attempt, requeued, unknown, got)
			}
			if ops, _ := e.q.Ops(ctx, leg.ID); len(ops) != 1 || ops[0].ID != opID || ops[0].State != "intended" {
				t.Fatalf("attempt %d: operations %+v not kept", attempt, ops)
			}
			continue
		}
		if requeued != 0 || unknown != 1 || got.State != "unknown" ||
			got.FailureDetail != "no runner could confirm the outcome after 5 attempts" || got.FinishedAt == nil {
			t.Fatalf("attempt 5: sweep = %d, %d; leg %+v", requeued, unknown, got)
		}
	}
	// An unknown leg is not offered again.
	if c, err := e.q.Claim(ctx, "r"); err != nil || c != nil {
		t.Fatalf("Claim after unknown = %v, %v", c, err)
	}
}

func TestSweepIgnoresSettledAndQueuedLegs(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	e := newEnv(t)
	e.addLeg("done", e.clock.Now())
	e.addLeg("queued", e.clock.Now())
	c := e.claim("r")
	if err := e.q.Complete(ctx, c.Leg.ID, c.Leg.Generation, Outcome{State: "succeeded"}); err != nil {
		t.Fatalf("Complete: %v", err)
	}
	e.clock.Advance(time.Hour)
	if requeued, unknown, err := e.q.Sweep(ctx); err != nil || requeued != 0 || unknown != 0 {
		t.Fatalf("Sweep = %d, %d, %v", requeued, unknown, err)
	}
	if got := e.get(c.Leg.ID); got.State != "succeeded" {
		t.Fatalf("settled leg state = %q", got.State)
	}
}

func TestSweepRacingCompleteLeavesOneConsistentOutcome(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	e := newEnv(t)
	for i := 0; i < 30; i++ {
		e.addLeg(fmt.Sprintf("svc-%d", i), e.clock.Now())
	}
	var claimed []*Claimed
	for i := 0; i < 30; i++ {
		claimed = append(claimed, e.claim("r"))
	}
	e.clock.Advance(testLease + time.Second)
	var wg sync.WaitGroup
	completed := make([]bool, len(claimed))
	for i, c := range claimed {
		wg.Add(1)
		go func() {
			defer wg.Done()
			err := e.q.Complete(ctx, c.Leg.ID, c.Leg.Generation, Outcome{State: "succeeded"})
			if err != nil && !errors.Is(err, ErrLeaseLost) {
				t.Errorf("Complete leg %d: %v; the loser must get ErrLeaseLost", c.Leg.ID, err)
			}
			completed[i] = err == nil
		}()
	}
	if _, _, err := e.q.Sweep(ctx); err != nil {
		t.Fatalf("Sweep: %v", err)
	}
	wg.Wait()
	for i, c := range claimed {
		got := e.get(c.Leg.ID)
		switch {
		case completed[i] && got.State != "succeeded":
			t.Errorf("leg %d: Complete reported success but state is %q", c.Leg.ID, got.State)
		case !completed[i] && got.State != "queued":
			t.Errorf("leg %d: Complete lost but state is %q, want queued", c.Leg.ID, got.State)
		}
	}
}

func TestReleaseReturnsLegToQueueKeepingResume(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	e := newEnv(t)
	e.addLeg("svc", e.clock.Now())
	c := e.claim("r1")
	if err := e.q.Checkpoint(ctx, c.Leg.ID, c.Leg.Generation, []byte(`{"cp":7}`)); err != nil {
		t.Fatalf("Checkpoint: %v", err)
	}
	op, err := e.q.Intend(ctx, c.Leg.ID, c.Leg.Generation, "n", "k", nil)
	if err != nil {
		t.Fatalf("Intend: %v", err)
	}
	if err := e.q.MarkRunning(ctx, c.Leg.ID, c.Leg.Generation); err != nil {
		t.Fatalf("MarkRunning: %v", err)
	}
	if err := e.q.Release(ctx, c.Leg.ID, c.Leg.Generation); err != nil {
		t.Fatalf("Release: %v", err)
	}
	got := e.get(c.Leg.ID)
	if got.State != "queued" || got.RunnerID != "r1" || got.LeaseUntil != nil || got.Attempt != 1 || got.LeaseExpiries != 0 || got.Generation != 1 || string(got.Resume) != `{"cp": 7}` {
		t.Fatalf("leg after Release = %+v", got)
	}
	if ops, _ := e.q.Ops(ctx, c.Leg.ID); len(ops) != 1 || ops[0].ID != op.ID {
		t.Fatalf("operations after Release = %+v", ops)
	}
	// The next claim is attempt 2, generation 2, and the released holder is stale.
	next := e.claim("r2")
	if next.Leg.Attempt != 2 || next.Leg.Generation != 2 || string(next.Leg.Resume) != `{"cp": 7}` {
		t.Fatalf("reclaimed leg = %+v", next.Leg)
	}
	if err := e.q.Heartbeat(ctx, c.Leg.ID, c.Leg.Generation); !errors.Is(err, ErrLeaseLost) {
		t.Fatalf("Heartbeat by released holder = %v, want ErrLeaseLost", err)
	}
}

func TestCancelRequested(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	e := newEnv(t)
	leg := e.addLeg("svc", e.clock.Now())
	if got, err := e.q.CancelRequested(ctx, leg.ID); err != nil || got {
		t.Fatalf("CancelRequested = %v, %v; want false", got, err)
	}
	if err := store.FlagLegCancel(ctx, e.pool, leg.ID); err != nil {
		t.Fatalf("FlagLegCancel: %v", err)
	}
	if got, err := e.q.CancelRequested(ctx, leg.ID); err != nil || !got {
		t.Fatalf("CancelRequested = %v, %v; want true", got, err)
	}
	if _, err := e.q.CancelRequested(ctx, 999999); !errors.Is(err, store.ErrNotFound) {
		t.Fatalf("CancelRequested(unknown) = %v, want store.ErrNotFound", err)
	}
}

func TestStaleHolderOfSweptQueuedLegIsRejected(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	e := newEnv(t)
	e.addLeg("svc", e.clock.Now())
	first := e.claim("old")
	op, err := e.q.Intend(ctx, first.Leg.ID, first.Leg.Generation, "n", "k", nil)
	if err != nil {
		t.Fatalf("Intend: %v", err)
	}
	e.clock.Advance(testLease + time.Second)
	if _, _, err := e.q.Sweep(ctx); err != nil {
		t.Fatalf("Sweep: %v", err)
	}
	before := e.get(first.Leg.ID)
	if before.State != "queued" {
		t.Fatalf("state = %q, want queued", before.State)
	}
	for name, call := range legWrites(e.q, first.Leg.ID, op.ID) {
		if err := call(first.Leg.Generation); !errors.Is(err, ErrLeaseLost) {
			t.Errorf("%s on a swept, queued leg = %v, want ErrLeaseLost", name, err)
		}
	}
	if after := e.get(first.Leg.ID); !reflect.DeepEqual(before, after) {
		t.Fatalf("stale writes changed the queued leg:\nbefore %+v\nafter  %+v", before, after)
	}
}

// A graceful Release is not a lease expiry: only expiries count toward unknown.
func TestReleasesDoNotConsumeTheExpiryBudget(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	e := newEnv(t)
	leg := e.addLeg("svc", e.clock.Now())
	for i := 1; i <= 4; i++ {
		c := e.claim("r")
		if err := e.q.Release(ctx, leg.ID, c.Leg.Generation); err != nil {
			t.Fatalf("Release %d: %v", i, err)
		}
	}
	for expiry := 1; expiry <= 5; expiry++ {
		c := e.claim("r")
		if c.Leg.Attempt != 4+expiry {
			t.Fatalf("claim %d: attempt = %d, want %d", expiry, c.Leg.Attempt, 4+expiry)
		}
		e.clock.Advance(testLease + time.Second)
		if _, _, err := e.q.Sweep(ctx); err != nil {
			t.Fatalf("Sweep: %v", err)
		}
		got := e.get(leg.ID)
		wantState := "queued"
		if expiry == 5 {
			wantState = "unknown"
		}
		if got.State != wantState || got.LeaseExpiries != expiry {
			t.Fatalf("after expiry %d: state %q expiries %d, want %q, %d", expiry, got.State, got.LeaseExpiries, wantState, expiry)
		}
	}
}

func TestIntendWithKnownKeyAndDifferentNameIsInvalid(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	e := newEnv(t)
	e.addLeg("svc", e.clock.Now())
	c := e.claim("r")
	if _, err := e.q.Intend(ctx, c.Leg.ID, c.Leg.Generation, "register", "k", nil); err != nil {
		t.Fatalf("Intend: %v", err)
	}
	if _, err := e.q.Intend(ctx, c.Leg.ID, c.Leg.Generation, "deregister", "k", nil); !errors.Is(err, store.ErrInvalid) {
		t.Fatalf("Intend with another name = %v, want store.ErrInvalid", err)
	}
	if ops, _ := e.q.Ops(ctx, c.Leg.ID); len(ops) != 1 || ops[0].Name != "register" {
		t.Fatalf("ops = %+v", ops)
	}
}

// With a nil clock the queue uses the database clock (R22).
func TestNilClockUsesDatabaseTime(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	e := newEnv(t)
	q := New(e.runnerPool, testLease, nil)
	// The legs' queued_at is far in the past of the fake clock's date, so the
	// database clock cannot be mistaken for the test clock.
	e.addLeg("svc", e.clock.Now())

	var before, after time.Time
	if err := e.pool.QueryRow(ctx, "SELECT now()").Scan(&before); err != nil {
		t.Fatal(err)
	}
	c, err := q.Claim(ctx, "r")
	if err != nil || c == nil {
		t.Fatalf("Claim = %v, %v", c, err)
	}
	if err := q.Heartbeat(ctx, c.Leg.ID, c.Leg.Generation); err != nil {
		t.Fatalf("Heartbeat: %v", err)
	}
	if err := e.pool.QueryRow(ctx, "SELECT clock_timestamp()").Scan(&after); err != nil {
		t.Fatal(err)
	}
	got := e.get(c.Leg.ID)
	if got.LeaseUntil == nil || got.LeaseUntil.Before(before.Add(testLease-time.Second)) || got.LeaseUntil.After(after.Add(testLease+time.Second)) {
		t.Fatalf("lease_until = %v, want database now (%v .. %v) + %v", got.LeaseUntil, before, after, testLease)
	}
	// Sweep compares against the database clock too: nothing is expired yet,
	// and a lease already in the database's past is.
	if requeued, unknown, err := q.Sweep(ctx); err != nil || requeued+unknown != 0 {
		t.Fatalf("Sweep = %d, %d, %v; want nothing", requeued, unknown, err)
	}
	if _, err := e.pool.Exec(ctx, "UPDATE legs SET lease_until = now() - interval '1 second' WHERE id = $1", c.Leg.ID); err != nil {
		t.Fatal(err)
	}
	if requeued, _, err := q.Sweep(ctx); err != nil || requeued != 1 {
		t.Fatalf("Sweep = %d, %v; want 1 requeued", requeued, err)
	}
}

// R23: a leg keeps its last holder's name while queued, and the next claim says
// who that was, so the runner can tell a person which attempt did not finish.
func TestClaimReportsPreviousRunner(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	e := newEnv(t)
	e.addLeg("svc", e.clock.Now())

	first := e.claim("old")
	if first.PreviousRunnerID != "" {
		t.Fatalf("first claim PreviousRunnerID = %q, want empty", first.PreviousRunnerID)
	}
	e.clock.Advance(testLease + time.Second)
	if requeued, _, err := e.q.Sweep(ctx); err != nil || requeued != 1 {
		t.Fatalf("Sweep = %d, %v", requeued, err)
	}
	if got := e.get(first.Leg.ID); got.State != "queued" || got.RunnerID != "old" || got.LeaseUntil != nil {
		t.Fatalf("swept leg = %+v, want queued, last holder kept, no lease", got)
	}
	second := e.claim("middle")
	if second.PreviousRunnerID != "old" || second.Leg.RunnerID != "middle" {
		t.Fatalf("after a sweep: PreviousRunnerID = %q, RunnerID = %q; want old and middle", second.PreviousRunnerID, second.Leg.RunnerID)
	}
	if err := e.q.Release(ctx, second.Leg.ID, second.Leg.Generation); err != nil {
		t.Fatalf("Release: %v", err)
	}
	third := e.claim("last")
	if third.PreviousRunnerID != "middle" {
		t.Fatalf("after a release: PreviousRunnerID = %q, want middle", third.PreviousRunnerID)
	}
}

func TestSweepRecordsLeaseExpired(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	e := newEnv(t)
	start := e.clock.Now().Add(-time.Minute)
	expired := func() int {
		t.Helper()
		n, err := store.CountEvents(ctx, e.pool, "lease_expired", start)
		if err != nil {
			t.Fatalf("CountEvents: %v", err)
		}
		return n
	}

	// Two legs held by dead runners and one that is still alive.
	e.addLeg("a", e.clock.Now())
	e.addLeg("b", e.clock.Now())
	e.claim("dead-1")
	e.claim("dead-2")
	e.clock.Advance(testLease - 5*time.Second)
	e.addLeg("c", e.clock.Now())
	e.claim("alive")
	e.clock.Advance(10 * time.Second)

	if requeued, unknown, err := e.q.Sweep(ctx); err != nil || requeued != 2 || unknown != 0 {
		t.Fatalf("Sweep = %d, %d, %v; want 2 requeued", requeued, unknown, err)
	}
	if n := expired(); n != 2 {
		t.Fatalf("lease_expired events after the first sweep = %d, want 2 (one per requeued leg, none for the live one)", n)
	}
	if _, _, err := e.q.Sweep(ctx); err != nil {
		t.Fatalf("second Sweep: %v", err)
	}
	if n := expired(); n != 2 {
		t.Fatalf("lease_expired events after a sweep that found nothing = %d, want still 2", n)
	}

	// A leg that reaches the fifth expiry becomes unknown and counts too.
	e2 := newEnv(t)
	e2.addLeg("svc", e2.clock.Now())
	for attempt := 1; attempt <= MaxLeaseExpiries; attempt++ {
		e2.claim(fmt.Sprintf("runner-%d", attempt))
		e2.clock.Advance(testLease + time.Second)
		if _, _, err := e2.q.Sweep(ctx); err != nil {
			t.Fatalf("Sweep: %v", err)
		}
	}
	n, err := store.CountEvents(ctx, e2.pool, "lease_expired", start)
	if err != nil || n != MaxLeaseExpiries {
		t.Fatalf("lease_expired events = %d, %v; want %d (four requeues and the unknown)", n, err, MaxLeaseExpiries)
	}
}

func TestSweepSurvivesEventRecordingFailure(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	e := newEnv(t)
	leg := e.addLeg("svc", e.clock.Now())
	e.claim("dead")
	// Every insert into system_events now fails.
	if _, err := e.pool.Exec(ctx, `ALTER TABLE system_events ADD CONSTRAINT never CHECK (false) NOT VALID`); err != nil {
		t.Fatalf("break system_events: %v", err)
	}
	e.clock.Advance(testLease + time.Second)
	requeued, unknown, err := e.q.Sweep(ctx)
	if err != nil || requeued != 1 || unknown != 0 {
		t.Fatalf("Sweep = %d, %d, %v; want the leg requeued and no error", requeued, unknown, err)
	}
	if got := e.get(leg.ID); got.State != "queued" {
		t.Fatalf("leg state = %q, want queued", got.State)
	}
}

// A runner connected as its own role, which cannot read the freezes table,
// still receives the freezes the orchestrator put in the resolve leg's input.
func TestRunnerRoleClaimsAResolveLegWithItsFreezes(t *testing.T) {
	e := newEnv(t)
	until := e.clock.Now().Add(time.Hour)
	queuedAt := e.clock.Now()
	if _, err := store.InsertLeg(context.Background(), e.pool, store.Leg{
		RunID: e.runID, Kind: "resolve", State: "queued", QueuedAt: &queuedAt,
		Input: store.FreezesInput([]store.Freeze{{Environment: "prod-1", Jobs: []string{"deploy-backend"}, Reason: "release freeze", ExpiresAt: until}}),
	}); err != nil {
		t.Fatalf("InsertLeg: %v", err)
	}
	if _, err := e.runnerPool.Exec(context.Background(), `SELECT 1 FROM freezes`); err == nil {
		t.Fatal("the runner role can read freezes")
	}

	claimed := e.claim("runner-a")
	active, err := store.FreezesFromInput(claimed.Leg.Input)
	if err != nil || len(active) != 1 {
		t.Fatalf("claimed freezes = %+v, %v; want the one in the input", active, err)
	}
	if reason := store.FrozenReason(store.Run{Environment: "prod-1", JobID: "deploy-backend"}, active); reason == "" {
		t.Error("the freeze does not apply to a run of its environment and job")
	}
}

func TestLegResultReadsOnlyASucceededLegOfTheStepAndService(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	e := newEnv(t)
	e.addLeg("web", e.clock.Now())
	c := e.claim("r")
	if _, found, err := e.q.LegResult(ctx, e.runID, "deploy", "web"); err != nil || found {
		t.Fatalf("LegResult of a leg that has not finished = %v, %v; want not found", found, err)
	}
	if err := e.q.Complete(ctx, c.Leg.ID, c.Leg.Generation, Outcome{State: "succeeded", Result: []byte(`{"kept_outputs":[]}`)}); err != nil {
		t.Fatalf("Complete: %v", err)
	}
	got, found, err := e.q.LegResult(ctx, e.runID, "deploy", "web")
	if err != nil || !found || string(got) != `{"kept_outputs": []}` {
		t.Fatalf("LegResult = %s, %v, %v", got, found, err)
	}
	if _, found, _ := e.q.LegResult(ctx, e.runID, "deploy", "other"); found {
		t.Error("the result of another service's leg was returned")
	}
	if _, found, _ := e.q.LegResult(ctx, e.runID, "other-step", "web"); found {
		t.Error("the result of another step's leg was returned")
	}
}

// A pinned read must never be satisfied by another run's leg of the same step and service.
func TestLegResultNeverReturnsAnotherRunsLeg(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	e := newEnv(t)
	first, err := store.GetRun(ctx, e.pool, e.runID)
	if err != nil {
		t.Fatalf("GetRun: %v", err)
	}
	other := first
	other.ID = 0
	created, err := store.InsertRun(ctx, e.pool, other, []store.RunStep{{Name: "deploy", Use: "ecs-deploy", Position: 0, Needs: []byte(`[]`)}}, nil)
	if err != nil {
		t.Fatalf("InsertRun: %v", err)
	}
	steps, err := store.StepsOfRun(ctx, e.pool, created.ID)
	if err != nil || len(steps) != 1 {
		t.Fatalf("StepsOfRun: %v", err)
	}
	now := e.clock.Now()
	leg, err := store.InsertLeg(ctx, e.pool, store.Leg{RunID: created.ID, StepID: &steps[0].ID, Kind: "step", Service: "web", Version: "1.0", State: "succeeded", QueuedAt: &now})
	if err != nil {
		t.Fatalf("InsertLeg: %v", err)
	}
	if _, err := e.pool.Exec(ctx, `UPDATE legs SET result = '{"kept_outputs":[{"path":"dist"}]}'::jsonb WHERE id = $1`, leg.ID); err != nil {
		t.Fatal(err)
	}
	if got, found, err := e.q.LegResult(ctx, created.ID, "deploy", "web"); err != nil || !found {
		t.Fatalf("the run's own leg: %s, %v, %v", got, found, err)
	}
	if got, found, err := e.q.LegResult(ctx, e.runID, "deploy", "web"); err != nil || found {
		t.Errorf("run %d got the result of run %d's leg: %s", e.runID, created.ID, got)
	}
}

func TestOutputsAreStoredWithASucceededLegAndReadBackForItsStepAndService(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	e := newEnv(t)
	e.addLeg("web", e.clock.Now())
	c := e.claim("r")
	if _, found, err := e.q.LegOutputs(ctx, e.runID, "deploy", "web"); err != nil || found {
		t.Fatalf("LegOutputs of a leg that has not finished = %v, %v; want not found", found, err)
	}
	hostile := map[string]string{"bundle": `3fa9c1`, "quote": `a"b\c{steps.x.y}`, "unicode": "é😀", "empty": ""}
	if err := e.q.Complete(ctx, c.Leg.ID, c.Leg.Generation, Outcome{State: "succeeded", Outputs: hostile}); err != nil {
		t.Fatalf("Complete: %v", err)
	}
	got, found, err := e.q.LegOutputs(ctx, e.runID, "deploy", "web")
	if err != nil || !found || len(got) != len(hostile) {
		t.Fatalf("LegOutputs = %v, %v, %v", got, found, err)
	}
	for name, want := range hostile {
		if got[name] != want {
			t.Errorf("%s = %q, want %q", name, got[name], want)
		}
	}
	if stored := e.get(c.Leg.ID).Outputs; stored["quote"] != hostile["quote"] {
		t.Errorf("the stored leg has %v", stored)
	}
	if _, found, _ := e.q.LegOutputs(ctx, e.runID, "deploy", "other"); found {
		t.Error("the outputs of another service's leg were returned")
	}
	if _, found, _ := e.q.LegOutputs(ctx, e.runID, "other-step", "web"); found {
		t.Error("the outputs of another step's leg were returned")
	}
}

func TestALegThatWroteNoOutputsHasNoneAndOnlyASucceededLegKeepsThem(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	e := newEnv(t)
	e.addLeg("web", e.clock.Now())
	e.addLeg("api", e.clock.Now())
	for _, state := range []string{"succeeded", "failed"} {
		c := e.claim("r")
		outputs := map[string]string{"bundle": "x"}
		if state == "succeeded" {
			outputs = nil
		}
		if err := e.q.Complete(ctx, c.Leg.ID, c.Leg.Generation, Outcome{State: state, FailureShort: "no", Outputs: outputs}); err != nil {
			t.Fatalf("Complete: %v", err)
		}
		if stored := e.get(c.Leg.ID).Outputs; stored != nil {
			t.Errorf("a %s leg stored outputs %v (a leg that wrote none, or did not succeed, keeps none)", state, stored)
		}
	}
	if got, found, err := e.q.LegOutputs(ctx, e.runID, "deploy", "web"); err != nil || (found && len(got) != 0) {
		t.Errorf("LegOutputs of a leg with none = %v, %v, %v", got, found, err)
	}
	if _, found, _ := e.q.LegOutputs(ctx, e.runID, "deploy", "api"); found {
		t.Error("a failed leg has outputs")
	}
}

// A retried step's outputs are those of the try that succeeded: a new try starts with none.
func TestAnotherTryOfAStepStartsWithNoOutputs(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	e := newEnv(t)
	e.addLeg("web", e.clock.Now())
	c := e.claim("r")
	if err := e.q.Complete(ctx, c.Leg.ID, c.Leg.Generation, Outcome{State: "failed", FailureShort: "no"}); err != nil {
		t.Fatalf("Complete: %v", err)
	}
	if _, err := e.pool.Exec(ctx, `UPDATE legs SET outputs = '{"bundle":"old"}' WHERE id = $1`, c.Leg.ID); err != nil {
		t.Fatalf("seed outputs: %v", err)
	}
	if err := store.RetryLeg(ctx, e.pool, c.Leg.ID, 1, time.Second, e.clock.Now(), ""); err != nil {
		t.Fatalf("RetryLeg: %v", err)
	}
	if got := e.get(c.Leg.ID).Outputs; got != nil {
		t.Errorf("the new try kept outputs %v of the earlier one", got)
	}
}

// A new try keeps how long the given-up tries ran, so the step health report
// can count the time a retried step lost even after it passed.
func TestAnotherTryAddsTheFailedTryDuration(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	e := newEnv(t)
	e.addLeg("web", e.clock.Now())
	c := e.claim("r")
	if err := e.q.Complete(ctx, c.Leg.ID, c.Leg.Generation, Outcome{State: "failed", FailureShort: "no"}); err != nil {
		t.Fatalf("Complete: %v", err)
	}
	start := time.Date(2026, 11, 20, 10, 0, 0, 0, time.UTC)
	setTimes := func(d time.Duration) {
		t.Helper()
		if _, err := e.pool.Exec(ctx, `UPDATE legs SET started_at = $2, finished_at = $3 WHERE id = $1`, c.Leg.ID, start, start.Add(d)); err != nil {
			t.Fatalf("set times: %v", err)
		}
	}
	failedTries := func() time.Duration {
		t.Helper()
		var ns int64
		if err := e.pool.QueryRow(ctx, `SELECT failed_tries_ns FROM legs WHERE id = $1`, c.Leg.ID).Scan(&ns); err != nil {
			t.Fatalf("read failed_tries_ns: %v", err)
		}
		return time.Duration(ns)
	}
	setTimes(90 * time.Second)
	if err := store.RetryLeg(ctx, e.pool, c.Leg.ID, 1, time.Second, e.clock.Now(), ""); err != nil {
		t.Fatalf("RetryLeg: %v", err)
	}
	if got := failedTries(); got != 90*time.Second {
		t.Fatalf("after try 1 failed_tries = %v, want 1m30s", got)
	}
	if _, err := e.pool.Exec(ctx, `UPDATE legs SET state = 'failed' WHERE id = $1`, c.Leg.ID); err != nil {
		t.Fatalf("fail try 2: %v", err)
	}
	setTimes(30 * time.Second)
	if err := store.RetryLeg(ctx, e.pool, c.Leg.ID, 2, time.Second, e.clock.Now(), ""); err != nil {
		t.Fatalf("RetryLeg: %v", err)
	}
	if got := failedTries(); got != 2*time.Minute {
		t.Errorf("after try 2 failed_tries = %v, want 2m (the sum)", got)
	}
}
