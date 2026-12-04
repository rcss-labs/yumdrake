package api

import (
	"context"
	"errors"
	"strings"
	"sync"
	"time"

	"github.com/aws/aws-sdk-go-v2/aws"
	"github.com/aws/aws-sdk-go-v2/service/secretsmanager"
	"golang.org/x/sync/singleflight"

	"github.com/rcss-labs/yumdrake/internal/store"
)

// webhookKeyTTL is how long a signing key is kept in memory, so a flood of
// requests does not become a flood of calls to AWS.
const webhookKeyTTL = time.Minute

// webhookFailureTTL is how long a failed read is kept: long enough to bound what
// unsigned traffic can cost (one read per period per secret), short enough that
// a brief AWS throttle does not block a trigger.
const webhookFailureTTL = 10 * time.Second

// webhookKeyReadTimeout bounds one read of a key; the read does not follow the
// request's context, which a caller without a key can cancel at will.
const webhookKeyReadTimeout = 5 * time.Second

// SecretsAPI is the part of Secrets Manager the keys use.
type SecretsAPI interface {
	GetSecretValue(ctx context.Context, in *secretsmanager.GetSecretValueInput, opts ...func(*secretsmanager.Options)) (*secretsmanager.GetSecretValueOutput, error)
}

// secretsManagerKeys reads signing keys from AWS Secrets Manager with the
// orchestrator's own identity (the secrets account, under the secrets prefix:
// the same permission, enable_webhook_secrets, that signs notify webhooks), and
// keeps them for a minute.
type secretsManagerKeys struct {
	client  SecretsAPI
	account string
	prefix  string
	// read fetches a value; the AWS read in production, a fake in tests.
	read   func(ctx context.Context, arn string) ([]byte, error)
	now    func() time.Time
	mu     sync.Mutex
	cached map[string]cachedKey
	flight singleflight.Group
}

type cachedKey struct {
	value   []byte
	err     error
	expires time.Time
}

func newSecretsManagerKeys(client SecretsAPI, account, prefix string, now func() time.Time) *secretsManagerKeys {
	k := &secretsManagerKeys{client: client, account: account, prefix: prefix, now: now, cached: map[string]cachedKey{}}
	k.read = k.readFromAWS
	return k
}

func (k *secretsManagerKeys) Key(ctx context.Context, arn string) ([]byte, error) {
	k.mu.Lock()
	if hit, ok := k.cached[arn]; ok && k.now().Before(hit.expires) {
		k.mu.Unlock()
		return hit.value, hit.err
	}
	k.mu.Unlock()
	// One read per secret at a time, whoever asks: until the first answer is
	// cached, a flood of unsigned requests would otherwise start a read each. The
	// read does not follow any request (whoever posts without a key could hang up
	// during it) and has its own timeout that covers getting the credentials too.
	// A caller that gives up only stops waiting.
	result := k.flight.DoChan(arn, func() (any, error) {
		readCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), webhookKeyReadTimeout)
		defer cancel()
		value, err := k.read(readCtx, arn)
		if errors.Is(err, context.Canceled) {
			return nil, err // a shutdown says nothing about the secret: never remembered
		}
		// A failure is kept too (a deadline in the credential step included), for
		// less time than a success: the key is read before the signature is checked,
		// so anyone could otherwise make one call to AWS per request by posting to a
		// trigger whose secret cannot be read. The cache holds one entry per defined
		// secret, so it stays small.
		ttl := webhookKeyTTL
		if err != nil {
			ttl = webhookFailureTTL
		}
		k.mu.Lock()
		k.cached[arn] = cachedKey{value: value, err: err, expires: k.now().Add(ttl)}
		k.mu.Unlock()
		return value, err
	})
	select {
	case <-ctx.Done():
		return nil, ctx.Err()
	case r := <-result:
		value, _ := r.Val.([]byte)
		return value, r.Err
	}
}

// readFromAWS fetches the secret's value with Yumdrake's own identity, as the
// webhooks of notify do: the secret must be one the instance knows (its ARN was
// checked when it was added) in the secrets account and under the prefix.
func (k *secretsManagerKeys) readFromAWS(ctx context.Context, arn string) ([]byte, error) {
	if k.client == nil || k.account == "" {
		return nil, errors.New("no secrets account is set")
	}
	if problem := store.SecretARNProblem(arn, k.account, k.prefix); problem != "" {
		return nil, errors.New("the secret is not usable here: " + problem)
	}
	parts := strings.SplitN(arn, ":", 6)
	out, err := k.client.GetSecretValue(ctx, &secretsmanager.GetSecretValueInput{SecretId: aws.String(arn)},
		func(o *secretsmanager.Options) { o.Region = parts[3] })
	if err != nil {
		return nil, errors.New("the secret could not be read") // AWS's message may name the secret; the cause is not kept
	}
	value := []byte(aws.ToString(out.SecretString))
	if len(value) == 0 {
		value = out.SecretBinary
	}
	if len(value) == 0 {
		return nil, errors.New("the secret has no value")
	}
	return value, nil
}
