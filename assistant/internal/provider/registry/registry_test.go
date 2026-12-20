package registry_test

import (
	"context"
	"errors"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/aws/aws-sdk-go-v2/aws"
	"github.com/aws/aws-sdk-go-v2/credentials"
	"github.com/aws/aws-sdk-go-v2/service/secretsmanager"
	"github.com/rcss-labs/yumdrake/assistant/internal/provider"
	"github.com/rcss-labs/yumdrake/assistant/internal/provider/fake"
	"github.com/rcss-labs/yumdrake/assistant/internal/provider/keys"
	"github.com/rcss-labs/yumdrake/assistant/internal/provider/registry"
	"github.com/rcss-labs/yumdrake/assistant/internal/wire"
)

const (
	testPrefix          = "yumdrake-assistant/"
	anthropicSecret     = "yumdrake-assistant/anthropic"
	anthropicTestKey    = "test-key-anthropic"
	plainBedrockModelID = "anthropic.claude-haiku-5-5"
	outsidePrefixName   = "other/anthropic"
)

type fakeSecrets map[string]string

func (f fakeSecrets) GetSecretValue(_ context.Context, in *secretsmanager.GetSecretValueInput, _ ...func(*secretsmanager.Options)) (*secretsmanager.GetSecretValueOutput, error) {
	value, ok := f[*in.SecretId]
	if !ok {
		return nil, errors.New("secret not found")
	}
	return &secretsmanager.GetSecretValueOutput{SecretString: aws.String(value)}, nil
}

type failing struct{ err error }

func (f failing) Stream(context.Context, provider.Request) (provider.Stream, error) {
	return nil, f.err
}

func answer(text string, stop provider.StopReason) fake.Scripts {
	return fake.Scripts{Default: [][]provider.Event{{
		{Kind: provider.EventTextDelta, Text: text},
		{Kind: provider.EventStop, StopReason: stop},
	}}}
}

func scripted(text string, stop provider.StopReason) provider.Provider {
	return fake.New(answer(text, stop), "")
}

func newRegistry(t *testing.T, allowFake bool, fakeProvider provider.Provider, build registry.Builders) *registry.Registry {
	t.Helper()
	k := keys.New(fakeSecrets{anthropicSecret: anthropicTestKey, testPrefix + "openai": "test-key-openai"}, testPrefix, nil, time.Now)
	return registry.New(registry.Deps{
		Keys:      k,
		AWS:       aws.Config{Credentials: credentials.NewStaticCredentialsProvider("TESTACCESSKEY", "TESTSECRETKEY", "")},
		AllowFake: allowFake,
		Fake:      fakeProvider,
		Build:     build,
	})
}

func TestBedrockNeedsARegionAndAPlainModelID(t *testing.T) {
	var regions []string
	r := newRegistry(t, false, nil, registry.Builders{
		Bedrock: func(_ context.Context, region string, _ aws.Config) (provider.Provider, error) {
			regions = append(regions, region)
			return scripted("ok", provider.StopEnd), nil
		},
	})
	ctx := context.Background()

	if _, err := r.For(ctx, "bedrock", plainBedrockModelID, nil); err == nil {
		t.Error("For without a region: want an error")
	}
	if _, err := r.For(ctx, "bedrock", "us."+plainBedrockModelID, map[string]string{"region": "eu-west-1"}); err == nil {
		t.Error("For with a region-prefixed model id: want an error")
	}
	if len(regions) != 0 {
		t.Fatalf("builder ran for an invalid request: regions %v", regions)
	}
	if _, err := r.For(ctx, "bedrock", plainBedrockModelID, map[string]string{"region": "eu-west-1"}); err != nil {
		t.Fatalf("For with a region and a plain model id: %v", err)
	}
	if len(regions) != 1 || regions[0] != "eu-west-1" {
		t.Fatalf("builder regions = %v, want [eu-west-1]", regions)
	}
}

func TestKeyProvidersReadTheirKeyByName(t *testing.T) {
	var gotKeys []string
	record := func(key string) (provider.Provider, error) {
		gotKeys = append(gotKeys, key)
		return scripted("ok", provider.StopEnd), nil
	}
	r := newRegistry(t, false, nil, registry.Builders{
		Anthropic: func(key string) provider.Provider { _, _ = record(key); return scripted("ok", provider.StopEnd) },
		OpenAI:    func(key string) provider.Provider { _, _ = record(key); return scripted("ok", provider.StopEnd) },
		Gemini: func(_ context.Context, key string) (provider.Provider, error) {
			return record(key)
		},
	})
	ctx := context.Background()

	if _, err := r.For(ctx, "anthropic", "claude-haiku-5-5", map[string]string{"key_secret": anthropicSecret}); err != nil {
		t.Fatalf("anthropic: %v", err)
	}
	if _, err := r.For(ctx, "openai", "gpt-5", map[string]string{"key_secret": testPrefix + "openai"}); err != nil {
		t.Fatalf("openai: %v", err)
	}
	if _, err := r.For(ctx, "gemini", "gemini-2.5-flash", map[string]string{"key_secret": testPrefix + "missing"}); err == nil {
		t.Error("gemini with an unknown secret: want an error")
	}
	if _, err := r.For(ctx, "anthropic", "claude-haiku-5-5", map[string]string{"key_secret": outsidePrefixName}); err == nil {
		t.Error("anthropic with a secret outside the prefix: want an error")
	}
	want := []string{anthropicTestKey, "test-key-openai"}
	if len(gotKeys) != len(want) || gotKeys[0] != want[0] || gotKeys[1] != want[1] {
		t.Fatalf("keys passed to builders = %v, want %v", gotKeys, want)
	}
}

