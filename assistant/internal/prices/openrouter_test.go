package prices

import (
	"context"
	"net/http"
	"net/http/httptest"
	"os"
	"testing"
	"time"

	"github.com/rcss-labs/yumdrake/assistant/internal/wire"
)

func openRouterServer(t *testing.T) *httptest.Server {
	t.Helper()
	body, err := os.ReadFile("testdata/openrouter_models.json")
	if err != nil {
		t.Fatal(err)
	}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") != "" {
			t.Error("the price lookup sent a credential to a public list")
		}
		_, _ = w.Write(body)
	}))
	t.Cleanup(srv.Close)
	return srv
}

func TestOpenRouterAnthropicSonnet55(t *testing.T) {
	srv := openRouterServer(t)
	rows := OpenRouter{URL: srv.URL}.Lookup(context.Background(), "anthropic", []string{"claude-sonnet-5-5"})
	want := wire.PriceRow{Model: "claude-sonnet-5-5", In: 2, Out: 10, Source: wire.PriceSourceOpenRouter, Found: true}
	if len(rows) != 1 || rows[0] != want {
		t.Fatalf("rows = %+v, want [%+v]", rows, want)
	}
}

func TestOpenRouterIgnoresVariantRows(t *testing.T) {
	srv := openRouterServer(t)
	rows := OpenRouter{URL: srv.URL}.Lookup(context.Background(), "openai", []string{"gpt-5"})
	// The :free row costs 0; the plain row costs 1.25 / 10.
	if len(rows) != 1 || rows[0].In != 1.25 || rows[0].Out != 10 || !rows[0].Found {
		t.Fatalf("rows = %+v, want gpt-5 at 1.25 / 10", rows)
	}
	rows = OpenRouter{URL: srv.URL}.Lookup(context.Background(), "openai", []string{"gpt-5:free"})
	if rows[0].Found {
		t.Fatalf("a model id with a variant tag was priced: %+v", rows[0])
	}
}

func TestOpenRouterGeminiUsesTheGooglePrefix(t *testing.T) {
	srv := openRouterServer(t)
	rows := OpenRouter{URL: srv.URL}.Lookup(context.Background(), "gemini", []string{"gemini-2.5-pro"})
	if len(rows) != 1 || !rows[0].Found || rows[0].In != 1.25 || rows[0].Out != 10 {
		t.Fatalf("rows = %+v", rows)
	}
}

func TestOpenRouterUnknownAndNegativePricesAreNotFound(t *testing.T) {
	srv := openRouterServer(t)
	rows := OpenRouter{URL: srv.URL}.Lookup(context.Background(), "gemini", []string{"gemini-9-ultra", "gemini-broken"})
	if len(rows) != 2 {
		t.Fatalf("rows = %+v, want two", rows)
	}
	for _, row := range rows {
		if row.Found || row.Error == "" {
			t.Errorf("row %+v, want found false with an error", row)
		}
	}
}

func TestOpenRouterServerErrorGivesErrorRowsNotAPanic(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		http.Error(w, "boom", http.StatusInternalServerError)
	}))
	defer srv.Close()
	rows := OpenRouter{URL: srv.URL}.Lookup(context.Background(), "anthropic", []string{"claude-sonnet-5-5"})
	if len(rows) != 1 || rows[0].Found || rows[0].Error == "" {
		t.Fatalf("rows = %+v, want one error row", rows)
	}
}

func TestOpenRouterTimeoutGivesErrorRows(t *testing.T) {
	release := make(chan struct{})
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		select {
		case <-release:
		case <-r.Context().Done():
		}
	}))
	defer srv.Close()
	defer close(release)
	client := &http.Client{Timeout: 50 * time.Millisecond}
	rows := OpenRouter{URL: srv.URL, Client: client}.Lookup(context.Background(), "anthropic", []string{"claude-sonnet-5-5"})
	if len(rows) != 1 || rows[0].Found || rows[0].Error == "" {
		t.Fatalf("rows = %+v, want one error row", rows)
	}
}

func TestOpenRouterAnswerOverTheSizeCapIsRefused(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		_, _ = w.Write([]byte(`{"data":[`))
		chunk := make([]byte, 1<<20)
		for i := range chunk {
			chunk[i] = ' '
		}
		for i := 0; i < 6; i++ {
			_, _ = w.Write(chunk)
		}
		_, _ = w.Write([]byte(`]}`))
	}))
	defer srv.Close()
	rows := OpenRouter{URL: srv.URL}.Lookup(context.Background(), "anthropic", []string{"claude-sonnet-5-5"})
	if len(rows) != 1 || rows[0].Found || rows[0].Error == "" {
		t.Fatalf("rows = %+v, want an error row for an answer over 5 MB", rows)
	}
}
