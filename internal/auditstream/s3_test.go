package auditstream

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"testing"
	"time"

	"github.com/aws/aws-sdk-go-v2/aws"
	"github.com/aws/aws-sdk-go-v2/service/s3"
	"github.com/aws/smithy-go"

	"github.com/rcss-labs/yumdrake/internal/audit"
	"github.com/rcss-labs/yumdrake/internal/store"
)

type fakeS3 struct {
	inputs []*s3.PutObjectInput
	fail   map[int]error
}

func (f *fakeS3) PutObject(_ context.Context, in *s3.PutObjectInput, _ ...func(*s3.Options)) (*s3.PutObjectOutput, error) {
	n := len(f.inputs)
	f.inputs = append(f.inputs, in)
	if err := f.fail[n]; err != nil {
		return nil, err
	}
	return &s3.PutObjectOutput{}, nil
}

func chainedEvents(t *testing.T, seqs ...int64) []audit.ChainedEvent {
	t.Helper()
	out := make([]audit.ChainedEvent, 0, len(seqs))
	prev := audit.GenesisHash
	for _, seq := range seqs {
		e, err := audit.NewChainedEvent(seq, prev, store.AuditEntry{
			ID: seq, At: time.Date(2026, 12, 12, 10, 0, 0, 0, time.UTC),
			Actor: "admin", Action: "run.create", TargetType: "run", TargetID: "r1",
			Detail: json.RawMessage(`{"n":1}`),
		})
		if err != nil {
			t.Fatalf("NewChainedEvent(%d): %v", seq, err)
		}
		out = append(out, e)
		prev = e.Hash
	}
	return out
}

func fixedNow() time.Time { return time.Date(2026, 12, 12, 10, 0, 0, 0, time.UTC) }

func TestS3KeyIsPrefixAndPaddedSeq(t *testing.T) {
	client := &fakeS3{}
	target := NewS3Target(client, S3Options{Bucket: "b", Prefix: "audit/"}, fixedNow)
	if err := target.Deliver(context.Background(), chainedEvents(t, 42)); err != nil {
		t.Fatalf("Deliver: %v", err)
	}
	const want = "audit/00000000000000000042.json"
	if got := aws.ToString(client.inputs[0].Key); got != want {
		t.Errorf("Key = %q, want %q", got, want)
	}
}

func TestS3BodyIsTheEventJSON(t *testing.T) {
	events := chainedEvents(t, 7)
	client := &fakeS3{}
	target := NewS3Target(client, S3Options{Bucket: "b"}, fixedNow)
	if err := target.Deliver(context.Background(), events); err != nil {
		t.Fatalf("Deliver: %v", err)
	}
	in := client.inputs[0]
	body := readBody(t, in)
	if !bytes.HasSuffix(body, []byte("\n")) {
		t.Errorf("body does not end with a newline: %q", body)
	}
	var got audit.ChainedEvent
	if err := json.Unmarshal(body, &got); err != nil {
		t.Fatalf("body is not an event: %v", err)
	}
	if got.Hash != events[0].Hash {
		t.Errorf("Hash = %s, want %s", got.Hash, events[0].Hash)
	}
	recomputed, err := got.ComputeHash()
	if err != nil || recomputed != got.Hash {
		t.Errorf("recomputed hash = %s, %v; want %s", recomputed, err, got.Hash)
	}
	if aws.ToString(in.ContentType) != "application/json" {
		t.Errorf("ContentType = %q, want application/json", aws.ToString(in.ContentType))
	}
	if in.ChecksumAlgorithm == "" {
		t.Error("ChecksumAlgorithm is not set; Object Lock needs a checksum")
	}
}

func TestS3SetsLockOnlyWithRetention(t *testing.T) {
	events := chainedEvents(t, 1)

	t.Run("no retention leaves lock to the bucket", func(t *testing.T) {
		client := &fakeS3{}
		target := NewS3Target(client, S3Options{Bucket: "b", LockMode: "COMPLIANCE"}, fixedNow)
		if err := target.Deliver(context.Background(), events); err != nil {
			t.Fatalf("Deliver: %v", err)
		}
		if client.inputs[0].ObjectLockMode != "" || client.inputs[0].ObjectLockRetainUntilDate != nil {
			t.Errorf("lock set without retention: mode=%q date=%v", client.inputs[0].ObjectLockMode, client.inputs[0].ObjectLockRetainUntilDate)
		}
	})

	t.Run("retention sets mode and now plus retention", func(t *testing.T) {
		client := &fakeS3{}
		target := NewS3Target(client, S3Options{Bucket: "b", Retention: 30 * 24 * time.Hour, LockMode: "COMPLIANCE"}, fixedNow)
		if err := target.Deliver(context.Background(), events); err != nil {
			t.Fatalf("Deliver: %v", err)
		}
		in := client.inputs[0]
		if string(in.ObjectLockMode) != "COMPLIANCE" {
			t.Errorf("ObjectLockMode = %q, want COMPLIANCE", in.ObjectLockMode)
		}
		want := fixedNow().Add(30 * 24 * time.Hour)
		if in.ObjectLockRetainUntilDate == nil || !in.ObjectLockRetainUntilDate.Equal(want) {
			t.Errorf("ObjectLockRetainUntilDate = %v, want %v", in.ObjectLockRetainUntilDate, want)
		}
	})
}

func TestS3StopsAtTheFirstFailure(t *testing.T) {
	client := &fakeS3{fail: map[int]error{1: &smithy.GenericAPIError{Code: "AccessDenied", Message: "no"}}}
	target := NewS3Target(client, S3Options{Bucket: "b"}, fixedNow)
	err := target.Deliver(context.Background(), chainedEvents(t, 1, 2, 3))
	if len(client.inputs) != 2 {
		t.Errorf("PutObject calls = %d, want 2", len(client.inputs))
	}
	if got := ErrorCode(err); got != "S3 AccessDenied" {
		t.Errorf("ErrorCode = %q, want %q", got, "S3 AccessDenied")
	}
}

func TestS3NonAPIErrorIsUnreachable(t *testing.T) {
	client := &fakeS3{fail: map[int]error{0: errors.New("connection refused")}}
	target := NewS3Target(client, S3Options{Bucket: "b"}, fixedNow)
	err := target.Deliver(context.Background(), chainedEvents(t, 1))
	if got := ErrorCode(err); got != "S3 unreachable" {
		t.Errorf("ErrorCode = %q, want %q", got, "S3 unreachable")
	}
}

func readBody(t *testing.T, in *s3.PutObjectInput) []byte {
	t.Helper()
	var buf bytes.Buffer
	if _, err := buf.ReadFrom(in.Body); err != nil {
		t.Fatalf("read body: %v", err)
	}
	return buf.Bytes()
}
