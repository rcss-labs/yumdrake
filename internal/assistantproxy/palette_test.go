package assistantproxy

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"reflect"
	"testing"
)

func TestPalettePostsToV1PaletteWithTheKey(t *testing.T) {
	req := goldenPaletteRequest()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodPost || r.URL.Path != "/v1/palette" {
			t.Errorf("got %s %s, want POST /v1/palette", r.Method, r.URL.Path)
		}
		if r.Header.Get("Authorization") != "Bearer "+testKey {
			t.Errorf("bad authorization header")
		}
		var got PaletteRequest
		if err := json.NewDecoder(r.Body).Decode(&got); err != nil {
			t.Errorf("body is not a palette request: %v", err)
		}
		if !reflect.DeepEqual(got, req) {
			t.Errorf("body\n got %+v\nwant %+v", got, req)
		}
		_ = json.NewEncoder(w).Encode(PaletteResult{Outcome: PaletteDone})
	}))
	defer srv.Close()
	c, err := New(srv.URL, testKey, nil)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := c.Palette(context.Background(), req); err != nil {
		t.Fatalf("palette: %v", err)
	}
}

func TestPaletteDecodesTheResult(t *testing.T) {
	want := goldenPaletteResult()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_ = json.NewEncoder(w).Encode(want)
	}))
	defer srv.Close()
	c, err := New(srv.URL, testKey, nil)
	if err != nil {
		t.Fatal(err)
	}
	got, err := c.Palette(context.Background(), goldenPaletteRequest())
	if err != nil {
		t.Fatalf("palette: %v", err)
	}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("result\n got %+v\nwant %+v", got, want)
	}
}

func TestPaletteNon200IsAnError(t *testing.T) {
	cases := []struct {
		status      int
		unavailable bool
	}{
		{http.StatusInternalServerError, true},
		{http.StatusForbidden, false},
	}
	for _, tc := range cases {
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			http.Error(w, "no", tc.status)
		}))
		c, _ := New(srv.URL, testKey, nil)
		_, err := c.Palette(context.Background(), goldenPaletteRequest())
		srv.Close()
		if err == nil {
			t.Fatalf("status %d was accepted", tc.status)
		}
		if tc.unavailable && !errors.Is(err, ErrUnavailable) {
			t.Fatalf("status %d: got %v, want ErrUnavailable", tc.status, err)
		}
	}
}

func TestPaletteUnreadableAnswerIsUnavailable(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = io.WriteString(w, "not json")
	}))
	defer srv.Close()
	c, _ := New(srv.URL, testKey, nil)
	_, err := c.Palette(context.Background(), goldenPaletteRequest())
	if !errors.Is(err, ErrUnavailable) {
		t.Fatalf("got %v, want ErrUnavailable", err)
	}
}
