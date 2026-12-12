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

// CloudWatch limits per PutLogEvents call: 1,048,576 bytes in all, where each
// event counts its message's UTF-8 bytes plus cloudWatchEventOverhead, and
// 262,144 bytes per event including that overhead.
const (
	cloudWatchMaxBatchBytes   = 1_048_576
	cloudWatchEventOverhead   = 26
	cloudWatchMaxMessageBytes = 262_144 - cloudWatchEventOverhead
	cloudWatchMaxBatchEvents  = 100
)

// cloudWatchOmittedEvent is an audit event whose detail did not fit in one
// CloudWatch event. Seq, PrevHash and Hash stay, so the chain still links; the
// detail is replaced by its size.
type cloudWatchOmittedEvent struct {
	Seq           int64  `json:"seq"`
	PrevHash      string `json:"prev_hash"`
	ID            int64  `json:"id"`
	At            string `json:"at"`
	ActorID       *int64 `json:"actor_id"`
	Actor         string `json:"actor"`
	Action        string `json:"action"`
	TargetType    string `json:"target_type"`
	TargetID      string `json:"target_id"`
	DetailOmitted bool   `json:"detail_omitted"`
	DetailBytes   int    `json:"detail_bytes"`
	Hash          string `json:"hash"`
}

// Deliver sends the events in Seq order, in as many PutLogEvents calls as the
// CloudWatch limits need: at most 100 events and 1,048,576 bytes per call. An
// event whose message is over 262,118 bytes is sent without its detail (see
// cloudWatchOmittedEvent). It stops at the first failed call and returns its
// error. The log event timestamp is the delivery time, because CloudWatch
// refuses events much older than now; the event's own time is in its message.
func (t *CloudWatchTarget) Deliver(ctx context.Context, events []audit.ChainedEvent) error {
	sorted := slices.Clone(events)
	slices.SortFunc(sorted, func(a, b audit.ChainedEvent) int { return cmp.Compare(a.Seq, b.Seq) })

	stamp := t.now().UnixMilli()
	var batch []types.InputLogEvent
	var batchBytes int
	for _, e := range sorted {
		message, err := encodeCloudWatchMessage(e)
		if err != nil {
			return &DeliveryError{Code: "CloudWatch encode", Err: err}
		}
		size := len(message) + cloudWatchEventOverhead
		if len(batch) > 0 && (batchBytes+size > cloudWatchMaxBatchBytes || len(batch) == cloudWatchMaxBatchEvents) {
			if err := t.put(ctx, batch); err != nil {
				return err
			}
			batch, batchBytes = nil, 0
		}
		batch = append(batch, types.InputLogEvent{Message: aws.String(string(message)), Timestamp: aws.Int64(stamp)})
		batchBytes += size
	}
	if len(batch) > 0 {
		return t.put(ctx, batch)
	}
	return nil
}

// encodeCloudWatchMessage is the event as JSON, or without its detail when that
// would not fit in one CloudWatch event.
func encodeCloudWatchMessage(e audit.ChainedEvent) ([]byte, error) {
	message, err := json.Marshal(e)
	if err != nil {
		return nil, err
	}
	if len(message) <= cloudWatchMaxMessageBytes {
		return message, nil
	}
	return json.Marshal(cloudWatchOmittedEvent{
		Seq: e.Seq, PrevHash: e.PrevHash, ID: e.ID, At: e.At, ActorID: e.ActorID, Actor: e.Actor,
		Action: e.Action, TargetType: e.TargetType, TargetID: e.TargetID,
		DetailOmitted: true, DetailBytes: len(e.Detail), Hash: e.Hash,
	})
}

// put sends one PutLogEvents call, creating the stream first if it is missing.
func (t *CloudWatchTarget) put(ctx context.Context, logEvents []types.InputLogEvent) error {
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
