// Package httprequest is the "http-request" step: send one HTTP request to
// another system and check the answer.
//
// The request is the one change a leg makes, and it goes through Env.Do once,
// as operation "send" with the key send:<leg id>. Nothing ever sends it a
// second time: not a restart, a takeover, a lost lease, nor Check again.
//
//   - A request that was never written to a connection (the address is refused,
//     the name does not exist, the connection or the TLS handshake failed) fails
//     the leg: the other system cannot have seen it.
//   - A request that was written and got no complete answer (a timeout, a reset,
//     a runner that stopped, a result that could not be recorded) may have been
//     received. The leg ends unknown, and so does any later attempt that finds
//     the request intended and unrecorded.
//   - An answer is recorded with the operation, already masked with every secret
//     of the run, and judged: its status, and the text it holds. A later attempt
//     judges that record instead of sending again. A 429 or a 503 is an answer,
//     not a reason to send again.
//
// A redirect is the answer and is never followed, so the body and the secret
// headers never travel to a second address. No proxy, no cookies, no kept
// connections, TLS 1.2 or later. The connection goes to an address safenet
// checked (and checks again), private addresses only when the operator allows
// them (YUMDRAKE_HTTP_REQUEST_ALLOW).
//
// Secret values are read once per leg, with the runner's own identity, only to
// be sent and to be masked. They are never logged, recorded or put in an error.
// Log lines and outcomes show the URL without its query; Go's own error text,
// which quotes the full URL, is never copied.
//
// IAM action called: secretsmanager:GetSecretValue (job secrets, as run-code).
package httprequest

import (
	"bytes"
	"context"
	"crypto/sha256"
	"crypto/tls"
	"crypto/x509"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptrace"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/rcss-labs/yumdrake/internal/manifest"
	"github.com/rcss-labs/yumdrake/internal/queue"
	"github.com/rcss-labs/yumdrake/internal/runner"
	"github.com/rcss-labs/yumdrake/internal/safenet"
	"github.com/rcss-labs/yumdrake/internal/spec"
	"github.com/rcss-labs/yumdrake/internal/steps/resolve"
	"github.com/rcss-labs/yumdrake/internal/steps/runcode"
	"github.com/rcss-labs/yumdrake/internal/store"
)

// OpSend is the name of the one operation of the step.
const OpSend = "send"

const (
	// storedAnswerChars bounds the (masked) answer kept with the operation.
	storedAnswerChars = 4096
	// shownAnswerChars is how much of the answer the log shows.
	shownAnswerChars = 2000
	// resultOutputChars is how much of the answer the output "result" holds.
	resultOutputChars = 1024
	// shownDetailChars bounds the answer quoted in a failure's detail.
	shownDetailChars = 300
)

// Clock tells the time; tests may replace it.
type Clock interface{ Now() time.Time }

type realClock struct{}

func (realClock) Now() time.Time { return time.Now() }

// Deps are what the executor needs from the outside.
type Deps struct {
	// Network holds the address rules; private addresses are always refused
	// except those Network.PrivateAllow lets in (the operator's
	// YUMDRAKE_HTTP_REQUEST_ALLOW). Only tests set AllowLoopback and Lookup.
	Network safenet.Network
	// Secrets reads the value of a job secret by its pinned ARN, with the
	// identity of the account the ARN is in (runcode.NewAccountSecrets).
	Secrets runcode.SecretsAPI
	// Masker returns, for the manifest of the run, the function that masks the
	// values of every secret the run's steps read; nil when the run has none. An
	// error means the secrets could not be read: the answer is then not kept.
	// A nil Masker means only the step's own secrets are masked.
	Masker func(ctx context.Context, manifestJSON []byte) (func(string) string, error)
	Clock  Clock // nil means real time

	// RootCAs are the certificate authorities the request trusts; nil means the
	// runner image's own store (a private CA is baked into the image). Only tests
	// set it: there is no way to set it from configuration.
	RootCAs *x509.CertPool
}

// Result is the leg's result.
type Result struct {
	Method     string `json:"method"`
	URL        string `json:"url"` // without query and fragment
	StatusCode int    `json:"status_code"`
	Matched    bool   `json:"matched"`
}

// record is what the operation keeps of the answer, enough to judge it again.
// Answer is already masked.
type record struct {
	StatusCode int    `json:"status_code"`
	Matched    bool   `json:"matched"` // the answer held expect_text when it came
	Searched   bool   `json:"searched_part,omitempty"`
	Answer     string `json:"answer"`
	AnswerCut  int    `json:"answer_cut,omitempty"` // characters left out of Answer
	// Withheld says the answer was not kept because the run's secrets could not be
	// read to mask it.
	Withheld bool `json:"withheld,omitempty"`
}

