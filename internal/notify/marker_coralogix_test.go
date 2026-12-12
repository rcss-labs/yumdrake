package notify

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/rcss-labs/yumdrake/internal/spec"
)

const coralogixTestKey = "k-secret-value"

func coralogixTestRow() MarkerRow {
	return MarkerRow{
		Target: MarkerTargetCoralogix,
		Marker: Marker{
			Service: "api", Environment: "prod", Version: "1.4.2", JobID: "deploy-api", RunID: 45,
			RunURL: "https://yd.example/runs/45", At: time.Date(2026, 12, 12, 9, 30, 0, 123000000, time.UTC),
		},
		Coralogix: &spec.Coralogix{Region: "eu2", Secret: "coralogix_key"}, //nolint:gosec // a secret name, not a credential
	}
}

// coralogixTestServer answers every call with status and records the last request.
type coralogixTestServer struct {
	calls    int
	method   string
	path     string
	header   http.Header
	body     []byte
	status   int
	location string
}

func newCoralogixTestServer(t *testing.T, status int) (*httptest.Server, *coralogixTestServer) {
	t.Helper()
	rec := &coralogixTestServer{status: status}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		rec.calls++
		rec.method, rec.path, rec.header = r.Method, r.URL.Path, r.Header.Clone()
		rec.body, _ = io.ReadAll(r.Body)
		if rec.location != "" {
			w.Header().Set("Location", rec.location)
		}
		w.WriteHeader(rec.status)
	}))
	t.Cleanup(srv.Close)
	return srv, rec
}

func coralogixTestSink(srv *httptest.Server) CoralogixSink {
	return CoralogixSink{
		Secret:  func(context.Context, string) (string, error) { return coralogixTestKey, nil },
		BaseURL: func(string) string { return srv.URL },
		Timeout: 2 * time.Second,
	}
}

func TestCoralogixSinkPostsTheTag(t *testing.T) {
	srv, rec := newCoralogixTestServer(t, http.StatusOK)
	row := coralogixTestRow()
	sink := coralogixTestSink(srv)
	sink.Secret = func(_ context.Context, name string) (string, error) {
		if name != "coralogix_key" {
			t.Errorf("Secret asked for %q, want the row's secret name", name)
		}
		return coralogixTestKey, nil
	}
	if err := sink.Send(context.Background(), row); err != nil {
		t.Fatalf("Send() = %v, want nil", err)
	}
	if rec.method != http.MethodPost || rec.path != "/api/v1/external/tags" {
		t.Errorf("request = %s %s, want POST /api/v1/external/tags", rec.method, rec.path)
	}
	if got := rec.header.Get("Authorization"); got != "Bearer "+coralogixTestKey {
		t.Errorf("Authorization = %q", got)
	}
	if got := rec.header.Get("Content-Type"); got != "application/json" {
		t.Errorf("Content-Type = %q", got)
	}
	var body struct {
		Name        string   `json:"name"`
		Application []string `json:"application"`
		Subsystem   []string `json:"subsystem"`
		Timestamp   int64    `json:"timestamp"`
	}
	if err := json.Unmarshal(rec.body, &body); err != nil {
		t.Fatalf("body is not JSON: %v", err)
	}
	if body.Name != row.Marker.Title() {
		t.Errorf("name = %q, want %q", body.Name, row.Marker.Title())
	}
	if len(body.Application) != 1 || body.Application[0] != "prod" {
		t.Errorf("application = %v, want [prod]", body.Application)
	}
	if len(body.Subsystem) != 1 || body.Subsystem[0] != "api" {
		t.Errorf("subsystem = %v, want [api]", body.Subsystem)
	}
	if want := row.Marker.At.UnixMilli(); body.Timestamp != want {
		t.Errorf("timestamp = %d, want %d", body.Timestamp, want)
	}
}

func TestCoralogixSinkUsesTheApplicationOverride(t *testing.T) {
	srv, rec := newCoralogixTestServer(t, http.StatusOK)
	row := coralogixTestRow()
	row.Coralogix.Application = "shop"
	if err := coralogixTestSink(srv).Send(context.Background(), row); err != nil {
		t.Fatalf("Send() = %v, want nil", err)
	}
	var body struct {
		Application []string `json:"application"`
	}
	if err := json.Unmarshal(rec.body, &body); err != nil {
		t.Fatalf("body is not JSON: %v", err)
	}
	if len(body.Application) != 1 || body.Application[0] != "shop" {
		t.Errorf("application = %v, want [shop]", body.Application)
	}
}

