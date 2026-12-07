package rdsaction

import (
	"context"
	"errors"
	"net/http"
	"sync"
	"time"

	awshttp "github.com/aws/aws-sdk-go-v2/aws/transport/http"
	"github.com/aws/smithy-go"
	smithyhttp "github.com/aws/smithy-go/transport/http"
)

const (
	account = "111111111111"
	region  = "eu-central-1"
)

var t0 = time.Date(2026, 3, 1, 12, 0, 0, 0, time.UTC)

// refusal is an HTTP answer with a status: 4xx is a definite refusal.
func refusal(status int, code string) error {
	return &awshttp.ResponseError{RequestID: "req-" + code, ResponseError: &smithyhttp.ResponseError{
		Response: &smithyhttp.Response{Response: &http.Response{StatusCode: status}},
		Err:      &smithy.GenericAPIError{Code: code, Message: "secret detail"},
	}}
}

var errDropped = errors.New("connection reset by peer")

// fakeClock is virtual time: Sleep moves it forward and runs onSleep, which
// the fixture uses to let the pretend databases settle.
type fakeClock struct {
	mu      sync.Mutex
	t       time.Time
	onSleep func()
}

func (c *fakeClock) Now() time.Time  { c.mu.Lock(); defer c.mu.Unlock(); return c.t }
func (c *fakeClock) Set(t time.Time) { c.mu.Lock(); c.t = t; c.mu.Unlock() }
func (c *fakeClock) Sleep(ctx context.Context, d time.Duration) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	c.mu.Lock()
	c.t = c.t.Add(d)
	hook := c.onSleep
	c.mu.Unlock()
	if hook != nil {
		hook()
	}
	return nil
}
