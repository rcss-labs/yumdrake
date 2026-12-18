package terraducktel

import (
	"context"
	"encoding/json"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/aws/aws-sdk-go-v2/service/secretsmanager"
	"github.com/aws/smithy-go"

	"github.com/rcss-labs/yumdrake/internal/approval"
	"github.com/rcss-labs/yumdrake/internal/manifest"
	"github.com/rcss-labs/yumdrake/internal/queue"
	"github.com/rcss-labs/yumdrake/internal/runner/runnertest"
	"github.com/rcss-labs/yumdrake/internal/store"
	tdt "github.com/rcss-labs/yumdrake/internal/terraducktel"
	"github.com/rcss-labs/yumdrake/internal/terraducktel/tdtfake"
)

const (
	apiKey   = "tdt_supersecretkey1234"
	wsID     = "ws-1"
	runNo    = 77
	legID    = 902
	secretAR = "arn:aws:secretsmanager:us-east-1:123456789012:secret:payments-db-AbCdEf"
	dbSecret = "hunter2-very-secret"
)

var t0 = time.Date(2026, 12, 18, 10, 0, 0, 0, time.UTC)

type fakeClock struct {
	mu sync.Mutex
	t  time.Time
	// onSleep, when set, runs at the start of each Sleep with its number.
	onSleep func(n int)
	sleeps  int
}

