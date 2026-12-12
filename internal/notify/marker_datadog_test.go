package notify

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"
	"unicode/utf8"

	"github.com/rcss-labs/yumdrake/internal/spec"
)

func datadogTestRow() MarkerRow {
	return MarkerRow{
		Target: MarkerTargetDatadog,
		Marker: Marker{
			Service: "api", Environment: "prod", Version: "1.4.2", JobID: "deploy-api", RunID: 45,
			RunURL: "https://yd.example/runs/45", At: time.Date(2026, 12, 12, 9, 30, 0, 123000000, time.UTC),
		},
		Datadog: &spec.Datadog{Site: "datadoghq.eu", Secret: "datadog_api_key"}, //nolint:gosec // a secret name, not a credential
	}
}

func datadogTestSink(srv *httptest.Server) DatadogSink {
	return DatadogSink{
		Secret:  func(context.Context, string) (string, error) { return coralogixTestKey, nil },
		BaseURL: func(string) string { return srv.URL },
		Timeout: 2 * time.Second,
	}
}

// datadogTestEvent mirrors the body the sink posts, so the tests can read every field.
type datadogTestEvent struct {
	Data struct {
		Type       string `json:"type"`
		Attributes struct {
			Title         string   `json:"title"`
			Category      string   `json:"category"`
			Message       string   `json:"message"`
			Timestamp     string   `json:"timestamp"`
			IntegrationID string   `json:"integration_id"`
			Tags          []string `json:"tags"`
			Attributes    struct {
				ChangedResource struct {
					Name string `json:"name"`
					Type string `json:"type"`
				} `json:"changed_resource"`
				ImpactedResources []struct {
					Name string `json:"name"`
					Type string `json:"type"`
				} `json:"impacted_resources"`
				Author struct {
					Name string `json:"name"`
					Type string `json:"type"`
				} `json:"author"`
				NewValue *struct {
					Version string `json:"version"`
				} `json:"new_value"`
				ChangeMetadata struct {
					RunURL  string `json:"run_url"`
					RunID   int64  `json:"run_id"`
					JobID   string `json:"job_id"`
					Restore bool   `json:"restore"`
				} `json:"change_metadata"`
			} `json:"attributes"`
		} `json:"attributes"`
	} `json:"data"`
}

func decodeDatadogEvent(t *testing.T, body []byte) datadogTestEvent {
	t.Helper()
	var event datadogTestEvent
	if err := json.Unmarshal(body, &event); err != nil {
		t.Fatalf("body is not JSON: %v", err)
	}
	return event
}

func TestDatadogSinkPostsTheChangeEvent(t *testing.T) {
	srv, rec := newCoralogixTestServer(t, http.StatusAccepted)
	row := datadogTestRow()
	sink := datadogTestSink(srv)
	sink.Secret = func(_ context.Context, name string) (string, error) {
		if name != "datadog_api_key" {
			t.Errorf("Secret asked for %q, want the row's secret name", name)
		}
		return coralogixTestKey, nil
	}
	if err := sink.Send(context.Background(), row); err != nil {
		t.Fatalf("Send() = %v, want nil", err)
	}
	if rec.method != http.MethodPost || rec.path != "/api/v2/events" {
		t.Errorf("request = %s %s, want POST /api/v2/events", rec.method, rec.path)
	}
	if got := rec.header.Get("DD-API-KEY"); got != coralogixTestKey {
		t.Errorf("DD-API-KEY = %q, want the key", got)
	}
	if got := rec.header.Get("Content-Type"); got != "application/json" {
		t.Errorf("Content-Type = %q", got)
	}
	if got := rec.header.Get("Accept"); got != "application/json" {
		t.Errorf("Accept = %q", got)
	}
	if got := rec.header.Get("User-Agent"); got != "yumdrake-marker" {
		t.Errorf("User-Agent = %q", got)
	}

	event := decodeDatadogEvent(t, rec.body)
	if event.Data.Type != "event" {
		t.Errorf("data.type = %q, want event", event.Data.Type)
	}
	a := event.Data.Attributes
	if a.Title != row.Marker.Title() {
		t.Errorf("title = %q, want %q", a.Title, row.Marker.Title())
	}
	if a.Category != "change" {
		t.Errorf("category = %q, want change", a.Category)
	}
	wantMessage := "Deploy api 1.4.2 to prod by job deploy-api. Run: https://yd.example/runs/45"
	if a.Message != wantMessage {
		t.Errorf("message = %q, want %q", a.Message, wantMessage)
	}
	if a.Timestamp != "2026-12-12T09:30:00Z" {
		t.Errorf("timestamp = %q, want 2026-12-12T09:30:00Z", a.Timestamp)
	}
	if a.IntegrationID != "custom-events" {
		t.Errorf("integration_id = %q, want custom-events", a.IntegrationID)
	}
	wantTags := []string{
		"service:api", "env:prod", "version:1.4.2",
		"yumdrake_kind:deploy", "yumdrake_job:deploy-api", "yumdrake_run:45",
	}
	if strings.Join(a.Tags, ",") != strings.Join(wantTags, ",") {
		t.Errorf("tags = %v, want %v", a.Tags, wantTags)
	}
	inner := a.Attributes
	if inner.ChangedResource.Name != "api" || inner.ChangedResource.Type != "configuration" {
		t.Errorf("changed_resource = %+v, want api/configuration", inner.ChangedResource)
	}
	if len(inner.ImpactedResources) != 1 || inner.ImpactedResources[0].Name != "api" || inner.ImpactedResources[0].Type != "service" {
		t.Errorf("impacted_resources = %+v, want one api/service", inner.ImpactedResources)
	}
	if inner.Author.Name != "yumdrake" || inner.Author.Type != "automation" {
		t.Errorf("author = %+v, want yumdrake/automation", inner.Author)
	}
	if inner.NewValue == nil || inner.NewValue.Version != "1.4.2" {
		t.Errorf("new_value = %+v, want version 1.4.2", inner.NewValue)
	}
	meta := inner.ChangeMetadata
	if meta.RunURL != "https://yd.example/runs/45" || meta.RunID != 45 || meta.JobID != "deploy-api" || meta.Restore {
		t.Errorf("change_metadata = %+v", meta)
	}
}

