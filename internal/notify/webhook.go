package notify

import (
	"bytes"
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"crypto/tls"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"strings"
	"time"

	"github.com/rcss-labs/yumdrake/internal/safenet"
	"github.com/rcss-labs/yumdrake/internal/spec"
	"github.com/rcss-labs/yumdrake/internal/store"
)

// SucceededWithWarningsPrefix starts the end reason of a run that succeeded
// although legs of steps with allow_failure failed.
const SucceededWithWarningsPrefix = "Succeeded with warnings: "

const (
	// KindWebhookPrefix starts the kind of an outbox row that is a webhook
	// call. The rest is the kind of the event, so a run has one webhook row per
	// event as it has one Slack row.
	KindWebhookPrefix = "webhook:"

	// WebhookBodyVersion is the version field of the body; it changes only when
	// a field is removed or changes meaning.
	WebhookBodyVersion = 1

	// SignatureHeader carries sha256=<hex HMAC-SHA256 of the body> when the job
	// names a secret.
	SignatureHeader = "X-Yumdrake-Signature"

	webhookTimeout       = 10 * time.Second
	webhookSecretTimeout = 10 * time.Second
	webhookAnswerRead    = 1024 // bytes of the answer that are read, and none are kept
)

// WebhookBody is the JSON a webhook receives for one event. It holds no
// secret and no log line.
type webhookBody struct {
	Version     int            `json:"version"`
	Event       string         `json:"event"`
	Job         webhookJob     `json:"job"`
	Run         webhookRun     `json:"run"`
	Environment string         `json:"environment"`
	Status      string         `json:"status"`
	Requester   string         `json:"requester"`
	Groups      []webhookGroup `json:"groups"`
	At          string         `json:"at"`
	Reason      string         `json:"reason,omitempty"`
	// AllowedFailures are the legs of steps with allow_failure that failed
	// without failing the run.
	AllowedFailures []webhookAllowed `json:"allowed_failures,omitempty"`
	// Final marks the second finished message of a run that announced
	// needs_reconciliation first: the last word on how it ended.
	Final bool `json:"final,omitempty"`
	// RestoreRun is the restore run Yumdrake started automatically for a failed run.
	RestoreRun int64 `json:"restore_run,omitempty"`
}

type webhookJob struct {
	ID    string `json:"id"`
	Title string `json:"title"`
}

type webhookRun struct {
	Number int64  `json:"number"`
	URL    string `json:"url"`
}

type webhookAllowed struct {
	Step    string `json:"step"`
	Service string `json:"service"`
}

type webhookGroup struct {
	Label    string `json:"label"`
	Version  string `json:"version"`
	Services int    `json:"services"`
}

// EventName is the name notify.on uses for a message of kind about a run in
// state: the kind itself, except that a finished run is named by how it ended.
func EventName(kind, state string) string {
	if kind == KindFinished || kind == KindFinishedFinal {
		return state
	}
	return kind
}

// WebhookBody renders the body of a webhook for e, named event (see EventName),
// at time at. reason is given when the run failed (the reason it ended with,
// else the services that failed) and when it succeeded with warnings.
// allowed_failures lists the legs of steps with allow_failure that failed.
func WebhookBody(e Event, event, publicURL string, at time.Time) []byte {
	body := webhookBody{
		Version: WebhookBodyVersion, Event: event,
		Job:         webhookJob{ID: e.Run.JobID, Title: e.JobTitle},
		Run:         webhookRun{Number: e.Run.ID, URL: fmt.Sprintf("%s/runs/%d", strings.TrimRight(publicURL, "/"), e.Run.ID)},
		Environment: e.Run.Environment, Status: e.Run.State, Requester: e.Requester,
		Groups: []webhookGroup{}, At: at.UTC().Format(time.RFC3339),
		Final: e.Kind == KindFinishedFinal, RestoreRun: e.RestoreRunID,
	}
	for _, g := range e.Groups {
		body.Groups = append(body.Groups, webhookGroup{Label: g.Label, Version: g.Version, Services: g.Count})
	}
	if event == "failed" {
		body.Reason = e.Run.EndReason
		if body.Reason == "" {
			parts := make([]string, 0, len(e.Failures))
			for _, f := range e.Failures {
				if f.Short == "" {
					parts = append(parts, f.Service)
				} else {
					parts = append(parts, fmt.Sprintf("%s (%s)", f.Service, truncateRunes(f.Short, maxShortRunes)))
				}
			}
			body.Reason = strings.Join(parts, ", ")
		}
	}
	if event == "succeeded" && strings.HasPrefix(e.Run.EndReason, SucceededWithWarningsPrefix) {
		body.Reason = e.Run.EndReason
	}
	for _, a := range e.Allowed {
		body.AllowedFailures = append(body.AllowedFailures, webhookAllowed{Step: a.Step, Service: a.Service})
	}
	raw, err := json.Marshal(body)
	if err != nil {
		return []byte(`{}`) // a struct of strings and numbers cannot fail to marshal
	}
	return raw
}

