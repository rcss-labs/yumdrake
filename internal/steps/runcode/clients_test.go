package runcode

import (
	"context"
	"net/url"
	"strings"
	"testing"
	"time"

	"github.com/aws/aws-sdk-go-v2/aws"

	"github.com/rcss-labs/yumdrake/internal/awsx"
	"github.com/rcss-labs/yumdrake/internal/workspace"
)

type countingProvider struct{ calls int }

func (p *countingProvider) Retrieve(context.Context) (aws.Credentials, error) {
	p.calls++
	return aws.Credentials{AccessKeyID: "k", SecretAccessKey: "s", CanExpire: true, Expires: time.Now().Add(time.Hour)}, nil
}

func TestRefreshingCredentialsAsksTheProviderAgain(t *testing.T) {
	provider := &countingProvider{}
	cfg := aws.Config{Region: "eu-west-1", Credentials: aws.NewCredentialsCache(provider)}
	presigner := NewPresigner(cfg, awsx.Options{}, "")
	for range 2 {
		if _, limited, err := presigner.CredentialLife(context.Background()); err != nil || !limited {
			t.Fatalf("limited = %v, err = %v", limited, err)
		}
	}
	if provider.calls != 1 {
		t.Fatalf("the cache did not hold: %d calls", provider.calls)
	}
	presigner.(CredentialRefresher).RefreshCredentials(context.Background())
	if _, _, err := presigner.CredentialLife(context.Background()); err != nil || provider.calls != 2 {
		t.Errorf("provider calls after a refresh = %d, err = %v, want 2", provider.calls, err)
	}
}

// A link for an object without a version is signed with If-Match as a signed
// header, so S3 refuses it for any other object; a versioned one names the version.
func TestAPinnedLinkIsSignedForTheETagOrTheVersion(t *testing.T) {
	cfg := aws.Config{Region: "eu-west-1", Credentials: aws.NewCredentialsCache(&countingProvider{})}
	presigner := NewPresigner(cfg, awsx.Options{}, "")

	link, err := presigner.GetAt(context.Background(), "ws", "p/files/a", workspace.At{ETag: `"abc"`}, time.Hour)
	if err != nil {
		t.Fatal(err)
	}
	parsed, err := url.Parse(link.URL)
	if err != nil {
		t.Fatal(err)
	}
	signed := strings.Split(parsed.Query().Get("X-Amz-SignedHeaders"), ";")
	found := false
	for _, name := range signed {
		found = found || name == "if-match"
	}
	if !found || link.Headers["If-Match"] != `"abc"` {
		t.Errorf("signed headers %v, headers to send %v: If-Match must be signed and handed to the client", signed, link.Headers)
	}
	if parsed.Query().Get("versionId") != "" {
		t.Error("an unversioned link names a version")
	}

	link, err = presigner.GetAt(context.Background(), "ws", "p/files/a", workspace.At{ETag: `"abc"`, VersionID: "v1"}, time.Hour)
	if err != nil {
		t.Fatal(err)
	}
	parsed, _ = url.Parse(link.URL)
	if parsed.Query().Get("versionId") != "v1" || len(link.Headers) != 0 {
		t.Errorf("a versioned link: %s, headers %v, want versionId=v1 and nothing to send", link.URL, link.Headers)
	}
}
