package notify

import (
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"crypto/tls"
	"crypto/x509"
	"encoding/hex"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"net/netip"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/rcss-labs/yumdrake/internal/safenet"
	"github.com/rcss-labs/yumdrake/internal/store"
)

const hookSecret = "s3cr3t-hook-value-0123456789" //nolint:gosec // a fake secret for tests

// hookServer is an https receiver the sender may reach: its name resolves to
// loopback, which production rules refuse, and its certificate is trusted.
type hookServer struct {
	*httptest.Server
	hits atomic.Int64
}

func newHookServer(t *testing.T, handler http.HandlerFunc) *hookServer {
	t.Helper()
	h := &hookServer{}
	h.Server = httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		h.hits.Add(1)
		handler(w, r)
	}))
	t.Cleanup(h.Close)
	return h
}

// url is the server's address under a name the test lookup resolves.
func (h *hookServer) url(path string) string {
	return "https://example.com:" + h.URL[strings.LastIndex(h.URL, ":")+1:] + path
}

func (h *hookServer) webhooks(secret func(context.Context, string) (string, error)) *Webhooks {
	pool := x509.NewCertPool()
	pool.AddCert(h.Certificate())
	return &Webhooks{
		Network: safenet.Network{AllowLoopback: true, Lookup: func(context.Context, string) ([]netip.Addr, error) {
			return []netip.Addr{netip.MustParseAddr("127.0.0.1")}, nil
		}},
		Secret:    secret,
		tlsConfig: &tls.Config{RootCAs: pool, MinVersion: tls.VersionTLS12},
	}
}

func TestWebhookBodyHasTheDocumentedFieldsAndNoSecrets(t *testing.T) {
	at := time.Date(2026, 12, 4, 9, 30, 0, 0, time.UTC)
	e := Event{
		Kind: KindFinished, Run: store.Run{ID: 12, JobID: "deploy-api", Environment: "dev-01", State: "failed", EndReason: "a service failed"},
		JobTitle: "Deploy <API>", Requester: "Ada", Groups: []GroupVersion{{Label: "Backend", Version: "1.2.3", Count: 4}},
		Failures: []Failure{{Service: "billing", Step: "restart", Short: "access denied"}},
	}
	raw := WebhookBody(e, "failed", "https://yum.example/", at)
	var got map[string]any
	if err := json.Unmarshal(raw, &got); err != nil {
		t.Fatalf("body is not JSON: %v\n%s", err, raw)
	}
	run, _ := got["run"].(map[string]any)
	job, _ := got["job"].(map[string]any)
	groups, _ := got["groups"].([]any)
	if got["version"] != float64(1) || got["event"] != "failed" || got["status"] != "failed" || got["environment"] != "dev-01" ||
		got["requester"] != "Ada" || got["at"] != "2026-12-04T09:30:00Z" || got["reason"] != "a service failed" {
		t.Errorf("body = %s", raw)
	}
	if run["number"] != float64(12) || run["url"] != "https://yum.example/runs/12" || job["id"] != "deploy-api" || job["title"] != "Deploy <API>" {
		t.Errorf("run %v job %v", run, job)
	}
	if len(groups) != 1 || groups[0].(map[string]any)["label"] != "Backend" || groups[0].(map[string]any)["version"] != "1.2.3" || groups[0].(map[string]any)["services"] != float64(4) {
		t.Errorf("groups = %v", groups)
	}
	// The failures' text is only a fallback when the run has an end reason.
	if strings.Contains(string(raw), "access denied") {
		t.Errorf("body = %s", raw)
	}

	// A run that did not fail carries no reason, even when the event holds one.
	started := WebhookBody(Event{Kind: KindStarted, Run: store.Run{ID: 3, State: "running", EndReason: "a service failed"},
		Failures: []Failure{{Service: "billing", Short: "access denied"}}}, "started", "https://yum.example", at)
	if strings.Contains(string(started), `"reason"`) {
		t.Errorf("a run that did not fail has no reason: %s", started)
	}
}

func TestWebhookBodyReasonFallsBackToTheFailedServices(t *testing.T) {
	e := Event{Kind: KindFinished, Run: store.Run{ID: 5, State: "failed"}, Failures: []Failure{{Service: "billing", Short: "access denied"}}}
	if got := string(WebhookBody(e, "failed", "https://yum.example", time.Now())); !strings.Contains(got, `"reason":"billing (access denied)"`) {
		t.Errorf("body = %s", got)
	}
}

