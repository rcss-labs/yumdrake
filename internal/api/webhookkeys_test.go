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
func TestAFailedKeyReadIsRememberedForTheSameMinuteAsASuccess(t *testing.T) {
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
	// After the minute it looks again, and a fixed secret works at once.
	now = now.Add(webhookKeyTTL + time.Second)
	fail = nil
	if key, err := keys.Key(context.Background(), arn); err != nil || string(key) != "key" || reads != 2 {
		t.Fatalf("after the minute: %q %v, reads %d", key, err, reads)
	}
}
