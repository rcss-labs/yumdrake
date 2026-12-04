package notify

import (
	"context"
	"errors"
	"strings"
	"testing"

	"github.com/aws/aws-sdk-go-v2/aws"
	"github.com/aws/aws-sdk-go-v2/service/secretsmanager"

	"github.com/rcss-labs/yumdrake/internal/store"
)

type fakeSecretsManager struct {
	value  *string
	err    error
	asked  []string
	region string
}

func (f *fakeSecretsManager) GetSecretValue(_ context.Context, in *secretsmanager.GetSecretValueInput, opts ...func(*secretsmanager.Options)) (*secretsmanager.GetSecretValueOutput, error) {
	f.asked = append(f.asked, aws.ToString(in.SecretId))
	o := secretsmanager.Options{}
	for _, opt := range opts {
		opt(&o)
	}
	f.region = o.Region
	if f.err != nil {
		return nil, f.err
	}
	return &secretsmanager.GetSecretValueOutput{SecretString: f.value}, nil
}

func lookupOf(secret store.Secret, err error) func(context.Context, string) (store.Secret, error) {
	return func(_ context.Context, name string) (store.Secret, error) {
		if name != "deploy_hook_key" {
			return store.Secret{}, store.ErrNotFound
		}
		return secret, err
	}
}

const secretARN = //nolint:gosec // an ARN, not a credential
"arn:aws:secretsmanager:eu-west-1:111122223333:secret:yumdrake-jobs/hook-AbCdEf"

func TestSecretSourceReadsTheValueOfAnAllowedSecretByItsARNInItsRegion(t *testing.T) {
	sm := &fakeSecretsManager{value: aws.String(hookSecret)}
	read := NewSecretSource(lookupOf(store.Secret{Name: "deploy_hook_key", ARN: secretARN}, nil), sm, "111122223333", "yumdrake-jobs/")
	got, err := read(context.Background(), "deploy_hook_key")
	if err != nil || got != hookSecret {
		t.Fatalf("value = %q, %v", got, err)
	}
	if len(sm.asked) != 1 || sm.asked[0] != secretARN || sm.region != "eu-west-1" {
		t.Errorf("asked %v in %q", sm.asked, sm.region)
	}
}

func TestSecretSourceRefusesWhatTheRunCodeRuleRefusesAndNeverEchoesTheValue(t *testing.T) {
	ok := store.Secret{Name: "deploy_hook_key", ARN: secretARN}
	tests := []struct {
		name   string
		lookup func(context.Context, string) (store.Secret, error)
		sm     *fakeSecretsManager
		secret string
		want   string
	}{
		{"not defined", lookupOf(ok, nil), &fakeSecretsManager{}, "other_name", "is not defined"},
		{"another account", lookupOf(store.Secret{Name: "deploy_hook_key", ARN: strings.Replace(secretARN, "111122223333", "999999999999", 1)}, nil), &fakeSecretsManager{}, "deploy_hook_key", "not usable"},
		{"outside the prefix", lookupOf(store.Secret{Name: "deploy_hook_key", ARN: strings.Replace(secretARN, "yumdrake-jobs/", "other/", 1)}, nil), &fakeSecretsManager{}, "deploy_hook_key", "not usable"},
		{"aws refuses", lookupOf(ok, nil), &fakeSecretsManager{err: errors.New("AccessDenied " + hookSecret)}, "deploy_hook_key", "could not be read"},
		{"binary secret", lookupOf(ok, nil), &fakeSecretsManager{}, "deploy_hook_key", "not a text secret"},
		{"empty secret", lookupOf(ok, nil), &fakeSecretsManager{value: aws.String("")}, "deploy_hook_key", "empty"},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			_, err := NewSecretSource(tc.lookup, tc.sm, "111122223333", "yumdrake-jobs/")(context.Background(), tc.secret)
			if err == nil || !strings.Contains(err.Error(), tc.want) || strings.Contains(err.Error(), hookSecret) {
				t.Fatalf("err = %v, want %q and no secret value", err, tc.want)
			}
		})
	}
	if _, err := NewSecretSource(lookupOf(ok, nil), nil, "", "yumdrake-jobs/")(context.Background(), "deploy_hook_key"); err == nil {
		t.Error("without a secrets account no secret can be read")
	}
}
