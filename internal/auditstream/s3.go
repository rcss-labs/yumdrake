package auditstream

import (
	"context"
	"time"

	"github.com/aws/aws-sdk-go-v2/service/s3"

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
type S3Target struct{}

// NewS3Target builds the S3 target. A nil now means time.Now.
func NewS3Target(client S3API, opts S3Options, now func() time.Time) *S3Target { return &S3Target{} }

func (t *S3Target) Name() string   { return TargetS3 }
func (t *S3Target) BatchSize() int { return 20 }
func (t *S3Target) Deliver(ctx context.Context, events []audit.ChainedEvent) error {
	panic("not implemented")
}
