package httprequest

import (
	"context"
	"crypto/tls"
	"crypto/x509"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/aws/aws-sdk-go-v2/aws"
	"github.com/aws/aws-sdk-go-v2/service/secretsmanager"

	"github.com/rcss-labs/yumdrake/internal/manifest"
	"github.com/rcss-labs/yumdrake/internal/queue"
	"github.com/rcss-labs/yumdrake/internal/runner/runnertest"
	"github.com/rcss-labs/yumdrake/internal/safenet"
	"github.com/rcss-labs/yumdrake/internal/store"
)

const (
	runID = 77
	legID = 902
)

// server is a test HTTP server that counts what reaches it.
type server struct {
	*httptest.Server
	hits atomic.Int64
	mu   sync.Mutex
	seen []seenRequest
}

type seenRequest struct {
	Method, Path, Query string
	Header              http.Header
	Body                string
	Close               bool
}

func newServer(t *testing.T, tlsServer bool, handler http.HandlerFunc) *server {
	t.Helper()
	s := &server{}
	wrapped := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, _ := io.ReadAll(r.Body)
		s.mu.Lock()
		s.seen = append(s.seen, seenRequest{r.Method, r.URL.Path, r.URL.RawQuery, r.Header.Clone(), string(body), r.Close})
		s.mu.Unlock()
		s.hits.Add(1)
		handler(w, r)
	})
	if tlsServer {
		s.Server = httptest.NewTLSServer(wrapped)
	} else {
		s.Server = httptest.NewServer(wrapped)
	}
	t.Cleanup(s.Close)
	return s
}

func (s *server) last() seenRequest {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.seen[len(s.seen)-1]
}

func answering(status int, body string) http.HandlerFunc {
	return func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(status)
		_, _ = io.WriteString(w, body)
	}
}

// fakeSecrets answers GetSecretValue from a map of ARN to value and counts reads.
type fakeSecrets struct {
	mu     sync.Mutex
	values map[string]string
	errs   map[string]error
	reads  map[string]int
}

func (f *fakeSecrets) GetSecretValue(_ context.Context, in *secretsmanager.GetSecretValueInput, _ ...func(*secretsmanager.Options)) (*secretsmanager.GetSecretValueOutput, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.reads == nil {
		f.reads = map[string]int{}
	}
	arn := aws.ToString(in.SecretId)
	f.reads[arn]++
	if err := f.errs[arn]; err != nil {
		return nil, err
	}
	value, ok := f.values[arn]
	if !ok {
		return &secretsmanager.GetSecretValueOutput{SecretBinary: []byte("x")}, nil
	}
	return &secretsmanager.GetSecretValueOutput{SecretString: aws.String(value)}, nil
}

type fixture struct {
	t       *testing.T
	env     *runnertest.Env
	plan    manifest.StepPlan
	timeout time.Duration
	network safenet.Network
	secrets *fakeSecrets
	masker  func(ctx context.Context, manifestJSON []byte) (func(string) string, error)
	tls     *tls.Config
	ctx     context.Context // nil means a context nobody cancels
}

// newFixture is a leg that posts to rawURL; loopback is allowed so the test
// servers can be reached.
func newFixture(t *testing.T, rawURL string) *fixture {
	t.Helper()
	return &fixture{
		t: t, env: &runnertest.Env{Attempt: 1}, secrets: &fakeSecrets{},
		network: safenet.Network{AllowLoopback: true},
		plan: manifest.StepPlan{Name: "status-page", Use: "http-request", Method: "POST", URL: rawURL,
			ExpectStatus: 200},
		timeout: 5 * time.Second,
	}
}

func (f *fixture) withTLSServer(s *server) {
	pool := x509.NewCertPool()
	pool.AddCert(s.Certificate())
	f.tls = &tls.Config{RootCAs: pool, MinVersion: tls.VersionTLS12}
}

func secretARN(name string) string {
	return "arn:aws:secretsmanager:eu-west-1:111122223333:secret:yumdrake-jobs/" + name + "-AbC123"
}