func TestCoralogixSinkMapsStatuses(t *testing.T) {
	cases := []struct {
		status    int
		wantErr   bool
		permanent bool
	}{
		{http.StatusOK, false, false},
		{http.StatusNoContent, false, false},
		{http.StatusBadRequest, true, true},
		{http.StatusUnauthorized, true, true},
		{http.StatusForbidden, true, true},
		{http.StatusNotFound, true, true},
		{http.StatusUnprocessableEntity, true, true},
		{http.StatusTooManyRequests, true, false},
		{http.StatusInternalServerError, true, false},
		{http.StatusServiceUnavailable, true, false},
		{http.StatusMovedPermanently, true, true},
		{http.StatusFound, true, true},
	}
	for _, tc := range cases {
		srv, rec := newCoralogixTestServer(t, tc.status)
		if tc.status >= 300 && tc.status < 400 {
			rec.location = "/elsewhere"
		}
		err := coralogixTestSink(srv).Send(context.Background(), coralogixTestRow())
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

func TestCoralogixSinkSecretFailures(t *testing.T) {
	cases := map[string]func(context.Context, string) (string, error){
		"nil source": nil,
		"error": func(context.Context, string) (string, error) {
			return "", errors.New("secret \"coralogix_key\" could not be read")
		},
		"empty value": func(context.Context, string) (string, error) { return "", nil },
	}
	for name, secret := range cases {
		srv, rec := newCoralogixTestServer(t, http.StatusOK)
		sink := coralogixTestSink(srv)
		sink.Secret = secret
		err := sink.Send(context.Background(), coralogixTestRow())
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

func TestCoralogixSinkTransportFailure(t *testing.T) {
	srv, _ := newCoralogixTestServer(t, http.StatusOK)
	srv.Close()
	err := coralogixTestSink(srv).Send(context.Background(), coralogixTestRow())
	var marker *MarkerError
	if !errors.As(err, &marker) {
		t.Fatalf("Send() = %v, want a *MarkerError", err)
	}
	if marker.Code != "could not reach Coralogix" || marker.Permanent {
		t.Errorf("got code %q permanent %v", marker.Code, marker.Permanent)
	}
}

func TestCoralogixSinkNeverPutsTheKeyInAnError(t *testing.T) {
	srv, _ := newCoralogixTestServer(t, http.StatusUnauthorized)
	err := coralogixTestSink(srv).Send(context.Background(), coralogixTestRow())
	assertNoKeyInError(t, "401", err)

	closed, _ := newCoralogixTestServer(t, http.StatusOK)
	closed.Close()
	err = coralogixTestSink(closed).Send(context.Background(), coralogixTestRow())
	assertNoKeyInError(t, "transport", err)
}

func assertNoKeyInError(t *testing.T, label string, err error) {
	t.Helper()
	var marker *MarkerError
	if !errors.As(err, &marker) {
		t.Fatalf("%s: Send() = %v, want a *MarkerError", label, err)
	}
	if strings.Contains(err.Error(), coralogixTestKey) || strings.Contains(marker.Detail, coralogixTestKey) {
		t.Errorf("%s: the key appears in the error: %q / %q", label, err.Error(), marker.Detail)
	}
}

func TestCoralogixSinkRowWithoutBlockIsPermanent(t *testing.T) {
	srv, rec := newCoralogixTestServer(t, http.StatusOK)
	row := coralogixTestRow()
	row.Coralogix = nil
	err := coralogixTestSink(srv).Send(context.Background(), row)
	var marker *MarkerError
	if !errors.As(err, &marker) || marker.Code != "bad marker" || !marker.Permanent {
		t.Fatalf("Send() = %v, want a permanent bad marker", err)
	}
	if rec.calls != 0 {
		t.Errorf("the server got %d requests, want none", rec.calls)
	}
}

func TestCoralogixAPIBaseIsTheRegionHost(t *testing.T) {
	if got := spec.CoralogixAPIBase("eu2"); got != "https://api.eu2.coralogix.com" {
		t.Errorf("CoralogixAPIBase(eu2) = %q", got)
	}
}
