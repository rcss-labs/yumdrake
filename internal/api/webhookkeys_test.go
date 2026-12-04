package api

import (
	"context"
	"errors"
	"testing"
	"time"
)

// Anyone may post to a webhook trigger's id without a signature, and the key is
// read before the signature is checked: a secret that cannot be read must not
// become one call to AWS per request.
func TestAFailedKeyReadIsRememberedBrieflyAndReadAgainAfterwards(t *testing.T) {
	now := time.Date(2026, 12, 4, 10, 0, 0, 0, time.UTC)
	reads := 0
	var fail error
	fail = errors.New("AccessDeniedException")
	keys := newSecretsManagerKeys(nil, func() time.Time { return now })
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
	keys := newSecretsManagerKeys(nil, func() time.Time { return now })
	keys.read = func(ctx context.Context, _ string) ([]byte, error) {
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		return []byte("key"), nil
	}
	const arn = "arn:aws:secretsmanager:eu-west-1:111122223333:secret:yumdrake-jobs/x-AbCdEf"
	gone, cancel := context.WithCancel(context.Background())
	cancel()
	if key, err := keys.Key(gone, arn); err != nil || string(key) != "key" {
		t.Fatalf("a request that hung up still reads the key with its own context: %q %v", key, err)
	}
	// A read that does end in a cancellation or a deadline is not remembered either.
	for _, cause := range []error{context.Canceled, context.DeadlineExceeded} {
		fresh := newSecretsManagerKeys(nil, func() time.Time { return now })
		reads := 0
		fresh.read = func(context.Context, string) ([]byte, error) {
			reads++
			if reads == 1 {
				return nil, cause
			}
			return []byte("key"), nil
		}
		if _, err := fresh.Key(context.Background(), arn); err == nil {
			t.Fatalf("%v: the first read failed", cause)
		}
		if key, err := fresh.Key(context.Background(), arn); err != nil || string(key) != "key" {
			t.Errorf("%v was remembered: %q %v", cause, key, err)
		}
	}
}
