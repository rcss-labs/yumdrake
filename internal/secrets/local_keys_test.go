package secrets

import (
	"bytes"
	"context"
	"errors"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"
)

func keyOf(b byte) []byte { return bytes.Repeat([]byte{b}, 32) }

// localPair builds the orchestrator's and the runner's ciphers from one set of
// four settings, the way a deployment does.
func localPair(t *testing.T) (orchestrator, runner Cipher, keys LocalKeys) {
	t.Helper()
	pub, err := DeployPublicKey(keyOf(3))
	if err != nil {
		t.Fatalf("DeployPublicKey: %v", err)
	}
	keys = LocalKeys{Orchestrator: keyOf(1), Shared: keyOf(2), Runner: keyOf(3), DeployPublic: pub}
	orchestratorKeys := LocalKeys{Orchestrator: keys.Orchestrator, Shared: keys.Shared, DeployPublic: keys.DeployPublic}
	runnerKeys := LocalKeys{Shared: keys.Shared, Runner: keys.Runner}
	if orchestrator, err = NewLocalFor(ServiceOrchestrator, orchestratorKeys); err != nil {
		t.Fatalf("NewLocalFor(orchestrator): %v", err)
	}
	if runner, err = NewLocalFor(ServiceRunner, runnerKeys); err != nil {
		t.Fatalf("NewLocalFor(runner): %v", err)
	}
	return orchestrator, runner, keys
}

func TestOrchestratorCannotOpenDeployCredentialsInLocalMode(t *testing.T) {
	ctx := context.Background()
	orchestrator, runner, keys := localPair(t)
	secret := []byte("AKIAEXAMPLE:secret-access-key")

	sealed, err := orchestrator.Encrypt(ctx, "aws-deploy", secret)
	if err != nil {
		t.Fatalf("orchestrator Encrypt(aws-deploy) = %v, want success", err)
	}
	if _, err := orchestrator.Decrypt(ctx, "aws-deploy", sealed); !errors.Is(err, ErrPurposeNotAllowed) {
		t.Errorf("orchestrator Decrypt(aws-deploy) error = %v, want ErrPurposeNotAllowed", err)
	}
	// Control: the runner opens it.
	got, err := runner.Decrypt(ctx, "aws-deploy", sealed)
	if err != nil || !bytes.Equal(got, secret) {
		t.Fatalf("runner Decrypt(aws-deploy) = %q, %v; want the credential", got, err)
	}
	// Every key the orchestrator holds, tried directly against the ciphertext.
	for name, key := range map[string][]byte{"orchestrator": keys.Orchestrator, "shared": keys.Shared, "deploy public": keys.DeployPublic} {
		direct, err := NewLocal(key)
		if err != nil {
			t.Fatalf("NewLocal(%s): %v", name, err)
		}
		if plain, err := direct.Decrypt(ctx, "aws-deploy", sealed); err == nil {
			t.Errorf("the %s key opened the deploy credential directly: %q", name, plain)
		}
	}
}

func TestRunnerCannotOpenOrchestratorPurposes(t *testing.T) {
	ctx := context.Background()
	orchestrator, runner, keys := localPair(t)
	for _, purpose := range []string{"aws-discovery", "slack", "saml-sp-key", "saml-relay-key", "log-archive:2026/leg-1"} {
		t.Run(purpose, func(t *testing.T) {
			sealed, err := orchestrator.Encrypt(ctx, purpose, []byte("value"))
			if err != nil {
				t.Fatalf("orchestrator Encrypt: %v", err)
			}
			if _, err := runner.Decrypt(ctx, purpose, sealed); !errors.Is(err, ErrPurposeNotAllowed) {
				t.Errorf("runner Decrypt error = %v, want ErrPurposeNotAllowed", err)
			}
			if _, err := runner.Encrypt(ctx, purpose, []byte("value")); !errors.Is(err, ErrPurposeNotAllowed) {
				t.Errorf("runner Encrypt error = %v, want ErrPurposeNotAllowed", err)
			}
			for name, key := range map[string][]byte{"shared": keys.Shared, "runner": keys.Runner} {
				direct, _ := NewLocal(key)
				if plain, err := direct.Decrypt(ctx, purpose, sealed); err == nil {
					t.Errorf("the runner's %s key opened %s: %q", name, purpose, plain)
				}
			}
		})
	}
}