// webhookRow is what the outbox row of a webhook holds in its payload: the
// body exactly as it is sent, and the name of the secret that signs it.
type webhookRow struct {
	SecretName string          `json:"secret_name,omitempty"`
	Body       json.RawMessage `json:"body"`
}

// EnqueueWebhook adds the webhook call for an event of the run to the outbox in
// tx. The row's channel is the address; the secret's value is never stored,
// only its name. A run has at most one webhook row per kind.
func EnqueueWebhook(ctx context.Context, tx store.DBTX, hook spec.Webhook, e Event, event, publicURL string, now time.Time) error {
	payload, err := json.Marshal(webhookRow{SecretName: hook.Secret, Body: WebhookBody(e, event, publicURL, now)})
	if err != nil {
		return fmt.Errorf("render webhook: %w", err)
	}
	return store.EnqueueNotification(ctx, tx, store.Notification{
		RunID: e.Run.ID, Kind: KindWebhookPrefix + e.Kind, Channel: hook.URL, Payload: payload, NextAttemptAt: now, CreatedAt: now,
	})
}

// IsWebhookKind says whether an outbox kind is a webhook call.
func IsWebhookKind(kind string) bool { return strings.HasPrefix(kind, KindWebhookPrefix) }

// What a person who wrote the job may learn of a call that did not arrive:
// the status of an answer, or one of these two sentences. Which address was
// refused, which name did not resolve or where a connection broke would let a
// job author probe the orchestrator's network, so those go to the log only.
const (
	codeUnreachable = "could not reach the address"
	codeUnsigned    = "could not sign the request"
)

// WebhookError is a call that did not succeed. Code is short and safe to store
// and show (see codeUnreachable); Detail is the cause, for the log only.
type WebhookError struct {
	Code      string
	Detail    string
	Permanent bool // retrying cannot help
}

func (e *WebhookError) Error() string { return "webhook: " + e.Code }

// Webhooks sends webhook calls. Private networks are refused unless
// Network.PrivateAllow lets them in; the environment's proxy is never used.
type Webhooks struct {
	// Network holds the address rules; the zero value is the production rules.
	Network safenet.Network
	// Secret reads the value of a stored secret by its name; nil means none can be read.
	Secret func(ctx context.Context, name string) (string, error)
	// Timeout bounds one call; 0 means 10 seconds.
	Timeout time.Duration
	// SecretTimeout bounds the read of the signing secret; 0 means 10 seconds.
	SecretTimeout time.Duration

	tlsConfig *tls.Config // tests only: the certificates they trust
}

