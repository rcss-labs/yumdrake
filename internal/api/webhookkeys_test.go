package api

import (
	"context"
	"errors"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/aws/aws-sdk-go-v2/aws"
	"github.com/aws/aws-sdk-go-v2/service/secretsmanager"
)

// Anyone may post to a webhook trigger's id without a signature, and the key is
// read before the signature is checked: a secret that cannot be read must not
// become one call to AWS per request.
func TestAFailedKeyReadIsRememberedBrieflyAndReadAgainAfterwards(t *testing.T) {
	now := time.Date(2026, 12, 4, 10, 0, 0, 0, time.UTC)
	reads := 0
	var fail error
	fail = errors.New("AccessDeniedException")
	keys := newSecretsManagerKeys(nil, "", "", func() time.Time { return now })
	keys.read = func(context.Context, string) ([]byte, error) {
		reads++
		if fail != nil {
			return nil, fail
		}
		return []byte("key"), nil
	}
	const arn = "arn:aws:secretsmanager:eu-west-1:111122223333:secret:yumdrake-jobs/x-AbCdEf"
	for i := 0; i < 50; i++ {
		if _, err := keys.Key(context.Background(), arn); err == nil {
			t.Fatal("the read failed, so must the answer")
		}
	}
	if reads != 1 {
		t.Fatalf("50 requests made %d reads; want 1", reads)
	}
	// A failure is kept for less time than a success, so a brief throttle does not
	// block a trigger for a minute; after it the secret is read again.
	now = now.Add(webhookFailureTTL + time.Second)
	if _, err := keys.Key(context.Background(), arn); err == nil || reads != 2 {
		t.Fatalf("after the short period: %v, reads %d; want a new read", err, reads)
	}
	now = now.Add(webhookFailureTTL + time.Second)
	fail = nil
	if key, err := keys.Key(context.Background(), arn); err != nil || string(key) != "key" || reads != 3 {
		t.Fatalf("after the minute: %q %v, reads %d", key, err, reads)
	}
}

// Someone without a key can post to a trigger's id and hang up during the read.
// That must neither fail the read for everyone nor be remembered as a failure.
func TestAHungUpRequestCannotPoisonTheKey(t *testing.T) {
	now := time.Date(2026, 12, 4, 10, 0, 0, 0, time.UTC)
	keys := newSecretsManagerKeys(nil, "", "", func() time.Time { return now })
	keys.read = func(ctx context.Context, _ string) ([]byte, error) {
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		return []byte("key"), nil
	}
	const arn = "arn:aws:secretsmanager:eu-west-1:111122223333:secret:yumdrake-jobs/x-AbCdEf"
	gone, cancel := context.WithCancel(context.Background())
	cancel()
	_, _ = keys.Key(gone, arn) // the caller that hung up gets nothing, and that is all it costs
	if key, err := keys.Key(context.Background(), arn); err != nil || string(key) != "key" {
		t.Fatalf("the next request after a hang-up: %q %v", key, err)
	}
	// A deadline inside the read (a stalled credential step) is an ordinary failure:
	// remembered for the short period, so a stall costs one read per period.
	stalled := newSecretsManagerKeys(nil, "", "", func() time.Time { return now })
	reads := 0
	stalled.read = func(context.Context, string) ([]byte, error) { reads++; return nil, context.DeadlineExceeded }
	for i := 0; i < 5; i++ {
		_, _ = stalled.Key(context.Background(), arn)
	}
	if reads != 1 {
		t.Errorf("a stalled read made %d reads for 5 requests; want 1", reads)
	}

}

