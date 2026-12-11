package keys

import (
	"context"
	"errors"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/aws/aws-sdk-go-v2/service/secretsmanager"
)

const testPrefix = "yumdrake/assistant/"

type fakeSecrets struct {
	calls int
	value string
	err   error
}

func (f *fakeSecrets) GetSecretValue(_ context.Context, _ *secretsmanager.GetSecretValueInput, _ ...func(*secretsmanager.Options)) (*secretsmanager.GetSecretValueOutput, error) {
	f.calls++
	secret := f.value
	return &secretsmanager.GetSecretValueOutput{SecretString: &secret}, f.err
}

type fixedClock struct{ now time.Time }

func (c *fixedClock) Now() time.Time { return c.now }

const fakeKey = "test-shared-key-0123456789abcdef0123456789"

func TestEnvWins(t *testing.T) {
	sm := &fakeSecrets{value: "from-secret"}
	k := New(sm, testPrefix, map[string]string{"anthropic": fakeKey}, time.Now)

	got, err := k.Get(context.Background(), "anthropic", testPrefix+"anthropic")
	if err != nil {
		t.Fatalf("Get: %v", err)
	}
	if got != fakeKey {
		t.Fatalf("Get returned %q, want the environment key", got)
	}
	if sm.calls != 0 {
		t.Fatalf("secret was read %d times, want 0", sm.calls)
	}
}

func TestPrefixIsRequired(t *testing.T) {
	sm := &fakeSecrets{value: fakeKey}
	k := New(sm, testPrefix, map[string]string{}, time.Now)

	for _, name := range []string{"", "other/anthropic"} {
		_, err := k.Get(context.Background(), "anthropic", name)
		if err == nil || !strings.Contains(err.Error(), "the secret name must start with "+testPrefix) {
			t.Fatalf("Get(%q) error = %v, want the prefix error", name, err)
		}
	}
	if sm.calls != 0 {
		t.Fatalf("secret was read %d times, want 0", sm.calls)
	}
}

func TestCachedForFiveMinutes(t *testing.T) {
	sm := &fakeSecrets{value: fakeKey}
	clock := &fixedClock{now: time.Date(2026, 12, 11, 9, 0, 0, 0, time.UTC)}
	k := New(sm, testPrefix, map[string]string{}, clock.Now)
	name := testPrefix + "openai"

	for range 2 {
		if _, err := k.Get(context.Background(), "openai", name); err != nil {
			t.Fatalf("Get: %v", err)
		}
	}
	if sm.calls != 1 {
		t.Fatalf("after two gets, calls = %d, want 1", sm.calls)
	}

	clock.now = clock.now.Add(5*time.Minute + time.Second)
	if _, err := k.Get(context.Background(), "openai", name); err != nil {
		t.Fatalf("Get after expiry: %v", err)
	}
	if sm.calls != 2 {
		t.Fatalf("after expiry, calls = %d, want 2", sm.calls)
	}
}

func TestEmptyValue(t *testing.T) {
	sm := &fakeSecrets{value: ""}
	k := New(sm, testPrefix, map[string]string{}, time.Now)

	if _, err := k.Get(context.Background(), "gemini", testPrefix+"gemini"); err == nil {
		t.Fatal("Get of an empty secret returned no error")
	}
}

func TestErrorNeverHoldsTheValue(t *testing.T) {
	sm := &fakeSecrets{value: fakeKey, err: errors.New("throttled")}
	k := New(sm, testPrefix, map[string]string{}, time.Now)

	_, err := k.Get(context.Background(), "anthropic", testPrefix+"anthropic")
	if err == nil {
		t.Fatal("Get returned no error for a failed read")
	}
	if strings.Contains(err.Error(), fakeKey) {
		t.Fatal("error message contains the key value")
	}
}

func TestNilClientWithoutEnvKey(t *testing.T) {
	k := New(nil, testPrefix, map[string]string{}, time.Now)

	_, err := k.Get(context.Background(), "anthropic", testPrefix+"anthropic")
	if err == nil || err.Error() != "no key is configured for anthropic" {
		t.Fatalf("Get error = %v, want no key is configured for anthropic", err)
	}
}

func TestEnvProviders(t *testing.T) {
	k := New(nil, testPrefix, map[string]string{"openai": fakeKey, "anthropic": fakeKey}, time.Now)

	want := []string{"anthropic", "openai"}
	if got := k.EnvProviders(); !reflect.DeepEqual(got, want) {
		t.Fatalf("EnvProviders() = %v, want %v", got, want)
	}
}

type gatedSecrets struct {
	slowName string
	started  chan struct{}
	release  chan struct{}
}

func (g *gatedSecrets) GetSecretValue(ctx context.Context, in *secretsmanager.GetSecretValueInput, _ ...func(*secretsmanager.Options)) (*secretsmanager.GetSecretValueOutput, error) {
	if *in.SecretId == g.slowName {
		g.started <- struct{}{}
		select {
		case <-g.release:
		case <-ctx.Done():
			return nil, ctx.Err()
		}
	}
	value := "value-of-" + *in.SecretId
	return &secretsmanager.GetSecretValueOutput{SecretString: &value}, nil
}

func TestSlowReadOfOneSecretDoesNotBlockAnother(t *testing.T) {
	sm := &gatedSecrets{slowName: testPrefix + "slow", started: make(chan struct{}, 1), release: make(chan struct{})}
	k := New(sm, testPrefix, nil, time.Now)
	done := make(chan error, 1)
	go func() {
		_, err := k.Get(context.Background(), "anthropic", testPrefix+"slow")
		done <- err
	}()
	<-sm.started

	fast := make(chan error, 1)
	go func() {
		_, err := k.Get(context.Background(), "openai", testPrefix+"fast")
		fast <- err
	}()
	select {
	case err := <-fast:
		if err != nil {
			t.Errorf("fast secret: %v", err)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("a slow read of one secret blocked another")
	}
	close(sm.release)
	if err := <-done; err != nil {
		t.Errorf("slow secret: %v", err)
	}
}
