package auditstream

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"time"

	"github.com/aws/aws-sdk-go-v2/aws"
	"github.com/aws/aws-sdk-go-v2/service/cloudwatchlogs"
	"github.com/aws/aws-sdk-go-v2/service/cloudwatchlogs/types"
	"github.com/aws/smithy-go"

	"github.com/rcss-labs/yumdrake/internal/audit"
)

// CloudWatchAPI is the part of the CloudWatch Logs client the target uses.
type CloudWatchAPI interface {
	PutLogEvents(ctx context.Context, in *cloudwatchlogs.PutLogEventsInput, opts ...func(*cloudwatchlogs.Options)) (*cloudwatchlogs.PutLogEventsOutput, error)
	CreateLogStream(ctx context.Context, in *cloudwatchlogs.CreateLogStreamInput, opts ...func(*cloudwatchlogs.Options)) (*cloudwatchlogs.CreateLogStreamOutput, error)
}

// CloudWatchTarget writes one log event per audit event to one stream.
type CloudWatchTarget struct {
	client CloudWatchAPI
	group  string
	stream string
	now    func() time.Time
}

// NewCloudWatchTarget builds the target for group and stream. A nil now means time.Now.
func NewCloudWatchTarget(client CloudWatchAPI, group, stream string, now func() time.Time) *CloudWatchTarget {
	if now == nil {
		now = time.Now
	}
	return &CloudWatchTarget{client: client, group: group, stream: stream, now: now}
}

func (t *CloudWatchTarget) Name() string   { return TargetCloudWatch }
func (t *CloudWatchTarget) BatchSize() int { return 100 }

// Deliver sends the events in Seq order. The log event timestamp is the
// delivery time, because CloudWatch refuses events much older than now; the
// event's own time is in its message.
func (t *CloudWatchTarget) Deliver(ctx context.Context, events []audit.ChainedEvent) error {
	sorted := slices.Clone(events)
	slices.SortFunc(sorted, func(a, b audit.ChainedEvent) int { return cmp.Compare(a.Seq, b.Seq) })

	stamp := t.now().UnixMilli()
	logEvents := make([]types.InputLogEvent, 0, len(sorted))
	for _, e := range sorted {
		message, err := json.Marshal(e)
		if err != nil {
			return &DeliveryError{Code: "CloudWatch encode", Err: err}
		}
		logEvents = append(logEvents, types.InputLogEvent{Message: aws.String(string(message)), Timestamp: aws.Int64(stamp)})
	}

	input := &cloudwatchlogs.PutLogEventsInput{
		LogGroupName: aws.String(t.group), LogStreamName: aws.String(t.stream), LogEvents: logEvents,
	}
	out, err := t.client.PutLogEvents(ctx, input)
	var notFound *types.ResourceNotFoundException
	if errors.As(err, &notFound) {
		if err := t.createStream(ctx); err != nil {
			return err
		}
		out, err = t.client.PutLogEvents(ctx, input)
	}
	if err != nil {
		return cloudWatchError(err)
	}
	if out != nil && out.RejectedLogEventsInfo != nil {
		info := out.RejectedLogEventsInfo
		return &DeliveryError{Code: "CloudWatch rejected events", Err: fmt.Errorf(
			"too old through index %d, expired through index %d, too new from index %d",
			aws.ToInt32(info.TooOldLogEventEndIndex), aws.ToInt32(info.ExpiredLogEventEndIndex), aws.ToInt32(info.TooNewLogEventStartIndex))}
	}
	return nil
}

// createStream creates the stream; one that exists already is fine.
func (t *CloudWatchTarget) createStream(ctx context.Context) error {
	_, err := t.client.CreateLogStream(ctx, &cloudwatchlogs.CreateLogStreamInput{
		LogGroupName: aws.String(t.group), LogStreamName: aws.String(t.stream),
	})
	var exists *types.ResourceAlreadyExistsException
	if err != nil && !errors.As(err, &exists) {
		return cloudWatchError(err)
	}
	return nil
}

// cloudWatchError is the DeliveryError for an SDK error: its API error code
// when there is one, else "unreachable".
func cloudWatchError(err error) *DeliveryError {
	code := "CloudWatch unreachable"
	var apiErr smithy.APIError
	if errors.As(err, &apiErr) && apiErr.ErrorCode() != "" {
		code = "CloudWatch " + apiErr.ErrorCode()
	}
	return &DeliveryError{Code: code, Err: err}
}
