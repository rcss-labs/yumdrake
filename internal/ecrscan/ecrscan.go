// Package ecrscan reads the ECR scan findings of one image by digest and
// judges them against an ecr-promote step's scan gate. Both the plan and the
// leg use it, so they say the same thing about the same answer.
//
// It reads basic and enhanced (Amazon Inspector) findings through
// DescribeImageScanFindings alone. A list (multi-architecture image) is judged
// by the findings of every image in it: ECR scans the images, not the list.
//
// IAM action: ecr:DescribeImageScanFindings on the source repository.
package ecrscan

import (
	"context"
	"errors"

	"github.com/aws/aws-sdk-go-v2/service/ecr"

	"github.com/rcss-labs/yumdrake/internal/ecrimage"
	"github.com/rcss-labs/yumdrake/internal/manifest"
)

// API is the ECR call this package makes. *ecr.Client satisfies it.
type API interface {
	DescribeImageScanFindings(ctx context.Context, in *ecr.DescribeImageScanFindingsInput, opts ...func(*ecr.Options)) (*ecr.DescribeImageScanFindingsOutput, error)
}

// ErrNotImplemented is returned until the package's bodies land.
var ErrNotImplemented = errors.New("ecrscan: not implemented")

// Read reads every page of the findings of one image digest and returns them
// as a ScanPlan without Gate, Verdict or Reason: Status (ScanComplete,
// ScanPending for ScanNotFoundException, IN_PROGRESS or PENDING, ScanUnscanned
// for FAILED, UNSUPPORTED_IMAGE, SCAN_ELIGIBILITY_EXPIRED,
// FINDINGS_UNAVAILABLE and any other), Counts, and Findings sorted and cut to
// manifest.MaxScanFindings. An AWS error other than ScanNotFoundException is
// returned as it is.
func Read(ctx context.Context, api API, repository ecrimage.Repository, digest string) (manifest.ScanPlan, error) {
	return manifest.ScanPlan{}, ErrNotImplemented
}

// ReadImage is Read for an image or a list: for a list it reads each child and
// merges (the worst status wins: unscanned, then pending, then complete; the
// counts add up; a CVE in one package is listed once).
func ReadImage(ctx context.Context, api API, repository ecrimage.Repository, image ecrimage.Image) (manifest.ScanPlan, error) {
	return manifest.ScanPlan{}, ErrNotImplemented
}

// Judge fills in seen's Gate, Verdict and Reason from the gate. A pending scan
// is ScanWait; an unscanned image is ScanFail unless AllowUnscanned (then
// ScanPass, saying so); otherwise the most severe finding decides: at or
// above FailOn is ScanFail, else at or above ApproveOn is ScanApprove, else
// ScanPass. Findings of a severity a gate cannot name never decide.
func Judge(gate manifest.ScanGate, seen manifest.ScanPlan) manifest.ScanPlan {
	seen.Gate = gate
	return seen
}
