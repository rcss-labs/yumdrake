package lambdadeploy

import (
	"context"
	"errors"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"net/http/httptrace"
	"strings"
	"testing"
	"time"

	"github.com/aws/aws-sdk-go-v2/credentials"
	"github.com/aws/aws-sdk-go-v2/service/lambda"

	"github.com/rcss-labs/yumdrake/internal/awsx"
	"github.com/rcss-labs/yumdrake/internal/steps/resolve"
	"github.com/rcss-labs/yumdrake/internal/store"
)

// overTheWire sends the first call of one change through the real SDK client
// and every other call to the fake.
type overTheWire struct {
	*fakeLambda
	real resolve.LambdaAPI
	op   string
	used bool
	// every sends every call of op over the wire, not only the first; wire counts them.
	every bool
	wire  int
}

func (c *overTheWire) first(op string) bool {
	if c.op == op && (!c.used || c.every) {
		c.used = true
		c.wire++
		return true
	}
	return false
}

func (c *overTheWire) UpdateFunctionCode(ctx context.Context, in *lambda.UpdateFunctionCodeInput, opts ...func(*lambda.Options)) (*lambda.UpdateFunctionCodeOutput, error) {
	if c.first("lambda:UpdateFunctionCode") {
		return c.real.UpdateFunctionCode(ctx, in, opts...)
	}
	return c.fakeLambda.UpdateFunctionCode(ctx, in, opts...)
}

func (c *overTheWire) PublishVersion(ctx context.Context, in *lambda.PublishVersionInput, opts ...func(*lambda.Options)) (*lambda.PublishVersionOutput, error) {
	if c.first("lambda:PublishVersion") {
		return c.real.PublishVersion(ctx, in, opts...)
	}
	return c.fakeLambda.PublishVersion(ctx, in, opts...)
}

func (c *overTheWire) UpdateAlias(ctx context.Context, in *lambda.UpdateAliasInput, opts ...func(*lambda.Options)) (*lambda.UpdateAliasOutput, error) {
	if c.first("lambda:UpdateAlias") {
		return c.real.UpdateAlias(ctx, in, opts...)
	}
	return c.fakeLambda.UpdateAlias(ctx, in, opts...)
}

// realClient is the SDK's Lambda client pointed at endpoint, over httpClient when given.
func realClient(t *testing.T, endpoint string, httpClient awsHTTPClient) resolve.LambdaAPI {
	t.Helper()
	options := awsx.Options{EndpointURL: endpoint}
	cfg, err := awsx.Config(context.Background(), region, credentials.NewStaticCredentialsProvider("AKIATEST", "secret", ""), options)
	if err != nil {
		t.Fatal(err)
	}
	if httpClient != nil {
		cfg.HTTPClient = httpClient
	}
	return NewClients(cfg, options).Lambda
}

type awsHTTPClient interface {
	Do(*http.Request) (*http.Response, error)
}

// closedPort is an address nothing listens on: a dial there is refused.
func closedPort(t *testing.T) string {
	t.Helper()
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	address := listener.Addr().String()
	_ = listener.Close()
	return address
}

// cutAfterWriting is a server that reads the whole request and closes the
// connection without answering.
func cutAfterWriting(t *testing.T) string {
	t.Helper()
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = io.Copy(io.Discard, r.Body)
		if conn, _, err := w.(http.Hijacker).Hijack(); err == nil {
			_ = conn.Close()
		}
	}))
	t.Cleanup(server.Close)
	return server.URL
}

// connectedThenDialError reports a connection to the request's trace and then
// fails with an error that looks like a dial failure (a proxy's, say).
type connectedThenDialError struct{}

func (connectedThenDialError) Do(req *http.Request) (*http.Response, error) {
	if trace := httptrace.ContextClientTrace(req.Context()); trace != nil && trace.GotConn != nil {
		trace.GotConn(httptrace.GotConnInfo{})
	}
	return nil, &net.OpError{Op: "dial", Net: "tcp", Err: errors.New("refused by the proxy")}
}

var changes = []struct{ api, op string }{
	{"lambda:UpdateFunctionCode", OpUpdateCode},
	{"lambda:PublishVersion", OpPublishVersion},
	{"lambda:UpdateAlias", OpUpdateAlias},
}