// secret pins a secret of the step and gives it a value.
func (f *fixture) secret(header, name, value string) {
	f.plan.Secrets = append(f.plan.Secrets, manifest.PlannedSecret{Env: header, Name: name, ARN: secretARN(name)})
	if f.secrets.values == nil {
		f.secrets.values = map[string]string{}
	}
	f.secrets.values[secretARN(name)] = value
}

func (f *fixture) task() queue.Claimed {
	raw, err := json.Marshal(manifest.Manifest{ID: "m1", RunID: runID, AWSAccount: "111122223333",
		Services: []manifest.Service{{Name: "orders", Steps: []manifest.StepPlan{f.plan}}}})
	if err != nil {
		f.t.Fatal(err)
	}
	return queue.Claimed{
		Leg:  store.Leg{ID: legID, RunID: runID, Kind: "step", Service: "orders", Attempt: f.env.Attempt},
		Run:  store.Run{ID: runID, AWSAccount: "111122223333", Manifest: raw},
		Step: &store.RunStep{Name: "status-page", Use: "http-request", Timeout: f.timeout},
	}
}

func (f *fixture) run() queue.Outcome {
	f.t.Helper()
	d := Deps{Network: f.network, Secrets: f.secrets, Masker: f.masker, tlsConfig: f.tls}
	ctx := f.ctx
	if ctx == nil {
		ctx = context.Background()
	}
	return New(d).Execute(ctx, f.env, f.task())
}

func (f *fixture) want(out queue.Outcome, state string) {
	f.t.Helper()
	if out.State != state {
		f.t.Fatalf("outcome = %q %q (%s), want %q\nlog:\n%s", out.State, out.FailureShort, out.FailureDetail, state, f.log())
	}
}

func (f *fixture) log() string {
	var b strings.Builder
	for _, l := range f.env.Lines() {
		b.WriteString(l.Level + ": " + l.Text + "\n")
	}
	return b.String()
}

// everything is all the text a person or a database could see of the leg.
func (f *fixture) everything(out queue.Outcome) string {
	var b strings.Builder
	b.WriteString(out.FailureShort + "\n" + out.FailureDetail + "\n" + string(out.Result) + "\n" + f.log())
	for k, v := range out.Outputs {
		b.WriteString(k + "=" + v + "\n")
	}
	for _, op := range f.env.OpsSnapshot() {
		b.WriteString(op.Name + op.Key + string(op.Intent) + string(op.Result) + "\n")
	}
	return b.String()
}

func TestARequestIsSentOnceAndAnAnswerAsExpectedSucceeds(t *testing.T) {
	s := newServer(t, false, answering(201, `{"ok":true,"id":7}`))
	f := newFixture(t, s.URL+"/api/maintenance?token=query-token")
	f.plan.Headers = map[string]string{"X-Source": "yumdrake-prod"}
	f.plan.Body = `{"state":"started"}`
	f.plan.ExpectStatus, f.plan.ExpectText = 201, `"ok":true`
	out := f.run()
	f.want(out, "succeeded")

	if got := s.hits.Load(); got != 1 {
		t.Fatalf("the server saw %d requests, want exactly 1", got)
	}
	seen := s.last()
	if seen.Method != "POST" || seen.Path != "/api/maintenance" || seen.Query != "token=query-token" {
		t.Errorf("request = %+v", seen)
	}
	if seen.Body != `{"state":"started"}` || seen.Header.Get("Content-Type") != "application/json" {
		t.Errorf("body %q, content type %q", seen.Body, seen.Header.Get("Content-Type"))
	}
	if seen.Header.Get("X-Source") != "yumdrake-prod" || seen.Header.Get("User-Agent") != "yumdrake-http-request" {
		t.Errorf("headers = %v", seen.Header)
	}
	if !seen.Close {
		t.Error("the connection was not marked to close: keep-alive must be off")
	}
	if out.Outputs["status"] != "201" || out.Outputs["result"] != `{"ok":true,"id":7}` {
		t.Errorf("outputs = %v", out.Outputs)
	}
	var res map[string]any
	if err := json.Unmarshal(out.Result, &res); err != nil || res["method"] != "POST" || res["url"] != s.URL+"/api/maintenance" || res["status_code"] != float64(201) || res["matched"] != true {
		t.Errorf("result = %s (%v)", out.Result, err)
	}
	if strings.Contains(f.everything(out), "query-token") {
		t.Errorf("the query of the URL reached the log, outcome or record:\n%s", f.everything(out))
	}
	ops := f.env.OpsSnapshot()
	if len(ops) != 1 || ops[0].Name != OpSend || ops[0].Key != "send:902" || ops[0].State != "done" {
		t.Fatalf("ops = %+v", ops)
	}
	var intent map[string]any
	if err := json.Unmarshal(ops[0].Intent, &intent); err != nil || intent["method"] != "POST" || intent["url"] != s.URL+"/api/maintenance" || intent["body_sha256"] == "" {
		t.Errorf("intent = %s (%v)", ops[0].Intent, err)
	}
	if !strings.Contains(f.log(), "POST "+s.URL+"/api/maintenance") {
		t.Errorf("the log does not show the request:\n%s", f.log())
	}
}

