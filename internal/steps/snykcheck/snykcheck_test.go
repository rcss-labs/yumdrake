package snykcheck_test

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/aws/aws-sdk-go-v2/aws"

	"github.com/rcss-labs/yumdrake/internal/approval"
	"github.com/rcss-labs/yumdrake/internal/approval/approvaltest"
	"github.com/rcss-labs/yumdrake/internal/ecrimage"
	"github.com/rcss-labs/yumdrake/internal/ecrimage/ecrfake"
	"github.com/rcss-labs/yumdrake/internal/manifest"
	"github.com/rcss-labs/yumdrake/internal/queue"
	"github.com/rcss-labs/yumdrake/internal/runner/runnertest"
	"github.com/rcss-labs/yumdrake/internal/snyk"
	"github.com/rcss-labs/yumdrake/internal/steps/snykcheck"
	"github.com/rcss-labs/yumdrake/internal/store"
)

const (
	account = "555566667777"
	region  = "eu-central-1"
	repo    = "apps/api"
)

var configBlob = []byte("config of the image")

// fakeClock advances only when the leg sleeps.
type fakeClock struct {
	mu     sync.Mutex
	now    time.Time
	sleeps int
	hook   func(sleeps int)
}

func (c *fakeClock) Now() time.Time {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.now
}

func (c *fakeClock) Sleep(ctx context.Context, d time.Duration) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	c.mu.Lock()
	c.now = c.now.Add(d)
	c.sleeps++
	n, hook := c.sleeps, c.hook
	c.mu.Unlock()
	if hook != nil {
		hook(n)
	}
	return nil
}

func (c *fakeClock) Sleeps() int {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.sleeps
}

// snykStub is an in-memory snyk.API that knows images by config digest.
type snykStub struct {
	mu        sync.Mutex
	images    map[string]bool
	issues    []snyk.Issue
	imagesErr error
	reads     int
}

func (s *snykStub) Org(context.Context) (snyk.Org, error) { return snyk.Org{}, nil }

func (s *snykStub) ContainerImages(_ context.Context, ids []string) ([]snyk.ContainerImage, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.reads++
	var out []snyk.ContainerImage
	for _, id := range ids {
		if s.images[id] {
			out = append(out, snyk.ContainerImage{ID: id})
		}
	}
	return out, s.imagesErr
}

func (s *snykStub) ImageTargetRefs(context.Context, string) ([]snyk.ImageTargetRef, error) {
	return []snyk.ImageTargetRef{{TargetID: "t1", TargetReference: "1.0"}}, nil
}

func (s *snykStub) Projects(context.Context, string, string) ([]snyk.Project, error) {
	return []snyk.Project{{ID: "p1", Status: "active"}}, nil
}

func (s *snykStub) Snapshots(_ context.Context, _, imageID string) ([]snyk.Snapshot, error) {
	return []snyk.Snapshot{{ID: "s1", ImageID: imageID, Created: time.Unix(100, 0)}}, nil
}

func (s *snykStub) SnapshotIssues(context.Context, string, string) ([]snyk.Issue, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.issues, nil
}

func (s *snykStub) know() {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.images[ecrfake.Digest(configBlob)] = true
}

func (s *snykStub) readCount() int {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.reads
}

func vuln(cve, severity string) snyk.Issue {
	return snyk.Issue{ID: "SNYK-" + cve, IssueType: "vuln", PkgName: "openssl", PkgVersions: []string{"3.0.1"}, Severity: severity, CVEs: []string{cve}}
}

type fixture struct {
	t      *testing.T
	world  *ecrfake.World
	env    *runnertest.Env
	deps   snykcheck.Deps
	plan   manifest.StepPlan
	snyk   *snykStub
	clock  *fakeClock
	digest string
}

