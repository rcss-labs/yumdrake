package ecrpromote_test

import (
	"context"
	"strings"
	"testing"
	"time"

	ecrtypes "github.com/aws/aws-sdk-go-v2/service/ecr/types"

	"github.com/rcss-labs/yumdrake/internal/approval"
	"github.com/rcss-labs/yumdrake/internal/approval/approvaltest"
	"github.com/rcss-labs/yumdrake/internal/manifest"
	"github.com/rcss-labs/yumdrake/internal/runner/runnertest"
	"github.com/rcss-labs/yumdrake/internal/store"
)

// A cancel that arrives once the primary is done is seen before the next region.
func TestPromoteCancelledBetweenRegionsNamesTheCopiedOnes(t *testing.T) {
	f := newFixture(t)
	f.plan.Tag = "stable"
	f.withRegions("us-east-1")
	f.env.AfterDo = func(e *runnertest.Env) {
		for _, key := range e.DoKeys() {
			if strings.HasPrefix(key, "put-tag:") {
				e.SetCancel(true)
			}
		}
	}
	out := f.run()
	f.want(out, "cancelled")
	if !strings.Contains(out.FailureShort, "us-east-1") || !strings.Contains(out.FailureDetail, destRegion) {
		t.Errorf("outcome = %q / %q", out.FailureShort, out.FailureDetail)
	}
	if f.world.HasImage(runAccount, "us-east-1", destRepo, f.digest) {
		t.Error("the second region got the image after the cancel")
	}
	if f.world.Tag(runAccount, destRegion, destRepo, version) != f.digest {
		t.Error("the primary keeps its image")
	}
}

func TestPromotePutsTheExtraTagInEveryRegionUnderItsOwnKey(t *testing.T) {
	f := newFixture(t)
	f.plan.Tag = "stable"
	f.withRegions("us-east-1")
	f.want(f.run(), "succeeded")
	for _, region := range []string{destRegion, "us-east-1"} {
		if got := f.world.Tag(runAccount, region, destRepo, "stable"); got != f.digest {
			t.Errorf("tag stable in %s = %q", region, got)
		}
	}
	keys := "\n" + strings.Join(f.env.DoKeys(), "\n") + "\n"
	for _, want := range []string{"put-tag:stable:" + f.digest, "put-tag:us-east-1:stable:" + f.digest} {
		if !strings.Contains(keys, "\n"+want+"\n") {
			t.Errorf("ledger keys %v lack %q", f.env.DoKeys(), want)
		}
	}
}

// Attempt 1 passes the gate after the clock has moved past the step's timeout
// and is then cancelled; attempt 2 must count the copy's time from the gate.
func TestScanGatePassedOnAnEarlierAttemptRestoresTheCopysStartTime(t *testing.T) {
	f := newFixture(t)
	clock := f.gated(manifest.ScanGate{FailOn: "critical", Wait: 10 * time.Minute}, scanStatus(ecrtypes.ScanStatusInProgress))
	clock.hook = func(n int) {
		if n == 3 {
			f.setScan(f.digest, scanComplete())
			f.env.SetCancel(true)
		}
	}
	f.deps.DefaultTimeout = time.Minute
	long := time.Now().Add(-2 * time.Minute)
	f.startedAt = &long
	f.want(f.run(), "cancelled")
	f.env.SetCancel(false)
	f.attempt = 2
	f.want(f.run(), "succeeded")
}

func TestSignedByPassedOnAnEarlierAttemptRestoresTheCopysStartTime(t *testing.T) {
	f := newFixture(t)
	clock := f.signed(10*time.Minute, signingStatus(signingProfile, ecrtypes.SigningStatusInProgress, "", ""))
	clock.hook = func(n int) {
		if n == 3 {
			f.setSigning(signingStatus(signingProfile, ecrtypes.SigningStatusComplete, "", ""))
			f.env.SetCancel(true)
		}
	}
	f.deps.DefaultTimeout = time.Minute
	long := time.Now().Add(-2 * time.Minute)
	f.startedAt = &long
	f.want(f.run(), "cancelled")
	f.env.SetCancel(false)
	f.attempt = 2
	f.want(f.run(), "succeeded")
}