func TestDatadogSinkMarksARestore(t *testing.T) {
	srv, rec := newCoralogixTestServer(t, http.StatusAccepted)
	row := datadogTestRow()
	row.Marker.Restore = true
	if err := datadogTestSink(srv).Send(context.Background(), row); err != nil {
		t.Fatalf("Send() = %v, want nil", err)
	}
	event := decodeDatadogEvent(t, rec.body)
	a := event.Data.Attributes
	if a.Message != "Restore api 1.4.2 to prod by job deploy-api. Run: https://yd.example/runs/45" {
		t.Errorf("message = %q", a.Message)
	}
	if !slices.Contains(a.Tags, "yumdrake_kind:restore") || slices.Contains(a.Tags, "yumdrake_kind:deploy") {
		t.Errorf("tags = %v, want yumdrake_kind:restore only", a.Tags)
	}
	if !a.Attributes.ChangeMetadata.Restore {
		t.Errorf("change_metadata.restore = false, want true")
	}
}

func TestDatadogSinkOmitsTheVersionWhenUnknown(t *testing.T) {
	srv, rec := newCoralogixTestServer(t, http.StatusAccepted)
	row := datadogTestRow()
	row.Marker.Version = ""
	if err := datadogTestSink(srv).Send(context.Background(), row); err != nil {
		t.Fatalf("Send() = %v, want nil", err)
	}
	a := decodeDatadogEvent(t, rec.body).Data.Attributes
	if a.Message != "Deploy api to prod by job deploy-api. Run: https://yd.example/runs/45" {
		t.Errorf("message = %q", a.Message)
	}
	for _, tag := range a.Tags {
		if strings.HasPrefix(tag, "version:") {
			t.Errorf("tags = %v, want no version tag", a.Tags)
		}
	}
	if a.Attributes.NewValue != nil {
		t.Errorf("new_value = %+v, want it omitted", a.Attributes.NewValue)
	}
	if strings.Contains(string(rec.body), `"new_value"`) {
		t.Errorf("body has new_value, want it omitted: %s", rec.body)
	}
}

func TestDatadogSinkCutsALongTitle(t *testing.T) {
	srv, rec := newCoralogixTestServer(t, http.StatusAccepted)
	row := datadogTestRow()
	row.Marker.Service = strings.Repeat("é", 600)
	if err := datadogTestSink(srv).Send(context.Background(), row); err != nil {
		t.Fatalf("Send() = %v, want nil", err)
	}
	title := decodeDatadogEvent(t, rec.body).Data.Attributes.Title
	if n := utf8.RuneCountInString(title); n != 500 {
		t.Errorf("title has %d runes, want 500", n)
	}
	if !utf8.ValidString(title) {
		t.Errorf("title is not valid UTF-8")
	}
	if want := string([]rune(row.Marker.Title())[:500]); title != want {
		t.Errorf("title is not the first 500 runes of the marker title")
	}
}

func TestDatadogSinkCutsALongMessage(t *testing.T) {
	srv, rec := newCoralogixTestServer(t, http.StatusAccepted)
	row := datadogTestRow()
	row.Marker.Version = strings.Repeat("é", 5000)
	if err := datadogTestSink(srv).Send(context.Background(), row); err != nil {
		t.Fatalf("Send() = %v, want nil", err)
	}
	message := decodeDatadogEvent(t, rec.body).Data.Attributes.Message
	if n := utf8.RuneCountInString(message); n != 4000 {
		t.Errorf("message has %d runes, want 4000", n)
	}
	if !utf8.ValidString(message) {
		t.Errorf("message is not valid UTF-8")
	}
}

