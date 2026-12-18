// Package ecrsigning reads ECR's managed-signing record of one image digest
// for one AWS Signer signing profile. It is not a cryptographic verification:
// it reports what ECR's signing rules did, and an image signed by hand with
// notation has no record here.
//
// IAM action: ecr:DescribeImageSigningStatus on the repository read.
package ecrsigning

import (
	"context"
	"errors"

	"github.com/aws/aws-sdk-go-v2/service/ecr"

	"github.com/rcss-labs/yumdrake/internal/ecrimage"
	"github.com/rcss-labs/yumdrake/internal/manifest"
)

// API is the ECR call this package makes. *ecr.Client satisfies it.
type API interface {
	DescribeImageSigningStatus(ctx context.Context, in *ecr.DescribeImageSigningStatusInput, opts ...func(*ecr.Options)) (*ecr.DescribeImageSigningStatusOutput, error)
}

// ErrNotImplemented is returned until the package's body lands.
var ErrNotImplemented = errors.New("ecrsigning: not implemented")

// Read asks ECR for the signing statuses of the digest in the repository
// (RegistryId = repository.Account) and returns Status and Reason for the
// profile: COMPLETE is manifest.SigningComplete; IN_PROGRESS SigningPending;
// FAILED SigningFailed with "FAILED (<failureCode>): <failureReason>" (cut to
// 200 characters); no entry for the profile, or an entry without a status,
// SigningMissing naming the profile (and the profiles ECR did list, if any).
// Profile ARNs compare exactly. An AWS error is returned as it is. The result
// has Profile set; Wait is left for the caller.
func Read(ctx context.Context, api API, repository ecrimage.Repository, digest, profile string) (manifest.SigningPlan, error) {
	return manifest.SigningPlan{Profile: profile}, ErrNotImplemented
}