func TestSharedAndRunnerPurposes(t *testing.T) {
	ctx := context.Background()
	orchestrator, runner, _ := localPair(t)

	// Admin stores these keys in the orchestrator; the runner uses them in steps.
	for _, purpose := range []string{"github-connection", "terraducktel-connection", "snyk-connection", "helm-repository"} {
		sealed, err := orchestrator.Encrypt(ctx, purpose, []byte("token"))
		if err != nil {
			t.Fatalf("Encrypt(%s): %v", purpose, err)
		}
		if got, err := runner.Decrypt(ctx, purpose, sealed); err != nil || string(got) != "token" {
			t.Errorf("runner Decrypt(%s) = %q, %v", purpose, got, err)
		}
	}

	// artifact belongs to the runner alone.
	own, err := runner.Encrypt(ctx, "artifact", []byte("copy"))
	if err != nil {
		t.Fatalf("runner Encrypt(artifact): %v", err)
	}
	if got, err := runner.Decrypt(ctx, "artifact", own); err != nil || string(got) != "copy" {
		t.Errorf("runner Decrypt(artifact) = %q, %v", got, err)
	}
	if _, err := orchestrator.Decrypt(ctx, "artifact", own); !errors.Is(err, ErrPurposeNotAllowed) {
		t.Errorf("orchestrator Decrypt(artifact) error = %v, want ErrPurposeNotAllowed", err)
	}
	if _, err := orchestrator.Encrypt(ctx, "artifact", []byte("x")); !errors.Is(err, ErrPurposeNotAllowed) {
		t.Errorf("orchestrator Encrypt(artifact) error = %v, want ErrPurposeNotAllowed", err)
	}

	// The runner never seals deployment credentials.
	if _, err := runner.Encrypt(ctx, "aws-deploy", []byte("x")); !errors.Is(err, ErrPurposeNotAllowed) {
		t.Errorf("runner Encrypt(aws-deploy) error = %v, want ErrPurposeNotAllowed", err)
	}
}

func TestTerragruntPlanKeyBelongsToTheRunnerAlone(t *testing.T) {
	ctx := context.Background()
	orchestrator, runner, _ := localPair(t)

	sealed, err := runner.Encrypt(ctx, "terragrunt-plan-key", []byte("key"))
	if err != nil {
		t.Fatalf("runner Encrypt(terragrunt-plan-key): %v", err)
	}
	if got, err := runner.Decrypt(ctx, "terragrunt-plan-key", sealed); err != nil || string(got) != "key" {
		t.Errorf("runner Decrypt(terragrunt-plan-key) = %q, %v", got, err)
	}
	if _, err := orchestrator.Decrypt(ctx, "terragrunt-plan-key", sealed); !errors.Is(err, ErrPurposeNotAllowed) {
		t.Errorf("orchestrator Decrypt error = %v, want ErrPurposeNotAllowed", err)
	}
	if _, err := orchestrator.Encrypt(ctx, "terragrunt-plan-key", []byte("x")); !errors.Is(err, ErrPurposeNotAllowed) {
		t.Errorf("orchestrator Encrypt error = %v, want ErrPurposeNotAllowed", err)
	}
}

func TestUnclassifiedPurposeIsRefusedBothWays(t *testing.T) {
	ctx := context.Background()
	orchestrator, runner, _ := localPair(t)
	for name, c := range map[string]Cipher{"orchestrator": orchestrator, "runner": runner} {
		if _, err := c.Encrypt(ctx, "something-new", []byte("x")); !errors.Is(err, ErrPurposeNotAllowed) {
			t.Errorf("%s Encrypt(unknown) error = %v, want ErrPurposeNotAllowed", name, err)
		}
		if _, err := c.Decrypt(ctx, "something-new", []byte("xxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxx")); !errors.Is(err, ErrPurposeNotAllowed) {
			t.Errorf("%s Decrypt(unknown) error = %v, want ErrPurposeNotAllowed", name, err)
		}
	}
}