func newFixture(t *testing.T, gate manifest.ScanGate, known bool, issues ...snyk.Issue) *fixture {
	t.Helper()
	world := ecrfake.NewWorld()
	t.Cleanup(world.Close)
	world.AddRepository(account, region, repo, false)
	digest, _ := world.PushImage(account, region, repo, configBlob, [][]byte{[]byte("layer")}, "1.0")
	gate.Sources = []string{manifest.ScanSourceSnyk}
	stub := &snykStub{images: map[string]bool{}, issues: issues}
	f := &fixture{t: t, world: world, env: &runnertest.Env{Attempt: 1}, snyk: stub, clock: &fakeClock{now: time.Now()}, digest: digest}
	if known {
		stub.know()
	}
	f.plan = manifest.StepPlan{
		Name: "check", Use: "snyk-check", Digest: digest,
		SnykCheck: &manifest.SnykCheckPlan{Account: account, Region: region, Repository: repo, Reference: "1.0"},
		Scan:      &manifest.ScanPlan{Gate: gate},
	}
	f.deps = snykcheck.Deps{
		AWS: func(_ context.Context, account, region, _ string) (aws.Config, error) {
			return aws.Config{Region: region, AppID: account}, nil
		},
		ECR:   func(cfg aws.Config) ecrimage.API { return world.Client(cfg.AppID, cfg.Region) },
		Snyk:  func(context.Context) (snyk.API, error) { return stub, nil },
		Clock: f.clock,
		Poll:  time.Minute,
	}
	return f
}

func (f *fixture) run() queue.Outcome {
	f.t.Helper()
	return f.runCtx(context.Background())
}

func (f *fixture) runCtx(ctx context.Context) queue.Outcome {
	f.t.Helper()
	m := manifest.Manifest{RunID: 9, Environment: "prod-1", AWSAccount: "111122223333", Services: []manifest.Service{{
		Name: "api", Version: "1.0", Steps: []manifest.StepPlan{f.plan},
	}}}
	raw, err := json.Marshal(m)
	if err != nil {
		f.t.Fatal(err)
	}
	task := queue.Claimed{
		Leg:  store.Leg{ID: 31, RunID: 9, Kind: "step", Service: "api", Version: "1.0", Attempt: f.env.Attempt},
		Run:  store.Run{ID: 9, Environment: "prod-1", AWSAccount: "111122223333", Manifest: raw},
		Step: &store.RunStep{Name: "check", Use: "snyk-check"},
	}
	return snykcheck.New(f.deps).Execute(ctx, f.env, task)
}

func (f *fixture) want(out queue.Outcome, state string) {
	f.t.Helper()
	if out.State != state {
		f.t.Fatalf("State = %q (%s: %s), want %q\nlog:\n%s", out.State, out.FailureShort, out.FailureDetail, state, f.log())
	}
}

func (f *fixture) log() string {
	var lines []string
	for _, line := range f.env.Lines() {
		lines = append(lines, line.Level+": "+line.Text)
	}
	return strings.Join(lines, "\n")
}

func (f *fixture) result(out queue.Outcome) snykcheck.Result {
	f.t.Helper()
	var res snykcheck.Result
	if err := json.Unmarshal(out.Result, &res); err != nil {
		f.t.Fatalf("result: %v", err)
	}
	return res
}

var approvalGate = manifest.ScanGate{
	ApproveOn: "high", FailOn: "critical", Required: 2, Wait: 5 * time.Minute,
	Approve: &manifest.ScanApprover{Groups: []string{"ops"}, Users: []string{"alice@example.org"}},
}

func TestPassSucceeds(t *testing.T) {
	f := newFixture(t, manifest.ScanGate{FailOn: "critical"}, true, vuln("CVE-2024-1", "low"))
	out := f.run()
	f.want(out, "succeeded")
	if out.Outputs["digest"] != f.digest || out.Outputs["verdict"] != "pass" {
		t.Errorf("outputs = %v", out.Outputs)
	}
	res := f.result(out)
	if res.Digest != f.digest || res.Scan == nil || res.Scan.Verdict != manifest.ScanPass || res.Scan.Counts["low"] != 1 {
		t.Errorf("result = %+v", res)
	}
	for _, call := range f.world.Calls() {
		if strings.HasPrefix(call, "PutImage") || strings.HasPrefix(call, "InitiateLayerUpload") {
			t.Errorf("snyk-check wrote: %s", call)
		}
	}
}

func TestFailFails(t *testing.T) {
	f := newFixture(t, manifest.ScanGate{FailOn: "critical"}, true, vuln("CVE-2024-9", "critical"))
	out := f.run()
	f.want(out, "failed")
	if !strings.HasPrefix(out.FailureShort, "scan gate: ") || !strings.Contains(out.FailureDetail, "CVE-2024-9 critical openssl 3.0.1") {
		t.Errorf("outcome = %q / %q", out.FailureShort, out.FailureDetail)
	}
	if len(out.Outputs) != 0 {
		t.Errorf("a failed leg has outputs %v", out.Outputs)
	}
}

