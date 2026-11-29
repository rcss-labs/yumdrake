package credsource

import (
	"context"
	"testing"
	"time"

	"github.com/aws/aws-sdk-go-v2/aws"

	"github.com/rcss-labs/yumdrake/internal/awsx"
	"github.com/rcss-labs/yumdrake/internal/store"
)

// A replaced secret leaves the key id as it was, so the account's version is
// what tells a cached credential it is out of date.
func TestCachedCredentialIsRebuiltWhenTheVersionChanges(t *testing.T) {
	now := time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)
	source := New("deploy", aws.Config{Region: "us-east-1"}, awsx.Options{}, func() time.Time { return now })
	loads := 0
	secret := func(context.Context) (string, error) { loads++; return "secret", nil }
	request := func(version int64) Request {
		return Request{
			AccountID: "123456789012", Region: "us-east-1", SessionName: "s", Version: version,
			Credential: store.AWSCredential{Method: "key", AccessKeyID: "AKIAEXAMPLE0000001"},
		}
	}
	ctx := context.Background()

	if _, err := source.Config(ctx, request(1), secret); err != nil {
		t.Fatal(err)
	}
	if _, err := source.Config(ctx, request(1), secret); err != nil {
		t.Fatal(err)
	}
	if loads != 1 {
		t.Fatalf("secret loaded %d times for the same version, want 1 (cached)", loads)
	}
	if _, err := source.Config(ctx, request(2), secret); err != nil {
		t.Fatal(err)
	}
	if loads != 2 {
		t.Fatalf("secret loaded %d times after the version changed, want 2", loads)
	}
}