func TestARequestWithoutABodySendsNoContentTypeAndNoBytes(t *testing.T) {
	s := newServer(t, false, answering(200, "closed"))
	f := newFixture(t, s.URL+"/window")
	f.plan.Method = "DELETE"
	f.want(f.run(), "succeeded")
	seen := s.last()
	if seen.Method != "DELETE" || seen.Body != "" || seen.Header.Get("Content-Type") != "" {
		t.Errorf("request = %+v", seen)
	}
}

func TestAWrongStatusFailsTheLegAndIsNotAskedAgain(t *testing.T) {
	for _, status := range []int{503, 429} {
		s := newServer(t, false, answering(status, "try later"))
		f := newFixture(t, s.URL+"/api")
		f.plan.ExpectStatus = 201
		out := f.run()
		f.want(out, "failed")
		if want := fmt.Sprintf("%s/api answered %d, expected 201", s.URL, status); out.FailureShort != want {
			t.Errorf("short = %q, want %q", out.FailureShort, want)
		}
		if got := s.hits.Load(); got != 1 {
			t.Errorf("status %d: the server saw %d requests, want 1", status, got)
		}
	}
}

func TestARedirectIsTheAnswerAndIsNeverFollowed(t *testing.T) {
	elsewhere := newServer(t, false, answering(200, "other"))
	s := newServer(t, false, func(w http.ResponseWriter, r *http.Request) {
		http.Redirect(w, r, elsewhere.URL+"/landed", http.StatusTemporaryRedirect)
	})
	f := newFixture(t, s.URL+"/api")
	f.plan.Body = `{"a":1}`
	f.plan.Headers = map[string]string{"X-Source": "y"}
	out := f.run()
	f.want(out, "failed")
	if !strings.Contains(out.FailureShort, "answered 307, expected 200") {
		t.Errorf("short = %q", out.FailureShort)
	}
	if elsewhere.hits.Load() != 0 || s.hits.Load() != 1 {
		t.Errorf("second address saw %d requests, first %d: a redirect must not be followed", elsewhere.hits.Load(), s.hits.Load())
	}

	f = newFixture(t, s.URL+"/api")
	f.plan.ExpectStatus = 307
	f.want(f.run(), "succeeded")
	if elsewhere.hits.Load() != 0 {
		t.Error("a redirect that was expected was followed")
	}
}

func TestExpectedTextMissingFailsTheLegWithoutRepeatingTheRequest(t *testing.T) {
	s := newServer(t, false, answering(200, `{"ok":false}`))
	f := newFixture(t, s.URL)
	f.plan.ExpectText = `"ok":true`
	out := f.run()
	f.want(out, "failed")
	if !strings.Contains(out.FailureShort, "does not contain the expected text") || s.hits.Load() != 1 {
		t.Errorf("short = %q, hits = %d", out.FailureShort, s.hits.Load())
	}
}

