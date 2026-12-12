package auditstream

import (
	"context"
	"time"

	"github.com/aws/aws-sdk-go-v2/service/cloudwatchlogs"

	"github.com/rcss-labs/yumdrake/internal/audit"
)

// CloudWatchAPI is the part of the CloudWatch Logs client the target uses.
type CloudWatchAPI interface {
	PutLogEvents(ctx context.Context, in *cloudwatchlogs.PutLogEventsInput, opts ...func(*cloudwatchlogs.Options)) (*cloudwatchlogs.PutLogEventsOutput, error)
	CreateLogStream(ctx context.Context, in *cloudwatchlogs.CreateLogStreamInput, opts ...func(*cloudwatchlogs.Options)) (*cloudwatchlogs.CreateLogStreamOutput, error)
}

// CloudWatchTarget writes one log event per audit event to one stream.
type CloudWatchTarget struct{}

// NewCloudWatchTarget builds the target for group and stream. A nil now means time.Now.
func NewCloudWatchTarget(client CloudWatchAPI, group, stream string, now func() time.Time) *CloudWatchTarget {
	return &CloudWatchTarget{}
}

func (t *CloudWatchTarget) Name() string   { return TargetCloudWatch }
func (t *CloudWatchTarget) BatchSize() int { return 100 }
func (t *CloudWatchTarget) Deliver(ctx context.Context, events []audit.ChainedEvent) error {
	panic("not implemented")
}
