package notify

import (
	"context"
	"errors"
	"fmt"
	"strings"

	"github.com/aws/aws-sdk-go-v2/aws"
	"github.com/aws/aws-sdk-go-v2/service/secretsmanager"

	"github.com/rcss-labs/yumdrake/internal/store"
)

// SecretsAPI is the part of Secrets Manager the webhook signing uses.
type SecretsAPI interface {
	GetSecretValue(ctx context.Context, in *secretsmanager.GetSecretValueInput, opts ...func(*secretsmanager.Options)) (*secretsmanager.GetSecretValueOutput, error)
}

// NewSecretSource returns what Webhooks.Secret needs: it reads the value of the
// stored secret a job names. The secret must be one of the secrets of the
// instance (Admin, Secrets), in the secrets account and under the prefix, the
// rule the secrets of run-code follow. Errors say what is wrong and never hold
// the value or what AWS answered.
func NewSecretSource(lookup func(ctx context.Context, name string) (store.Secret, error), client SecretsAPI, account, prefix string) func(ctx context.Context, name string) (string, error) {
	return func(ctx context.Context, name string) (string, error) {
		secret, err := lookup(ctx, name)
		switch {
		case errors.Is(err, store.ErrNotFound):
			return "", fmt.Errorf("secret %q is not defined", name)
		case err != nil:
			return "", fmt.Errorf("secret %q could not be looked up", name)
		}
		if client == nil || account == "" {
			return "", fmt.Errorf("secret %q cannot be read: no secrets account is set", name)
		}
		if problem := store.SecretARNProblem(secret.ARN, account, prefix); problem != "" {
			return "", fmt.Errorf("secret %q is not usable here: %s", name, problem)
		}
		parts := strings.SplitN(secret.ARN, ":", 6)
		got, err := client.GetSecretValue(ctx, &secretsmanager.GetSecretValueInput{SecretId: aws.String(secret.ARN)},
			func(o *secretsmanager.Options) { o.Region = parts[3] })
		if err != nil {
			return "", fmt.Errorf("secret %q could not be read", name)
		}
		if got.SecretString == nil {
			return "", fmt.Errorf("secret %q is not a text secret", name)
		}
		if *got.SecretString == "" {
			return "", fmt.Errorf("secret %q is empty", name)
		}
		return *got.SecretString, nil
	}
}
