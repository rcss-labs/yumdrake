package auditstream

import (
	"context"
	"encoding/json"
	"errors"
	"testing"
	"time"

	"github.com/aws/aws-sdk-go-v2/aws"
	"github.com/aws/aws-sdk-go-v2/service/cloudwatchlogs"
	"github.com/aws/aws-sdk-go-v2/service/cloudwatchlogs/types"
	"github.com/aws/smithy-go"

	"github.com/rcss-labs/yumdrake/internal/audit"
	"github.com/rcss-labs/yumdrake/internal/store"
)

type fakeCloudWatch struct {
	puts    []*cloudwatchlogs.PutLogEventsInput
	creates []*cloudwatchlogs.CreateLogStreamInput
	// putErrs[i] is the error of the i-th PutLogEvents call; a missing entry is success.
	putErrs   []error
	putOut    *cloudwatchlogs.PutLogEventsOutput
	createErr error
}

func (f *fakeCloudWatch) PutLogEvents(_ context.Context, in *cloudwatchlogs.PutLogEventsInput, _ ...func(*cloudwatchlogs.Options)) (*cloudwatchlogs.PutLogEventsOutput, error) {
	i := len(f.puts)
	f.puts = append(f.puts, in)
	if i < len(f.putErrs) && f.putErrs[i] != nil {
		return nil, f.putErrs[i]
	}
	if f.putOut != nil {
		return f.putOut, nil
	}
	return &cloudwatchlogs.PutLogEventsOutput{}, nil
}

func (f *fakeCloudWatch) CreateLogStream(_ context.Context, in *cloudwatchlogs.CreateLogStreamInput, _ ...func(*cloudwatchlogs.Options)) (*cloudwatchlogs.CreateLogStreamOutput, error) {
	f.creates = append(f.creates, in)
	if f.createErr != nil {
		return nil, f.createErr
	}
	return &cloudwatchlogs.CreateLogStreamOutput{}, nil
}

func cloudWatchEvents(t *testing.T, seqs ...int64) []audit.ChainedEvent {
	t.Helper()
	var events []audit.ChainedEvent
	for _, seq := range seqs {
		e, err := audit.NewChainedEvent(seq, audit.GenesisHash, store.AuditEntry{
			ID: seq + 100, At: time.Date(2026, 12, 12, 10, 0, 0, 0, time.UTC),
			Actor: "admin", Action: "user.update", TargetType: "user", TargetID: "7",
			Detail: json.RawMessage(`{"n":1}`),
		})
		if err != nil {
			t.Fatalf("NewChainedEvent(%d): %v", seq, err)
		}
		events = append(events, e)
	}
	return events
}

func TestCloudWatchSendsOneLogEventPerAuditEventInSeqOrder(t *testing.T) {
	fake := &fakeCloudWatch{}
	deliveredAt := time.Date(2027, 1, 2, 3, 4, 5, 0, time.UTC)
	target := NewCloudWatchTarget(fake, "/yd-audit/test", "stream-a", func() time.Time { return deliveredAt })
	events := cloudWatchEvents(t, 3, 1, 2)

	if err := target.Deliver(context.Background(), events); err != nil {
		t.Fatalf("Deliver: %v", err)
	}
	if events[0].Seq != 3 {
		t.Errorf("Deliver reordered the caller's slice: first seq = %d", events[0].Seq)
	}
	if len(fake.puts) != 1 {
		t.Fatalf("PutLogEvents calls = %d, want 1", len(fake.puts))
	}
	in := fake.puts[0]
	if aws.ToString(in.LogGroupName) != "/yd-audit/test" || aws.ToString(in.LogStreamName) != "stream-a" {
		t.Errorf("destination = %q/%q, want /yd-audit/test/stream-a", aws.ToString(in.LogGroupName), aws.ToString(in.LogStreamName))
	}
	if len(in.LogEvents) != 3 {
		t.Fatalf("log events = %d, want 3", len(in.LogEvents))
	}
	for i, le := range in.LogEvents {
		if aws.ToInt64(le.Timestamp) != deliveredAt.UnixMilli() {
			t.Errorf("event %d timestamp = %d, want delivery time %d", i, aws.ToInt64(le.Timestamp), deliveredAt.UnixMilli())
		}
		var got audit.ChainedEvent
		if err := json.Unmarshal([]byte(aws.ToString(le.Message)), &got); err != nil {
			t.Fatalf("event %d message is not an audit event: %v", i, err)
		}
		if got.Seq != int64(i+1) {
			t.Errorf("event %d seq = %d, want %d", i, got.Seq, i+1)
		}
	}
}

