package ecrpromote_test

import (
	"context"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/aws/aws-sdk-go-v2/aws"
	"github.com/aws/aws-sdk-go-v2/service/ecr"
	ecrtypes "github.com/aws/aws-sdk-go-v2/service/ecr/types"

	"github.com/rcss-labs/yumdrake/internal/approval"
	"github.com/rcss-labs/yumdrake/internal/approval/approvaltest"
	"github.com/rcss-labs/yumdrake/internal/ecrimage/ecrfake"
	"github.com/rcss-labs/yumdrake/internal/manifest"
)

// fakeClock advances only when the leg sleeps; hook runs after each sleep with
// the number of sleeps so far.
type fakeClock struct {
	mu     sync.Mutex
	now    time.Time
	sleeps int
	hook   func(sleeps int)
	// sleepErr, when set, ends every sleep with it, as a context that ends would.
	sleepErr error
}

func newClock() *fakeClock { return &fakeClock{now: time.Now()} }

func (c *fakeClock) Now() time.Time {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.now
}

func (c *fakeClock) Sleep(ctx context.Context, d time.Duration) error {
	if c.sleepErr != nil {
		return c.sleepErr
	}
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

func scanComplete(findings ...ecrtypes.ImageScanFinding) *ecr.DescribeImageScanFindingsOutput {
	return &ecr.DescribeImageScanFindingsOutput{
		ImageScanStatus:   &ecrtypes.ImageScanStatus{Status: ecrtypes.ScanStatusComplete},
		ImageScanFindings: &ecrtypes.ImageScanFindings{Findings: findings},
	}
}

func scanStatus(status ecrtypes.ScanStatus) *ecr.DescribeImageScanFindingsOutput {
	return &ecr.DescribeImageScanFindingsOutput{ImageScanStatus: &ecrtypes.ImageScanStatus{Status: status}}
}

func finding(cve string, severity ecrtypes.FindingSeverity) ecrtypes.ImageScanFinding {
	return ecrtypes.ImageScanFinding{
		Name: aws.String(cve), Severity: severity,
		Attributes: []ecrtypes.Attribute{{Key: aws.String("package_name"), Value: aws.String("openssl")}, {Key: aws.String("package_version"), Value: aws.String("3.0.1")}},
	}
}

// gated gives the fixture a scan gate, a fake clock and the answer the scan has now.
func (f *fixture) gated(gate manifest.ScanGate, answer *ecr.DescribeImageScanFindingsOutput) *fakeClock {
	f.t.Helper()
	f.pinSize()
	f.plan.Scan = &manifest.ScanPlan{Gate: gate}
	clock := newClock()
	f.deps.Clock = clock
	f.setScan(f.digest, answer)
	return clock
}

func (f *fixture) setScan(digest string, answer *ecr.DescribeImageScanFindingsOutput) {
	f.world.SetScan(srcAccount, srcRegion, srcRepo, digest, answer)
}

func (f *fixture) noWrites() {
	f.t.Helper()
	for _, write := range []string{"InitiateLayerUpload", "PutImage"} {
		if n := f.world.Count(write); n != 0 {
			f.t.Errorf("%s was called %d times: nothing may be written", write, n)
		}
	}
}

var approvalGate = manifest.ScanGate{
	ApproveOn: "high", FailOn: "critical", Required: 2, Wait: 5 * time.Minute,
	Approve: &manifest.ScanApprover{Groups: []string{"ops"}, Users: []string{"alice@example.org"}},
}

func TestScanGatePassesACleanImageAndCopies(t *testing.T) {
	f := newFixture(t)
	f.gated(manifest.ScanGate{FailOn: "critical"}, scanComplete(finding("CVE-2024-1", ecrtypes.FindingSeverityLow)))
	out := f.run()
	f.want(out, "succeeded")
	if f.destTag(version) != f.digest {
		t.Fatalf("destination tag = %q", f.destTag(version))
	}
	res := f.result(out)
	if res.Scan == nil || res.Scan.Verdict != manifest.ScanPass || res.Scan.Counts["low"] != 1 {
		t.Errorf("result scan = %+v", res.Scan)
	}
}

func TestScanGateFailsOnCriticalBeforeAnyWrite(t *testing.T) {
	f := newFixture(t)
	f.gated(manifest.ScanGate{FailOn: "critical"}, scanComplete(finding("CVE-2024-9", ecrtypes.FindingSeverityCritical)))
	out := f.run()
	f.want(out, "failed")
	if !strings.HasPrefix(out.FailureShort, "scan gate: ") || !strings.Contains(f.log(), "CVE-2024-9 critical openssl 3.0.1") {
		t.Errorf("short = %q\nlog:\n%s", out.FailureShort, f.log())
	}
	f.noWrites()
	if got := f.world.Count("DescribeImages"); got != 0 {
		t.Errorf("the destination was read %d times before the gate", got)
	}
}

func TestScanGateWaitsForAPendingScanThenJudges(t *testing.T) {
	f := newFixture(t)
	clock := f.gated(manifest.ScanGate{FailOn: "critical", Wait: 10 * time.Minute}, scanStatus(ecrtypes.ScanStatusInProgress))
	clock.hook = func(n int) {
		if n == 2 {
			f.setScan(f.digest, scanComplete(finding("CVE-2024-1", ecrtypes.FindingSeverityLow)))
		}
	}
	f.want(f.run(), "succeeded")
	if clock.Sleeps() != 2 {
		t.Errorf("sleeps = %d, want 2", clock.Sleeps())
	}
}

func TestScanGateCountsAScanThatNeverFinishesAsUnscanned(t *testing.T) {
	f := newFixture(t)
	f.gated(manifest.ScanGate{FailOn: "critical", Wait: 5 * time.Minute}, scanStatus(ecrtypes.ScanStatusInProgress))
	out := f.run()
	f.want(out, "failed")
	if !strings.Contains(out.FailureShort, "the scan did not finish within 5m0s") {
		t.Errorf("short = %q", out.FailureShort)
	}
	f.noWrites()
}

func TestScanGateAllowsUnscannedWhenTold(t *testing.T) {
	f := newFixture(t)
	f.gated(manifest.ScanGate{FailOn: "critical", Wait: 2 * time.Minute, AllowUnscanned: true}, scanStatus(ecrtypes.ScanStatusPending))
	f.want(f.run(), "succeeded")
	if !strings.Contains(f.log(), "allow_unscanned") {
		t.Errorf("the log should say the unscanned image was allowed:\n%s", f.log())
	}
}

func TestScanGateFailsAtOnceOnAFailedScan(t *testing.T) {
	f := newFixture(t)
	clock := f.gated(manifest.ScanGate{FailOn: "critical"}, scanStatus(ecrtypes.ScanStatusFailed))
	out := f.run()
	f.want(out, "failed")
	if clock.Sleeps() != 0 {
		t.Errorf("sleeps = %d: a failed scan is not waited for", clock.Sleeps())
	}
	f.noWrites()
}

func TestScanGateAsksForApprovalAndCopiesWhenApproved(t *testing.T) {
	f := newFixture(t)
	approvals := &approvaltest.Fake{}
	f.deps.Approvals = approvals
	f.gated(approvalGate, scanComplete(finding("CVE-2024-5", ecrtypes.FindingSeverityHigh)))
	out := f.run()
	f.want(out, "succeeded")
	opened := approvals.Opened()
	if len(opened) != 1 {
		t.Fatalf("requests = %d, want 1", len(opened))
	}
	o := opened[0]
	if o.Leg != (approval.Leg{RunID: 9, LegID: 31}) || o.Request.Key != "scan:"+f.digest {
		t.Errorf("leg %+v key %q", o.Leg, o.Request.Key)
	}
	if got := o.Request.From; len(got.Groups) != 1 || got.Groups[0] != "ops" || len(got.Users) != 1 || got.Users[0] != "alice@example.org" {
		t.Errorf("from = %+v", got)
	}
	if o.Request.Required != 2 {
		t.Errorf("required = %d", o.Request.Required)
	}
	if want := "Promote " + srcRepo + "@" + f.digest[:19] + " despite its scan findings"; o.Request.Title != want {
		t.Errorf("title = %q, want %q", o.Request.Title, want)
	}
	if !strings.Contains(o.Request.Summary, "CVE-2024-5 high openssl 3.0.1") || !strings.Contains(o.Request.Summary, "approve_on (high)") {
		t.Errorf("summary = %q", o.Request.Summary)
	}
	if res := f.result(out); len(res.ApprovedBy) != 1 || res.ApprovedBy[0] != "Approver" {
		t.Errorf("approved by = %v", res.ApprovedBy)
	}
	if !strings.Contains(f.log(), "Approved by Approver") {
		t.Errorf("log:\n%s", f.log())
	}
}

func TestScanGateRejectedFails(t *testing.T) {
	f := newFixture(t)
	f.deps.Approvals = &approvaltest.Fake{Decide: func(approval.Request) approval.Decision {
		return approval.Decision{Outcome: approval.Rejected, By: []approval.Person{{Name: "Bob"}}, Comment: "too risky"}
	}}
	f.gated(approvalGate, scanComplete(finding("CVE-2024-5", ecrtypes.FindingSeverityHigh)))
	out := f.run()
	f.want(out, "failed")
	if out.FailureShort != "scan gate: rejected by Bob" || !strings.Contains(out.FailureDetail, "too risky") {
		t.Errorf("outcome = %q / %q", out.FailureShort, out.FailureDetail)
	}
	f.noWrites()
}

func TestScanGateExpiredFails(t *testing.T) {
	f := newFixture(t)
	f.deps.Approvals = &approvaltest.Fake{Decide: func(approval.Request) approval.Decision {
		return approval.Decision{Outcome: approval.Expired}
	}}
	f.gated(approvalGate, scanComplete(finding("CVE-2024-5", ecrtypes.FindingSeverityHigh)))
	out := f.run()
	f.want(out, "failed")
	if out.FailureShort != "scan gate: the approval expired" {
		t.Errorf("short = %q", out.FailureShort)
	}
	f.noWrites()
}

func TestScanGateCancelledApprovalCancelsTheLeg(t *testing.T) {
	f := newFixture(t)
	f.deps.Approvals = &approvaltest.Fake{Decide: func(approval.Request) approval.Decision {
		return approval.Decision{Outcome: approval.Cancelled}
	}}
	f.gated(approvalGate, scanComplete(finding("CVE-2024-5", ecrtypes.FindingSeverityHigh)))
	f.want(f.run(), "cancelled")
	f.noWrites()
}

func TestScanGateReattachesToTheSameRequestOnALaterAttempt(t *testing.T) {
	f := newFixture(t)
	approvals := &approvaltest.Fake{Block: true}
	f.deps.Approvals = approvals
	f.gated(approvalGate, scanComplete(finding("CVE-2024-5", ecrtypes.FindingSeverityHigh)))
	ctx, cancel := context.WithCancel(context.Background())
	go func() {
		for len(approvals.Opened()) == 0 {
			time.Sleep(time.Millisecond)
		}
		cancel()
	}()
	f.want(f.runCtx(ctx), "unknown")
	f.noWrites()
	approvals.Block = false
	f.env.Cancel = false
	f.attempt = 2
	f.want(f.run(), "succeeded")
	if n := len(approvals.Opened()); n != 1 {
		t.Errorf("requests = %d: a later attempt must find the earlier request", n)
	}
}

func TestScanGateWithoutAnApproverFails(t *testing.T) {
	f := newFixture(t)
	f.gated(approvalGate, scanComplete(finding("CVE-2024-5", ecrtypes.FindingSeverityHigh)))
	out := f.run()
	f.want(out, "failed")
	if !strings.Contains(out.FailureShort, "needs an approval") {
		t.Errorf("short = %q", out.FailureShort)
	}
	f.noWrites()
}

func TestScanGatePassedOnAnEarlierAttemptIsNotAskedAgain(t *testing.T) {
	f := newFixture(t)
	approvals := &approvaltest.Fake{}
	f.deps.Approvals = approvals
	f.gated(approvalGate, scanComplete(finding("CVE-2024-5", ecrtypes.FindingSeverityHigh)))
	// The gate passes, then the leg is cancelled before anything is put.
	f.env.Cancel = true
	f.want(f.run(), "cancelled")
	reads := f.world.Count("DescribeImageScanFindings")
	f.env.Cancel = false
	f.attempt = 2
	f.setScan(f.digest, scanComplete(finding("CVE-2024-9", ecrtypes.FindingSeverityCritical)))
	f.want(f.run(), "succeeded")
	if n := len(approvals.Opened()); n != 1 {
		t.Errorf("requests = %d, want the one of the first attempt", n)
	}
	if n := f.world.Count("DescribeImageScanFindings"); n != reads {
		t.Errorf("the scan was read again (%d reads, %d before)", n, reads)
	}
}

func TestScanWaitDoesNotUseTheStepTimeout(t *testing.T) {
	f := newFixture(t)
	clock := f.gated(manifest.ScanGate{FailOn: "critical", Wait: 10 * time.Minute}, scanStatus(ecrtypes.ScanStatusInProgress))
	clock.hook = func(n int) {
		if n == 3 {
			f.setScan(f.digest, scanComplete())
		}
	}
	f.deps.DefaultTimeout = time.Minute
	long := time.Now().Add(-2 * time.Minute)
	f.startedAt = &long
	f.attempt = 2
	out := f.run()
	f.want(out, "succeeded")
}

func TestScanGateCancelledWhileWaiting(t *testing.T) {
	f := newFixture(t)
	clock := f.gated(manifest.ScanGate{FailOn: "critical", Wait: 10 * time.Minute}, scanStatus(ecrtypes.ScanStatusInProgress))
	clock.hook = func(int) { f.env.SetCancel(true) }
	out := f.run()
	f.want(out, "cancelled")
	if !strings.Contains(out.FailureShort, "cancelled while waiting for the scan") {
		t.Errorf("short = %q", out.FailureShort)
	}
	f.noWrites()
}

func TestScanGateJudgesEveryImageOfAList(t *testing.T) {
	f := newFixture(t)
	media := "application/vnd.docker.distribution.manifest.v2+json"
	arm, armManifest := f.world.PushImage(srcAccount, srcRegion, srcRepo, []byte("arm config"), [][]byte{layerOne, []byte("arm layer")})
	amd, amdManifest := f.world.PushImage(srcAccount, srcRegion, srcRepo, []byte("amd config"), [][]byte{layerOne, []byte("amd layer")})
	list, _ := f.world.PushIndex(srcAccount, srcRegion, srcRepo, []ecrfake.ChildImage{
		{MediaType: media, Digest: arm, Size: int64(len(armManifest))}, {MediaType: media, Digest: amd, Size: int64(len(amdManifest))},
	}, "2.0.0")
	f.digest, f.plan.Digest = list, list
	f.gated(manifest.ScanGate{FailOn: "critical"}, nil)
	f.world.SetScan(srcAccount, srcRegion, srcRepo, list) // ECR scans the images, not the list
	f.setScan(arm, scanComplete(finding("CVE-2024-1", ecrtypes.FindingSeverityLow)))
	f.setScan(amd, scanComplete(finding("CVE-2024-9", ecrtypes.FindingSeverityCritical)))
	out := f.run()
	f.want(out, "failed")
	if !strings.Contains(out.FailureShort, "scan gate") {
		t.Errorf("short = %q", out.FailureShort)
	}
	f.noWrites()
}
