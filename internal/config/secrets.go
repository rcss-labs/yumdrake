package config

import (
	"crypto/ecdh"
	"crypto/rand"
	"encoding/base64"
	"fmt"
	"log/slog"
	"net/url"
	"strings"
	"time"
)

const (
	secretsModeLocal      = "local"
	secretsModeKMS        = "kms"
	localSecretKeyBytes   = 32
	minSyncInterval       = 10 * time.Second
	defaultGitHubAPIURL   = "https://api.github.com"
	redactedSecretDisplay = "REDACTED"
)

// DemoSecretKey is the local secret key of the demo setup (deploy/compose).
// It is PUBLIC: it is committed to the repository, so anything it encrypts is
// readable by anyone. Both services refuse it unless YUMDRAKE_ENV=dev. It is
// the base64 of "yumdrake-demo-key-not-a-secret!!".
const DemoSecretKey = "eXVtZHJha2UtZGVtby1rZXktbm90LWEtc2VjcmV0ISE=" //nolint:gosec // public demo key

// DevComposeSecretKey is the local secret key of the root compose.yaml dev
// stack. It is PUBLIC for the same reason as DemoSecretKey and is refused the
// same way. It is the base64 of "dev-only-insecure-key-32-bytes!!".
const DevComposeSecretKey = "ZGV2LW9ubHktaW5zZWN1cmUta2V5LTMyLWJ5dGVzISE=" //nolint:gosec // public dev key

// The public values of the other three local-mode variables, for the demo
// and the dev stacks. They are committed to the repository, so they are refused
// outside dev for the same reason. DemoDeployPublicKey is the public key of
// DemoRunnerSecretKey. The two secrets are the base64 of
// "yumdrake-demo-shared-not-secret!" and "yumdrake-demo-runner-not-secret!".
const (
	DemoSharedSecretKey = "eXVtZHJha2UtZGVtby1zaGFyZWQtbm90LXNlY3JldCE=" //nolint:gosec // public demo key
	DemoRunnerSecretKey = "eXVtZHJha2UtZGVtby1ydW5uZXItbm90LXNlY3JldCE=" //nolint:gosec // public demo key
	DemoDeployPublicKey = "+lIEdAnKRDTXe/f0gHRr39gf/BoDaPXSx2/DGkMvPTU=" //nolint:gosec // public demo key
)

const (
	envLocalSecretKey       = "YUMDRAKE_LOCAL_SECRET_KEY" //nolint:gosec // a variable name, not a credential
	envLocalSharedKey       = "YUMDRAKE_LOCAL_SHARED_SECRET_KEY"
	envLocalDeployPublicKey = "YUMDRAKE_LOCAL_DEPLOY_PUBLIC_KEY"
	envLocalRunnerKey       = "YUMDRAKE_LOCAL_RUNNER_SECRET_KEY"

	serviceOrchestrator = "orchestrator"
	serviceRunner       = "runner"

	// localKeyVariables names the four variables in messages.
	localKeyVariables = envLocalSecretKey + ", " + envLocalSharedKey + ", " + envLocalDeployPublicKey + " and " + envLocalRunnerKey
)

// publicLocalKeys lists, per variable, the base64 values that are committed to
// the repository.
var publicLocalKeys = map[string][]string{
	envLocalSecretKey:       {DemoSecretKey, DevComposeSecretKey},
	envLocalSharedKey:       {DemoSharedSecretKey},
	envLocalDeployPublicKey: {DemoDeployPublicKey},
	envLocalRunnerKey:       {DemoRunnerSecretKey},
}

