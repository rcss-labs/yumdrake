package metrics

import (
	"bytes"
	"context"
	"errors"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"os"
	"regexp"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

const testMetricsToken = "test-metrics-token-0123456789abcdef0123"

var testFamilies = []Family{{
	Name: "yumdrake_runners_active", Help: "Runners seen.", Kind: PromGauge,
	Series: []Series{{Value: 3}},
}}

type fakeClock struct {
	mu sync.Mutex
	t  time.Time
}

func (c *fakeClock) now() time.Time {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.t
}

func (c *fakeClock) advance(d time.Duration) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.t = c.t.Add(d)
}

func serve(h http.Handler, method, auth string) *httptest.ResponseRecorder {
	req := httptest.NewRequest(method, "/metrics", nil)
	if auth != "" {
		req.Header.Set("Authorization", auth)
	}
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	return rec
}

func countingCollect(calls *atomic.Int32) func(context.Context) ([]Family, error) {
	return func(context.Context) ([]Family, error) {
		calls.Add(1)
		return testFamilies, nil
	}
}

func TestHandlerServesTheExposition(t *testing.T) {
	var calls atomic.Int32
	h := NewPromHandler(PromHandlerOptions{Collect: countingCollect(&calls)})
	rec := serve(h, http.MethodGet, "")
	if rec.Code != http.StatusOK {
		t.Fatalf("status = %d, want 200", rec.Code)
	}
	if got := rec.Header().Get("Content-Type"); got != PromContentType {
		t.Fatalf("content type = %q, want %q", got, PromContentType)
	}
	if !strings.Contains(rec.Body.String(), "yumdrake_runners_active") {
		t.Fatalf("body lacks the family: %q", rec.Body.String())
	}
}

func TestHandlerCachesForTTL(t *testing.T) {
	var calls atomic.Int32
	clock := &fakeClock{t: time.Unix(1000, 0)}
	h := NewPromHandler(PromHandlerOptions{
		Collect: countingCollect(&calls), TTL: 10 * time.Second, Now: clock.now,
	})
	serve(h, http.MethodGet, "")
	clock.advance(9 * time.Second)
	serve(h, http.MethodGet, "")
	if got := calls.Load(); got != 1 {
		t.Fatalf("collections within the TTL = %d, want 1", got)
	}
	clock.advance(2 * time.Second)
	serve(h, http.MethodGet, "")
	if got := calls.Load(); got != 2 {
		t.Fatalf("collections after the TTL = %d, want 2", got)
	}
}

func TestHandlerSerialisesConcurrentScrapes(t *testing.T) {
	var calls atomic.Int32
	h := NewPromHandler(PromHandlerOptions{
		Collect: func(context.Context) ([]Family, error) {
			calls.Add(1)
			time.Sleep(150 * time.Millisecond)
			return testFamilies, nil
		},
	})
	const n = 20
	bodies := make([]string, n)
	codes := make([]int, n)
	var wg sync.WaitGroup
	for i := range n {
		wg.Add(1)
		go func() {
			defer wg.Done()
			rec := serve(h, http.MethodGet, "")
			bodies[i], codes[i] = rec.Body.String(), rec.Code
		}()
	}
	wg.Wait()
	if got := calls.Load(); got != 1 {
		t.Fatalf("collections = %d, want 1", got)
	}
	for i := range n {
		if codes[i] != http.StatusOK || bodies[i] != bodies[0] {
			t.Fatalf("answer %d differs: %d %q vs %q", i, codes[i], bodies[i], bodies[0])
		}
	}
}

