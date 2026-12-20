package bedrock

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"

	"github.com/anthropics/anthropic-sdk-go/v2/option"
	"github.com/aws/aws-sdk-go-v2/aws"
	"github.com/aws/aws-sdk-go-v2/aws/protocol/eventstream"
	"github.com/rcss-labs/yumdrake/assistant/internal/provider"
)

const testRegion = "eu-central-1"

// Fixtures are P2's recorded Anthropic SSE streams, re-framed here as AWS event-stream "chunk" frames, which is
// how InvokeModelWithResponseStream delivers the same events.
const fixtureDir = "../anthropic/testdata"

func sseDataLines(t *testing.T, name string) [][]byte {
	t.Helper()
	raw, err := os.ReadFile(filepath.Join(fixtureDir, name)) //nolint:gosec // test fixture
	if err != nil {
		t.Fatal(err)
	}
	var out [][]byte
	for _, line := range strings.Split(string(raw), "\n") {
		if rest, ok := strings.CutPrefix(line, "data: "); ok {
			out = append(out, []byte(rest))
		}
	}
	return out
}

func eventStreamFrames(t *testing.T, name string) []byte {
	t.Helper()
	var buf bytes.Buffer
	enc := eventstream.NewEncoder()
	for _, data := range sseDataLines(t, name) {
		payload, err := json.Marshal(map[string]string{"bytes": base64.StdEncoding.EncodeToString(data)})
		if err != nil {
			t.Fatal(err)
		}
		msg := eventstream.Message{Payload: payload}
		msg.Headers.Set(":message-type", eventstream.StringValue("event"))
		msg.Headers.Set(":event-type", eventstream.StringValue("chunk"))
		msg.Headers.Set(":content-type", eventstream.StringValue("application/json"))
		if err := enc.Encode(&buf, msg); err != nil {
			t.Fatal(err)
		}
	}
	return buf.Bytes()
}

type server struct {
	*httptest.Server
	mu     sync.Mutex
	paths  []string
	auths  []string
	bodies [][]byte
}

// newServer answers call n with replies[n] (the last repeats): a fixture name, or "status:<code>:<body>".
func newServer(t *testing.T, replies ...string) *server {
	t.Helper()
	s := &server{}
	s.Server = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, _ := io.ReadAll(r.Body)
		s.mu.Lock()
		s.paths = append(s.paths, r.URL.EscapedPath())
		s.auths = append(s.auths, r.Header.Get("Authorization"))
		s.bodies = append(s.bodies, body)
		reply := replies[min(len(s.paths)-1, len(replies)-1)]
		s.mu.Unlock()
		if rest, ok := strings.CutPrefix(reply, "status:"); ok {
			code, msg, _ := strings.Cut(rest, ":")
			status := map[string]int{"400": 400, "403": 403, "429": 429, "500": 500}[code]
			if code == "429" {
				w.Header().Set("retry-after-ms", "1")
			}
			w.Header().Set("Content-Type", "application/json")
			w.WriteHeader(status)
			_, _ = io.WriteString(w, msg)
			return
		}
		w.Header().Set("Content-Type", "application/vnd.amazon.eventstream")
		_, _ = w.Write(eventStreamFrames(t, reply))
	}))
	t.Cleanup(s.Close)
	return s
}

func testConfig() aws.Config {
	return aws.Config{
		Region: testRegion,
		Credentials: aws.CredentialsProviderFunc(func(context.Context) (aws.Credentials, error) {
			return aws.Credentials{AccessKeyID: "test", SecretAccessKey: "test"}, nil
		}),
	}
}

func newTestProvider(t *testing.T, s *server, opts ...option.RequestOption) provider.Provider {
	t.Helper()
	p, err := newProvider(t.Context(), testRegion, testConfig(), append([]option.RequestOption{option.WithBaseURL(s.URL)}, opts...)...)
	if err != nil {
		t.Fatal(err)
	}
	return p
}

func request() provider.Request {
	return provider.Request{
		Model:     "anthropic.claude-haiku-5-5",
		System:    "system prompt",
		MaxOutput: 777,
		Tools: []provider.ToolDef{{Name: "get_run", Description: "reads a run",
			Schema: json.RawMessage(`{"type":"object","properties":{"run_id":{"type":"string"}},"required":["run_id"],"additionalProperties":false}`)}},
		Messages: []provider.Message{{Role: provider.RoleUser, Parts: []provider.Part{{Text: "hello"}}}},
	}
}

func run(t *testing.T, p provider.Provider, req provider.Request) ([]provider.Event, error) {
	t.Helper()
	s, err := p.Stream(t.Context(), req)
	if err != nil {
		return nil, err
	}
	defer func() { _ = s.Close() }()
	var events []provider.Event
	for {
		ev, err := s.Next()
		if errors.Is(err, io.EOF) {
			return events, nil
		}
		if err != nil {
			return events, err
		}
		events = append(events, ev)
	}
}

