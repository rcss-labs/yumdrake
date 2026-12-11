// Package keys resolves model-provider API keys from the environment or AWS Secrets Manager.
package keys

import (
	"context"
	"fmt"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/aws/aws-sdk-go-v2/service/secretsmanager"
	"golang.org/x/sync/singleflight"
)

// SecretsAPI is the part of the Secrets Manager client that keys needs.
type SecretsAPI interface {
	GetSecretValue(ctx context.Context, in *secretsmanager.GetSecretValueInput, opts ...func(*secretsmanager.Options)) (*secretsmanager.GetSecretValueOutput, error)
}

const cacheTTL = 5 * time.Minute

type cachedKey struct {
	value     string
	fetchedAt time.Time
}

// Keys returns provider keys. An environment key wins; otherwise the key is read from a
// secret whose name starts with the prefix, and cached for five minutes per name.
type Keys struct {
	sm     SecretsAPI
	prefix string
	env    map[string]string
	now    func() time.Time

	mu    sync.Mutex
	cache map[string]cachedKey
	reads singleflight.Group // one secret read per name, run outside mu
}

// New builds a Keys. A nil sm is allowed when every provider key comes from env.
func New(sm SecretsAPI, prefix string, env map[string]string, now func() time.Time) *Keys {
	return &Keys{sm: sm, prefix: prefix, env: env, now: now, cache: map[string]cachedKey{}}
}

// Get returns the key for provider, from env when set, otherwise from the named secret.
func (k *Keys) Get(ctx context.Context, provider, secretName string) (string, error) {
	if value := k.env[provider]; value != "" {
		return value, nil
	}
	if secretName == "" || !strings.HasPrefix(secretName, k.prefix) {
		return "", fmt.Errorf("the secret name must start with %s", k.prefix)
	}
	if k.sm == nil {
		return "", fmt.Errorf("no key is configured for %s", provider)
	}

	if value, ok := k.cached(secretName); ok {
		return value, nil
	}
	// The read runs outside k.mu so a slow secret never holds up another one.
	res, err, _ := k.reads.Do(secretName, func() (any, error) {
		if value, ok := k.cached(secretName); ok {
			return value, nil
		}
		out, err := k.sm.GetSecretValue(ctx, &secretsmanager.GetSecretValueInput{SecretId: &secretName})
		if err != nil {
			return "", fmt.Errorf("read secret %s: %w", secretName, err)
		}
		value := ""
		if out.SecretString != nil {
			value = *out.SecretString
		}
		if value == "" {
			return "", fmt.Errorf("secret %s is empty", secretName)
		}
		k.mu.Lock()
		k.cache[secretName] = cachedKey{value: value, fetchedAt: k.now()}
		k.mu.Unlock()
		return value, nil
	})
	if err != nil {
		return "", err
	}
	return res.(string), nil
}

func (k *Keys) cached(secretName string) (string, bool) {
	k.mu.Lock()
	defer k.mu.Unlock()
	hit, ok := k.cache[secretName]
	if !ok || k.now().Sub(hit.fetchedAt) >= cacheTTL {
		return "", false
	}
	return hit.value, true
}

// EnvProviders returns the sorted names of providers whose key is set in the environment.
func (k *Keys) EnvProviders() []string {
	var names []string
	for provider, value := range k.env {
		if value != "" {
			names = append(names, provider)
		}
	}
	sort.Strings(names)
	return names
}