func TestFakeOnlyWhenAllowed(t *testing.T) {
	fakeProvider := scripted("fake", provider.StopEnd)
	closed := newRegistry(t, false, fakeProvider, registry.Builders{})
	_, err := closed.For(context.Background(), "fake", "anything", nil)
	if err == nil || err.Error() != "the test provider is not enabled" {
		t.Fatalf("For fake when not allowed: got %v, want the not-enabled error", err)
	}

	open := newRegistry(t, true, fakeProvider, registry.Builders{})
	got, err := open.For(context.Background(), "fake", "anything", nil)
	if err != nil {
		t.Fatalf("For fake when allowed: %v", err)
	}
	if got != fakeProvider {
		t.Error("For fake did not return the configured fake provider")
	}
}

func TestUnknownProvider(t *testing.T) {
	r := newRegistry(t, true, scripted("fake", provider.StopEnd), registry.Builders{})
	if _, err := r.For(context.Background(), "mystery", "model", nil); err == nil {
		t.Error("For an unknown provider: want an error")
	}
}

func TestProvidersAreCached(t *testing.T) {
	builds := 0
	r := newRegistry(t, false, nil, registry.Builders{
		Bedrock: func(_ context.Context, _ string, _ aws.Config) (provider.Provider, error) {
			builds++
			return scripted("ok", provider.StopEnd), nil
		},
	})
	ctx := context.Background()
	eu := map[string]string{"region": "eu-west-1"}
	us := map[string]string{"region": "us-east-1"}

	for range 2 {
		if _, err := r.For(ctx, "bedrock", plainBedrockModelID, eu); err != nil {
			t.Fatalf("eu-west-1: %v", err)
		}
	}
	if builds != 1 {
		t.Fatalf("builds after two calls for one region = %d, want 1", builds)
	}
	if _, err := r.For(ctx, "bedrock", plainBedrockModelID, us); err != nil {
		t.Fatalf("us-east-1: %v", err)
	}
	if builds != 2 {
		t.Fatalf("builds after a second region = %d, want 2", builds)
	}
}

func testRequest() wire.TestRequest {
	return wire.TestRequest{
		Provider: "anthropic",
		Model:    "claude-haiku-5-5",
		Config:   map[string]string{"key_secret": anthropicSecret},
	}
}

func TestTestOK(t *testing.T) {
	probe := scripted(strings.Repeat("x", 100), provider.StopEnd)
	r := newRegistry(t, false, nil, registry.Builders{
		Anthropic: func(string) provider.Provider { return probe },
	})

	res := r.Test(context.Background(), testRequest())
	if !res.OK {
		t.Fatalf("Test OK = false, error %q", res.Error)
	}
	if res.Reply != strings.Repeat("x", 80) {
		t.Errorf("Reply length = %d, want the text clipped to 80 characters", len(res.Reply))
	}
}

func TestTestRefusal(t *testing.T) {
	r := newRegistry(t, false, nil, registry.Builders{
		Anthropic: func(string) provider.Provider { return scripted("no", provider.StopRefusal) },
	})
	if res := r.Test(context.Background(), testRequest()); res.OK {
		t.Fatal("Test OK = true for a refusal, want false")
	}
}

func TestTestFailureHasNoInternals(t *testing.T) {
	r := newRegistry(t, false, nil, registry.Builders{
		Anthropic: func(string) provider.Provider {
			return failing{err: &provider.Error{Provider: "anthropic", Status: 401, Err: errors.New("sk-leaked-in-body")}}
		},
	})
	res := r.Test(context.Background(), testRequest())
	if res.OK {
		t.Fatal("Test OK = true for a failed call, want false")
	}
	if res.Error != "Anthropic did not answer (HTTP 401)" {
		t.Fatalf("Error = %q, want the fixed failure text with the status", res.Error)
	}
}

func TestTestFailureShowsTheReason(t *testing.T) {
	r := newRegistry(t, false, nil, registry.Builders{
		Anthropic: func(string) provider.Provider {
			return failing{err: &provider.Error{Provider: "anthropic", Status: 400, Err: errors.New("the API answered 400"),
				Detail: "model: not found"}}
		},
	})
	res := r.Test(context.Background(), testRequest())
	if res.Error != "Anthropic did not answer (HTTP 400): model: not found" {
		t.Fatalf("Error = %q, want the status and the provider's reason", res.Error)
	}
}

