package auditstream

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"time"

	"github.com/aws/aws-sdk-go-v2/aws"
	"github.com/aws/aws-sdk-go-v2/service/s3"
	"github.com/aws/aws-sdk-go-v2/service/s3/types"
	"github.com/aws/smithy-go"

	"github.com/rcss-labs/yumdrake/internal/audit"
)

// S3API is the part of the S3 client the S3 target uses.
type S3API interface {
	PutObject(ctx context.Context, in *s3.PutObjectInput, opts ...func(*s3.Options)) (*s3.PutObjectOutput, error)
}

// S3Options configure the S3 target.
type S3Options struct {
	Bucket string
	Prefix string // "" or ends with "/"
	// Retention > 0 sets Object Lock on every object: LockMode ("COMPLIANCE"
	// or "GOVERNANCE") until now+Retention. 0 leaves it to the bucket's
	// default retention.
	Retention time.Duration
	LockMode  string
}

// S3Target writes one object per event.
type S3Target struct {
	client S3API
	opts   S3Options
	now    func() time.Time
}

// NewS3Target builds the S3 target. A nil now means time.Now.
func NewS3Target(client S3API, opts S3Options, now func() time.Time) *S3Target {
	if now == nil {
		now = time.Now
	}
	return &S3Target{client: client, opts: opts, now: now}
}

func (t *S3Target) Name() string   { return TargetS3 }
func (t *S3Target) BatchSize() int { return 20 }

// Deliver puts each event in order and stops at the first failure: the
// events before it are stored, and the whole batch is tried again later.
func (t *S3Target) Deliver(ctx context.Context, events []audit.ChainedEvent) error {
	for _, e := range events {
		body, err := json.Marshal(e)
		if err != nil {
			return fmt.Errorf("audit s3: encode event %d: %w", e.Seq, err)
		}
		body = append(body, '\n')
		in := &s3.PutObjectInput{
			Bucket:            aws.String(t.opts.Bucket),
			Key:               aws.String(fmt.Sprintf("%s%020d.json", t.opts.Prefix, e.Seq)),
			Body:              bytes.NewReader(body),
			ContentType:       aws.String("application/json"),
			ChecksumAlgorithm: types.ChecksumAlgorithmSha256,
		}
		if t.opts.Retention > 0 {
			in.ObjectLockMode = types.ObjectLockMode(t.opts.LockMode)
			in.ObjectLockRetainUntilDate = aws.Time(t.now().Add(t.opts.Retention))
		}
		if _, err := t.client.PutObject(ctx, in); err != nil {
			return s3DeliveryError(err)
		}
	}
	return nil
}

// s3DeliveryError names an AWS API refusal by its error code, and anything
// else (no answer, a broken connection) as unreachable.
func s3DeliveryError(err error) *DeliveryError {
	var api smithy.APIError
	if errors.As(err, &api) && api.ErrorCode() != "" {
		return &DeliveryError{Code: "S3 " + api.ErrorCode(), Err: err}
	}
	return &DeliveryError{Code: "S3 unreachable", Err: err}
}
