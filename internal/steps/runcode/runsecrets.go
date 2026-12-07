package runcode

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"sync"

	"github.com/aws/aws-sdk-go-v2/aws"
	"github.com/aws/aws-sdk-go-v2/service/secretsmanager"

	"github.com/rcss-labs/yumdrake/internal/manifest"
	"github.com/rcss-labs/yumdrake/internal/store"
)

// RunSecretCheck returns the function that, given the manifest of a run, says
// which texts hold a value of any secret the run's steps use (a run-code step
// anywhere in the run, not only the step asking). The outputs of other actions
// are checked with it: a Lambda that returns a secret the run reads must not
// have it stored as an output. Each secret is read once, with the identity of
// the account its ARN is in (see NewAccountSecrets), only to be compared; the value is never stored or logged. The
// function it returns is nil for a run without secrets. An error names the
// secret and the AWS error code, never a value.
func RunSecretCheck(client SecretsAPI) func(ctx context.Context, manifestJSON []byte) (func(string) bool, error) {
	return func(ctx context.Context, manifestJSON []byte) (func(string) bool, error) {
		masker, err := runMasker(ctx, client, manifestJSON)
		if err != nil || masker == nil {
			return nil, err
		}
		return masker.holds, nil
	}
}

// RunSecretMasker is RunSecretCheck for log text: the function it returns
// replaces every secret value of the run in a text with ***, and is nil for a
// run without secrets (nothing is read then).
func RunSecretMasker(client SecretsAPI) func(ctx context.Context, manifestJSON []byte) (func(string) string, error) {
	return func(ctx context.Context, manifestJSON []byte) (func(string) string, error) {
		masker, err := runMasker(ctx, client, manifestJSON)
		if err != nil || masker == nil {
			return nil, err
		}
		return masker.apply, nil
	}
}

type sharedKey struct{}

// sharedRead is one read of the run's secrets that every asker of a leg shares.
type sharedRead struct {
	once sync.Once
	m    *masker
	err  error
}

// WithSharedSecretRead returns a context in which RunSecretCheck and
// RunSecretMasker read the run's secrets once, for the first of them to ask,
// and give the same answer to the others. Make one per leg: the values are
// held for that leg only and never kept beyond it.
func WithSharedSecretRead(ctx context.Context) context.Context {
	return context.WithValue(ctx, sharedKey{}, &sharedRead{})
}

// runMasker reads the secrets the manifest's steps use and builds the masker of
// their values; nil for none.
func runMasker(ctx context.Context, client SecretsAPI, manifestJSON []byte) (*masker, error) {
	if shared, ok := ctx.Value(sharedKey{}).(*sharedRead); ok {
		shared.once.Do(func() { shared.m, shared.err = readMasker(ctx, client, manifestJSON) })
		return shared.m, shared.err
	}
	return readMasker(ctx, client, manifestJSON)
}

func readMasker(ctx context.Context, client SecretsAPI, manifestJSON []byte) (*masker, error) {
	var m manifest.Manifest
	if err := json.Unmarshal(manifestJSON, &m); err != nil {
		return nil, fmt.Errorf("the run's plan cannot be read")
	}
	ctx = withSession(ctx, m.RunID)
	var planned []manifest.PlannedSecret
	seen := map[string]bool{}
	for _, service := range m.Services {
		for _, step := range service.Steps {
			for _, secret := range step.Secrets {
				if !seen[secret.ARN] {
					seen[secret.ARN] = true
					planned = append(planned, secret)
				}
			}
		}
	}
	if len(planned) == 0 {
		return nil, nil
	}
	values := make([]string, 0, len(planned))
	for _, secret := range planned {
		region := regionOf(secret.ARN)
		if client == nil || region == "" {
			return nil, fmt.Errorf("secret %q cannot be read here", secret.Name)
		}
		got, err := client.GetSecretValue(ctx, &secretsmanager.GetSecretValueInput{SecretId: aws.String(secret.ARN)},
			func(o *secretsmanager.Options) { o.Region = region })
		if err != nil {
			return nil, fmt.Errorf("secret %q could not be read (%s)", secret.Name, codeOf(err))
		}
		if got.SecretString != nil {
			values = append(values, *got.SecretString)
		}
	}
	return newMasker(values), nil
}

// errNoSecretsClient is what a read of a secret returns when the runner has no
// client for the account the secret is in.
var errNoSecretsClient = errors.New("the runner has no Secrets Manager client for this secret's account")

// accountSecrets reads each secret with the identity that belongs to the
// account in its pinned ARN: Yumdrake's own when the ARN is in the own account,
// the deployment role of that account otherwise. The choice follows the
// secret, never the step that uses it, because ECS gives a task its secrets
// with the execution role of the task's account, while the runner reads each
// value once, only to mask it.
type accountSecrets struct {
	own        SecretsAPI
	ownAccount string
	awsFor     func(ctx context.Context, accountID, region, session string) (aws.Config, error)
	clients    func(cfg aws.Config) (ECSAPI, LogsAPI, SecretsAPI)
}

// NewAccountSecrets returns a SecretsAPI that picks the client by the account
// in the ARN being read. awsFor returns the deployment credentials of an
// account (nil: only the own account's secrets can be read) and clients builds
// the Secrets Manager client over them (nil means the real one). ownAccount is
// Yumdrake's own account; empty means every secret is read with the own client.
func NewAccountSecrets(own SecretsAPI, ownAccount string, awsFor func(ctx context.Context, accountID, region, session string) (aws.Config, error), clients func(aws.Config) (ECSAPI, LogsAPI, SecretsAPI)) SecretsAPI {
	return &accountSecrets{own: own, ownAccount: ownAccount, awsFor: awsFor, clients: clients}
}

func (a *accountSecrets) GetSecretValue(ctx context.Context, in *secretsmanager.GetSecretValueInput, opts ...func(*secretsmanager.Options)) (*secretsmanager.GetSecretValueOutput, error) {
	account, wellFormed := store.SecretARNAccount(aws.ToString(in.SecretId))
	if !wellFormed || a.ownAccount == "" || account == a.ownAccount {
		if a.own == nil {
			return nil, errNoSecretsClient
		}
		return a.own.GetSecretValue(ctx, in, opts...)
	}
	if a.awsFor == nil {
		return nil, errNoSecretsClient
	}
	region := regionOf(aws.ToString(in.SecretId))
	session, ok := ctx.Value(sessionKey{}).(string)
	if !ok {
		session = sessionPrefix + "secrets"
	}
	cfg, err := a.awsFor(ctx, account, region, session)
	if err != nil {
		return nil, fmt.Errorf("could not get credentials for account %s: %w", account, err)
	}
	var client SecretsAPI
	if a.clients != nil {
		_, _, client = a.clients(cfg)
	} else {
		client = NewSecrets(cfg)
	}
	if client == nil {
		return nil, errNoSecretsClient
	}
	return client.GetSecretValue(ctx, in, opts...)
}