// The global inference profile is invoked by its id, on the configured region's endpoint.
func TestGlobalProfileIsInvoked(t *testing.T) {
	s := newServer(t, "text.sse")
	req := request()
	req.Model = "global.anthropic.claude-haiku-5-5"
	if _, err := run(t, newTestProvider(t, s), req); err != nil {
		t.Fatal(err)
	}
	if got := s.paths[0]; got != "/model/global.anthropic.claude-haiku-5-5/invoke-with-response-stream" {
		t.Errorf("path = %s", got)
	}
}

func TestRefusedIDMakesNoRequest(t *testing.T) {
	s := newServer(t, "text.sse")
	for _, id := range []string{"us.anthropic.claude-sonnet-5-5", "arn:aws:bedrock:eu-central-1::foundation-model/anthropic.x", ""} {
		req := request()
		req.Model = id
		if _, err := newTestProvider(t, s).Stream(t.Context(), req); err == nil {
			t.Errorf("Stream with model %q: want an error", id)
		}
	}
	if len(s.paths) != 0 {
		t.Errorf("requests made for refused ids: %v", s.paths)
	}
}

type recordingTransport struct {
	mu    sync.Mutex
	hosts []string
}

func (r *recordingTransport) RoundTrip(req *http.Request) (*http.Response, error) {
	r.mu.Lock()
	r.hosts = append(r.hosts, req.URL.Host)
	r.mu.Unlock()
	return &http.Response{StatusCode: 500, Header: http.Header{}, Body: io.NopCloser(strings.NewReader("{}")), Request: req}, nil
}

func TestOnlyTheConfiguredRegionIsCalled(t *testing.T) {
	// A stray endpoint override in the environment must not redirect the call to another host.
	t.Setenv("ANTHROPIC_BEDROCK_BASE_URL", "https://example.invalid")
	rec := &recordingTransport{}
	cfg := testConfig()
	cfg.HTTPClient = &http.Client{Transport: rec}
	p, err := New(t.Context(), testRegion, cfg)
	if err != nil {
		t.Fatal(err)
	}
	_, _ = run(t, p, request())
	if len(rec.hosts) == 0 {
		t.Fatal("no request reached the AWS config's HTTP client")
	}
	for _, host := range rec.hosts {
		if host != "bedrock-runtime."+testRegion+".amazonaws.com" {
			t.Errorf("call to host %q, want only the %s runtime endpoint", host, testRegion)
		}
	}
}

func TestNewNeedsARegion(t *testing.T) {
	if _, err := New(t.Context(), "", testConfig()); err == nil {
		t.Error("New with an empty region: want an error")
	}
}

func TestRequestShape(t *testing.T) {
	s := newServer(t, "text.sse")
	if _, err := run(t, newTestProvider(t, s), request()); err != nil {
		t.Fatal(err)
	}
	if got := s.paths[0]; got != "/model/anthropic.claude-haiku-5-5/invoke-with-response-stream" {
		t.Errorf("path = %s", got)
	}
	if !strings.HasPrefix(s.auths[0], "AWS4-HMAC-SHA256 ") {
		t.Errorf("request is not SigV4 signed: %q", s.auths[0])
	}
	var body map[string]any
	if err := json.Unmarshal(s.bodies[0], &body); err != nil {
		t.Fatal(err)
	}
	for _, key := range []string{"model", "stream", "temperature", "top_p", "top_k", "tool_choice", "thinking"} {
		if _, ok := body[key]; ok {
			t.Errorf("body carries %q", key)
		}
	}
	if body["max_tokens"] != float64(777) || body["anthropic_version"] == nil {
		t.Errorf("max_tokens/anthropic_version = %v/%v", body["max_tokens"], body["anthropic_version"])
	}
}

// Tools are not marked strict: Bedrock refuses more than 20 strict tools in one request ("Too many strict tools
// (22)") and strict schemas reject number and length limits. The agent loop validates every call against the full
// schema and hands a bad call back to the model, so strict mode guaranteed nothing the loop needs.
func TestToolsAreNotMarkedStrict(t *testing.T) {
	s := newServer(t, "text.sse")
	if _, err := run(t, newTestProvider(t, s), request()); err != nil {
		t.Fatal(err)
	}
	var body struct {
		Tools []map[string]any `json:"tools"`
	}
	if err := json.Unmarshal(s.bodies[0], &body); err != nil || len(body.Tools) != 1 {
		t.Fatalf("tools = %v (%v)", body.Tools, err)
	}
	if strict, present := body.Tools[0]["strict"]; present && strict != false {
		t.Errorf("tool strict = %v, want it left out", strict)
	}
}

func collect(events []provider.Event, kind provider.EventKind) []provider.Event {
	var out []provider.Event
	for _, ev := range events {
		if ev.Kind == kind {
			out = append(out, ev)
		}
	}
	return out
}