func TestApproveAsksAndRecordsApprover(t *testing.T) {
	f := newFixture(t, approvalGate, true, vuln("CVE-2024-5", "high"))
	approvals := &approvaltest.Fake{}
	f.deps.Approvals = approvals
	out := f.run()
	f.want(out, "succeeded")
	opened := approvals.Opened()
	if len(opened) != 1 {
		t.Fatalf("requests = %d, want 1", len(opened))
	}
	o := opened[0]
	if o.Leg != (approval.Leg{RunID: 9, LegID: 31}) || o.Request.Key != "snyk:"+f.digest || o.Request.Required != 2 {
		t.Errorf("leg %+v request %+v", o.Leg, o.Request)
	}
	if want := "Accept " + repo + "@" + f.digest[:19] + " despite its Snyk findings"; o.Request.Title != want {
		t.Errorf("title = %q, want %q", o.Request.Title, want)
	}
	if g := o.Request.From; len(g.Groups) != 1 || g.Groups[0] != "ops" || len(g.Users) != 1 {
		t.Errorf("from = %+v", g)
	}
	if res := f.result(out); len(res.ApprovedBy) != 1 || res.ApprovedBy[0] != "Approver" {
		t.Errorf("approved by = %v", res.ApprovedBy)
	}
	if out.Outputs["verdict"] != "approved" || out.Outputs["digest"] != f.digest {
		t.Errorf("outputs = %v", out.Outputs)
	}
}

func TestRejectedFails(t *testing.T) {
	f := newFixture(t, approvalGate, true, vuln("CVE-2024-5", "high"))
	f.deps.Approvals = &approvaltest.Fake{Decide: func(approval.Request) approval.Decision {
		return approval.Decision{Outcome: approval.Rejected, By: []approval.Person{{Name: "Bob"}}, Comment: "too risky"}
	}}
	out := f.run()
	f.want(out, "failed")
	if out.FailureShort != "scan gate: rejected by Bob" || !strings.Contains(out.FailureDetail, "too risky") {
		t.Errorf("outcome = %q / %q", out.FailureShort, out.FailureDetail)
	}
}

func TestPendingWaitsThenUnscanned(t *testing.T) {
	f := newFixture(t, manifest.ScanGate{FailOn: "critical", Wait: 5 * time.Minute}, false)
	out := f.run()
	f.want(out, "failed")
	if !strings.Contains(out.FailureShort, "the scan did not finish within 5m0s") {
		t.Errorf("short = %q", out.FailureShort)
	}
	if f.clock.Sleeps() == 0 {
		t.Error("the leg did not wait")
	}
}

func TestPendingThenTestedPasses(t *testing.T) {
	f := newFixture(t, manifest.ScanGate{FailOn: "critical", Wait: 10 * time.Minute}, false)
	f.clock.hook = func(n int) {
		if n == 2 {
			f.snyk.know()
		}
	}
	f.want(f.run(), "succeeded")
	if f.clock.Sleeps() != 2 {
		t.Errorf("sleeps = %d, want 2", f.clock.Sleeps())
	}
}

func TestAllowUnscannedPasses(t *testing.T) {
	f := newFixture(t, manifest.ScanGate{FailOn: "critical", Wait: 2 * time.Minute, AllowUnscanned: true}, false)
	out := f.run()
	f.want(out, "succeeded")
	if out.Outputs["verdict"] != "pass" || !strings.Contains(f.log(), "allow_unscanned") {
		t.Errorf("outputs = %v\nlog:\n%s", out.Outputs, f.log())
	}
}

func TestImageGoneFails(t *testing.T) {
	f := newFixture(t, manifest.ScanGate{FailOn: "critical"}, true)
	f.plan.Digest = "sha256:" + strings.Repeat("a", 64)
	out := f.run()
	f.want(out, "failed")
	if !strings.Contains(out.FailureShort, "no longer in repository "+repo) {
		t.Errorf("short = %q", out.FailureShort)
	}
}

func TestCancelWhileWaiting(t *testing.T) {
	f := newFixture(t, manifest.ScanGate{FailOn: "critical", Wait: 10 * time.Minute}, false)
	f.clock.hook = func(int) { f.env.SetCancel(true) }
	out := f.run()
	f.want(out, "cancelled")
	if !strings.Contains(out.FailureShort, "cancelled while waiting for the scan") {
		t.Errorf("short = %q", out.FailureShort)
	}
}