// G3: a call that provably never left (refused at dial, or a TLS handshake that
// failed before any request byte was written) is asked again under the next key.
func TestAChangeThatWasNeverSentIsAskedAgainUnderTheNextKey(t *testing.T) {
	ways := map[string]func(t *testing.T) (string, awsHTTPClient){
		"dial refused": func(t *testing.T) (string, awsHTTPClient) { return "http://" + closedPort(t), nil },
		"tls handshake failed": func(t *testing.T) (string, awsHTTPClient) {
			server := httptest.NewTLSServer(http.NotFoundHandler()) // a certificate the client does not trust
			t.Cleanup(server.Close)
			return server.URL, nil
		},
	}
	for way, endpoint := range ways {
		for _, change := range changes {
			t.Run(way+"/"+change.api, func(t *testing.T) {
				f := newFixture(t)
				url, httpClient := endpoint(t)
				f.client = &overTheWire{fakeLambda: f.aws, real: realClient(t, url, httpClient), op: change.api}
				out := f.run()
				f.want(out, "succeeded")
				var states []string
				for _, op := range f.env.OpsSnapshot() {
					if op.Name == change.op {
						states = append(states, op.Key+"="+op.State)
					}
				}
				base := change.op + ":901"
				if len(states) != 2 || states[0] != base+"=failed" || states[1] != base+":t2=done" || f.aws.called(change.api) != 1 {
					t.Errorf("%s ops %v, calls to the fake %d", change.op, states, f.aws.called(change.api))
				}
			})
		}
	}
}

// G3: once the request may have been written, the outcome is not known and the
// change is not asked again.
func TestAChangeThatMayHaveBeenSentIsNotAskedAgain(t *testing.T) {
	ways := map[string]func(t *testing.T) (string, awsHTTPClient){
		"cut after writing":            func(t *testing.T) (string, awsHTTPClient) { return cutAfterWriting(t), nil },
		"connected, then a dial error": func(t *testing.T) (string, awsHTTPClient) { return "http://" + closedPort(t), connectedThenDialError{} },
	}
	for way, endpoint := range ways {
		for _, change := range changes {
			t.Run(way+"/"+change.api, func(t *testing.T) {
				f := newFixture(t)
				url, httpClient := endpoint(t)
				f.client = &overTheWire{fakeLambda: f.aws, real: realClient(t, url, httpClient), op: change.api}
				out := f.run()
				f.want(out, "unknown")
				f.noRawAWSText(out)
				last := f.env.OpsSnapshot()[len(f.env.OpsSnapshot())-1]
				if last.Name != change.op || last.State != "intended" || f.aws.called(change.api) != 0 {
					t.Errorf("last op %s=%s, calls to the fake %d", last.Name, last.State, f.aws.called(change.api))
				}
			})
		}
	}
}

// G3, takeover: an earlier attempt recorded its update as never sent; the
// takeover asks again under the next key instead of calling it refused.
func TestATakeoverAsksAgainAfterAnUpdateThatWasNeverSent(t *testing.T) {
	f := newFixture(t)
	f.env.PresetOps = []store.Op{{ID: 1, Seq: 1, Name: OpUpdateCode, Key: "update-code:901", State: "failed", At: t0,
		Result: []byte(`{"error":"yumdrake-not-sent: dial tcp: connection refused"}`)}}
	f.want(f.run(), "succeeded")
	if len(f.aws.updates) != 1 || !contains(f.env.DoKeys(), "update-code:901:t2") {
		t.Errorf("updates %d, keys %v", len(f.aws.updates), f.env.DoKeys())
	}
}

// H4: a call that keeps failing before it is sent is asked again only until
// the step's timeout, and then the leg ends failed.
func TestAChangeThatCanNeverBeSentEndsFailedAtTheTimeout(t *testing.T) {
	f := newFixture(t)
	f.timeout = 20 * time.Second
	wire := &overTheWire{fakeLambda: f.aws, real: realClient(t, "http://"+closedPort(t), nil), op: "lambda:UpdateFunctionCode", every: true}
	f.client = wire
	out := f.run()
	f.want(out, "failed")
	if !strings.Contains(out.FailureShort, "could not be sent for 20s") || wire.wire < 2 || wire.wire > 10 || len(f.aws.updates) != 0 {
		t.Errorf("%q, calls over the wire %d, updates %d", out.FailureShort, wire.wire, len(f.aws.updates))
	}
}