func (c *fakeClock) Now() time.Time { c.mu.Lock(); defer c.mu.Unlock(); return c.t }
func (c *fakeClock) Sleep(ctx context.Context, d time.Duration) error {
	c.mu.Lock()
	c.sleeps++
	n, hook := c.sleeps, c.onSleep
	c.mu.Unlock()
	if hook != nil {
		hook(n)
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	c.mu.Lock()
	c.t = c.t.Add(d)
	c.mu.Unlock()
	return nil
}

// fakeApprovals is a scripted approval.Waiter. It stays in-package instead of
// approvaltest.Fake because the tests assert that the leg's Wait goroutine has
// ended (waitEnded) and count withdrawals, which the shared Fake does not expose.
// Decide is called once by Wait;
// with Block set (or Decide nil) Wait blocks until ctx ends or Withdraw.
type fakeApprovals struct {
	mu        sync.Mutex
	decide    func() (approval.Decision, bool) // ok=false blocks
	opened    []approval.Request
	withdrawn []string
	waiting   int
	released  chan struct{}
	waitEnded int
	openErr   error
}

func newApprovals(decide func() (approval.Decision, bool)) *fakeApprovals {
	return &fakeApprovals{decide: decide, released: make(chan struct{})}
}

func decides(outcome approval.Outcome, by string) *fakeApprovals {
	return newApprovals(func() (approval.Decision, bool) {
		d := approval.Decision{Outcome: outcome}
		if by != "" {
			d.By = []approval.Person{{Name: by}}
		}
		return d, true
	})
}

func blocks() *fakeApprovals {
	return newApprovals(func() (approval.Decision, bool) { return approval.Decision{}, false })
}

func (a *fakeApprovals) Open(_ context.Context, _ approval.Leg, req approval.Request) (approval.Pending, error) {
	a.mu.Lock()
	defer a.mu.Unlock()
	if a.openErr != nil {
		return approval.Pending{}, a.openErr
	}
	a.opened = append(a.opened, req)
	return approval.Pending{ID: 5, Key: req.Key}, nil
}

func (a *fakeApprovals) Wait(ctx context.Context, _ approval.Pending) (approval.Decision, error) {
	a.mu.Lock()
	a.waiting++
	a.mu.Unlock()
	defer func() { a.mu.Lock(); a.waitEnded++; a.mu.Unlock() }()
	if d, ok := a.decide(); ok {
		return d, nil
	}
	select {
	case <-ctx.Done():
		return approval.Decision{}, ctx.Err()
	case <-a.released:
		return approval.Decision{Outcome: approval.Cancelled}, nil
	}
}

func (a *fakeApprovals) Withdraw(_ context.Context, _ approval.Pending, reason string) error {
	a.mu.Lock()
	defer a.mu.Unlock()
	a.withdrawn = append(a.withdrawn, reason)
	select {
	case <-a.released:
	default:
		close(a.released)
	}
	return nil
}

func (a *fakeApprovals) counts() (opened, withdrawn, ended int) {
	a.mu.Lock()
	defer a.mu.Unlock()
	return len(a.opened), len(a.withdrawn), a.waitEnded
}

type fakeSecrets struct{ values map[string]string }

func (s fakeSecrets) GetSecretValue(_ context.Context, in *secretsmanager.GetSecretValueInput, _ ...func(*secretsmanager.Options)) (*secretsmanager.GetSecretValueOutput, error) {
	v, ok := s.values[*in.SecretId]
	if !ok {
		return nil, &smithy.GenericAPIError{Code: "ResourceNotFoundException", Message: "no such secret"}
	}
	return &secretsmanager.GetSecretValueOutput{SecretString: &v}, nil
}

type fixture struct {
	t         *testing.T
	srv       *tdtfake.Server
	env       *runnertest.Env
	clock     *fakeClock
	plan      manifest.TerraDuckTelPlan
	approvals *fakeApprovals
	secrets   fakeSecrets
	apply     bool
	ctx       context.Context
	// wrap, when set, wraps the client the leg gets (to make a call fail).
	wrap func(tdt.API) tdt.API
}

func newFixture(t *testing.T, apply bool) *fixture {
	t.Helper()
	srv := tdtfake.New(t, apiKey)
	srv.AddWorkspace(tdt.Workspace{ID: wsID, Name: "net-prod"})
	return &fixture{t: t, srv: srv, env: &runnertest.Env{Attempt: 1}, clock: &fakeClock{t: t0}, apply: apply,
		secrets: fakeSecrets{values: map[string]string{secretAR: dbSecret}},
		ctx:     context.Background(),
		plan: manifest.TerraDuckTelPlan{Connection: "main", ConnectionURL: srv.URL, WorkspaceID: wsID, WorkspaceName: "net-prod",
			ApproverGroups: []string{"platform"}, PlanTimeout: 10 * time.Minute, ApprovalTimeout: time.Hour, ApplyTimeout: 10 * time.Minute}}
}

// changes is a graph with the given counts of creates and updates (and deletes).
func graph(add, change, destroy int) tdt.Graph {
	g := tdt.Graph{Summary: tdt.GraphSummary{Add: add, Change: change, Destroy: destroy}}
	n := 0
	for _, kv := range []struct {
		count  int
		action string
	}{{add, "create"}, {change, "update"}, {destroy, "delete"}} {
		for i := 0; i < kv.count; i++ {
			n++
			g.Nodes = append(g.Nodes, tdt.GraphNode{Address: "aws_thing.t" + itoa(n), Change: kv.action})
		}
	}
	return g
}

func itoa(n int) string { b, _ := json.Marshal(n); return string(b) }

func (f *fixture) run() queue.Outcome {
	f.t.Helper()
	cl, err := tdt.New(f.srv.URL, apiKey, nil)
	if err != nil {
		f.t.Fatal(err)
	}
	plan := f.plan
	raw, _ := json.Marshal(manifest.Manifest{ID: "m1", RunID: runNo,
		Services: []manifest.Service{{Name: "net", Steps: []manifest.StepPlan{{Name: "tf", Use: "terraducktel-apply", TerraDuckTel: &plan}}}}})
	task := queue.Claimed{
		Leg:  store.Leg{ID: legID, RunID: runNo, Kind: "step", Service: "net", Attempt: f.env.Attempt},
		Run:  store.Run{ID: runNo, Manifest: raw},
		Step: &store.RunStep{Name: "tf", Use: "terraducktel-apply"},
	}
	var api tdt.API = cl
	if f.wrap != nil {
		api = f.wrap(cl)
	}
	deps := Deps{Client: func(context.Context, string) (tdt.API, error) { return api, nil }, Secrets: f.secrets,
		PollEvery: 10 * time.Second, Clock: f.clock}
	if f.approvals != nil {
		deps.Approval = f.approvals
	}
	exec := NewPlan(deps)
	if f.apply {
		exec = NewApply(deps)
	}
	out := exec.Execute(f.ctx, f.env, task)
	f.scan(out)
	return out
}

func (f *fixture) want(out queue.Outcome, state string) {
	f.t.Helper()
	if out.State != state {
		f.t.Fatalf("outcome = %q %q (%s), want %q\nlog:\n%s", out.State, out.FailureShort, out.FailureDetail, state, f.log())
	}
}

func (f *fixture) log() string {
	var b strings.Builder
	for _, l := range f.env.Lines() {
		b.WriteString(l.Level + ": " + l.Text + "\n")
	}
	return b.String()
}

// scan fails when the API key or a secret value shows in any log line, the
// outcome, the checkpoint or what the approvers are shown.
func (f *fixture) scan(out queue.Outcome) {
	f.t.Helper()
	outJSON, _ := json.Marshal(out)
	all := f.log() + string(outJSON) + string(f.env.Resumed)
	if f.approvals != nil {
		f.approvals.mu.Lock()
		reqs, _ := json.Marshal(f.approvals.opened)
		f.approvals.mu.Unlock()
		all += string(reqs)
	}
	for _, op := range f.env.OpsSnapshot() {
		all += string(op.Intent) + string(op.Result)
	}
	for _, needle := range []string{apiKey, dbSecret} {
		if strings.Contains(all, needle) {
			f.t.Errorf("%q appears in the log, outcome, checkpoint or an operation", needle[:6]+"…")
		}
	}
}

func (f *fixture) calls(method, suffix string) []tdtfake.Call {
	var out []tdtfake.Call
	for _, c := range f.srv.Calls() {
		if c.Method == method && strings.HasSuffix(c.Path, suffix) {
			out = append(out, c)
		}
	}
	return out
}

func resultOf(t *testing.T, out queue.Outcome) Result {
	t.Helper()
	var r Result
	if err := json.Unmarshal(out.Result, &r); err != nil {
		t.Fatal(err)
	}
	return r
}