func TestWebhookSendPostsJSONSignedOverTheExactBytes(t *testing.T) {
	body := []byte(`{"version":1,"event":"failed"}`)
	var gotBody []byte
	var gotHeader http.Header
	var gotMethod string
	srv := newHookServer(t, func(w http.ResponseWriter, r *http.Request) {
		gotBody, _ = io.ReadAll(r.Body)
		gotHeader, gotMethod = r.Header.Clone(), r.Method
		w.WriteHeader(http.StatusNoContent)
	})
	w := srv.webhooks(func(_ context.Context, name string) (string, error) {
		if name != "deploy_hook_key" {
			t.Errorf("secret asked for = %q", name)
		}
		return hookSecret, nil
	})
	if err := w.Send(context.Background(), srv.url("/hook"), "deploy_hook_key", body); err != nil {
		t.Fatalf("Send: %v", err)
	}
	mac := hmac.New(sha256.New, []byte(hookSecret))
	mac.Write(gotBody)
	if gotMethod != http.MethodPost || gotHeader.Get("Content-Type") != "application/json" || string(gotBody) != string(body) {
		t.Errorf("method %q content-type %q body %q", gotMethod, gotHeader.Get("Content-Type"), gotBody)
	}
	if want := "sha256=" + hex.EncodeToString(mac.Sum(nil)); gotHeader.Get("X-Yumdrake-Signature") != want {
		t.Errorf("signature = %q, want %q: it must sign the exact bytes sent", gotHeader.Get("X-Yumdrake-Signature"), want)
	}
	for name, values := range gotHeader {
		if strings.Contains(strings.Join(values, ","), hookSecret) {
			t.Errorf("header %s carries the secret", name)
		}
	}
	if strings.Contains(string(gotBody), hookSecret) {
		t.Error("the body carries the secret")
	}
}

func TestWebhookSendWithoutASecretSendsNoSignature(t *testing.T) {
	var signature string
	srv := newHookServer(t, func(w http.ResponseWriter, r *http.Request) { signature = r.Header.Get("X-Yumdrake-Signature") })
	w := srv.webhooks(func(context.Context, string) (string, error) {
		t.Error("no secret was named, none may be read")
		return "", nil
	})
	if err := w.Send(context.Background(), srv.url("/"), "", []byte(`{}`)); err != nil || signature != "" {
		t.Errorf("err %v signature %q", err, signature)
	}
}

func TestWebhookSendRefusesRedirectsAndNeverFollowsThem(t *testing.T) {
	other := newHookServer(t, func(http.ResponseWriter, *http.Request) {})
	srv := newHookServer(t, func(w http.ResponseWriter, r *http.Request) {
		http.Redirect(w, r, other.url("/elsewhere"), http.StatusFound)
	})
	err := srv.webhooks(nil).Send(context.Background(), srv.url("/"), "", []byte(`{}`))
	var failure *WebhookError
	if !errors.As(err, &failure) || failure.Code != "HTTP 302" || !failure.Permanent {
		t.Fatalf("err = %v, want a permanent HTTP 302", err)
	}
	if other.hits.Load() != 0 {
		t.Errorf("the redirect was followed (%d requests)", other.hits.Load())
	}
}

func TestWebhookSendNon2xxIsAFailureWithTheStatusAndIsRetryable(t *testing.T) {
	srv := newHookServer(t, func(w http.ResponseWriter, r *http.Request) { w.WriteHeader(http.StatusInternalServerError) })
	err := srv.webhooks(nil).Send(context.Background(), srv.url("/"), "", []byte(`{}`))
	var failure *WebhookError
	if !errors.As(err, &failure) || failure.Code != "HTTP 500" || failure.Permanent {
		t.Fatalf("err = %v", err)
	}
	ok := newHookServer(t, func(w http.ResponseWriter, r *http.Request) { w.WriteHeader(http.StatusCreated) })
	if err := ok.webhooks(nil).Send(context.Background(), ok.url("/"), "", []byte(`{}`)); err != nil {
		t.Errorf("a 2xx is success: %v", err)
	}
}

func TestWebhookSendTimesOut(t *testing.T) {
	srv := newHookServer(t, func(w http.ResponseWriter, r *http.Request) {
		_, _ = io.Copy(io.Discard, r.Body) // the server notices a closed connection once the body is read
		<-r.Context().Done()
	})
	w := srv.webhooks(nil)
	w.Timeout = 50 * time.Millisecond
	err := w.Send(context.Background(), srv.url("/"), "", []byte(`{}`))
	var failure *WebhookError
	if !errors.As(err, &failure) || failure.Code != "could not reach the address" || !strings.Contains(failure.Detail, "timeout") {
		t.Fatalf("err = %v", err)
	}
}