func TestCloudWatchCreatesAMissingStreamOnce(t *testing.T) {
	fake := &fakeCloudWatch{putErrs: []error{&types.ResourceNotFoundException{}, nil}}
	target := NewCloudWatchTarget(fake, "/yd-audit/test", "stream-a", nil)

	if err := target.Deliver(context.Background(), cloudWatchEvents(t, 1)); err != nil {
		t.Fatalf("Deliver: %v", err)
	}
	if len(fake.puts) != 2 {
		t.Errorf("PutLogEvents calls = %d, want 2", len(fake.puts))
	}
	if len(fake.creates) != 1 {
		t.Fatalf("CreateLogStream calls = %d, want 1", len(fake.creates))
	}
	if aws.ToString(fake.creates[0].LogGroupName) != "/yd-audit/test" || aws.ToString(fake.creates[0].LogStreamName) != "stream-a" {
		t.Errorf("created %q/%q, want /yd-audit/test/stream-a", aws.ToString(fake.creates[0].LogGroupName), aws.ToString(fake.creates[0].LogStreamName))
	}
}

func TestCloudWatchStreamCreatedMeanwhileIsFine(t *testing.T) {
	fake := &fakeCloudWatch{
		putErrs:   []error{&types.ResourceNotFoundException{}, nil},
		createErr: &types.ResourceAlreadyExistsException{},
	}
	target := NewCloudWatchTarget(fake, "/yd-audit/test", "stream-a", nil)

	if err := target.Deliver(context.Background(), cloudWatchEvents(t, 1)); err != nil {
		t.Fatalf("Deliver: %v", err)
	}
	if len(fake.puts) != 2 {
		t.Errorf("PutLogEvents calls = %d, want 2", len(fake.puts))
	}
}

func TestCloudWatchRejectedEventsFail(t *testing.T) {
	fake := &fakeCloudWatch{
		putOut: &cloudwatchlogs.PutLogEventsOutput{
			RejectedLogEventsInfo: &types.RejectedLogEventsInfo{TooOldLogEventEndIndex: aws.Int32(0)},
		},
	}
	target := NewCloudWatchTarget(fake, "/yd-audit/test", "stream-a", nil)

	err := target.Deliver(context.Background(), cloudWatchEvents(t, 1))
	if got := ErrorCode(err); got != "CloudWatch rejected events" {
		t.Errorf("ErrorCode = %q, want %q (err %v)", got, "CloudWatch rejected events", err)
	}
}

func TestCloudWatchErrorCodes(t *testing.T) {
	tests := []struct {
		name string
		err  error
		want string
	}{
		{"api error", &smithy.GenericAPIError{Code: "AccessDeniedException", Message: "denied"}, "CloudWatch AccessDeniedException"},
		{"not an api error", errors.New("connection refused"), "CloudWatch unreachable"},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			fake := &fakeCloudWatch{putErrs: []error{tc.err}}
			target := NewCloudWatchTarget(fake, "/yd-audit/test", "stream-a", nil)

			err := target.Deliver(context.Background(), cloudWatchEvents(t, 1))
			if got := ErrorCode(err); got != tc.want {
				t.Errorf("ErrorCode = %q, want %q", got, tc.want)
			}
		})
	}
}