// refusePublicLocalKeys fails for every local key that is a public value from
// the repository. The caller runs it outside dev only.
func (l *loader) refusePublicLocalKeys(s SecretSettings) {
	if s.SecretsMode != secretsModeLocal {
		return
	}
	held := map[string]Secret{
		envLocalSecretKey:       s.LocalSecretKey,
		envLocalSharedKey:       s.LocalSharedSecretKey,
		envLocalDeployPublicKey: s.LocalDeployPublicKey,
		envLocalRunnerKey:       s.LocalRunnerSecretKey,
	}
	for variable, value := range held {
		if value == "" {
			continue
		}
		// Every variable is checked against every public value: one pasted into
		// the wrong variable is just as public.
		for _, publics := range publicLocalKeys {
			for _, public := range publics {
				decoded, err := base64.StdEncoding.DecodeString(public)
				if err != nil {
					panic("config: a public local key constant is not base64")
				}
				if value.Reveal() == string(decoded) {
					l.fail(variable, "is a public key from the repository; it is allowed only with YUMDRAKE_ENV=dev")
				}
			}
		}
	}
}

// Secret holds a sensitive value. It prints as REDACTED through fmt, slog and
// JSON, so a configuration struct can be logged without leaking it. Use
// Reveal where the real value is needed.
type Secret string

// Reveal returns the underlying value.
func (s Secret) Reveal() string { return string(s) }

// String implements fmt.Stringer.
func (Secret) String() string { return redactedSecretDisplay }

// GoString implements fmt.GoStringer, used by %#v.
func (Secret) GoString() string { return redactedSecretDisplay }

// LogValue implements slog.LogValuer.
func (Secret) LogValue() slog.Value { return slog.StringValue(redactedSecretDisplay) }

// MarshalText keeps the value out of JSON and other text encodings.
func (Secret) MarshalText() ([]byte, error) { return []byte(redactedSecretDisplay), nil }

// SecretSettings is read by both binaries.
type SecretSettings struct {
	SecretsMode string // "local" or "kms"
	// Local mode: each service reads only its own keys, decoded to raw bytes.
	// The orchestrator takes LocalSecretKey, LocalSharedSecretKey and
	// LocalDeployPublicKey; the runner takes LocalSharedSecretKey and
	// LocalRunnerSecretKey.
	LocalSecretKey       Secret // YUMDRAKE_LOCAL_SECRET_KEY: the orchestrator's own purposes
	LocalSharedSecretKey Secret // YUMDRAKE_LOCAL_SHARED_SECRET_KEY: github-connection
	LocalDeployPublicKey Secret // YUMDRAKE_LOCAL_DEPLOY_PUBLIC_KEY: seals aws-deploy (a public value)
	LocalRunnerSecretKey Secret // YUMDRAKE_LOCAL_RUNNER_SECRET_KEY: the runner's own purposes
	// KMSKeyID is the id, ARN or alias of the KMS key (mode kms). It names a
	// key and holds no key material.
	KMSKeyID string
}

// SyncSettings is read by the orchestrator only.
type SyncSettings struct {
	SyncInterval time.Duration
	GitHubAPIURL string
}

func (l *loader) loadSecretSettings(service string) SecretSettings {
	var s SecretSettings
	s.SecretsMode = l.valueOr("YUMDRAKE_SECRETS_MODE", secretsModeLocal)
	switch s.SecretsMode {
	case secretsModeLocal:
	case secretsModeKMS:
		// Not secret, but kept out of messages like every value here.
		s.KMSKeyID = l.getenv("YUMDRAKE_KMS_KEY_ID")
		switch {
		case s.KMSKeyID == "":
			l.fail("YUMDRAKE_KMS_KEY_ID", "is required when YUMDRAKE_SECRETS_MODE is kms")
		case len(s.KMSKeyID) > 2048 || strings.ContainsFunc(s.KMSKeyID, func(r rune) bool { return r <= ' ' || r == 0x7f }):
			l.fail("YUMDRAKE_KMS_KEY_ID", "must be a KMS key id, ARN or alias without spaces or control characters")
		}
		return s
	default:
		l.fail("YUMDRAKE_SECRETS_MODE", `must be "local" or "kms"`)
		return s
	}
	// Each service takes only its own keys. The messages never include a
	// value: it is key material.
	switch service {
	case serviceOrchestrator:
		l.refuseLocalKey(envLocalRunnerKey, "the orchestrator must not hold the runner's key")
		s.LocalSecretKey = l.localKey(envLocalSecretKey)
		s.LocalSharedSecretKey = l.localKey(envLocalSharedKey)
		s.LocalDeployPublicKey = l.localKey(envLocalDeployPublicKey)
		if s.LocalSecretKey != "" && s.LocalSecretKey == s.LocalSharedSecretKey {
			l.fail(envLocalSharedKey, "must differ from "+envLocalSecretKey)
		}
	case serviceRunner:
		l.refuseLocalKey(envLocalSecretKey, "the runner must not hold the orchestrator's key")
		s.LocalSharedSecretKey = l.localKey(envLocalSharedKey)
		s.LocalRunnerSecretKey = l.localKey(envLocalRunnerKey)
		if s.LocalRunnerSecretKey != "" && s.LocalRunnerSecretKey == s.LocalSharedSecretKey {
			l.fail(envLocalRunnerKey, "must differ from "+envLocalSharedKey)
		}
	}
	return s
}

