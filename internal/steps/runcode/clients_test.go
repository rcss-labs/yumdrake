package runcode

import (
	"context"
	"testing"
	"time"

	"github.com/aws/aws-sdk-go-v2/aws"

	"github.com/rcss-labs/yumdrake/internal/awsx"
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
