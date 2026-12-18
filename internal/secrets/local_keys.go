package secrets

import (
	"bytes"
	"context"
	"crypto/ecdh"
	"errors"
	"fmt"
	"strings"

	"github.com/rcss-labs/yumdrake/internal/awsx"
)

// Services that can run in local secrets mode.
const (
	ServiceOrchestrator = "orchestrator"
	ServiceRunner       = "runner"
)

// ErrPurposeNotAllowed is returned when a service asks for a purpose, or a
// direction, that its class does not permit.
var ErrPurposeNotAllowed = errors.New("secrets: this service may not use this purpose in this direction")

type purposeClass int

const (
	// classOrchestrator: only the orchestrator, one key of its own.
	classOrchestrator purposeClass = iota + 1
	// classRunner: only the runner, one key of its own.
	classRunner
	// classDeploy: the orchestrator seals to the runner's public key and cannot
	// open; the runner opens.
	classDeploy
	// classShared: both services, one shared key.
	classShared
)

// purposeClasses is the fixed table of every purpose. A purpose that is not
// here is refused in both directions; a new purpose is added here on purpose.
var purposeClasses = map[string]purposeClass{
	"aws-discovery":       classOrchestrator,
	"slack":               classOrchestrator,
	"saml-sp-key":         classOrchestrator,
	"saml-relay-key":      classOrchestrator,
	"log-archive":         classOrchestrator,
	"artifact":            classRunner,
	"terragrunt-plan-key": classRunner,
	awsx.PurposeDeploy:    classDeploy,
	"github-connection":   classShared,
	// The TerraDuckTel API key: Admin stores it, the runner calls TerraDuckTel with it.
	"terraducktel-connection": classShared,
	// The Snyk API token: Admin stores it, the runner reads Snyk with it.
	"snyk-connection": classShared,
	// Admin, Helm private chart repository credentials: Admin stores them, the
	// runner gives them to the Helm task.
	"helm-repository": classShared,
}

// LocalKeys holds the keys of local secrets mode. Each service gets only its
// own: the orchestrator sets Orchestrator, Shared and DeployPublic; the runner
// sets Shared and Runner.
type LocalKeys struct {
	Orchestrator []byte // 32 bytes: the orchestrator's own purposes
	Shared       []byte // 32 bytes: purposes both services use
	Runner       []byte // 32 bytes: the runner's own purposes and the secret behind its public key
	DeployPublic []byte // 32 bytes: the runner's X25519 public key (DeployPublicKey)
}

// classOf returns the class of a purpose. A purpose may carry a suffix after a
// colon (a log archive object key); only the part before it is looked up.
func classOf(purpose string) (purposeClass, bool) {
	base, _, _ := strings.Cut(purpose, ":")
	class, ok := purposeClasses[base]
	return class, ok
}

type scopedCipher struct {
	service string
	own     Cipher // the service's own symmetric key
	shared  Cipher
	deploy  *ecdh.PublicKey // orchestrator: seals to it
	runner  []byte          // runner: opens with it
}

// NewLocalFor returns the local-mode cipher of one service. It checks that the
// service holds exactly its own keys and routes each purpose by the table.
func NewLocalFor(service string, keys LocalKeys) (Cipher, error) {
	c := &scopedCipher{service: service}
	var err error
	switch service {
	case ServiceOrchestrator:
		if len(keys.Runner) != 0 {
			return nil, errors.New("secrets: the orchestrator must not hold the runner key")
		}
		if c.own, err = namedLocal("orchestrator", keys.Orchestrator); err != nil {
			return nil, err
		}
		if c.shared, err = namedLocal("shared", keys.Shared); err != nil {
			return nil, err
		}
		if c.deploy, err = ecdh.X25519().NewPublicKey(keys.DeployPublic); err != nil {
			return nil, fmt.Errorf("secrets: the deploy public key must be a %d-byte X25519 public key", x25519KeySize)
		}
		if bytes.Equal(keys.Orchestrator, keys.Shared) {
			return nil, errors.New("secrets: the orchestrator key and the shared key must differ")
		}
	case ServiceRunner:
		if len(keys.Orchestrator) != 0 {
			return nil, errors.New("secrets: the runner must not hold the orchestrator key")
		}
		if c.shared, err = namedLocal("shared", keys.Shared); err != nil {
			return nil, err
		}
		if c.own, err = namedLocal("runner", keys.Runner); err != nil {
			return nil, err
		}
		if _, err = runnerPrivateKey(keys.Runner); err != nil {
			return nil, err
		}
		if bytes.Equal(keys.Runner, keys.Shared) {
			return nil, errors.New("secrets: the runner key and the shared key must differ")
		}
		c.runner = bytes.Clone(keys.Runner)
	default:
		return nil, fmt.Errorf("secrets: unknown service %q", service)
	}
	return c, nil
}

func namedLocal(name string, key []byte) (Cipher, error) {
	c, err := NewLocal(key)
	if err != nil {
		return nil, fmt.Errorf("secrets: %s key: %w", name, err)
	}
	return c, nil
}

func (c *scopedCipher) Encrypt(ctx context.Context, purpose string, plaintext []byte) ([]byte, error) {
	class, ok := classOf(purpose)
	if !ok {
		return nil, ErrPurposeNotAllowed
	}
	switch {
	case class == classShared:
		return c.shared.Encrypt(ctx, purpose, plaintext)
	case class == classOrchestrator && c.service == ServiceOrchestrator,
		class == classRunner && c.service == ServiceRunner:
		return c.own.Encrypt(ctx, purpose, plaintext)
	case class == classDeploy && c.service == ServiceOrchestrator:
		return sealTo(c.deploy, purpose, plaintext)
	}
	return nil, ErrPurposeNotAllowed
}

func (c *scopedCipher) Decrypt(ctx context.Context, purpose string, ciphertext []byte) ([]byte, error) {
	class, ok := classOf(purpose)
	if !ok {
		return nil, ErrPurposeNotAllowed
	}
	switch {
	case class == classShared:
		return c.shared.Decrypt(ctx, purpose, ciphertext)
	case class == classOrchestrator && c.service == ServiceOrchestrator,
		class == classRunner && c.service == ServiceRunner:
		return c.own.Decrypt(ctx, purpose, ciphertext)
	case class == classDeploy && c.service == ServiceRunner:
		return openSealed(c.runner, purpose, ciphertext)
	}
	return nil, ErrPurposeNotAllowed
}
