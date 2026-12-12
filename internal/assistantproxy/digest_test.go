package assistantproxy

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"reflect"
	"strings"
	"testing"
)

const digestTestFacts = "Team #payments, 2026-12-05 to 2026-12-12.\nShipped: run 42, Payments API to prod-eu.\n"

func digestTestRequest() DigestRequest {
	req := goldenDigestRequest()
	req.Facts = digestTestFacts
	return req
}

func TestDigestPostsTheRequestAndReadsTheResult(t *testing.T) {
	want := DigestResult{Outcome: DigestDone, Text: "*Week* summary", UnitsIn: 120, UnitsOut: 30}
	req := digestTestRequest()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodPost || r.URL.Path != "/v1/digest" {
			t.Errorf("got %s %s, want POST /v1/digest", r.Method, r.URL.Path)
		}
		if r.Header.Get("Authorization") != "Bearer "+testKey {
			t.Errorf("bad authorization header")
		}
		if r.Header.Get("Content-Type") != "application/json" {
			t.Errorf("content type %q", r.Header.Get("Content-Type"))
		}
		var got DigestRequest
		if err := json.NewDecoder(r.Body).Decode(&got); err != nil {
			t.Errorf("body is not a digest request: %v", err)
		}
		if !reflect.DeepEqual(got, req) {
			t.Errorf("body\n got %+v\nwant %+v", got, req)
		}
		_ = json.NewEncoder(w).Encode(want)
	}))
	defer srv.Close()
	c, err := New(srv.URL, testKey, nil)
	if err != nil {
		t.Fatal(err)
	}
	got, err := c.Digest(context.Background(), req)
	if err != nil {
		t.Fatalf("digest: %v", err)
	}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("result\n got %+v\nwant %+v", got, want)
	}
}

func TestDigestMapsServerErrorsToUnavailable(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		http.Error(w, "down", http.StatusInternalServerError)
	}))
	defer srv.Close()
	c, _ := New(srv.URL, testKey, nil)
	_, err := c.Digest(context.Background(), digestTestRequest())
	if !errors.Is(err, ErrUnavailable) {
		t.Fatalf("got %v, want ErrUnavailable", err)
	}
}

func TestDigestRejectsAnUnreadableAnswer(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = io.WriteString(w, "not json")
	}))
	defer srv.Close()
	c, _ := New(srv.URL, testKey, nil)
	_, err := c.Digest(context.Background(), digestTestRequest())
	if !errors.Is(err, ErrUnavailable) {
		t.Fatalf("got %v, want ErrUnavailable", err)
	}
}

func TestDigestErrorHoldsNoKeyOrFacts(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusBadRequest)
		_, _ = io.WriteString(w, testKey+" "+digestTestFacts)
	}))
	defer srv.Close()
	c, _ := New(srv.URL, testKey, nil)
	_, err := c.Digest(context.Background(), digestTestRequest())
	if err == nil {
		t.Fatal("a 400 answer was accepted")
	}
	if strings.Contains(err.Error(), testKey) || strings.Contains(err.Error(), "payments") {
		t.Fatalf("error text holds the key or the facts: %v", err)
	}
}

func TestWeeklyDigestIsNotAChatTask(t *testing.T) {
	if KnownTask(TaskWeeklyDigest) {
		t.Fatalf("%q is a chat task; it must not be", TaskWeeklyDigest)
	}
}
