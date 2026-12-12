package notify

import (
	"bytes"
	"context"
	"crypto/tls"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strings"
	"time"

	"github.com/rcss-labs/yumdrake/internal/safenet"
	"github.com/rcss-labs/yumdrake/internal/spec"
)

const (
	grafanaDefaultTimeout = 10 * time.Second
	grafanaAnswerRead     = 1024 // bytes of the answer that are read, and none are kept
)

// What a person who wrote the job may learn of a marker that did not arrive.
const (
	codeGrafanaBadRow      = "bad marker"
	codeGrafanaToken       = "could not read the token"
	codeGrafanaUnreachable = "could not reach Grafana"
)

// GrafanaSink creates a Grafana annotation for each marker, through the
// Grafana HTTP API (POST <url>/api/annotations) with a service account token.
// The Grafana address is written by people, so it is called by the rules of a
// webhook: the address is checked again, the name is resolved by Network when
// the connection is made, private networks only by the operator's allow list,
// never through the environment's proxy, and redirects are not followed.
type GrafanaSink struct {
	// Secret reads the value of a stored secret by its name (NewSecretSource); nil means none can be read.
	Secret func(ctx context.Context, name string) (string, error)
	// Network holds the address rules; the zero value is the production rules.
	// RefusePrivate is always set when the call is made.
	Network safenet.Network
	// Timeout bounds the secret read and the call, each; 0 means 10 seconds.
	Timeout time.Duration

	tlsConfig *tls.Config // tests only: the certificates they trust
}

// grafanaAnnotation is the body of an annotation.
type grafanaAnnotation struct {
	Time         int64    `json:"time"`
	Text         string   `json:"text"`
	Tags         []string `json:"tags"`
	DashboardUID string   `json:"dashboardUID,omitempty"`
}

// Send creates the annotation of row. It returns nil when Grafana answers 2xx,
// and a *MarkerError otherwise. The token travels only in the Authorization
// header and never appears in an error. Redirects are not followed, and at most
// 1 KiB of the answer is read and dropped.
func (s GrafanaSink) Send(ctx context.Context, row MarkerRow) error {
	if row.Grafana == nil {
		return &MarkerError{Code: codeGrafanaBadRow, Detail: "the row has no grafana block", Permanent: true}
	}
	address := row.Grafana.URL
	if problem := grafanaURLProblem(address); problem != "" {
		return &MarkerError{Code: codeGrafanaUnreachable, Detail: "address refused: " + problem, Permanent: true}
	}
	timeout := s.Timeout
	if timeout <= 0 {
		timeout = grafanaDefaultTimeout
	}
	token, marker := s.readToken(ctx, row.Grafana.Secret, timeout)
	if marker != nil {
		return marker
	}

	tags := []string{"yumdrake", strings.ToLower(row.Marker.Verb()), "service:" + row.Marker.Service, "env:" + row.Marker.Environment}
	if row.Marker.Version != "" {
		tags = append(tags, "version:"+row.Marker.Version)
	}
	body, err := json.Marshal(grafanaAnnotation{
		Time: row.Marker.At.UnixMilli(), Text: row.Marker.Title(), Tags: tags, DashboardUID: row.Grafana.DashboardUID,
	})
	if err != nil {
		return fmt.Errorf("render grafana annotation: %w", err) // a struct of strings and numbers cannot fail to marshal
	}

	ctx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, strings.TrimRight(address, "/")+spec.GrafanaAnnotationsPath, bytes.NewReader(body))
	if err != nil {
		return &MarkerError{Code: codeGrafanaUnreachable, Detail: "bad request: " + err.Error(), Permanent: true}
	}
	req.Header.Set("Authorization", "Bearer "+token)
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("User-Agent", "yumdrake-marker")

	client := &http.Client{
		Timeout:   timeout,
		Transport: checkedTransport(s.Network, s.tlsConfig, timeout),
		// A redirect is the answer: it is not followed.
		CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse },
	}
	resp, err := client.Do(req)
	if err != nil {
		detail, permanent := classifyCallError(ctx, err)
		return &MarkerError{Code: codeGrafanaUnreachable, Detail: detail, Permanent: permanent}
	}
	defer func() { _ = resp.Body.Close() }()
	_, _ = io.CopyN(io.Discard, resp.Body, grafanaAnswerRead)

	switch {
	case resp.StatusCode >= 200 && resp.StatusCode < 300:
		return nil
	case resp.StatusCode >= 300 && resp.StatusCode < 400: // not followed, so asking again cannot help
		return &MarkerError{Code: fmt.Sprintf("HTTP %d", resp.StatusCode), Permanent: true}
	}
	switch resp.StatusCode {
	case 400, 401, 403, 404, 413, 422:
		return &MarkerError{Code: fmt.Sprintf("HTTP %d", resp.StatusCode), Permanent: true}
	}
	return &MarkerError{Code: fmt.Sprintf("HTTP %d", resp.StatusCode)}
}

// grafanaURLProblem is what is wrong with the address of a Grafana, or "": the
// rules of a webhook address, and no query or fragment.
func grafanaURLProblem(address string) string {
	if problem := spec.WebhookURLProblem(address); problem != "" {
		return problem
	}
	if u, err := url.Parse(address); err != nil || u.RawQuery != "" || u.Fragment != "" || strings.ContainsAny(address, "?#") {
		return "cannot have a query or fragment"
	}
	return ""
}

// readToken reads the service account token of the named secret within
// timeout. The failure it returns says what is wrong and never holds the token.
func (s GrafanaSink) readToken(ctx context.Context, name string, timeout time.Duration) (string, *MarkerError) {
	if s.Secret == nil {
		return "", &MarkerError{Code: codeGrafanaToken, Detail: "no secret source is configured"}
	}
	secretCtx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()
	token, err := s.Secret(secretCtx, name)
	if err != nil {
		return "", &MarkerError{Code: codeGrafanaToken, Detail: err.Error()}
	}
	if token == "" {
		return "", &MarkerError{Code: codeGrafanaToken, Detail: "the secret is empty"}
	}
	return token, nil
}