func TestCheckpointSkipsPassedGate(t *testing.T) {
	f := newFixture(t, approvalGate, true, vuln("CVE-2024-5", "high"))
	approvals := &approvaltest.Fake{}
	f.deps.Approvals = approvals
	f.want(f.run(), "succeeded")
	reads := f.snyk.readCount()
	// A later attempt finds a worse scan, but the gate already passed.
	f.snyk.mu.Lock()
	f.snyk.issues = []snyk.Issue{vuln("CVE-2024-9", "critical")}
	f.snyk.mu.Unlock()
	f.env.Attempt = 2
	out := f.run()
	f.want(out, "succeeded")
	if n := len(approvals.Opened()); n != 1 {
		t.Errorf("requests = %d, want the one of the first attempt", n)
	}
	if n := f.snyk.readCount(); n != reads {
		t.Errorf("Snyk was read again (%d reads, %d before)", n, reads)
	}
	if out.Outputs["verdict"] != "approved" {
		t.Errorf("outputs = %v", out.Outputs)
	}
}

func TestLaterPassWithdrawsApprovalOfEarlierAttempt(t *testing.T) {
	f := newFixture(t, approvalGate, true, vuln("CVE-2024-5", "high"))
	approvals := &approvaltest.Fake{OpenErr: errors.New("approvals are down")}
	f.deps.Approvals = approvals
	// Attempt 1 records that it may have opened the approval, then dies.
	f.want(f.run(), "failed")
	// Attempt 2 reaches Open again, now that approvals work, and sees a pass.
	approvals.OpenErr = nil
	f.snyk.mu.Lock()
	f.snyk.issues = []snyk.Issue{vuln("CVE-2024-1", "low")}
	f.snyk.mu.Unlock()
	f.env.Attempt = 2
	out := f.run()
	f.want(out, "succeeded")
	opened := approvals.Opened()
	if len(opened) != 1 || opened[0].Withdrawn == "" {
		t.Fatalf("opened = %+v, want the request of attempt 1 withdrawn", opened)
	}
	if out.Outputs["verdict"] != "pass" || !strings.Contains(f.log(), "was withdrawn") {
		t.Errorf("outputs = %v\nlog:\n%s", out.Outputs, f.log())
	}
}

func TestSnykAuthErrorNamesAdmin(t *testing.T) {
	for _, status := range []int{http.StatusUnauthorized, http.StatusForbidden} {
		f := newFixture(t, manifest.ScanGate{FailOn: "critical"}, true)
		f.snyk.imagesErr = &snyk.APIError{Method: "GET", Path: "/rest/orgs/x/container_images", Status: status}
		out := f.run()
		f.want(out, "failed")
		if !strings.Contains(out.FailureShort, "Admin, Snyk") {
			t.Errorf("status %d: short = %q", status, out.FailureShort)
		}
	}
}

func TestConnectionLoadErrorIsNotCalledMissing(t *testing.T) {
	f := newFixture(t, manifest.ScanGate{FailOn: "critical"}, true)
	f.deps.Snyk = func(context.Context) (snyk.API, error) { return nil, errors.New("database is down") }
	out := f.run()
	f.want(out, "failed")
	if out.FailureShort != "could not load the Snyk connection" || !strings.Contains(out.FailureDetail, "database is down") {
		t.Errorf("outcome = %q / %q", out.FailureShort, out.FailureDetail)
	}
}

func TestMissingConnectionRecordFails(t *testing.T) {
	f := newFixture(t, manifest.ScanGate{FailOn: "critical"}, true)
	f.deps.Snyk = func(context.Context) (snyk.API, error) {
		return nil, fmt.Errorf("no connection: %w", store.ErrNotFound)
	}
	out := f.run()
	f.want(out, "failed")
	if !strings.Contains(out.FailureShort, "has no Snyk connection") {
		t.Errorf("short = %q", out.FailureShort)
	}
}

func TestWithoutConnectionFails(t *testing.T) {
	f := newFixture(t, manifest.ScanGate{FailOn: "critical"}, true)
	f.deps.Snyk = nil
	out := f.run()
	f.want(out, "failed")
	if !strings.Contains(out.FailureShort, "no Snyk connection") {
		t.Errorf("short = %q", out.FailureShort)
	}
}