func TestTheExpectedTextIsLookedForInTheFirstMiBOfTheAnswerOnly(t *testing.T) {
	s := newServer(t, false, func(w http.ResponseWriter, _ *http.Request) {
		_, _ = w.Write([]byte(strings.Repeat("a", 1<<20)))
		_, _ = w.Write([]byte("needle"))
	})
	f := newFixture(t, s.URL)
	f.plan.ExpectText = "needle"
	out := f.run()
	f.want(out, "failed")
	if !strings.Contains(out.FailureShort, "first 1 MiB") {
		t.Errorf("short = %q", out.FailureShort)
	}
}

func TestTheResultOutputIsTheFirst1024CharactersOfTheAnswer(t *testing.T) {
	s := newServer(t, false, answering(200, strings.Repeat("é", 3000)))
	f := newFixture(t, s.URL)
	out := f.run()
	f.want(out, "succeeded")
	if got := []rune(out.Outputs["result"]); len(got) != 1024 {
		t.Errorf("result has %d characters, want 1024", len(got))
	}
	if !strings.Contains(f.log(), "Answer: ") {
		t.Errorf("the log has no answer line:\n%s", f.log())
	}
}

func TestThePlanWithoutAUsableEntryFailsBeforeAnythingIsSent(t *testing.T) {
	s := newServer(t, false, answering(200, ""))
	for name, mutate := range map[string]func(*manifest.StepPlan){
		"no url":         func(p *manifest.StepPlan) { p.URL = "" },
		"unknown method": func(p *manifest.StepPlan) { p.Method = "GET" },
		"unreadable":     func(p *manifest.StepPlan) { p.Unreadable = true },
	} {
		f := newFixture(t, s.URL)
		mutate(&f.plan)
		f.want(f.run(), "failed")
		if s.hits.Load() != 0 {
			t.Errorf("%s: a request was sent", name)
		}
	}
}

func TestABodyThatIsNotJSONOnceFilledInIsNotSent(t *testing.T) {
	s := newServer(t, false, answering(200, ""))
	f := newFixture(t, s.URL)
	f.plan.Body = `{"a": "unclosed`
	out := f.run()
	f.want(out, "failed")
	if !strings.Contains(out.FailureShort, "body is not valid JSON") || s.hits.Load() != 0 {
		t.Errorf("short = %q, hits = %d", out.FailureShort, s.hits.Load())
	}
}

func TestACancelBeforeTheSendEndsTheLegCancelled(t *testing.T) {
	s := newServer(t, false, answering(200, ""))
	f := newFixture(t, s.URL)
	f.env.Cancel = true
	f.want(f.run(), "cancelled")
	if s.hits.Load() != 0 || len(f.env.OpsSnapshot()) != 0 {
		t.Error("a cancelled leg sent a request or recorded an operation")
	}
}

func TestABodyWithAnOutputFilledInIsSentAsOneJSONText(t *testing.T) {
	s := newServer(t, false, answering(200, ""))
	f := newFixture(t, s.URL)
	f.plan.Body = `{"bundle":"say \"hi\" \\ é😀","n":1}` // what the runner's fill made of a hostile output
	f.want(f.run(), "succeeded")
	if got := s.last().Body; got != f.plan.Body || !json.Valid([]byte(got)) {
		t.Errorf("the server got %q", got)
	}
}

func TestABodyWhoseOutputsWereNotFilledInIsNotSent(t *testing.T) {
	s := newServer(t, false, answering(200, ""))
	f := newFixture(t, s.URL)
	f.plan.Body = `{"bundle":"{steps.build.bundle}"}`
	f.plan.FillIn = []string{"body"}
	out := f.run()
	f.want(out, "failed")
	if s.hits.Load() != 0 || !strings.Contains(out.FailureShort, "outputs") {
		t.Errorf("short = %q, hits = %d", out.FailureShort, s.hits.Load())
	}
}
