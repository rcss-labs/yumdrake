//go:build floci

package auditstream

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"testing"
	"time"

	"github.com/aws/aws-sdk-go-v2/aws"
	"github.com/aws/aws-sdk-go-v2/credentials"
	"github.com/aws/aws-sdk-go-v2/service/cloudwatchlogs"

	"github.com/rcss-labs/yumdrake/internal/audit"
	"github.com/rcss-labs/yumdrake/internal/awsx"
	"github.com/rcss-labs/yumdrake/internal/store"
)

func TestCloudWatchTargetWritesEvents(t *testing.T) {
	endpoint := os.Getenv("YUMDRAKE_TEST_AWS_ENDPOINT")
	if endpoint == "" {
		t.Skip("YUMDRAKE_TEST_AWS_ENDPOINT is not set")
	}
	ctx := context.Background()
	creds := credentials.NewStaticCredentialsProvider("test", "test", "")
	cfg, err := awsx.Config(ctx, "us-east-1", creds, awsx.Options{EndpointURL: endpoint})
	if err != nil {
		t.Fatalf("awsx.Config: %v", err)
	}
	client := cloudwatchlogs.NewFromConfig(cfg)

	suffix := fmt.Sprint(time.Now().UnixNano())
	group := "/yd-audit/" + suffix
	const stream = "audit"
	if _, err := client.CreateLogGroup(ctx, &cloudwatchlogs.CreateLogGroupInput{LogGroupName: aws.String(group)}); err != nil {
		t.Fatalf("CreateLogGroup(%s): %v", group, err)
	}
	t.Cleanup(func() {
		_, _ = client.DeleteLogGroup(context.Background(), &cloudwatchlogs.DeleteLogGroupInput{LogGroupName: aws.String(group)})
	})

	var events []audit.ChainedEvent
	prev := audit.GenesisHash
	for seq := int64(1); seq <= 2; seq++ {
		e, err := audit.NewChainedEvent(seq, prev, store.AuditEntry{
			ID: seq, At: time.Date(2026, 12, 12, 10, 0, 0, 0, time.UTC), Actor: "admin", Action: "user.update",
		})
		if err != nil {
			t.Fatalf("NewChainedEvent(%d): %v", seq, err)
		}
		events = append(events, e)
		prev = e.Hash
	}

	target := NewCloudWatchTarget(client, group, stream, nil)
	if err := target.Deliver(ctx, events); err != nil {
		t.Fatalf("Deliver: %v", err)
	}

	out, err := client.GetLogEvents(ctx, &cloudwatchlogs.GetLogEventsInput{
		LogGroupName: aws.String(group), LogStreamName: aws.String(stream), StartFromHead: aws.Bool(true),
	})
	if err != nil {
		t.Fatalf("GetLogEvents: %v", err)
	}
	if len(out.Events) != 2 {
		t.Fatalf("stored events = %d, want 2", len(out.Events))
	}
	for i, le := range out.Events {
		var got audit.ChainedEvent
		if err := json.Unmarshal([]byte(aws.ToString(le.Message)), &got); err != nil {
			t.Fatalf("stored message %d: %v", i, err)
		}
		if got.Seq != events[i].Seq || got.Hash != events[i].Hash {
			t.Errorf("stored event %d = seq %d hash %s, want seq %d hash %s", i, got.Seq, got.Hash, events[i].Seq, events[i].Hash)
		}
	}
}