func TestHandlerRequiresTheToken(t *testing.T) {
	var calls atomic.Int32
	h := NewPromHandler(PromHandlerOptions{Collect: countingCollect(&calls), Token: testMetricsToken})
	bad := map[string]string{
		"no header":    "",
		"basic":        "Basic dXNlcjpwYXNz",
		"wrong":        "Bearer test-metrics-token-ffffffffffffffffffff",
		"prefix":       "Bearer " + testMetricsToken[:len(testMetricsToken)-1],
		"longer":       "Bearer " + testMetricsToken + "x",
		"bare token":   testMetricsToken,
		"empty bearer": "Bearer ",
	}
	var firstBody string
	for name, auth := range bad {
		rec := serve(h, http.MethodGet, auth)
		if rec.Code != http.StatusUnauthorized {
			t.Fatalf("%s: status = %d, want 401", name, rec.Code)
		}
		if got := rec.Header().Get("WWW-Authenticate"); got != "Bearer" {
			t.Fatalf("%s: WWW-Authenticate = %q", name, got)
		}
		if firstBody == "" {
			firstBody = rec.Body.String()
		} else if rec.Body.String() != firstBody {
			t.Fatalf("%s: body differs between failures, which hints at the reason", name)
		}
		if strings.Contains(rec.Body.String(), testMetricsToken) {
			t.Fatalf("%s: the token was echoed", name)
		}
	}
	if calls.Load() != 0 {
		t.Fatalf("Collect ran %d times for refused requests", calls.Load())
	}
	if rec := serve(h, http.MethodGet, "Bearer "+testMetricsToken); rec.Code != http.StatusOK {
		t.Fatalf("right token: status = %d, want 200", rec.Code)
	}

	open := NewPromHandler(PromHandlerOptions{Collect: countingCollect(&calls)})
	if rec := serve(open, http.MethodGet, ""); rec.Code != http.StatusOK {
		t.Fatalf("no token configured: status = %d, want 200", rec.Code)
	}
}

func TestHandlerRefusesOtherMethods(t *testing.T) {
	var calls atomic.Int32
	h := NewPromHandler(PromHandlerOptions{Collect: countingCollect(&calls)})
	for _, m := range []string{http.MethodPost, http.MethodDelete, http.MethodPut} {
		rec := serve(h, m, "")
		if rec.Code != http.StatusMethodNotAllowed {
			t.Fatalf("%s: status = %d, want 405", m, rec.Code)
		}
		if !strings.Contains(rec.Header().Get("Allow"), "GET") {
			t.Fatalf("%s: Allow = %q", m, rec.Header().Get("Allow"))
		}
	}
	if calls.Load() != 0 {
		t.Fatalf("Collect ran for a refused method")
	}
	if rec := serve(h, http.MethodHead, ""); rec.Code != http.StatusOK || rec.Body.Len() != 0 {
		t.Fatalf("HEAD: status = %d, body length = %d", rec.Code, rec.Body.Len())
	}
}

func TestHandlerAnswers503WhenCollectFails(t *testing.T) {
	var calls atomic.Int32
	var fail atomic.Bool
	clock := &fakeClock{t: time.Unix(1000, 0)}
	h := NewPromHandler(PromHandlerOptions{
		Collect: func(context.Context) ([]Family, error) {
			calls.Add(1)
			if fail.Load() {
				return nil, errors.New("database is down")
			}
			return testFamilies, nil
		},
		TTL: 10 * time.Second, Now: clock.now,
		Log: slog.New(slog.NewTextHandler(&bytes.Buffer{}, nil)),
	})

	fail.Store(true)
	rec := serve(h, http.MethodGet, "")
	if rec.Code != http.StatusServiceUnavailable || strings.TrimSpace(rec.Body.String()) != "metrics are unavailable" {
		t.Fatalf("failure: %d %q", rec.Code, rec.Body.String())
	}
	fail.Store(false)
	if rec := serve(h, http.MethodGet, ""); rec.Code != http.StatusServiceUnavailable {
		t.Fatalf("request right after a failure: status = %d, want 503 (the failure is cached for a second)", rec.Code)
	}
	if calls.Load() != 1 {
		t.Fatalf("collections = %d, want 1", calls.Load())
	}
	clock.advance(time.Second)
	if rec := serve(h, http.MethodGet, ""); rec.Code != http.StatusOK {
		t.Fatalf("request a second after a failure: status = %d, want 200 (retry)", rec.Code)
	}
	if calls.Load() != 2 {
		t.Fatalf("collections = %d, want 2", calls.Load())
	}

	clock.advance(11 * time.Second)
	fail.Store(true)
	rec = serve(h, http.MethodGet, "")
	if rec.Code != http.StatusServiceUnavailable || strings.Contains(rec.Body.String(), "yumdrake_runners_active") {
		t.Fatalf("after success then failure: %d %q (old body served)", rec.Code, rec.Body.String())
	}
}

