//go:build floci

package auditstream

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"os"
	"testing"
	"time"

	"github.com/aws/aws-sdk-go-v2/aws"
	"github.com/aws/aws-sdk-go-v2/credentials"
	"github.com/aws/aws-sdk-go-v2/service/s3"
	s3types "github.com/aws/aws-sdk-go-v2/service/s3/types"

	"github.com/rcss-labs/yumdrake/internal/audit"
	"github.com/rcss-labs/yumdrake/internal/awsx"
)

func TestS3TargetWritesLockedObjects(t *testing.T) {
	endpoint := os.Getenv("YUMDRAKE_TEST_AWS_ENDPOINT")
	if endpoint == "" {
		t.Skip("YUMDRAKE_TEST_AWS_ENDPOINT is not set")
	}
	ctx := context.Background()
	cfg, err := awsx.Config(ctx, "us-east-1", credentials.NewStaticCredentialsProvider("test", "test", ""), awsx.Options{EndpointURL: endpoint})
	if err != nil {
		t.Fatalf("awsx.Config: %v", err)
	}
	client := s3.NewFromConfig(cfg, func(o *s3.Options) { o.UsePathStyle = true })

	bucket := fmt.Sprintf("yd-audit-%d", time.Now().UnixNano())
	if _, err := client.CreateBucket(ctx, &s3.CreateBucketInput{
		Bucket:                     aws.String(bucket),
		ObjectLockEnabledForBucket: aws.Bool(true),
	}); err != nil {
		t.Fatalf("CreateBucket(%s): %v", bucket, err)
	}

	events := chainedEvents(t, 1, 2)
	target := NewS3Target(client, S3Options{
		Bucket: bucket, Prefix: "audit/", Retention: 24 * time.Hour, LockMode: "COMPLIANCE",
	}, nil)
	if err := target.Deliver(ctx, events); err != nil {
		t.Fatalf("Deliver: %v", err)
	}

	for _, e := range events {
		key := fmt.Sprintf("audit/%020d.json", e.Seq)
		got, err := client.GetObject(ctx, &s3.GetObjectInput{Bucket: aws.String(bucket), Key: aws.String(key)})
		if err != nil {
			t.Fatalf("GetObject(%s): %v", key, err)
		}
		body := new(bytes.Buffer)
		_, readErr := body.ReadFrom(got.Body)
		_ = got.Body.Close()
		if readErr != nil {
			t.Fatalf("read %s: %v", key, readErr)
		}
		var stored audit.ChainedEvent
		if err := json.Unmarshal(body.Bytes(), &stored); err != nil {
			t.Fatalf("%s is not an event: %v", key, err)
		}
		if stored.Hash != e.Hash {
			t.Errorf("%s: Hash = %s, want %s", key, stored.Hash, e.Hash)
		}

		retention, err := client.GetObjectRetention(ctx, &s3.GetObjectRetentionInput{Bucket: aws.String(bucket), Key: aws.String(key)})
		if err != nil {
			t.Fatalf("GetObjectRetention(%s): %v", key, err)
		}
		if retention.Retention == nil || retention.Retention.Mode != s3types.ObjectLockRetentionModeCompliance {
			t.Errorf("%s: retention = %+v, want COMPLIANCE", key, retention.Retention)
		}
	}

	versions, err := client.ListObjectVersions(ctx, &s3.ListObjectVersionsInput{Bucket: aws.String(bucket), Prefix: aws.String("audit/")})
	if err != nil {
		t.Fatalf("ListObjectVersions: %v", err)
	}
	if len(versions.Versions) != 2 {
		t.Fatalf("versions = %d, want 2", len(versions.Versions))
	}
	v := versions.Versions[0]
	if _, err := client.DeleteObject(ctx, &s3.DeleteObjectInput{
		Bucket: aws.String(bucket), Key: v.Key, VersionId: v.VersionId,
	}); err == nil {
		t.Errorf("deleting locked version %s succeeded, want refusal", aws.ToString(v.VersionId))
	}
}
