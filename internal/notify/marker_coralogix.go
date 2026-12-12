package notify

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"time"

	"github.com/rcss-labs/yumdrake/internal/spec"
)

const (
	coralogixDefaultTimeout = 10 * time.Second
	coralogixAnswerRead     = 1024 // bytes of the answer that are read, and none are kept
	coralogixTagPath        = "/api/v1/external/tags"
)

// What a person who wrote the job may learn of a marker that did not arrive.
const (
	codeCoralogixBadRow      = "bad marker"
	codeCoralogixKey         = "could not read the API key"
	codeCoralogixUnreachable = "could not reach Coralogix"
)

// CoralogixSink creates a Coralogix version tag for each marker.
type CoralogixSink struct {
	// Secret reads the value of a stored secret by its name (NewSecretSource); nil means none can be read.
	Secret func(ctx context.Context, name string) (string, error)
	// BaseURL is the API base of a region; nil means spec.CoralogixAPIBase. Tests point it at httptest.
	BaseURL func(region string) string
	// Timeout bounds the secret read and the call, each; 0 means 10 seconds.
	Timeout time.Duration
}

// coralogixTag is the body of a version tag.
type coralogixTag struct {
	Name        string   `json:"name"`
	Application []string `json:"application"`
	Subsystem   []string `json:"subsystem"`
	Timestamp   int64    `json:"timestamp"`
}

// Send creates the version tag of row. It returns nil when Coralogix answers
// 2xx, and a *MarkerError otherwise. The API key travels only in the
// Authorization header and never appears in an error. Redirects are not
// followed, and at most 1 KiB of the answer is read and dropped.
func (s CoralogixSink) Send(ctx context.Context, row MarkerRow) error {
	if row.Coralogix == nil {
		return &MarkerError{Code: codeCoralogixBadRow, Detail: "the row has no coralogix block", Permanent: true}
	}
	timeout := s.Timeout
	if timeout <= 0 {
		timeout = coralogixDefaultTimeout
	}
	key, marker := s.readKey(ctx, row.Coralogix.Secret, timeout)
	if marker != nil {
		return marker
	}

	application := row.Coralogix.Application
	if application == "" {
		application = row.Marker.Environment
	}
	body, err := json.Marshal(coralogixTag{
		Name:        row.Marker.Title(),
		Application: []string{application},
		Subsystem:   []string{row.Marker.Service},
		Timestamp:   row.Marker.At.UnixMilli(),
	})
	if err != nil {
		return fmt.Errorf("render coralogix tag: %w", err) // a struct of strings and numbers cannot fail to marshal
	}

	baseURL := spec.CoralogixAPIBase
	if s.BaseURL != nil {
		baseURL = s.BaseURL
	}
	ctx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, baseURL(row.Coralogix.Region)+coralogixTagPath, bytes.NewReader(body))
	if err != nil {
		return &MarkerError{Code: codeCoralogixUnreachable, Detail: "bad request: " + err.Error(), Permanent: true}
	}
	req.Header.Set("Authorization", "Bearer "+key)
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("User-Agent", "yumdrake-marker")

	client := &http.Client{
		Timeout: timeout,
		// A redirect is the answer: it is not followed.
		CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse },
	}
	resp, err := client.Do(req)
	if err != nil {
		return &MarkerError{Code: codeCoralogixUnreachable, Detail: err.Error()}
	}
	defer func() { _ = resp.Body.Close() }()
	_, _ = io.CopyN(io.Discard, resp.Body, coralogixAnswerRead)

	switch resp.StatusCode {
	case 400, 401, 403, 404, 422:
		return &MarkerError{Code: fmt.Sprintf("HTTP %d", resp.StatusCode), Permanent: true}
	}
	// A redirect is permanent too: it is not followed, so asking again cannot help.
	if resp.StatusCode >= 300 && resp.StatusCode < 400 {
		return &MarkerError{Code: fmt.Sprintf("HTTP %d", resp.StatusCode), Permanent: true}
	}
	if resp.StatusCode >= 200 && resp.StatusCode < 300 {
		return nil
	}
	return &MarkerError{Code: fmt.Sprintf("HTTP %d", resp.StatusCode)}
}

// readKey reads the API key of the named secret within timeout. The failure it
// returns says what is wrong and never holds the key.
func (s CoralogixSink) readKey(ctx context.Context, name string, timeout time.Duration) (string, *MarkerError) {
	if s.Secret == nil {
		return "", &MarkerError{Code: codeCoralogixKey, Detail: "no secret source is configured"}
	}
	secretCtx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()
	key, err := s.Secret(secretCtx, name)
	if err != nil {
		return "", &MarkerError{Code: codeCoralogixKey, Detail: err.Error()}
	}
	if key == "" {
		return "", &MarkerError{Code: codeCoralogixKey, Detail: "the secret is empty"}
	}
	return key, nil
}
