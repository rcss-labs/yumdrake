package runcode

import (
	"context"
	"fmt"
	"strings"

	"github.com/aws/aws-sdk-go-v2/aws"
	"github.com/aws/aws-sdk-go-v2/service/s3"
	s3types "github.com/aws/aws-sdk-go-v2/service/s3/types"

	"github.com/rcss-labs/yumdrake/internal/steps/resolve"
)

// The start-up script holds the upload links of every kept path, and the link
// to the script itself is in the task's start command, which anyone who may
// describe the task can read. So the script is deleted as soon as the task has
// fetched it, and at the end of the step whatever happened.

// scriptPrefix is the key prefix of every start-up script of this leg: one per
// attempt of the leg and Spot attempt, so a takeover finds what an earlier
// attempt left.
func (l *leg) scriptPrefix() string {
	return fmt.Sprintf("%ssteps/%d-", l.ws.Prefix(), l.task.Leg.ID)
}

// dropScripts deletes every start-up script of the leg.
func (l *leg) dropScripts(ctx context.Context) error {
	bucket := l.ws.Bucket()
	store := l.x.d.Store
	var token *string
	for {
		listed, err := store.ListObjectsV2(ctx, &s3.ListObjectsV2Input{Bucket: aws.String(bucket), Prefix: aws.String(l.scriptPrefix()), ContinuationToken: token})
		if err != nil {
			return err
		}
		var ids []s3types.ObjectIdentifier
		for _, object := range listed.Contents {
			if strings.HasSuffix(aws.ToString(object.Key), "/bootstrap.sh") {
				ids = append(ids, s3types.ObjectIdentifier{Key: object.Key})
			}
		}
		if len(ids) > 0 {
			deleted, err := store.DeleteObjects(ctx, &s3.DeleteObjectsInput{Bucket: aws.String(bucket), Delete: &s3types.Delete{Objects: ids, Quiet: aws.Bool(true)}})
			if err != nil {
				return err
			}
			if len(deleted.Errors) > 0 {
				return fmt.Errorf("could not delete %d objects (first: %s)", len(deleted.Errors), aws.ToString(deleted.Errors[0].Code))
			}
		}
		if !aws.ToBool(listed.IsTruncated) || listed.NextContinuationToken == nil {
			return nil
		}
		token = listed.NextContinuationToken
	}
}

// removeScripts deletes the leg's start-up scripts. A failure is a warning and
// the scripts stay pending, so the next poll tries again; it never fails the
// step. The context outlives a cancelled step, so that a cancel still cleans up.
func (l *leg) removeScripts() {
	if !l.scriptsPending {
		return
	}
	ctx, cancel := context.WithTimeout(context.WithoutCancel(l.ctx), resolve.CallTimeout)
	defer cancel()
	if err := l.dropScripts(ctx); err != nil {
		if !l.scriptWarned {
			l.scriptWarned = true
			l.env.Log("warn", "The task's start-up script could not be deleted from the workspace ("+codeOf(err)+"); trying again.")
		}
		return
	}
	l.scriptsPending = false
}