// Until the first answer is cached, concurrent unsigned requests must share one read.
func TestConcurrentRequestsDuringOneSlowReadMakeOneRead(t *testing.T) {
	now := time.Date(2026, 12, 4, 10, 0, 0, 0, time.UTC)
	keys := newSecretsManagerKeys(nil, "", "", func() time.Time { return now })
	release := make(chan struct{})
	var reads atomic.Int32
	keys.read = func(context.Context, string) ([]byte, error) {
		reads.Add(1)
		<-release
		return []byte("key"), nil
	}
	const arn = "arn:aws:secretsmanager:eu-west-1:111122223333:secret:yumdrake-jobs/x-AbCdEf"
	var wg sync.WaitGroup
	for i := 0; i < 50; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			if key, err := keys.Key(context.Background(), arn); err != nil || string(key) != "key" {
				t.Errorf("key = %q, %v", key, err)
			}
		}()
	}
	time.Sleep(200 * time.Millisecond) // let them all reach the read
	close(release)
	wg.Wait()
	if n := reads.Load(); n != 1 {
		t.Errorf("50 concurrent requests made %d reads; want 1", n)
	}
}

// A caller that gives up stops waiting; the read goes on for the others and nothing is cached from the give-up.
func TestACallerThatGivesUpWaitingCachesNothing(t *testing.T) {
	now := time.Date(2026, 12, 4, 10, 0, 0, 0, time.UTC)
	keys := newSecretsManagerKeys(nil, "", "", func() time.Time { return now })
	release := make(chan struct{})
	reads := 0
	var mu sync.Mutex
	keys.read = func(context.Context, string) ([]byte, error) {
		mu.Lock()
		reads++
		mu.Unlock()
		<-release
		return []byte("key"), nil
	}
	const arn = "arn:aws:secretsmanager:eu-west-1:111122223333:secret:yumdrake-jobs/x-AbCdEf"
	gone, cancel := context.WithCancel(context.Background())
	done := make(chan error, 1)
	go func() { _, err := keys.Key(gone, arn); done <- err }()
	time.Sleep(100 * time.Millisecond)
	cancel()
	if err := <-done; !errors.Is(err, context.Canceled) {
		t.Fatalf("the caller that gave up got %v", err)
	}
	close(release)
	time.Sleep(100 * time.Millisecond)
	if key, err := keys.Key(context.Background(), arn); err != nil || string(key) != "key" {
		t.Errorf("the next request: %q %v", key, err)
	}
}

type fakeSecretsAPI struct {
	region string
	calls  int
}

func (f *fakeSecretsAPI) GetSecretValue(_ context.Context, _ *secretsmanager.GetSecretValueInput, opts ...func(*secretsmanager.Options)) (*secretsmanager.GetSecretValueOutput, error) {
	f.calls++
	var o secretsmanager.Options
	for _, opt := range opts {
		opt(&o)
	}
	f.region = o.Region
	return &secretsmanager.GetSecretValueOutput{SecretString: aws.String("the-key")}, nil
}

// The key is read with Yumdrake's own identity, and only for a secret of the
// secrets account under the prefix, in the region its ARN names.
func TestAWebhookKeyIsReadOnlyFromTheSecretsAccountUnderThePrefix(t *testing.T) {
	client := &fakeSecretsAPI{}
	keys := newSecretsManagerKeys(client, "111122223333", "yumdrake-jobs/", time.Now)
	good := "arn:aws:secretsmanager:eu-west-1:111122223333:secret:yumdrake-jobs/hook-AbCdEf"
	if key, err := keys.Key(context.Background(), good); err != nil || string(key) != "the-key" || client.region != "eu-west-1" {
		t.Fatalf("key %q, err %v, region %q", key, err, client.region)
	}
	for _, bad := range []string{
		"arn:aws:secretsmanager:eu-west-1:999999999999:secret:yumdrake-jobs/hook-AbCdEf",
		"arn:aws:secretsmanager:eu-west-1:111122223333:secret:other/hook-AbCdEf",
	} {
		if _, err := keys.Key(context.Background(), bad); err == nil {
			t.Errorf("%s was read", bad)
		}
	}
	if client.calls != 1 {
		t.Errorf("AWS was called %d times; a secret outside the account or prefix is refused before any call", client.calls)
	}
}