// blockingSecrets answers each read after release is closed, or fails when the read's context ends.
type blockingSecrets struct {
	reads   atomic.Int32
	started chan struct{}
	release chan struct{}
}

func newBlockingSecrets() *blockingSecrets {
	return &blockingSecrets{started: make(chan struct{}, 64), release: make(chan struct{})}
}

func (b *blockingSecrets) GetSecretValue(ctx context.Context, _ *secretsmanager.GetSecretValueInput, _ ...func(*secretsmanager.Options)) (*secretsmanager.GetSecretValueOutput, error) {
	b.reads.Add(1)
	b.started <- struct{}{}
	select {
	case <-b.release:
		return &secretsmanager.GetSecretValueOutput{SecretString: aws.String("slow-key")}, nil
	case <-ctx.Done():
		return nil, ctx.Err()
	}
}

func registryWithSecrets(sm keys.SecretsAPI, keyTimeout time.Duration, build registry.Builders) *registry.Registry {
	return registry.New(registry.Deps{
		Keys:       keys.New(sm, testPrefix, nil, time.Now),
		AWS:        aws.Config{Credentials: credentials.NewStaticCredentialsProvider("TESTACCESSKEY", "TESTSECRETKEY", "")},
		AllowFake:  true,
		Fake:       scripted("ok", provider.StopEnd),
		Build:      build,
		KeyTimeout: keyTimeout,
	})
}

func TestSlowKeyReadDoesNotBlockOtherProviders(t *testing.T) {
	sm := newBlockingSecrets()
	r := registryWithSecrets(sm, time.Minute, registry.Builders{
		Anthropic: func(string) provider.Provider { return scripted("ok", provider.StopEnd) },
		Bedrock: func(context.Context, string, aws.Config) (provider.Provider, error) {
			return scripted("ok", provider.StopEnd), nil
		},
	})
	ctx := context.Background()
	done := make(chan error, 1)
	go func() {
		_, err := r.For(ctx, "anthropic", "m", map[string]string{"key_secret": anthropicSecret})
		done <- err
	}()
	<-sm.started

	other := make(chan error, 2)
	go func() {
		_, err := r.For(ctx, "bedrock", plainBedrockModelID, map[string]string{"region": "eu-west-1"})
		other <- err
	}()
	go func() {
		_, err := r.For(ctx, "fake", "m", nil)
		other <- err
	}()
	for range 2 {
		select {
		case err := <-other:
			if err != nil {
				t.Errorf("other provider: %v", err)
			}
		case <-time.After(2 * time.Second):
			t.Fatal("a slow key read for anthropic blocked another provider")
		}
	}
	close(sm.release)
	if err := <-done; err != nil {
		t.Errorf("anthropic: %v", err)
	}
}

func TestConcurrentTurnsShareOneKeyRead(t *testing.T) {
	sm := newBlockingSecrets()
	var builds atomic.Int32
	r := registryWithSecrets(sm, time.Minute, registry.Builders{
		Anthropic: func(string) provider.Provider {
			builds.Add(1)
			return scripted("ok", provider.StopEnd)
		},
	})
	const callers = 20
	var wg sync.WaitGroup
	errs := make(chan error, callers)
	for range callers {
		wg.Add(1)
		go func() {
			defer wg.Done()
			_, err := r.For(context.Background(), "anthropic", "m", map[string]string{"key_secret": anthropicSecret})
			errs <- err
		}()
	}
	<-sm.started
	time.Sleep(50 * time.Millisecond) // let the other callers queue behind the read
	close(sm.release)
	wg.Wait()
	close(errs)
	for err := range errs {
		if err != nil {
			t.Errorf("For: %v", err)
		}
	}
	if got := sm.reads.Load(); got != 1 {
		t.Errorf("key reads = %d, want 1", got)
	}
	if got := builds.Load(); got != 1 {
		t.Errorf("builds = %d, want 1", got)
	}
}

func TestKeyReadPastTheTimeoutFailsAndIsNotCached(t *testing.T) {
	sm := newBlockingSecrets()
	r := registryWithSecrets(sm, 50*time.Millisecond, registry.Builders{
		Anthropic: func(string) provider.Provider { return scripted("ok", provider.StopEnd) },
	})
	cfg := map[string]string{"key_secret": anthropicSecret}
	for attempt := 1; attempt <= 2; attempt++ {
		start := time.Now()
		if _, err := r.For(context.Background(), "anthropic", "m", cfg); err == nil {
			t.Fatalf("attempt %d: want an error from the slow key read", attempt)
		}
		if elapsed := time.Since(start); elapsed > 2*time.Second {
			t.Errorf("attempt %d took %v, want the timeout to cut it short", attempt, elapsed)
		}
	}
	if got := sm.reads.Load(); got != 2 {
		t.Errorf("key reads = %d, want 2 (a failure must not be cached)", got)
	}
}