func TestNewLocalForRejectsWrongKeySets(t *testing.T) {
	pub, _ := DeployPublicKey(keyOf(3))
	good := LocalKeys{Orchestrator: keyOf(1), Shared: keyOf(2), DeployPublic: pub}
	runnerGood := LocalKeys{Shared: keyOf(2), Runner: keyOf(3)}
	tests := []struct {
		name    string
		service string
		keys    LocalKeys
	}{
		{"orchestrator holding the runner key", ServiceOrchestrator, LocalKeys{Orchestrator: keyOf(1), Shared: keyOf(2), DeployPublic: pub, Runner: keyOf(3)}},
		{"runner holding the orchestrator key", ServiceRunner, LocalKeys{Shared: keyOf(2), Runner: keyOf(3), Orchestrator: keyOf(1)}},
		{"orchestrator without its key", ServiceOrchestrator, LocalKeys{Shared: keyOf(2), DeployPublic: pub}},
		{"orchestrator without the public key", ServiceOrchestrator, LocalKeys{Orchestrator: keyOf(1), Shared: keyOf(2)}},
		{"orchestrator with a bad public key", ServiceOrchestrator, LocalKeys{Orchestrator: keyOf(1), Shared: keyOf(2), DeployPublic: []byte("short")}},
		{"runner without the shared key", ServiceRunner, LocalKeys{Runner: keyOf(3)}},
		{"runner without its key", ServiceRunner, LocalKeys{Shared: keyOf(2)}},
		{"equal orchestrator and shared keys", ServiceOrchestrator, LocalKeys{Orchestrator: keyOf(2), Shared: keyOf(2), DeployPublic: pub}},
		{"equal shared and runner keys", ServiceRunner, LocalKeys{Shared: keyOf(3), Runner: keyOf(3)}},
		{"unknown service", "other", good},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			if _, err := NewLocalFor(tc.service, tc.keys); err == nil {
				t.Fatal("NewLocalFor succeeded, want an error")
			}
		})
	}
	if _, err := NewLocalFor(ServiceOrchestrator, good); err != nil {
		t.Errorf("orchestrator with a valid set: %v", err)
	}
	if _, err := NewLocalFor(ServiceRunner, runnerGood); err != nil {
		t.Errorf("runner with a valid set: %v", err)
	}
}

func TestDeployPublicKeyIsStableAndDependsOnTheRunnerKey(t *testing.T) {
	a1, err := DeployPublicKey(keyOf(3))
	if err != nil {
		t.Fatal(err)
	}
	a2, _ := DeployPublicKey(keyOf(3))
	b, _ := DeployPublicKey(keyOf(4))
	if len(a1) != 32 || !bytes.Equal(a1, a2) || bytes.Equal(a1, b) || bytes.Equal(a1, keyOf(3)) {
		t.Errorf("public keys: len %d, stable %v, differs for another key %v", len(a1), bytes.Equal(a1, a2), !bytes.Equal(a1, b))
	}
	if _, err := DeployPublicKey([]byte("short")); err == nil {
		t.Error("DeployPublicKey accepted a short key")
	}
}

// purposeConstant finds string constants that name a purpose.
var purposeConstant = regexp.MustCompile(`(?i)purpose\w*\s*=\s*"([a-z][a-z-]*)"`)

func TestEveryPurposeIsClassified(t *testing.T) {
	found := map[string]string{}
	for _, root := range []string{"../../internal", "../../cmd"} {
		err := walkGo(root, func(path string, src []byte) {
			for _, m := range purposeConstant.FindAllSubmatch(src, -1) {
				found[string(m[1])] = path
			}
		})
		if err != nil {
			t.Fatal(err)
		}
	}
	if len(found) < 8 {
		t.Fatalf("found only %d purpose constants (%v); the scan is broken", len(found), found)
	}
	for purpose, path := range found {
		if _, ok := purposeClasses[purpose]; !ok {
			t.Errorf("purpose %q (%s) is not in the purpose table in local_keys.go", purpose, path)
		}
	}
	for purpose := range purposeClasses {
		if _, ok := found[purpose]; !ok {
			t.Errorf("the purpose table lists %q, which no constant defines", purpose)
		}
	}
}

func walkGo(root string, visit func(path string, src []byte)) error {
	return filepath.WalkDir(root, func(path string, d os.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if d.IsDir() || !strings.HasSuffix(path, ".go") || strings.HasSuffix(path, "_test.go") || strings.Contains(path, "/internal/secrets/") {
			return nil
		}
		src, err := os.ReadFile(path) //nolint:gosec // repository source files
		if err != nil {
			return err
		}
		visit(path, src)
		return nil
	})
}
