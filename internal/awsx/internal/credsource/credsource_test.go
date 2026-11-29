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

// A configuration keeps the credential it resolved: after the account is
// edited (new key id and secret, new version) and a later leg of the same run
// resolves, the earlier configuration still signs with its own pair, also
// after the cache refreshes.
func TestResolvedConfigurationKeepsItsCredentialAfterAnEdit(t *testing.T) {
	now := time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)
	source := New("deploy", aws.Config{Region: "us-east-1"}, awsx.Options{}, func() time.Time { return now })
	ctx := context.Background()
	// The loader stands for the provider's: it reads the row as it is now.
	stored := "old-secret"
	secret := func(context.Context) (string, error) { return stored, nil }
	request := func(version int64, keyID string) Request {
		return Request{
			AccountID: "123456789012", Region: "us-east-1", SessionName: "yumdrake-runner-run-1", Version: version,
			Credential: store.AWSCredential{Method: "key", AccessKeyID: keyID},
		}
	}

	first, err := source.Config(ctx, request(1, "AKIAOLDKEYID000001"), secret)
	if err != nil {
		t.Fatal(err)
	}
	stored = "new-secret" // the edit
	second, err := source.Config(ctx, request(2, "AKIANEWKEYID000002"), secret)
	if err != nil {
		t.Fatal(err)
	}

	for step, advance := range []time.Duration{0, time.Hour} {
		now = now.Add(advance)
		old, err := first.Credentials.Retrieve(ctx)
		if err != nil {
			t.Fatalf("step %d: first configuration: %v", step, err)
		}
		if old.AccessKeyID != "AKIAOLDKEYID000001" || old.SecretAccessKey != "old-secret" {
			t.Errorf("step %d: first configuration signs with %q and its secret %q, want the old pair", step, old.AccessKeyID, old.SecretAccessKey)
		}
		fresh, err := second.Credentials.Retrieve(ctx)
		if err != nil {
			t.Fatalf("step %d: second configuration: %v", step, err)
		}
		if fresh.AccessKeyID != "AKIANEWKEYID000002" || fresh.SecretAccessKey != "new-secret" {
			t.Errorf("step %d: second configuration signs with %q and secret %q, want the new pair", step, fresh.AccessKeyID, fresh.SecretAccessKey)
		}
	}
}
