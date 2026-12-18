// Package ecrsigning reads ECR's managed-signing record of one image digest
// for one AWS Signer signing profile. It is not a cryptographic verification:
// it reports what ECR's signing rules did, and an image signed by hand with
// notation has no record here.
//
// IAM action: ecr:DescribeImageSigningStatus on the repository read.
package ecrsigning

import (
	"context"
	"fmt"
	"strings"
	"unicode"

	"github.com/aws/aws-sdk-go-v2/aws"
	"github.com/aws/aws-sdk-go-v2/service/ecr"
	ecrtypes "github.com/aws/aws-sdk-go-v2/service/ecr/types"

	"github.com/rcss-labs/yumdrake/internal/ecrimage"
	"github.com/rcss-labs/yumdrake/internal/manifest"
)

// API is the ECR call this package makes. *ecr.Client satisfies it.
type API interface {
	DescribeImageSigningStatus(ctx context.Context, in *ecr.DescribeImageSigningStatusInput, opts ...func(*ecr.Options)) (*ecr.DescribeImageSigningStatusOutput, error)
}

const maxFailedReason = 200

// Read asks ECR for the signing statuses of the digest in the repository
// (RegistryId = repository.Account) and returns Status and Reason for the
// profile: COMPLETE is manifest.SigningComplete; IN_PROGRESS SigningPending;
// FAILED SigningFailed with "FAILED (<failureCode>): <failureReason>" (cut to
// 200 characters); no entry for the profile, or an entry without a status,
// SigningMissing naming the profile (and the profiles ECR did list, if any).
// Profile ARNs compare exactly. An AWS error is returned as it is. The result
// has Profile set; Wait is left for the caller.
func Read(ctx context.Context, api API, repository ecrimage.Repository, digest, profile string) (manifest.SigningPlan, error) {
	plan := manifest.SigningPlan{Profile: profile}
	out, err := api.DescribeImageSigningStatus(ctx, &ecr.DescribeImageSigningStatusInput{
		RegistryId:     aws.String(repository.Account),
		RepositoryName: aws.String(repository.Name),
		ImageId:        &ecrtypes.ImageIdentifier{ImageDigest: aws.String(digest)},
	})
	if err != nil {
		return plan, err
	}

	var mine *ecrtypes.ImageSigningStatus
	var others []string
	for i := range out.SigningStatuses {
		entry := &out.SigningStatuses[i]
		arn := aws.ToString(entry.SigningProfileArn)
		switch {
		case arn == profile:
			if mine == nil {
				mine = entry
			}
		case arn != "" && !contains(others, arn):
			others = append(others, arn)
		}
	}

	if mine == nil || mine.Status == "" {
		plan.Status = manifest.SigningMissing
		plan.Reason = "no ECR signing record for " + profile
		if len(others) > 0 {
			plan.Reason += "; ECR has records for " + strings.Join(others, ", ")
		}
		return plan, nil
	}
	switch mine.Status {
	case ecrtypes.SigningStatusComplete:
		plan.Status, plan.Reason = manifest.SigningComplete, "COMPLETE"
	case ecrtypes.SigningStatusInProgress:
		plan.Status, plan.Reason = manifest.SigningPending, "IN_PROGRESS"
	case ecrtypes.SigningStatusFailed:
		plan.Status, plan.Reason = manifest.SigningFailed, failedReason(mine)
	default:
		plan.Status, plan.Reason = manifest.SigningMissing, fmt.Sprintf("ECR status %s for %s", mine.Status, profile)
	}
	return plan, nil
}

// failedReason is "FAILED (<code>): <reason>", leaving out an empty part, and
// cut to maxFailedReason characters.
func failedReason(status *ecrtypes.ImageSigningStatus) string {
	text := "FAILED"
	if code := plainText(aws.ToString(status.FailureCode)); code != "" {
		text += " (" + code + ")"
	}
	if reason := plainText(aws.ToString(status.FailureReason)); reason != "" {
		text += ": " + reason
	}
	if runes := []rune(text); len(runes) > maxFailedReason {
		text = string(runes[:maxFailedReason])
	}
	return text
}

// plainText replaces control characters and newlines with spaces: the text is
// AWS's and ends up in logs and screens.
func plainText(text string) string {
	return strings.Map(func(r rune) rune {
		if unicode.IsControl(r) {
			return ' '
		}
		return r
	}, text)
}

func contains(list []string, value string) bool {
	for _, item := range list {
		if item == value {
			return true
		}
	}
	return false
}