func TestWebhookSendDoesNotReadMoreThanAKiBOfTheAnswer(t *testing.T) {
	var written atomic.Int64
	srv := newHookServer(t, func(w http.ResponseWriter, r *http.Request) {
		chunk := []byte(strings.Repeat("x", 4096))
		for range 8192 { // 32 MiB offered
			n, err := w.Write(chunk)
			written.Add(int64(n))
			if err != nil {
				return
			}
		}
	})
	if err := srv.webhooks(nil).Send(context.Background(), srv.url("/"), "", []byte(`{}`)); err != nil {
		t.Fatalf("Send: %v", err)
	}
	if written.Load() >= 32<<20 {
		t.Errorf("the whole answer was read (%d bytes)", written.Load())
	}
}

func TestWebhookSendRefusesAddressesTheRulesForbidAtSendTime(t *testing.T) {
	for name, addr := range map[string]string{"loopback": "127.0.0.1", "metadata": "169.254.169.254", "metadata ipv6": "fd00:ec2::254", "mapped loopback": "::ffff:127.0.0.1"} {
		t.Run(name, func(t *testing.T) {
			var asked atomic.Int64
			w := &Webhooks{Network: safenet.Network{Lookup: func(context.Context, string) ([]netip.Addr, error) {
				asked.Add(1)
				return []netip.Addr{netip.MustParseAddr(addr)}, nil
			}}}
			err := w.Send(context.Background(), "https://hooks.example.com/y", "", []byte(`{}`))
			var failure *WebhookError
			if !errors.As(err, &failure) || !failure.Permanent || failure.Code != "could not reach the address" || !strings.Contains(failure.Detail, "refused") {
				t.Fatalf("err = %v, want a permanent refusal that a job author sees only as unreachable", err)
			}
			if asked.Load() != 1 {
				t.Errorf("the name was looked up %d times, want once, at send time", asked.Load())
			}
		})
	}
}

func TestWebhookSendChecksTheAddressAgainWhenSending(t *testing.T) {
	for _, bad := range []string{"http://hooks.example.com/y", "https://user:pw@hooks.example.com/y", "https://hooks.example.com/{env}", "https://127.0.0.1/y"} {
		err := (&Webhooks{}).Send(context.Background(), bad, "", []byte(`{}`))
		var failure *WebhookError
		if !errors.As(err, &failure) || failure.Code != "could not reach the address" || !failure.Permanent {
			t.Errorf("Send(%q) = %v", bad, err)
		}
	}
}

func TestWebhookSendNeverSendsWhenTheSecretCannotBeRead(t *testing.T) {
	srv := newHookServer(t, func(http.ResponseWriter, *http.Request) {})
	w := srv.webhooks(func(context.Context, string) (string, error) { return "", errors.New("boom: " + hookSecret) })
	err := w.Send(context.Background(), srv.url("/"), "deploy_hook_key", []byte(`{}`))
	var failure *WebhookError
	if !errors.As(err, &failure) || failure.Code != "could not sign the request" || failure.Permanent {
		t.Fatalf("err = %v", err)
	}
	if !strings.Contains(failure.Detail, "boom") {
		t.Errorf("detail %q: the secret source's own error is kept for the log", failure.Detail)
	}
	if srv.hits.Load() != 0 {
		t.Error("a request was sent without its signature")
	}
	if strings.Contains(err.Error(), hookSecret) {
		t.Errorf("the error carries the secret: %v", err)
	}
}

// A private address is refused by default, whatever the name looks like, so a
// job author cannot reach the orchestrator's own network.
func TestWebhookSendRefusesPrivateAddressesByDefault(t *testing.T) {
	for _, addr := range []string{"10.0.0.5", "172.16.3.4", "192.168.1.1", "100.64.0.9", "fd12::7"} {
		w := &Webhooks{Network: safenet.Network{Lookup: func(context.Context, string) ([]netip.Addr, error) {
			return []netip.Addr{netip.MustParseAddr(addr)}, nil
		}}}
		err := w.Send(context.Background(), "https://hooks.corp.example.com/y", "", []byte(`{}`))
		var failure *WebhookError
		if !errors.As(err, &failure) || !failure.Permanent || !strings.Contains(failure.Detail, "private") {
			t.Errorf("%s: err = %v", addr, err)
		}
	}
}

// The transport never takes a proxy from the environment. http.ProxyFromEnvironment
// reads the variables once per process, so a request-level test cannot tell: the
// transport itself is checked.
func TestWebhookTransportHasNoProxy(t *testing.T) {
	transport := (&Webhooks{}).transport(time.Second)
	if transport.Proxy != nil {
		t.Error("the webhook transport has a Proxy: it would reach what the address rules refuse")
	}
	if !transport.DisableKeepAlives || transport.DialContext == nil {
		t.Error("the transport must dial through the checked dialer and not reuse connections")
	}
}