func TestSignedByPassedOnAnEarlierAttemptIsNotReadAgain(t *testing.T) {
	f := newFixture(t)
	f.signed(0, signingStatus(signingProfile, ecrtypes.SigningStatusComplete, "", ""))
	f.env.Cancel = true
	f.want(f.run(), "cancelled")
	reads := f.world.Count("DescribeImageSigningStatus")
	f.env.Cancel = false
	f.attempt = 2
	f.setSigning(signingStatus(signingProfile, ecrtypes.SigningStatusFailed, "X", "y"))
	out := f.run()
	f.want(out, "succeeded")
	if n := f.world.Count("DescribeImageSigningStatus"); n != reads {
		t.Errorf("the signing status was read again (%d reads, %d before)", n, reads)
	}
	if res := f.result(out); res.Signing == nil || res.Signing.Status != manifest.SigningComplete {
		t.Errorf("result signing = %+v", res.Signing)
	}
}

func TestScanSleepEndedByTheContextIsInterruptedNotFailed(t *testing.T) {
	f := newFixture(t)
	clock := f.gated(manifest.ScanGate{FailOn: "critical", Wait: 10 * time.Minute}, scanStatus(ecrtypes.ScanStatusInProgress))
	clock.sleepErr = context.Canceled
	out := f.run()
	f.want(out, "unknown")
	if !strings.Contains(out.FailureShort, "the scan") {
		t.Errorf("short = %q", out.FailureShort)
	}
	f.noWrites()
}

func TestSigningSleepEndedByTheContextIsInterruptedNotFailed(t *testing.T) {
	f := newFixture(t)
	clock := f.signed(10*time.Minute, signingStatus(signingProfile, ecrtypes.SigningStatusInProgress, "", ""))
	clock.sleepErr = context.DeadlineExceeded
	out := f.run()
	f.want(out, "unknown")
	if !strings.Contains(out.FailureShort, "the signing") {
		t.Errorf("short = %q", out.FailureShort)
	}
	f.noWrites()
}

// An earlier attempt may have opened the approval for findings that are gone.
func TestScanGateWithdrawsAnApprovalThatIsNoLongerNeeded(t *testing.T) {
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
	// The image was rescanned meanwhile and is clean.
	f.setScan(f.digest, scanComplete())
	f.attempt = 2
	f.want(f.run(), "succeeded")
	opened := approvals.Opened()
	if len(opened) != 1 || opened[0].Withdrawn != "the scan no longer needs an approval" {
		t.Errorf("requests = %+v", opened)
	}
}

func TestScanGateOpensNothingWhenNoApprovalWasEverNeeded(t *testing.T) {
	f := newFixture(t)
	approvals := &approvaltest.Fake{}
	f.deps.Approvals = approvals
	f.gated(approvalGate, scanComplete())
	f.want(f.run(), "succeeded")
	if n := len(approvals.Opened()); n != 0 {
		t.Errorf("requests = %d, want none", n)
	}
}

func TestScanGateUnexpectedApprovalOutcomeFails(t *testing.T) {
	f := newFixture(t)
	f.deps.Approvals = &approvaltest.Fake{Decide: func(approval.Request) approval.Decision {
		return approval.Decision{Outcome: ""}
	}}
	f.gated(approvalGate, scanComplete(finding("CVE-2024-5", ecrtypes.FindingSeverityHigh)))
	out := f.run()
	f.want(out, "failed")
	if !strings.Contains(out.FailureShort, `unexpected approval outcome ""`) {
		t.Errorf("short = %q", out.FailureShort)
	}
	f.noWrites()
}

// Only a put of this destination's image counts as an earlier attempt's put.
func TestPromoteAlreadyThereInAnExtraRegionIgnoresThePrimarysPut(t *testing.T) {
	f := newFixture(t)
	f.withRegions("us-east-1")
	for _, region := range []string{destRegion, "us-east-1"} {
		f.world.PushImage(runAccount, region, destRepo, configBlob, [][]byte{layerOne, layerTwo, layerThree}, version)
	}
	f.env.PresetOps = []store.Op{{Name: "put-image", Key: "put-image:" + version + ":" + f.digest, State: "done"}}
	f.want(f.run(), "succeeded")
	if n := strings.Count(f.log(), "An earlier attempt put the image"); n != 1 {
		t.Errorf("the log says an earlier attempt put the image %d times, want once (the primary)\n%s", n, f.log())
	}
}
