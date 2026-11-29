package app

import (
	"bytes"
	"context"
	"errors"
	"strings"
	"testing"

	"github.com/aws/aws-sdk-go-v2/aws"

	"github.com/rcss-labs/yumdrake/internal/config"
	"github.com/rcss-labs/yumdrake/internal/secrets"
)

// localSettings returns the settings of one service in local mode, with
// distinct keys; the public key belongs to the runner key.
func localSettings(t *testing.T, service string) config.Common {
	t.Helper()
	runnerKey := bytes.Repeat([]byte{3}, 32)
	public, err := secrets.DeployPublicKey(runnerKey)
	if err != nil {
		t.Fatalf("DeployPublicKey: %v", err)
	}
	s := config.SecretSettings{
		SecretsMode:          "local",
		LocalSharedSecretKey: config.Secret(bytes.Repeat([]byte{2}, 32)),
	}
	if service == secrets.ServiceOrchestrator {
		s.LocalSecretKey = config.Secret(bytes.Repeat([]byte{1}, 32))
		s.LocalDeployPublicKey = config.Secret(public)
	} else {
		s.LocalRunnerSecretKey = config.Secret(runnerKey)
	}
	return config.Common{SecretSettings: s}
}

func TestNewCipherLocalWorksWithoutAWS(t *testing.T) {
	c, err := NewCipher(secrets.ServiceOrchestrator, localSettings(t, secrets.ServiceOrchestrator), aws.Config{})
	if err != nil {
		t.Fatalf("NewCipher: %v", err)
	}
	sealed, err := c.Encrypt(context.Background(), "slack", []byte("v"))
	if err != nil || len(sealed) == 0 {
		t.Fatalf("Encrypt = %v, %v", sealed, err)
	}
}

func TestNewCipherLocalKeepsDeployCredentialsFromTheOrchestrator(t *testing.T) {
	ctx := context.Background()
	orchestrator, err := NewCipher(secrets.ServiceOrchestrator, localSettings(t, secrets.ServiceOrchestrator), aws.Config{})
	if err != nil {
		t.Fatalf("orchestrator NewCipher: %v", err)
	}
	runner, err := NewCipher(secrets.ServiceRunner, localSettings(t, secrets.ServiceRunner), aws.Config{})
	if err != nil {
		t.Fatalf("runner NewCipher: %v", err)
	}
	sealed, err := orchestrator.Encrypt(ctx, "aws-deploy", []byte("AKIA:secret"))
	if err != nil {
		t.Fatalf("orchestrator Encrypt(aws-deploy): %v", err)
	}
	if _, err := orchestrator.Decrypt(ctx, "aws-deploy", sealed); !errors.Is(err, secrets.ErrPurposeNotAllowed) {
		t.Errorf("orchestrator Decrypt(aws-deploy) error = %v, want ErrPurposeNotAllowed", err)
	}
	if got, err := runner.Decrypt(ctx, "aws-deploy", sealed); err != nil || string(got) != "AKIA:secret" {
		t.Errorf("runner Decrypt(aws-deploy) = %q, %v", got, err)
	}
	// A GitHub connection saved by the orchestrator is read by the runner.
	connection, err := orchestrator.Encrypt(ctx, "github-connection", []byte("ghp_x"))
	if err != nil {
		t.Fatalf("Encrypt(github-connection): %v", err)
	}
	if got, err := runner.Decrypt(ctx, "github-connection", connection); err != nil || string(got) != "ghp_x" {
		t.Errorf("runner Decrypt(github-connection) = %q, %v", got, err)
	}
}

func TestNewCipherKMSNeedsARegionAndNamesNoKey(t *testing.T) {
	cfg := config.Common{SecretSettings: config.SecretSettings{SecretsMode: "kms", KMSKeyID: "alias/very-private-name"}}
	if _, err := NewCipher(secrets.ServiceOrchestrator, cfg, aws.Config{}); err == nil || strings.Contains(err.Error(), "very-private-name") {
		t.Fatalf("kms without a region: error = %v, want one that does not name the key", err)
	}
	if c, err := NewCipher(secrets.ServiceRunner, cfg, aws.Config{Region: "eu-west-1"}); err != nil || c == nil {
		t.Fatalf("kms with a region = %v, %v", c, err)
	}
}