type executor struct{ d Deps }

// New returns the "http-request" executor.
func New(d Deps) runner.Executor {
	if d.Clock == nil {
		d.Clock = realClock{}
	}
	// Private networks only by the operator's PrivateAllow, whatever the caller set.
	d.Network.RefusePrivate = true
	return &executor{d: d}
}

type leg struct {
	x       *executor
	ctx     context.Context
	env     runner.Env
	task    queue.Claimed
	plan    manifest.StepPlan
	timeout time.Duration
	target  string // the URL without query and fragment

	// Set by prepare, before anything is sent.
	secretHeaders map[string]string // header name to secret value
	mask          func(string) string
	withheld      bool // the run's secrets could not be read, so the answer is not kept
}

// Execute runs the step for one service.
func (x *executor) Execute(ctx context.Context, env runner.Env, task queue.Claimed) queue.Outcome {
	l := &leg{x: x, ctx: ctx, env: env, task: task}
	if task.Step != nil {
		l.timeout = spec.Step{Timeout: task.Step.Timeout}.EffectiveHTTPRequestTimeout()
	}
	if !l.readPlan() || l.plan.Unreadable || l.plan.URL == "" || !validMethod(l.plan.Method) {
		env.Log("error", "The run's plan has no usable entry for this step.")
		return fail("the run's plan has no usable entry for this step", "")
	}
	l.target = spec.ShownURL(l.plan.URL)
	if len(l.plan.FillIn) > 0 {
		env.Log("error", "The outputs of earlier steps were not filled into the body; nothing was sent.")
		return fail("the outputs of earlier steps were not filled into the body: nothing was sent", "")
	}
	if l.plan.Body != "" && !json.Valid([]byte(l.plan.Body)) {
		env.Log("error", "The body is not valid JSON; nothing was sent.")
		return fail("the body is not valid JSON once the placeholders are filled in: nothing was sent", "")
	}
	ops, err := env.Ops(ctx)
	if err != nil {
		env.Log("error", "The leg's earlier operations could not be read.")
		return queue.Outcome{State: "unknown", FailureShort: "could not read the leg's earlier operations", FailureDetail: resolve.ErrorDetail("reading operations", err)}
	}
	if len(ops) == 0 && env.CancelRequested(ctx) {
		env.Log("warn", "Cancelled before the request was sent.")
		return queue.Outcome{State: "cancelled", FailureShort: "cancelled before the request was sent"}
	}
	if !hasOp(ops, sendKey(task.Leg.ID)) {
		if out := l.prepare(); out != nil {
			return *out
		}
	}
	rec, out := l.send()
	if out != nil {
		return *out
	}
	return l.judge(rec)
}

func sendKey(legID int64) string { return OpSend + ":" + strconv.FormatInt(legID, 10) }

// hasOp says whether an earlier attempt already intended the send: then Do
// answers from the record and nothing, not even a secret, is needed.
func hasOp(ops []store.Op, key string) bool {
	for _, op := range ops {
		if op.Key == key {
			return true
		}
	}
	return false
}

func (l *leg) readPlan() bool {
	if l.task.Step == nil {
		return false
	}
	var m manifest.Manifest
	if json.Unmarshal(l.task.Run.Manifest, &m) != nil {
		return false
	}
	for _, service := range m.Services {
		if service.Name != l.task.Leg.Service {
			continue
		}
		for _, step := range service.Steps {
			if step.Name == l.task.Step.Name {
				l.plan = step
				return true
			}
		}
	}
	return false
}

func validMethod(method string) bool {
	for _, allowed := range spec.HTTPRequestMethods() {
		if method == allowed {
			return true
		}
	}
	return false
}

func fail(short, detail string) queue.Outcome {
	return queue.Outcome{State: "failed", FailureShort: short, FailureDetail: detail}
}

func failed(short, detail string) *queue.Outcome {
	out := fail(short, detail)
	return &out
}

func unknown(short, detail string) *queue.Outcome {
	return &queue.Outcome{State: "unknown", FailureShort: short, FailureDetail: detail}
}

