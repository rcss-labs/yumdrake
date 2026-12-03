package awsx

import (
	"bytes"
	"context"
	"io"
	"net/http"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/aws/aws-sdk-go-v2/aws"
	"github.com/aws/aws-sdk-go-v2/credentials"
	"github.com/aws/aws-sdk-go-v2/service/ecs"
)

// throttleThenSucceed answers ThrottlingException to the first n calls and a
// ListClusters success afterwards.
func throttleThenSucceed(n int64, calls *atomic.Int64) aws.HTTPClient {
	return roundTripper(func(*http.Request) (*http.Response, error) {
		h := http.Header{"Content-Type": {"application/x-amz-json-1.1"}}
		if calls.Add(1) <= n {
			h.Set("X-Amzn-Errortype", "ThrottlingException")
			return &http.Response{StatusCode: 400, Header: h, Body: io.NopCloser(bytes.NewReader([]byte(`{"__type":"ThrottlingException","message":"Rate exceeded"}`)))}, nil
		}
		return &http.Response{StatusCode: 200, Header: h, Body: io.NopCloser(strings.NewReader(`{"clusterArns":[]}`))}, nil
	})
}

var testCredentials = credentials.NewStaticCredentialsProvider("AKIDEXAMPLE", "not-a-real-key", "")

// configBuilders are the two entry points every client derives from.
func configBuilders() map[string]func(context.Context) (aws.Config, error) {
	return map[string]func(context.Context) (aws.Config, error){
		"Config": func(ctx context.Context) (aws.Config, error) {
			return Config(ctx, "eu-west-1", testCredentials, Options{})
		},
		"BaseConfig": func(ctx context.Context) (aws.Config, error) {
			cfg, err := BaseConfig(ctx, Options{})
			cfg.Region = "eu-west-1"
			cfg.Credentials = testCredentials
			return cfg, err
		},
	}
}

// testConfig builds the production configuration with the backoff cap
// shortened so retries do not slow the test, then swaps in a stub transport.
func testConfig(t *testing.T, build func(context.Context) (aws.Config, error), httpClient aws.HTTPClient) aws.Config {
	t.Helper()
	old := retryMaxBackoff
	retryMaxBackoff = 2 * time.Millisecond
	t.Cleanup(func() { retryMaxBackoff = old })
	t.Setenv("AWS_EC2_METADATA_DISABLED", "true")
	cfg, err := build(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	cfg.HTTPClient = httpClient
	return cfg
}

func TestClientsRetryThrottlingMoreThanTheSDKDefault(t *testing.T) {
	for name, build := range configBuilders() {
		t.Run(name, func(t *testing.T) {
			var calls atomic.Int64
			cfg := testConfig(t, build, throttleThenSucceed(8, &calls))
			if _, err := ecs.NewFromConfig(cfg).ListClusters(context.Background(), &ecs.ListClustersInput{}); err != nil {
				t.Fatalf("a call throttled 8 times then answered failed: %v", err)
			}
			if got := calls.Load(); got != 9 {
				t.Fatalf("attempts = %d, want 9", got)
			}
		})
	}
}

func TestClientsGiveUpAfterTheMaximumAttempts(t *testing.T) {
	var calls atomic.Int64
	cfg := testConfig(t, configBuilders()["Config"], throttleThenSucceed(1000, &calls))
	_, err := ecs.NewFromConfig(cfg).ListClusters(context.Background(), &ecs.ListClustersInput{})
	if err == nil || !strings.Contains(err.Error(), "ThrottlingException") {
		t.Fatalf("err = %v, want the throttling error", err)
	}
	if got := calls.Load(); got != retryMaxAttempts {
		t.Fatalf("attempts = %d, want %d", got, retryMaxAttempts)
	}
}

// Many goroutines share one process; the SDK's default client-side retry
// bucket would run dry and fail calls with "retry quota exceeded".
func TestABurstOfThrottledCallsDoesNotExhaustARetryQuota(t *testing.T) {
	const callers = 64
	var calls atomic.Int64
	// The first callers*4 answers are all throttles, costing 5 quota each
	// under the SDK default (500): far more than the default bucket holds.
	cfg := testConfig(t, configBuilders()["Config"], throttleThenSucceed(callers*4, &calls))
	client := ecs.NewFromConfig(cfg)

	var wg sync.WaitGroup
	errs := make(chan error, callers)
	for range callers {
		wg.Add(1)
		go func() {
			defer wg.Done()
			_, err := client.ListClusters(context.Background(), &ecs.ListClustersInput{})
			errs <- err
		}()
	}
	wg.Wait()
	close(errs)
	for err := range errs {
		if err != nil {
			t.Fatalf("a throttled call failed: %v", err)
		}
	}
}

func TestRetriedThrottlesAreStillCounted(t *testing.T) {
	TakeThrottles()
	var calls atomic.Int64
	cfg := testConfig(t, configBuilders()["Config"], throttleThenSucceed(5, &calls))
	if _, err := ecs.NewFromConfig(cfg).ListClusters(context.Background(), &ecs.ListClustersInput{}); err != nil {
		t.Fatal(err)
	}
	if got := TakeThrottles(); got != 5 {
		t.Fatalf("counted %d throttles, want 5", got)
	}
}