// usableX25519PublicKey does a trial key agreement with the key, so a
// low-order or all-zero key fails at start-up instead of at the first seal.
func usableX25519PublicKey(key []byte) bool {
	public, err := ecdh.X25519().NewPublicKey(key)
	if err != nil {
		return false
	}
	trial, err := ecdh.X25519().GenerateKey(rand.Reader)
	if err != nil {
		return false
	}
	_, err = trial.ECDH(public)
	return err == nil
}

// refuseLocalKey fails when a variable that does not belong to this service is
// set. The message names the four variables so the operator can see the split.
func (l *loader) refuseLocalKey(variable, reason string) {
	if l.getenv(variable) != "" {
		l.fail(variable, reason+"; local secrets mode uses "+localKeyVariables+", each service getting only its own")
	}
}

// localKey reads one required base64 variable of exactly 32 bytes and returns
// the decoded bytes, or "" after reporting why it is not valid.
func (l *loader) localKey(variable string) Secret {
	raw := l.getenv(variable)
	if raw == "" {
		l.fail(variable, "is required when YUMDRAKE_SECRETS_MODE is local")
		return ""
	}
	key, err := base64.StdEncoding.DecodeString(raw)
	if err != nil {
		l.fail(variable, "must be standard base64")
		return ""
	}
	if len(key) != localSecretKeyBytes {
		l.fail(variable, fmt.Sprintf("must decode to exactly %d bytes", localSecretKeyBytes))
		return ""
	}
	if variable == envLocalDeployPublicKey {
		if !usableX25519PublicKey(key) {
			l.fail(variable, "must be the public key printed by the runner's local-deploy-public-key command")
			return ""
		}
	}
	return Secret(key)
}

func (l *loader) loadSyncSettings() SyncSettings {
	var s SyncSettings

	s.SyncInterval = l.duration("YUMDRAKE_SYNC_INTERVAL", "60s")
	if s.SyncInterval > 0 && s.SyncInterval < minSyncInterval {
		l.fail("YUMDRAKE_SYNC_INTERVAL", "must be at least 10s")
	}

	s.GitHubAPIURL = l.githubAPIURL()
	return s
}

// githubAPIURL reads YUMDRAKE_GITHUB_API_URL; the runner reads config sources
// from GitHub too, so both binaries load it.
func (l *loader) githubAPIURL() string {
	value := l.valueOr("YUMDRAKE_GITHUB_API_URL", defaultGitHubAPIURL)
	if reason := validateHTTPURL(value); reason != "" {
		l.fail("YUMDRAKE_GITHUB_API_URL", reason)
	}
	return value
}

// validateHTTPURL returns a reason that never contains raw.
func validateHTTPURL(raw string) string {
	u, err := url.Parse(raw)
	if err != nil {
		return "is not a valid URL"
	}
	if scheme := strings.ToLower(u.Scheme); scheme != "http" && scheme != "https" {
		return "must use the http:// or https:// scheme"
	}
	if u.Host == "" {
		return "must include a host"
	}
	return ""
}