func TestTextToolUsageRefusalError(t *testing.T) {
	t.Run("text and usage", func(t *testing.T) {
		events, err := run(t, newTestProvider(t, newServer(t, "text.sse")), request())
		if err != nil {
			t.Fatal(err)
		}
		var text string
		for _, ev := range collect(events, provider.EventTextDelta) {
			text += ev.Text
		}
		if text != "Hello, world" {
			t.Errorf("text = %q", text)
		}
		if last := events[len(events)-1]; last.Kind != provider.EventStop || last.StopReason != provider.StopEnd {
			t.Errorf("last = %+v", last)
		}
		if u := collect(events, provider.EventUsage); len(u) != 1 || u[0].Usage != (provider.Usage{In: 12, Out: 7}) {
			t.Errorf("usage = %+v", u)
		}
	})
	t.Run("two tool calls", func(t *testing.T) {
		events, err := run(t, newTestProvider(t, newServer(t, "tools.sse")), request())
		if err != nil {
			t.Fatal(err)
		}
		calls := collect(events, provider.EventToolCall)
		if len(calls) != 2 || calls[0].ToolCall.ID != "toolu_a" || calls[1].ToolCall.Name != "get_run_log" {
			t.Fatalf("calls = %+v", calls)
		}
		if last := events[len(events)-1]; last.StopReason != provider.StopToolUse {
			t.Errorf("stop = %v", last.StopReason)
		}
	})
	t.Run("usage includes cached input", func(t *testing.T) {
		events, err := run(t, newTestProvider(t, newServer(t, "usage.sse")), request())
		if err != nil {
			t.Fatal(err)
		}
		if u := collect(events, provider.EventUsage); len(u) != 1 || u[0].Usage != (provider.Usage{In: 3210, Out: 50}) {
			t.Errorf("usage = %+v", u)
		}
	})
	t.Run("refusal", func(t *testing.T) {
		events, err := run(t, newTestProvider(t, newServer(t, "refusal.sse")), request())
		if err != nil {
			t.Fatal(err)
		}
		if last := events[len(events)-1]; last.StopReason != provider.StopRefusal {
			t.Errorf("last = %+v", last)
		}
	})
	t.Run("429 is retryable", func(t *testing.T) {
		_, err := run(t, newTestProvider(t, newServer(t, "status:429:{}"), option.WithMaxRetries(0)), request())
		var perr *provider.Error
		if !errors.As(err, &perr) || perr.Status != 429 || !perr.Retryable || perr.Provider != Name {
			t.Fatalf("err = %#v", err)
		}
	})
	t.Run("error has no body", func(t *testing.T) {
		s := newServer(t, `status:403:{"message":"User arn:aws:iam::123456789012:user/x is not authorized sk-leak"}`)
		_, err := run(t, newTestProvider(t, s), request())
		var perr *provider.Error
		if !errors.As(err, &perr) || perr.Status != 403 || perr.Retryable {
			t.Fatalf("err = %#v", err)
		}
		for e := error(perr); e != nil; e = errors.Unwrap(e) {
			if strings.Contains(e.Error(), "sk-leak") || strings.Contains(e.Error(), "123456789012") {
				t.Errorf("error leaks the body: %v", e)
			}
		}
		if !strings.Contains(perr.Detail, "is not authorized") || strings.Contains(perr.Detail, "sk-leak") {
			t.Errorf("Detail = %q, want the reason without the secret", perr.Detail)
		}
	})
	t.Run("exception frame mid-stream", func(t *testing.T) {
		var buf bytes.Buffer
		msg := eventstream.Message{Payload: []byte(`{"message":"throttled sk-leak"}`)}
		msg.Headers.Set(":message-type", eventstream.StringValue("exception"))
		msg.Headers.Set(":exception-type", eventstream.StringValue("throttlingException"))
		_ = eventstream.NewEncoder().Encode(&buf, msg)
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
			w.Header().Set("Content-Type", "application/vnd.amazon.eventstream")
			_, _ = w.Write(append(eventStreamFrames(t, "midstream.sse"), buf.Bytes()...))
		}))
		defer srv.Close()
		p, err := newProvider(t.Context(), testRegion, testConfig(), option.WithBaseURL(srv.URL))
		if err != nil {
			t.Fatal(err)
		}
		_, err = run(t, p, request())
		var perr *provider.Error
		if !errors.As(err, &perr) || perr.Provider != Name {
			t.Fatalf("err = %#v, want *provider.Error for bedrock", err)
		}
		if strings.Contains(err.Error(), "sk-leak") {
			t.Errorf("error leaks the frame: %v", err)
		}
	})
}

func TestNoStaticCredentialsInThePackage(t *testing.T) {
	files, err := filepath.Glob("*.go")
	if err != nil {
		t.Fatal(err)
	}
	banned := []string{"StaticCredentialsProvider", "WithCredentialsProvider", "AccessKeyID", "SecretAccessKey", "WithAccessKey"}
	for _, f := range files {
		if strings.HasSuffix(f, "_test.go") {
			continue
		}
		src, err := os.ReadFile(f) //nolint:gosec // own source
		if err != nil {
			t.Fatal(err)
		}
		for _, word := range banned {
			if strings.Contains(string(src), word) {
				t.Errorf("%s names %s", f, word)
			}
		}
	}
}
