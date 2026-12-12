package backupcheck

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

const fakeSlackPath = "/services/T000/B000/fake-secret"

func TestPostFailureSendsText(t *testing.T) {
	var gotMethod, gotContentType, gotText string
	srv := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		gotMethod = r.Method
		gotContentType = r.Header.Get("Content-Type")
		var body struct {
			Text string `json:"text"`
		}
		if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
			t.Errorf("decode body: %v", err)
		}
		gotText = body.Text
		w.WriteHeader(http.StatusOK)
	}))
	defer srv.Close()

	err := PostFailure(context.Background(), srv.Client(), srv.URL+fakeSlackPath, "backup failed")
	if err != nil {
		t.Fatalf("PostFailure: %v", err)
	}
	if gotMethod != http.MethodPost {
		t.Errorf("method = %q, want POST", gotMethod)
	}
	if gotContentType != "application/json" {
		t.Errorf("Content-Type = %q, want application/json", gotContentType)
	}
	if gotText != "backup failed" {
		t.Errorf("text = %q, want %q", gotText, "backup failed")
	}
}

func TestPostFailureRejectsHTTP(t *testing.T) {
	const want = "must be https"
	for _, raw := range []string{"http://hooks.example.test/x", ""} {
		err := PostFailure(context.Background(), nil, raw, "backup failed")
		if err == nil || !strings.Contains(err.Error(), want) {
			t.Errorf("PostFailure(%q) error = %v, want error containing %q", raw, err, want)
		}
	}
}

func TestPostFailureNon2xx(t *testing.T) {
	srv := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusNotFound)
	}))
	defer srv.Close()

	err := PostFailure(context.Background(), srv.Client(), srv.URL+fakeSlackPath, "backup failed")
	if err == nil {
		t.Fatal("PostFailure: want error for HTTP 404, got nil")
	}
	if err.Error() != "slack webhook: HTTP 404" {
		t.Errorf("error = %q, want %q", err.Error(), "slack webhook: HTTP 404")
	}
	if strings.Contains(err.Error(), "fake-secret") {
		t.Errorf("error leaks webhook path: %q", err.Error())
	}
}

func TestPostFailureTransportErrorHidesURL(t *testing.T) {
	srv := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusOK)
	}))
	webhookURL := srv.URL + fakeSlackPath
	srv.Close()

	err := PostFailure(context.Background(), srv.Client(), webhookURL, "backup failed")
	if err == nil {
		t.Fatal("PostFailure: want transport error after server close, got nil")
	}
	// The secret is the webhook's path; the host in a dial error is not secret.
	for _, leak := range []string{"fake-secret", "/services/"} {
		if strings.Contains(err.Error(), leak) {
			t.Errorf("error leaks webhook path (%q): %q", leak, err.Error())
		}
	}
}