// A secret read that hangs must not outlive the claim: it has its own short
// timeout, and counts as a failure to sign that is tried again.
func TestWebhookSendGivesUpOnASecretReadThatHangs(t *testing.T) {
	srv := newHookServer(t, func(http.ResponseWriter, *http.Request) {})
	w := srv.webhooks(func(ctx context.Context, _ string) (string, error) {
		<-ctx.Done()
		return "", ctx.Err()
	})
	w.SecretTimeout = 50 * time.Millisecond
	start := time.Now()
	err := w.Send(context.Background(), srv.url("/"), "deploy_hook_key", []byte(`{}`))
	var failure *WebhookError
	if !errors.As(err, &failure) || failure.Code != "could not sign the request" || failure.Permanent {
		t.Fatalf("err = %v, want a retryable could not sign the request", err)
	}
	if time.Since(start) > 2*time.Second || srv.hits.Load() != 0 {
		t.Errorf("took %v, %d requests", time.Since(start), srv.hits.Load())
	}
}

func TestEventNameOfTheFinalFinishedMessageIsTheRunsOutcomeToo(t *testing.T) {
	for kind, want := range map[string]string{KindFinished: "failed", KindFinishedFinal: "failed", KindStarted: "started", KindApproved: "approved"} {
		if got := EventName(kind, "failed"); got != want {
			t.Errorf("EventName(%s) = %q, want %q", kind, got, want)
		}
	}
}

// The final word after a reconciliation says so, and names the restore run.
func TestWebhookBodyOfTheFinalMessageMarksItAndNamesTheRestoreRun(t *testing.T) {
	at := time.Date(2026, 12, 4, 9, 30, 0, 0, time.UTC)
	e := Event{Kind: KindFinishedFinal, Run: store.Run{ID: 12, State: "failed", EndReason: "x"}, RestoreRunID: 77}
	var got map[string]any
	if err := json.Unmarshal(WebhookBody(e, "failed", "https://yum.example", at), &got); err != nil {
		t.Fatal(err)
	}
	if got["final"] != true || got["restore_run"] != float64(77) || got["version"] != float64(1) || got["event"] != "failed" {
		t.Errorf("body = %v", got)
	}
	var first map[string]any
	e.Kind, e.RestoreRunID = KindFinished, 0
	if err := json.Unmarshal(WebhookBody(e, "failed", "https://yum.example", at), &first); err != nil {
		t.Fatal(err)
	}
	if _, has := first["final"]; has {
		t.Errorf("the first finished message is not final: %v", first)
	}
	if _, has := first["restore_run"]; has {
		t.Errorf("no restore run was started: %v", first)
	}
}

func TestWebhookBodyOfARunWithAllowedFailuresStaysSucceededAndNamesThem(t *testing.T) {
	e := Event{
		Kind: KindFinished,
		Run:  store.Run{ID: 7, State: "succeeded", EndReason: SucceededWithWarningsPrefix + "warm-cache failed for api"},
		Allowed: []Failure{
			{Service: "api", Step: "warm-cache", Short: "timeout"},
			{Service: "web", Step: "warm-cache"},
		},
	}
	var got struct {
		Status         string `json:"status"`
		Reason         string `json:"reason"`
		AllowedFailure []struct {
			Step    string `json:"step"`
			Service string `json:"service"`
		} `json:"allowed_failures"`
	}
	if err := json.Unmarshal(WebhookBody(e, "succeeded", "https://yum.example", time.Now()), &got); err != nil {
		t.Fatal(err)
	}
	if got.Status != "succeeded" || got.Reason != e.Run.EndReason {
		t.Errorf("status %q reason %q", got.Status, got.Reason)
	}
	if len(got.AllowedFailure) != 2 || got.AllowedFailure[0].Step != "warm-cache" || got.AllowedFailure[0].Service != "api" || got.AllowedFailure[1].Service != "web" {
		t.Errorf("allowed_failures = %+v", got.AllowedFailure)
	}
}

func TestWebhookBodyOfACleanSucceededRunHasNeitherReasonNorAllowedFailures(t *testing.T) {
	e := Event{Kind: KindFinished, Run: store.Run{ID: 8, State: "succeeded", EndReason: "something else"}}
	if got := string(WebhookBody(e, "succeeded", "https://yum.example", time.Now())); strings.Contains(got, `"reason"`) || strings.Contains(got, "allowed_failures") {
		t.Errorf("body = %s", got)
	}
}
