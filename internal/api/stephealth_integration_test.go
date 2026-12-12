//go:build integration

package api

import (
	"encoding/json"
	"fmt"
	"net/http"
	"testing"
)

func TestStepHealthValidatesDaysLabelAndEnvironment(t *testing.T) {
	f := newRunFixture(t)
	const path = "/api/v1/analytics/step-health"
	for _, tc := range []struct{ query, message string }{
		{"?days=0", "days must be 7, 14 or 30"},
		{"?days=10", "days must be 7, 14 or 30"},
		{"?days=abc", "days must be 7, 14 or 30"},
		{"?label=nowhere", "unknown label"},
		{"?environment=nowhere", "unknown environment"},
		{fmt.Sprintf("?label=dev&environment=%s", prodEnvironment), "environment is not in that label"},
	} {
		code, body := f.get(f.adminToken, path+tc.query)
		if code != http.StatusBadRequest || errorCode(t, body) != "invalid" || errorMessage(body) != tc.message {
			t.Errorf("%s = %d %v, want 400 invalid %q", tc.query, code, body, tc.message)
		}
	}
	for _, query := range []string{
		"",
		"?days=7",
		"?label=prod",
		fmt.Sprintf("?environment=%s", devEnvironment),
		fmt.Sprintf("?label=dev&environment=%s&days=30", devEnvironment),
	} {
		if code, body := f.get(f.adminToken, path+query); code != http.StatusOK {
			t.Errorf("%s = %d %v, want 200", query, code, body)
		}
	}
}

func TestStepHealthWithNoRunsAnswersEmptySteps(t *testing.T) {
	f := newRunFixture(t)
	code, raw := f.doRaw("GET", "/api/v1/analytics/step-health", f.adminToken, nil)
	if code != http.StatusOK {
		t.Fatalf("step-health = %d %s", code, raw)
	}
	var body map[string]json.RawMessage
	if err := json.Unmarshal(raw, &body); err != nil {
		t.Fatalf("decode: %v", err)
	}
	if string(body["steps"]) != "[]" {
		t.Errorf("steps = %s, want []", body["steps"])
	}
	if body["from"] == nil || body["to"] == nil {
		t.Errorf("from and to must be present, got %s", raw)
	}
}

func TestStepFailingRunsValidatesUseAndLimit(t *testing.T) {
	f := newRunFixture(t)
	const path = "/api/v1/analytics/step-health/failures"
	for _, tc := range []struct{ query, message string }{
		{"", "use is required"},
		{"?use=", "use is required"},
		{"?use=verify&limit=0", "limit must be between 1 and 50"},
		{"?use=verify&limit=51", "limit must be between 1 and 50"},
		{"?use=verify&limit=x", "limit must be between 1 and 50"},
		{"?use=verify&days=10", "days must be 7, 14 or 30"},
	} {
		code, body := f.get(f.adminToken, path+tc.query)
		if code != http.StatusBadRequest || errorCode(t, body) != "invalid" || errorMessage(body) != tc.message {
			t.Errorf("%q = %d %v, want 400 invalid %q", tc.query, code, body, tc.message)
		}
	}
	code, raw := f.doRaw("GET", path+"?use=verify&service=", f.adminToken, nil)
	if code != http.StatusOK {
		t.Fatalf("failing runs = %d %s", code, raw)
	}
	var body map[string]json.RawMessage
	if err := json.Unmarshal(raw, &body); err != nil {
		t.Fatalf("decode: %v", err)
	}
	if string(body["runs"]) != "[]" {
		t.Errorf("runs = %s, want []", body["runs"])
	}
}
