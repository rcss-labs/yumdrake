package ecrpromote_test

import (
	"strings"
	"testing"
	"time"

	"github.com/aws/aws-sdk-go-v2/aws"
	"github.com/aws/aws-sdk-go-v2/service/ecr"
	ecrtypes "github.com/aws/aws-sdk-go-v2/service/ecr/types"

	"github.com/rcss-labs/yumdrake/internal/manifest"
)

const signingProfile = "arn:aws:signer:eu-central-1:555566667777:/signing-profiles/release_signing"

func signingStatus(arn string, status ecrtypes.SigningStatus, code, reason string) *ecr.DescribeImageSigningStatusOutput {
	entry := ecrtypes.ImageSigningStatus{SigningProfileArn: aws.String(arn), Status: status}
	if code != "" {
		entry.FailureCode = aws.String(code)
		entry.FailureReason = aws.String(reason)
	}
	return &ecr.DescribeImageSigningStatusOutput{SigningStatuses: []ecrtypes.ImageSigningStatus{entry}}
}

// signed gives the fixture a signed_by, a fake clock and the answer ECR gives now.
func (f *fixture) signed(wait time.Duration, answer *ecr.DescribeImageSigningStatusOutput) *fakeClock {
	f.t.Helper()
	f.pinSize()
	f.plan.Signing = &manifest.SigningPlan{Profile: signingProfile, Wait: wait}
	clock := newClock()
	f.deps.Clock = clock
	f.setSigning(answer)
	return clock
}

func (f *fixture) setSigning(answer *ecr.DescribeImageSigningStatusOutput) {
	f.world.SetSigning(srcAccount, srcRegion, srcRepo, f.digest, answer)
}

func TestSignedByCompleteCopies(t *testing.T) {
	f := newFixture(t)
	f.signed(0, signingStatus(signingProfile, ecrtypes.SigningStatusComplete, "", ""))
	out := f.run()
	f.want(out, "succeeded")
	if f.destTag(version) != f.digest {
		t.Errorf("destination tag = %q", f.destTag(version))
	}
	if res := f.result(out); res.Signing == nil || res.Signing.Status != manifest.SigningComplete {
		t.Errorf("result signing = %+v", res.Signing)
	}
}

func TestSignedByWaitsWhileInProgress(t *testing.T) {
	f := newFixture(t)
	clock := f.signed(10*time.Minute, signingStatus(signingProfile, ecrtypes.SigningStatusInProgress, "", ""))
	clock.hook = func(n int) {
		if n == 2 {
			f.setSigning(signingStatus(signingProfile, ecrtypes.SigningStatusComplete, "", ""))
		}
	}
	f.want(f.run(), "succeeded")
	if clock.Sleeps() != 2 {
		t.Errorf("sleeps = %d, want 2", clock.Sleeps())
	}
}

func TestSignedByInProgressTooLongFails(t *testing.T) {
	f := newFixture(t)
	f.signed(3*time.Minute, signingStatus(signingProfile, ecrtypes.SigningStatusInProgress, "", ""))
	out := f.run()
	f.want(out, "failed")
	if !strings.Contains(out.FailureShort, "signed_by: ECR's signing did not finish within 3m0s") {
		t.Errorf("short = %q", out.FailureShort)
	}
	f.noWrites()
}

func TestSignedByFailedFailsWithTheStatus(t *testing.T) {
	f := newFixture(t)
	clock := f.signed(0, signingStatus(signingProfile, ecrtypes.SigningStatusFailed, "SIGNER_ERROR", "no permission"))
	out := f.run()
	f.want(out, "failed")
	if !strings.Contains(out.FailureShort, "signed_by: FAILED (SIGNER_ERROR): no permission") || clock.Sleeps() != 0 {
		t.Errorf("short = %q, sleeps = %d", out.FailureShort, clock.Sleeps())
	}
	f.noWrites()
}

func TestSignedByMissingProfileFails(t *testing.T) {
	f := newFixture(t)
	other := "arn:aws:signer:eu-central-1:555566667777:/signing-profiles/staging_signing"
	f.signed(0, signingStatus(other, ecrtypes.SigningStatusComplete, "", ""))
	out := f.run()
	f.want(out, "failed")
	if !strings.Contains(out.FailureShort, "signed_by: no ECR signing record for "+signingProfile) {
		t.Errorf("short = %q", out.FailureShort)
	}
	f.noWrites()
}

func TestPromoteWithoutSignedByNeverReadsTheSigningStatus(t *testing.T) {
	f := newFixture(t)
	f.pinSize()
	f.want(f.run(), "succeeded")
	if n := f.world.Count("DescribeImageSigningStatus"); n != 0 {
		t.Errorf("DescribeImageSigningStatus was called %d times", n)
	}
}

func TestSignedByIsCheckedBeforeTheScan(t *testing.T) {
	f := newFixture(t)
	f.signed(0, signingStatus(signingProfile, ecrtypes.SigningStatusFailed, "X", "y"))
	f.plan.Scan = &manifest.ScanPlan{Gate: manifest.ScanGate{FailOn: "critical"}}
	f.want(f.run(), "failed")
	if n := f.world.Count("DescribeImageScanFindings"); n != 0 {
		t.Errorf("the scan was read %d times before signed_by passed", n)
	}
}

func TestSigningWaitDoesNotUseTheStepTimeout(t *testing.T) {
	f := newFixture(t)
	clock := f.signed(10*time.Minute, signingStatus(signingProfile, ecrtypes.SigningStatusInProgress, "", ""))
	clock.hook = func(n int) {
		if n == 3 {
			f.setSigning(signingStatus(signingProfile, ecrtypes.SigningStatusComplete, "", ""))
		}
	}
	f.deps.DefaultTimeout = time.Minute
	long := time.Now().Add(-2 * time.Minute)
	f.startedAt = &long
	f.attempt = 2
	out := f.run()
	f.want(out, "succeeded")
}
