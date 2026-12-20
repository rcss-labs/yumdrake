package assistantproxy

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"reflect"
	"testing"
)

func TestPricesPostsToV1PricesWithTheKey(t *testing.T) {
	req := goldenPricesRequest()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodPost || r.URL.Path != "/v1/prices" {
			t.Errorf("got %s %s, want POST /v1/prices", r.Method, r.URL.Path)
		}
		if r.Header.Get("Authorization") != "Bearer "+testKey {
			t.Errorf("bad authorization header")
		}
		var got PricesRequest
		if err := json.NewDecoder(r.Body).Decode(&got); err != nil {
			t.Errorf("body is not a prices request: %v", err)
		}
		if !reflect.DeepEqual(got, req) {
			t.Errorf("body\n got %+v\nwant %+v", got, req)
		}
		_ = json.NewEncoder(w).Encode(goldenPricesResult())
	}))
	defer srv.Close()
	c, err := New(srv.URL, testKey, nil)
	if err != nil {
		t.Fatal(err)
	}
	got, err := c.Prices(context.Background(), req)
	if err != nil {
		t.Fatalf("prices: %v", err)
	}
	if !reflect.DeepEqual(got, goldenPricesResult()) {
		t.Fatalf("result\n got %+v\nwant %+v", got, goldenPricesResult())
	}
}

func TestPricesAnOlderAssistantWithoutTheRouteIsErrNotFound(t *testing.T) {
	srv := httptest.NewServer(http.NotFoundHandler())
	defer srv.Close()
	c, err := New(srv.URL, testKey, nil)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := c.Prices(context.Background(), goldenPricesRequest()); !errors.Is(err, ErrNotFound) {
		t.Fatalf("err = %v, want ErrNotFound", err)
	}
}

func TestPricesServerErrorIsUnavailable(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		http.Error(w, "boom", http.StatusInternalServerError)
	}))
	defer srv.Close()
	c, err := New(srv.URL, testKey, nil)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := c.Prices(context.Background(), goldenPricesRequest()); !errors.Is(err, ErrUnavailable) {
		t.Fatalf("err = %v, want ErrUnavailable", err)
	}
}