// send makes the request through Env.Do and returns the answer it recorded.
func (l *leg) send() (record, *queue.Outcome) {
	sum := sha256.Sum256([]byte(l.plan.Body))
	names := make([]string, 0, len(l.plan.Headers)+len(l.plan.Secrets))
	for name := range l.plan.Headers {
		names = append(names, name)
	}
	for _, secret := range l.plan.Secrets {
		names = append(names, secret.Env)
	}
	sort.Strings(names)
	intent := map[string]any{"method": l.plan.Method, "url": l.target, "body_sha256": hex.EncodeToString(sum[:]), "headers": names}
	key := sendKey(l.task.Leg.ID)

	var rec record
	var ran bool
	var refusal *notSent
	op, err := l.env.Do(l.ctx, OpSend, key, intent, func() (any, error) {
		ran = true
		var sendErr error
		rec, sendErr = l.roundTrip()
		if sendErr == nil {
			return rec, nil
		}
		if errors.As(sendErr, &refusal) {
			return nil, sendErr // a plain error: the operation is recorded failed
		}
		// Written, or not known not to be: the other side may have it. Go's own
		// error text quotes the full URL, so it is not carried on.
		return nil, fmt.Errorf("%w: no answer", runner.ErrMaybeApplied)
	})
	switch {
	case err == nil:
		if !ran { // an earlier attempt's answer
			if json.Unmarshal(op.Result, &rec) != nil {
				return rec, unknown("the answer an earlier attempt recorded cannot be read", "")
			}
			l.env.Log("info", "Using the answer an earlier attempt recorded; the request is not sent again.")
		}
		return rec, nil
	case errors.Is(err, runner.ErrPreviouslyFailed):
		l.env.Log("error", "An earlier attempt could not send the request, and it is not tried again.")
		return rec, failed("an earlier attempt could not send the request, so it was not tried again", "")
	case errors.Is(err, runner.ErrAmbiguous):
		l.env.Log("error", "An earlier attempt sent the request and its answer was not recorded; it is not sent again.")
		return rec, unknown("an earlier attempt sent the request and its answer was not recorded: it may have been received, so it was not sent again", "")
	case refusal != nil && err == error(refusal): //nolint:errorlint // identity on purpose: a wrapped error means Do did not record the failure
		// Do returns the function's own error, unwrapped, only when it recorded the
		// operation as failed. When the leg's context ended at the same moment, Do
		// leaves the operation intended (the next attempt says unknown), so this
		// attempt must not claim "failed" either: it falls through to unknown.
		l.env.Log("error", refusal.reason+".")
		return rec, failed(refusal.reason, "")
	case !ran:
		// Nothing was sent, yet this is unknown, not failed: Do may have stored the
		// intent before the error came back (a database timeout after the commit), in
		// which case the next attempt finds it intended and says unknown, and a
		// failed leg here would contradict it and release the run.
		l.env.Log("error", "The request could not be recorded; it was not sent.")
		return rec, unknown("could not record the request", "recording the request failed: "+err.Error())
	case refusal != nil:
		// The connection failed before anything was written, but Do did not record
		// the operation as failed because the leg was stopped at the same moment.
		l.env.Log("error", "The leg was stopped while connecting; the request was most likely not sent, and it is not sent again.")
		return rec, unknown(fmt.Sprintf("the leg was stopped while connecting to %s: the request was most likely not sent, but it is not recorded as failed, so it was not sent again", l.target), "")
	default:
		l.env.Log("error", "No answer came; the request may have been received, so it is not sent again.")
		return rec, unknown(fmt.Sprintf("no answer from %s: the request may have been received, so it was not sent again", l.target), "")
	}
}

// roundTrip writes the request and reads the answer.
func (l *leg) roundTrip() (record, error) {
	l.env.Log("info", l.plan.Method+" "+l.target)
	callCtx, cancel := context.WithTimeout(l.ctx, l.timeout)
	defer cancel()

	var body io.Reader
	if l.plan.Body != "" {
		body = bytes.NewReader([]byte(l.plan.Body))
	}
	// written is set when the request line and headers are handed to the
	// connection; before that, nothing of the request has left this process.
	var written bool
	trace := &httptrace.ClientTrace{WroteHeaders: func() { written = true }}
	req, err := http.NewRequestWithContext(httptrace.WithClientTrace(callCtx, trace), l.plan.Method, l.plan.URL, body)
	if err != nil {
		return record{}, &notSent{"the request cannot be built for " + l.target}
	}
	req.GetBody = nil // the body is never replayed
	for name, value := range l.plan.Headers {
		req.Header.Set(name, value)
	}
	for name, value := range l.secretHeaders {
		req.Header.Set(name, value)
	}
	if l.plan.Body != "" {
		req.Header.Set("Content-Type", "application/json")
	}
	req.Header.Set("User-Agent", spec.HTTPRequestUserAgent)

	resp, err := l.client().Do(req)
	if err != nil {
		if !written {
			return record{}, &notSent{couldNotReach(l.target, err)}
		}
		return record{}, err
	}
	defer func() { _ = resp.Body.Close() }()
	answer, err := io.ReadAll(io.LimitReader(resp.Body, spec.MaxHTTPRequestAnswerBytes+1))
	if err != nil {
		return record{}, err
	}
	return l.recordOf(resp.StatusCode, answer), nil
}

