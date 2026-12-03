package awsx

import (
	"time"

	"github.com/aws/aws-sdk-go-v2/aws"
	"github.com/aws/aws-sdk-go-v2/aws/ratelimit"
	"github.com/aws/aws-sdk-go-v2/aws/retry"
)

// The retry settings of every AWS client Yumdrake builds. A deploy of many
// services makes hundreds of calls at once to the same account and region, so
// throttling is expected and must be waited out rather than failed on.
const (
	// retryMaxAttempts is how often one call is tried in all (the SDK default
	// is 3, which a burst of throttling exhausts in under a second).
	retryMaxAttempts = 10
	// defaultRetryMaxBackoff caps the wait between two attempts.
	defaultRetryMaxBackoff = 20 * time.Second
)

// retryMaxBackoff is a variable only so tests can shorten the waits.
var retryMaxBackoff = defaultRetryMaxBackoff

// withRetries sets the retryer on cfg: the SDK's standard retryer with more
// attempts, exponential backoff with full jitter, and no client-side retry
// quota.
//
// The SDK's default quota (a bucket of 500, 5 spent per throttle retry) is
// per client and drains when many goroutines are throttled together; calls
// then fail at once with "retry quota exceeded", which turns a burst into
// hard failures. The attempts cap and the jittered backoff already bound the
// load a retrying caller adds, so the quota is switched off. Adaptive mode was
// not chosen: its sending rate limiter is per client and learns slowly, so it
// would delay unrelated calls without making a shared-process burst any safer.
func withRetries(cfg aws.Config) aws.Config {
	maxBackoff := retryMaxBackoff
	cfg.RetryMaxAttempts = retryMaxAttempts
	cfg.Retryer = func() aws.Retryer {
		return retry.NewStandard(func(o *retry.StandardOptions) {
			o.MaxAttempts = retryMaxAttempts
			o.Backoff = retry.NewExponentialJitterBackoff(maxBackoff)
			o.RateLimiter = ratelimit.None
		})
	}
	return cfg
}
