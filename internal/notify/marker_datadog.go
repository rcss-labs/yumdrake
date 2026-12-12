package notify

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"slices"
	"time"

	"github.com/rcss-labs/yumdrake/internal/spec"
)

const (
	datadogDefaultTimeout = 10 * time.Second
	datadogAnswerRead     = 1024 // bytes of the answer that are read, and none are kept
	datadogTitleRunes     = 500  // the intake's limit on a title
	datadogMessageRunes   = 4000 // the intake's limit on a message
)

// What a person who wrote the job may learn of a marker that did not arrive.
const (
	codeDatadogBadRow      = "bad marker"
	codeDatadogKey         = "could not read the API key"
	codeDatadogUnreachable = "could not reach Datadog"
)

// DatadogSink posts a Datadog change event for each marker, through the
// Datadog v2 events intake (POST https://event-management-intake.<site>/api/v2/events)
// with the API key in the DD-API-KEY header.
type DatadogSink struct {
	// Secret reads the value of a stored secret by its name (NewSecretSource); nil means none can be read.
	Secret func(ctx context.Context, name string) (string, error)
	// BaseURL is the intake base of a site; nil means spec.DatadogIntakeBase. Tests point it at httptest.
	BaseURL func(site string) string
	// Timeout bounds the secret read and the call, each; 0 means 10 seconds.
	Timeout time.Duration
}

// datadogEvent is the body of a change event.
type datadogEvent struct {
	Data datadogEventData `json:"data"`
}

type datadogEventData struct {
	Type       string             `json:"type"`
	Attributes datadogEventFields `json:"attributes"`
}

type datadogEventFields struct {
	Title         string        `json:"title"`
	Category      string        `json:"category"`
	Message       string        `json:"message"`
	Timestamp     string        `json:"timestamp"`
	IntegrationID string        `json:"integration_id"`
	Tags          []string      `json:"tags"`
	Attributes    datadogChange `json:"attributes"`
}

type datadogChange struct {
	ChangedResource   datadogResource      `json:"changed_resource"`
	ImpactedResources []datadogResource    `json:"impacted_resources"`
	Author            datadogAuthor        `json:"author"`
	NewValue          *datadogNewValue     `json:"new_value,omitempty"`
	ChangeMetadata    datadogChangeDetails `json:"change_metadata"`
}

type datadogResource struct {
	Name string `json:"name"`
	Type string `json:"type"`
}

type datadogAuthor struct {
	Name string `json:"name"`
	Type string `json:"type"`
}

type datadogNewValue struct {
	Version string `json:"version"`
}

type datadogChangeDetails struct {
	RunURL  string `json:"run_url"`
	RunID   int64  `json:"run_id"`
	JobID   string `json:"job_id"`
	Restore bool   `json:"restore"`
}

// Send posts the change event of row. It returns nil when Datadog answers 2xx,
// and a *MarkerError otherwise. The API key travels only in the DD-API-KEY
// header and never appears in an error. Redirects are not followed, and at
// most 1 KiB of the answer is read and dropped.
func (s DatadogSink) Send(ctx context.Context, row MarkerRow) error {
	if row.Datadog == nil {
		return &MarkerError{Code: codeDatadogBadRow, Detail: "the row has no datadog block", Permanent: true}
	}
	// The key goes only to a known intake host, whatever the stored row says.
	if !slices.Contains(spec.DatadogSites, row.Datadog.Site) {
		return &MarkerError{Code: codeDatadogBadRow, Detail: "the site is not a Datadog site", Permanent: true}
	}
	timeout := s.Timeout
	if timeout <= 0 {
		timeout = datadogDefaultTimeout
	}
	key, marker := s.readKey(ctx, row.Datadog.Secret, timeout)
	if marker != nil {
		return marker
	}

	body, err := json.Marshal(datadogEventFor(row.Marker))
	if err != nil {
		return fmt.Errorf("render datadog event: %w", err) // a struct of strings and numbers cannot fail to marshal
	}

	baseURL := spec.DatadogIntakeBase
	if s.BaseURL != nil {
		baseURL = s.BaseURL
	}
	ctx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, baseURL(row.Datadog.Site)+spec.DatadogEventsPath, bytes.NewReader(body))
	if err != nil {
		return &MarkerError{Code: codeDatadogUnreachable, Detail: "bad request: " + err.Error(), Permanent: true}
	}
	req.Header.Set("DD-API-KEY", key)
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Accept", "application/json")
	req.Header.Set("User-Agent", "yumdrake-marker")

	client := &http.Client{
		Timeout: timeout,
		// A redirect is the answer: it is not followed.
		CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse },
	}
	resp, err := client.Do(req)
	if err != nil {
		return &MarkerError{Code: codeDatadogUnreachable, Detail: err.Error()}
	}
	defer func() { _ = resp.Body.Close() }()
	_, _ = io.CopyN(io.Discard, resp.Body, datadogAnswerRead)

	switch resp.StatusCode {
	case 400, 401, 403, 404, 413, 422:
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

// datadogEventFor builds the change event of one marker.
func datadogEventFor(m Marker) datadogEvent {
	kind := "deploy"
	if m.Restore {
		kind = "restore"
	}
	what := m.Verb() + " " + m.Service
	tags := []string{"service:" + m.Service, "env:" + m.Environment}
	var newValue *datadogNewValue
	if m.Version != "" {
		what += " " + m.Version
		tags = append(tags, "version:"+m.Version)
		newValue = &datadogNewValue{Version: m.Version}
	}
	tags = append(tags, "yumdrake_kind:"+kind, "yumdrake_job:"+m.JobID, fmt.Sprintf("yumdrake_run:%d", m.RunID))

	return datadogEvent{Data: datadogEventData{
		Type: "event",
		Attributes: datadogEventFields{
			Title:         cutRunes(m.Title(), datadogTitleRunes),
			Category:      "change",
			Message:       cutRunes(fmt.Sprintf("%s to %s by job %s. Run: %s", what, m.Environment, m.JobID, m.RunURL), datadogMessageRunes),
			Timestamp:     m.At.UTC().Format(time.RFC3339),
			IntegrationID: "custom-events",
			Tags:          tags,
			Attributes: datadogChange{
				ChangedResource:   datadogResource{Name: m.Service, Type: "configuration"},
				ImpactedResources: []datadogResource{{Name: m.Service, Type: "service"}},
				Author:            datadogAuthor{Name: "yumdrake", Type: "automation"},
				NewValue:          newValue,
				ChangeMetadata: datadogChangeDetails{
					RunURL: m.RunURL, RunID: m.RunID, JobID: m.JobID, Restore: m.Restore,
				},
			},
		},
	}}
}

// readKey reads the API key of the named secret within timeout. The failure it
// returns says what is wrong and never holds the key.
func (s DatadogSink) readKey(ctx context.Context, name string, timeout time.Duration) (string, *MarkerError) {
	if s.Secret == nil {
		return "", &MarkerError{Code: codeDatadogKey, Detail: "no secret source is configured"}
	}
	secretCtx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()
	key, err := s.Secret(secretCtx, name)
	if err != nil {
		return "", &MarkerError{Code: codeDatadogKey, Detail: err.Error()}
	}
	if key == "" {
		return "", &MarkerError{Code: codeDatadogKey, Detail: "the secret is empty"}
	}
	return key, nil
}

// cutRunes keeps at most limit runes of text.
func cutRunes(text string, limit int) string {
	runes := []rune(text)
	if len(runes) > limit {
		return string(runes[:limit])
	}
	return text
}