func TestHandlerCollectSurvivesACancelledRequest(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	var seen error
	var deadline bool
	h := NewPromHandler(PromHandlerOptions{
		Collect: func(c context.Context) ([]Family, error) {
			cancel()
			_, deadline = c.Deadline()
			seen = c.Err()
			return testFamilies, nil
		},
	})
	req := httptest.NewRequest(http.MethodGet, "/metrics", nil).WithContext(ctx)
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	if seen != nil {
		t.Fatalf("Collect's context ended with the request: %v", seen)
	}
	if !deadline {
		t.Fatalf("Collect's context has no timeout")
	}
	if rec.Code != http.StatusOK {
		t.Fatalf("status = %d, want 200", rec.Code)
	}
}

func TestHandlerNeverLogsTheToken(t *testing.T) {
	var logs bytes.Buffer
	h := NewPromHandler(PromHandlerOptions{
		Collect: func(context.Context) ([]Family, error) { return nil, errors.New("boom") },
		Token:   testMetricsToken,
		Log:     slog.New(slog.NewTextHandler(&logs, &slog.HandlerOptions{Level: slog.LevelDebug})),
	})
	wrong := "test-metrics-token-ffffffffffffffffffff"
	serve(h, http.MethodGet, "Bearer "+wrong)
	serve(h, http.MethodGet, "Bearer "+testMetricsToken)
	if logs.Len() == 0 {
		t.Fatalf("expected an error line for the failed collection")
	}
	for _, secret := range []string{testMetricsToken, wrong} {
		if strings.Contains(logs.String(), secret) {
			t.Fatalf("a token reached the log")
		}
	}
}

func TestHandlerSharesAFailingCollectionAmongConcurrentScrapes(t *testing.T) {
	const scrapers = 8
	var calls atomic.Int32
	release := make(chan struct{})
	clock := &fakeClock{t: time.Unix(1000, 0)}
	h := NewPromHandler(PromHandlerOptions{
		Collect: func(context.Context) ([]Family, error) {
			calls.Add(1)
			<-release
			return nil, errors.New("database is down")
		},
		Now: clock.now,
		Log: slog.New(slog.NewTextHandler(&bytes.Buffer{}, nil)),
	})
	codes := make(chan int, scrapers)
	var started sync.WaitGroup
	for range scrapers {
		started.Add(1)
		go func() {
			started.Done()
			codes <- serve(h, http.MethodGet, "").Code
		}()
	}
	started.Wait()
	time.Sleep(50 * time.Millisecond) // let the scrapes queue behind the collection
	close(release)
	for range scrapers {
		if code := <-codes; code != http.StatusServiceUnavailable {
			t.Fatalf("status = %d, want 503", code)
		}
	}
	if calls.Load() != 1 {
		t.Fatalf("collections = %d, want 1 shared by every waiting scrape", calls.Load())
	}
	clock.advance(time.Second)
	if code := serve(h, http.MethodGet, "").Code; code != http.StatusServiceUnavailable {
		t.Fatalf("retry status = %d, want 503 (still failing)", code)
	}
	if calls.Load() != 2 {
		t.Fatalf("collections = %d, want 2 (a scrape a second later retries)", calls.Load())
	}
}

// The comparison must stay constant-time; no behavioural test can see timing,
// so guard the source.
func TestHandlerComparesTheTokenInConstantTime(t *testing.T) {
	src, err := os.ReadFile("promhandler.go")
	if err != nil {
		t.Fatal(err)
	}
	text := string(src)
	if !strings.Contains(text, "subtle.ConstantTimeCompare(") {
		t.Error("promhandler.go does not use subtle.ConstantTimeCompare")
	}
	// Testing the token for emptiness (o.Token == "") is fine; comparing it
	// with anything else is not.
	comparison := regexp.MustCompile(`(==|!=)\s*o\.Token\b|\bo\.Token\s*(==|!=)\s*[^"\s]`)
	if m := comparison.FindString(text); m != "" {
		t.Errorf("promhandler.go compares the token with an operator: %q", m)
	}
}