// Send posts body to address. With a secret name the request carries the
// signature of body. It returns nil on a 2xx answer and a *WebhookError
// otherwise. The address is checked again here, and the name it holds is
// resolved when the connection is made, by the same rules as the URL of a
// verify step; redirects are not followed; at most 1 KiB of the answer is read
// and none of it is kept.
func (w *Webhooks) Send(ctx context.Context, address, secretName string, body []byte) error {
	if problem := spec.WebhookURLProblem(address); problem != "" {
		return &WebhookError{Code: codeUnreachable, Detail: "address refused: " + problem, Permanent: true}
	}
	timeout := w.Timeout
	if timeout <= 0 {
		timeout = webhookTimeout
	}
	var signature string
	if secretName != "" {
		if w.Secret == nil {
			return &WebhookError{Code: codeUnsigned, Detail: "no secret source is configured"}
		}
		// The read has its own short timeout: a Secrets Manager call that hangs must
		// not outlive the claim, or another orchestrator could send the call too.
		secretTimeout := w.SecretTimeout
		if secretTimeout <= 0 {
			secretTimeout = webhookSecretTimeout
		}
		secretCtx, cancelSecret := context.WithTimeout(ctx, secretTimeout)
		value, err := w.Secret(secretCtx, secretName)
		cancelSecret()
		if err != nil {
			return &WebhookError{Code: codeUnsigned, Detail: err.Error()} // the source's errors never carry the value
		}
		if value == "" {
			return &WebhookError{Code: codeUnsigned, Detail: "the secret is empty"}
		}
		mac := hmac.New(sha256.New, []byte(value))
		mac.Write(body)
		signature = "sha256=" + hex.EncodeToString(mac.Sum(nil))
	}
	ctx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, address, bytes.NewReader(body))
	if err != nil {
		return &WebhookError{Code: codeUnreachable, Detail: "bad request: " + err.Error(), Permanent: true}
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("User-Agent", "yumdrake-webhook")
	if signature != "" {
		req.Header.Set(SignatureHeader, signature)
	}
	client := &http.Client{
		Timeout:   timeout,
		Transport: w.transport(timeout),
		// A redirect is the answer: it is not followed.
		CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse },
	}
	resp, err := client.Do(req)
	if err != nil {
		return classifyWebhookError(ctx, err)
	}
	defer func() { _ = resp.Body.Close() }()
	_, _ = io.CopyN(io.Discard, resp.Body, webhookAnswerRead)
	switch {
	case resp.StatusCode >= 200 && resp.StatusCode < 300:
		return nil
	case resp.StatusCode >= 300 && resp.StatusCode < 400:
		return &WebhookError{Code: fmt.Sprintf("HTTP %d", resp.StatusCode), Permanent: true} // asking again gets the same redirect
	}
	return &WebhookError{Code: fmt.Sprintf("HTTP %d", resp.StatusCode)}
}

// transport is how a call connects: through the checked dialer only, never
// through a proxy from the environment, and without reusing connections.
func (w *Webhooks) transport(timeout time.Duration) *http.Transport {
	return checkedTransport(w.Network, w.tlsConfig, timeout)
}

// checkedTransport is the transport of every call to an address people wrote
// (a webhook, a Grafana): private networks only by network.PrivateAllow, never
// the environment's proxy, no reused connections, and bounded header waits.
func checkedTransport(network safenet.Network, tlsConfig *tls.Config, timeout time.Duration) *http.Transport {
	network.RefusePrivate = true // private networks only by the operator's PrivateAllow
	return &http.Transport{
		Proxy:                  nil, // never the environment's proxy
		DialContext:            network.DialContext,
		TLSClientConfig:        tlsConfig,
		DisableKeepAlives:      true,
		TLSHandshakeTimeout:    timeout,
		ResponseHeaderTimeout:  timeout,
		MaxResponseHeaderBytes: 64 << 10,
	}
}

func classifyWebhookError(ctx context.Context, err error) error {
	detail, permanent := classifyCallError(ctx, err)
	return &WebhookError{Code: codeUnreachable, Detail: detail, Permanent: permanent}
}

// classifyCallError says why a call failed to get an answer, for the log, and
// whether retrying cannot help: the dial was refused by the address rules.
func classifyCallError(ctx context.Context, err error) (detail string, permanent bool) {
	var forbidden *safenet.ForbiddenError
	var policy *safenet.PolicyError
	switch {
	case errors.As(err, &forbidden), errors.As(err, &policy):
		return "address refused: " + err.Error(), true
	case errors.Is(err, context.DeadlineExceeded), ctx.Err() != nil, isTimeout(err):
		return "timeout: " + err.Error(), false
	}
	return "could not connect: " + err.Error(), false
}

func isTimeout(err error) bool {
	var t interface{ Timeout() bool }
	return errors.As(err, &t) && t.Timeout()
}