func TestDatadogSinkRefusesAnUnknownSite(t *testing.T) {
	srv, rec := newCoralogixTestServer(t, http.StatusAccepted)
	row := datadogTestRow()
	row.Datadog.Site = "attacker.example"
	err := datadogTestSink(srv).Send(context.Background(), row)
	var marker *MarkerError
	if !errors.As(err, &marker) || marker.Code != "bad marker" || !marker.Permanent {
		t.Fatalf("Send() = %v, want a permanent bad marker", err)
	}
	if rec.calls != 0 {
		t.Errorf("the server got %d requests, want none", rec.calls)
	}
}

func TestDatadogSinkMapsStatuses(t *testing.T) {
	cases := []struct {
		status    int
		wantErr   bool
		permanent bool
	}{
		{http.StatusOK, false, false},
		{http.StatusAccepted, false, false},
		{http.StatusMovedPermanently, true, true},
		{http.StatusBadRequest, true, true},
		{http.StatusUnauthorized, true, true},
		{http.StatusForbidden, true, true},
		{http.StatusNotFound, true, true},
		{http.StatusRequestEntityTooLarge, true, true},
		{http.StatusUnprocessableEntity, true, true},
		{http.StatusTooManyRequests, true, false},
		{http.StatusInternalServerError, true, false},
		{http.StatusServiceUnavailable, true, false},
	}
	for _, tc := range cases {
		srv, rec := newCoralogixTestServer(t, tc.status)
		if tc.status >= 300 && tc.status < 400 {
			rec.location = "/elsewhere"
		}
		err := datadogTestSink(srv).Send(context.Background(), datadogTestRow())
		if !tc.wantErr {
			if err != nil {
				t.Errorf("status %d: Send() = %v, want nil", tc.status, err)
			}
			continue
		}
		var marker *MarkerError
		if !errors.As(err, &marker) {
			t.Errorf("status %d: Send() = %v, want a *MarkerError", tc.status, err)
			continue
		}
		if marker.Code != "HTTP "+strconv.Itoa(tc.status) {
			t.Errorf("status %d: code = %q", tc.status, marker.Code)
		}
		if marker.Permanent != tc.permanent {
			t.Errorf("status %d: permanent = %v, want %v", tc.status, marker.Permanent, tc.permanent)
		}
	}
}

func TestDatadogSinkSecretFailures(t *testing.T) {
	cases := map[string]func(context.Context, string) (string, error){
		"nil source": nil,
		"error": func(context.Context, string) (string, error) {
			return "", errors.New("secret \"datadog_api_key\" could not be read")
		},
		"empty value": func(context.Context, string) (string, error) { return "", nil },
	}
	for name, secret := range cases {
		srv, rec := newCoralogixTestServer(t, http.StatusAccepted)
		sink := datadogTestSink(srv)
		sink.Secret = secret
		err := sink.Send(context.Background(), datadogTestRow())
		var marker *MarkerError
		if !errors.As(err, &marker) {
			t.Errorf("%s: Send() = %v, want a *MarkerError", name, err)
			continue
		}
		if marker.Code != "could not read the API key" || marker.Permanent {
			t.Errorf("%s: got code %q permanent %v", name, marker.Code, marker.Permanent)
		}
		if rec.calls != 0 {
			t.Errorf("%s: the server got %d requests, want none", name, rec.calls)
		}
	}
}

func TestDatadogSinkTransportFailure(t *testing.T) {
	srv, _ := newCoralogixTestServer(t, http.StatusAccepted)
	srv.Close()
	err := datadogTestSink(srv).Send(context.Background(), datadogTestRow())
	var marker *MarkerError
	if !errors.As(err, &marker) {
		t.Fatalf("Send() = %v, want a *MarkerError", err)
	}
	if marker.Code != "could not reach Datadog" || marker.Permanent {
		t.Errorf("got code %q permanent %v", marker.Code, marker.Permanent)
	}
}

func TestDatadogSinkNeverPutsTheKeyInAnError(t *testing.T) {
	srv, _ := newCoralogixTestServer(t, http.StatusUnauthorized)
	err := datadogTestSink(srv).Send(context.Background(), datadogTestRow())
	assertNoKeyInError(t, "401", err)

	closed, _ := newCoralogixTestServer(t, http.StatusAccepted)
	closed.Close()
	err = datadogTestSink(closed).Send(context.Background(), datadogTestRow())
	assertNoKeyInError(t, "transport", err)
}

func TestDatadogSinkRowWithoutBlockIsPermanent(t *testing.T) {
	srv, rec := newCoralogixTestServer(t, http.StatusAccepted)
	row := datadogTestRow()
	row.Datadog = nil
	err := datadogTestSink(srv).Send(context.Background(), row)
	var marker *MarkerError
	if !errors.As(err, &marker) || marker.Code != "bad marker" || !marker.Permanent {
		t.Fatalf("Send() = %v, want a permanent bad marker", err)
	}
	if rec.calls != 0 {
		t.Errorf("the server got %d requests, want none", rec.calls)
	}
}

func TestDatadogIntakeBaseIsTheSiteHost(t *testing.T) {
	if got := spec.DatadogIntakeBase("datadoghq.eu"); got != "https://event-management-intake.datadoghq.eu" {
		t.Errorf("DatadogIntakeBase(datadoghq.eu) = %q", got)
	}
}
