package lambdainvoke

import (
	"context"
	"errors"
	"io"
	"net/http"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/aws/aws-sdk-go-v2/aws"
	awshttp "github.com/aws/aws-sdk-go-v2/aws/transport/http"
	"github.com/aws/aws-sdk-go-v2/credentials"
	"github.com/aws/aws-sdk-go-v2/service/lambda"

	"github.com/rcss-labs/yumdrake/internal/awsx"
	"github.com/rcss-labs/yumdrake/internal/spec"
)

// countingTransport counts the requests that reach the wire.
type countingTransport struct {
	requests atomic.Int32
	respond  func(*http.Request) (*http.Response, error)
}

func (c *countingTransport) Do(req *http.Request) (*http.Response, error) {
	c.requests.Add(1)
	if req.Body != nil {
		_, _ = io.Copy(io.Discard, req.Body) // the request was written
	}
	return c.respond(req)
}

// realConfig is the configuration the runner builds: the standard retryer with 10 attempts.
func realConfig(t *testing.T, transport aws.HTTPClient) aws.Config {
	t.Helper()
	cfg, err := awsx.Config(context.Background(), "eu-west-1", credentials.NewStaticCredentialsProvider("AKIATEST", "secret", ""), awsx.Options{})
	if err != nil {
		t.Fatal(err)
	}
	cfg.HTTPClient = transport
	return cfg
}

func TestTheSDKNeverResendsAnInvokeThatMayHaveRun(t *testing.T) {
	cases := map[string]func(*http.Request) (*http.Response, error){
		"the connection drops after the request was written": func(*http.Request) (*http.Response, error) {
			return nil, errors.New("read: connection reset by peer")
		},
		"the answer is a 500": func(req *http.Request) (*http.Response, error) {
			return &http.Response{StatusCode: 500, Header: http.Header{"X-Amzn-Errortype": {"ServiceException"}}, Body: io.NopCloser(strings.NewReader(`{"Message":"x"}`)), Request: req}, nil
		},
	}
	for name, respond := range cases {
		t.Run(name, func(t *testing.T) {
			transport := &countingTransport{respond: respond}
			clients := NewClients(realConfig(t, transport), awsx.Options{})
			ctx, cancel := context.WithTimeout(context.Background(), 4*time.Second) // a retrying client would still be sending
			defer cancel()
			_, err := clients.Lambda.Invoke(ctx, &lambda.InvokeInput{FunctionName: aws.String("f"), Payload: []byte("{}")})
			if err == nil {
				t.Fatal("the call should fail")
			}
			if got := transport.requests.Load(); got != 1 {
				t.Fatalf("the function was asked to run %d times, want exactly 1", got)
			}
		})
	}
}

func TestTheHTTPClientOfACallOutlastsTheLongestStepTimeout(t *testing.T) {
	for name, cfg := range map[string]aws.Config{
		"no client set":      {},
		"a buildable client": {HTTPClient: awshttp.NewBuildableClient().WithTimeout(10 * time.Second)},
	} {
		t.Run(name, func(t *testing.T) {
			client, ok := invokeHTTPClient(cfg).(*awshttp.BuildableClient)
			if !ok {
				t.Fatalf("the client is %T", invokeHTTPClient(cfg))
			}
			if client.GetTimeout() <= spec.MaxInvokeTimeout {
				t.Fatalf("the client cuts a call at %s, which is not after the step's longest timeout %s", client.GetTimeout(), spec.MaxInvokeTimeout)
			}
		})
	}
}