// client is the HTTP client of one request: no proxy, no cookies, no kept
// connections, no redirects.
func (l *leg) client() *http.Client {
	tlsConfig := &tls.Config{MinVersion: tls.VersionTLS12, RootCAs: l.x.d.RootCAs}
	return &http.Client{
		Transport: &http.Transport{
			Proxy:                  nil, // never the environment's proxy
			DialContext:            l.x.d.Network.DialContext,
			TLSClientConfig:        tlsConfig,
			DisableKeepAlives:      true,
			ForceAttemptHTTP2:      false,
			TLSNextProto:           map[string]func(string, *tls.Conn) http.RoundTripper{},
			TLSHandshakeTimeout:    l.timeout,
			ResponseHeaderTimeout:  l.timeout,
			MaxResponseHeaderBytes: 64 << 10,
		},
		// A redirect is the answer: it is not followed.
		CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse },
	}
}

// recordOf keeps the parts of an answer that judge needs.
func (l *leg) recordOf(status int, raw []byte) record {
	answer := strings.ToValidUTF8(string(raw), "")
	searched := answer
	if len(searched) > spec.MaxHTTPRequestAnswerBytes {
		searched = searched[:spec.MaxHTTPRequestAnswerBytes]
	}
	rec := record{StatusCode: status, Searched: searched != answer}
	rec.Matched = l.plan.ExpectText == "" || strings.Contains(searched, l.plan.ExpectText)
	// Masked before it is kept, over the whole text so that a value on the cut is
	// not left half unmasked; the control characters go first so that none can
	// split a value.
	if l.withheld {
		rec.Withheld = true
		return rec
	}
	text := cleaned(answer)
	if l.mask != nil {
		text = l.mask(text)
	}
	rec.Answer, rec.AnswerCut = cut(text, storedAnswerChars)
	return rec
}

// cleaned takes the control characters other than line breaks and tabs out of
// text, which a database cannot keep and a log should not show.
func cleaned(text string) string {
	return strings.Map(func(r rune) rune {
		if r == '\n' || r == '\t' || r == '\r' || r >= 0x20 && r != 0x7f {
			return r
		}
		return -1
	}, text)
}

// cut returns the first max characters of text and how many were left out.
func cut(text string, max int) (string, int) {
	runes := []rune(text)
	if len(runes) <= max {
		return text, 0
	}
	return string(runes[:max]), len(runes) - max
}

// judge logs the answer and decides the outcome.
func (l *leg) judge(rec record) queue.Outcome {
	if rec.Withheld {
		l.env.Log("warn", "Answer not shown: the run's secrets could not be read to mask it.")
	} else {
		l.env.Log("info", "Answer: "+excerpt(rec.Answer, shownAnswerChars))
	}
	expected := l.plan.ExpectStatus
	if expected == 0 {
		expected = http.StatusOK
	}
	switch {
	case rec.StatusCode != expected:
		short := fmt.Sprintf("%s answered %d, expected %d", l.target, rec.StatusCode, expected)
		l.env.Log("error", short+".")
		return fail(short, "the answer begins: "+excerpt(rec.Answer, shownDetailChars))
	case !rec.Matched:
		short := fmt.Sprintf("%s answered %d but the answer does not contain the expected text", l.target, rec.StatusCode)
		if rec.Searched {
			short = fmt.Sprintf("%s answered %d but its first 1 MiB does not contain the expected text", l.target, rec.StatusCode)
		}
		l.env.Log("error", short+".")
		return fail(short, "the answer begins: "+excerpt(rec.Answer, shownDetailChars))
	}
	l.env.Log("ok", fmt.Sprintf("%s answered %d.", l.target, rec.StatusCode))
	result, _ := cut(rec.Answer, resultOutputChars)
	out := queue.Outcome{State: "succeeded", Outputs: map[string]string{"status": strconv.Itoa(rec.StatusCode), "result": result}}
	out.Result, _ = json.Marshal(Result{Method: l.plan.Method, URL: l.target, StatusCode: rec.StatusCode, Matched: rec.Matched})
	return out
}

// excerpt is the first max characters of text, with a note of how many were left out.
func excerpt(text string, max int) string {
	shown, left := cut(text, max)
	if left == 0 {
		return shown
	}
	return shown + fmt.Sprintf("... (%d more characters)", left)
}
