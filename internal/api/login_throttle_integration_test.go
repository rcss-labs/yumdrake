//go:build integration

package api

import (
	"context"
	"net/http"
	"net/http/httptest"
	"net/netip"
	"strconv"
	"strings"
	"testing"
	"time"
)

// proxiedNetwork holds the peer address httptest gives every request, so a
// test can play different clients with X-Forwarded-For.
var proxiedNetwork = []netip.Prefix{netip.MustParsePrefix("192.0.2.0/24")}

func (h *harness) trustTestProxy() {
	h.t.Helper()
	h.rebuild(func(d *Deps) { d.TrustedProxies = proxiedNetwork })
}

func (h *harness) loginFrom(source, email, password string) *httptest.ResponseRecorder {
	h.t.Helper()
	return h.login(email, password, func(r *sent) { r.forwardedFor = source })
}

// One source cannot lock an email for everybody else: the failures are counted
// per email and source.
func TestLockoutIsPerSource(t *testing.T) {
	h := newHarness(t)
	h.trustTestProxy()
	user := h.newUser("persource")
	for i := range maxLoginFailures {
		h.expect(h.loginFrom("198.51.100.1", user.Email, "wrong "+strconv.Itoa(i)), http.StatusUnauthorized, "unauthorized")
	}
	// Control: the source that failed is locked, even with the right password.
	h.expect(h.loginFrom("198.51.100.1", user.Email, testPassword), http.StatusTooManyRequests, "")
	// Another source signs in.
	h.expect(h.loginFrom("198.51.100.2", user.Email, testPassword), http.StatusOK, "")
}

func TestSprayFromOneSourceIsThrottled(t *testing.T) {
	h := newHarness(t)
	h.trustTestProxy()
	for i := range maxLoginsPerSource {
		h.expect(h.loginFrom("198.51.100.7", uniqueEmail(t, "spray"+strconv.Itoa(i)), "guess"), http.StatusUnauthorized, "unauthorized")
	}
	rec := h.loginFrom("198.51.100.7", uniqueEmail(t, "spray-over"), "guess")
	h.expect(rec, http.StatusTooManyRequests, "")
	if rec.Header().Get("Retry-After") == "" {
		t.Error("the throttled request has no Retry-After")
	}
	// Another source is not affected, and a throttled request ran no password check.
	user := h.newUser("sprayother")
	h.expect(h.loginFrom("198.51.100.8", user.Email, testPassword), http.StatusOK, "")
}

// A successful sign-in counts against its source too.
func TestSuccessfulSignInsCountPerSource(t *testing.T) {
	h := newHarness(t)
	h.trustTestProxy()
	user := h.newUser("successcount")
	for range maxLoginsPerSource {
		h.expect(h.loginFrom("198.51.100.9", user.Email, testPassword), http.StatusOK, "")
	}
	rec := h.loginFrom("198.51.100.9", user.Email, testPassword)
	h.expect(rec, http.StatusTooManyRequests, "")
	// The limit counts every sign-in of the address, so the message says that and not "failed".
	if got := messageOf(rec); !strings.HasPrefix(got, "too many sign-ins from this address; try again in ") || !strings.HasSuffix(got, " minutes") && !strings.HasSuffix(got, " minute") {
		t.Errorf("message = %q, want it to say too many sign-ins from this address and how long to wait", got)
	}
}

func TestBackstopLocksAnEmailAcrossSources(t *testing.T) {
	h := newHarness(t)
	h.trustTestProxy()
	user := h.newUser("backstop")
	// Seed the backstop at its limit, as many sources working together would.
	_, backstop := LoginFailureKeys(h.deps.KeyPrefix, user.Email)
	err := h.valkey.Do(context.Background(),
		h.valkey.B().Set().Key(backstop).Value(strconv.Itoa(maxLoginFailuresAllSources)).Ex(time.Minute).Build()).Error()
	if err != nil {
		t.Fatalf("seed the backstop: %v", err)
	}
	rec := h.loginFrom("198.51.100.20", user.Email, testPassword)
	h.expect(rec, http.StatusTooManyRequests, "")
	if rec.Header().Get("Retry-After") == "" {
		t.Error("the backstop refusal has no Retry-After")
	}
	// Other emails from the same source still sign in.
	other := h.newUser("backstopother")
	h.expect(h.loginFrom("198.51.100.20", other.Email, testPassword), http.StatusOK, "")
}

// Many sources failing for one email count towards the backstop, and a
// successful sign-in does not reset it.
func TestBackstopCountsFailuresAndSurvivesSuccess(t *testing.T) {
	h := newHarness(t)
	h.trustTestProxy()
	user := h.newUser("backstopcount")
	h.expect(h.loginFrom("198.51.100.30", user.Email, "wrong"), http.StatusUnauthorized, "unauthorized")
	h.expect(h.loginFrom("198.51.100.31", user.Email, testPassword), http.StatusOK, "")
	_, backstop := LoginFailureKeys(h.deps.KeyPrefix, user.Email)
	n, err := h.valkey.Do(context.Background(), h.valkey.B().Get().Key(backstop).Build()).AsInt64()
	if err != nil || n != 2 {
		t.Fatalf("backstop = %d (%v), want 2 reserved attempts kept after a success", n, err)
	}
}

// A source with a password check in flight cannot occupy every slot: the
// other source still gets one.
func TestConcurrentSignInsFromOneSourceDoNotStarveOthers(t *testing.T) {
	productionHashes(t) // the check must take long enough for requests to overlap
	h := newHarness(t)
	h.rebuild(func(d *Deps) {
		d.TrustedProxies = proxiedNetwork
		d.MaxConcurrentLogins = 2
		d.VerifyWait = 20 * time.Millisecond
	})
	attacked, legit := h.newUser("starved"), h.newUser("legit")
	const parallel = 6
	start := make(chan struct{})
	done := make(chan int, parallel)
	for range parallel {
		go func() {
			<-start
			done <- h.loginFrom("198.51.100.40", attacked.Email, "wrong").Code
		}()
	}
	close(start)
	time.Sleep(15 * time.Millisecond)
	rec := h.loginFrom("198.51.100.41", legit.Email, testPassword)
	for range parallel {
		<-done
	}
	if rec.Code == http.StatusServiceUnavailable {
		t.Fatalf("a sign-in from another source was answered 503 while one source flooded")
	}
	h.expect(rec, http.StatusOK, "")
}

// The second request of a source that has a check running is refused at once
// and is not held against the email.
func TestSecondInFlightRequestFromASourceIsRefusedAndRefunded(t *testing.T) {
	productionHashes(t) // the check must take long enough for requests to overlap
	h := newHarness(t)
	h.rebuild(func(d *Deps) {
		d.TrustedProxies = proxiedNetwork
		d.MaxConcurrentLogins = 4
		d.VerifyWait = time.Minute
	})
	user := h.newUser("inflight")
	const parallel = 4 // below the per-email limit, so only the in-flight rule refuses
	start := make(chan struct{})
	codes := make(chan int, parallel)
	for range parallel {
		go func() {
			<-start
			codes <- h.loginFrom("198.51.100.50", user.Email, "wrong").Code
		}()
	}
	close(start)
	counts := map[int]int{}
	for range parallel {
		counts[<-codes]++
	}
	if counts[http.StatusUnauthorized] == 0 || counts[http.StatusTooManyRequests] == 0 || counts[http.StatusServiceUnavailable] != 0 {
		t.Fatalf("statuses = %v; want some 401 (checked) and some 429 (in flight), no 503", counts)
	}
	key := loginFailureKey(h.deps.KeyPrefix, user.Email, "198.51.100.50")
	n, err := h.valkey.Do(context.Background(), h.valkey.B().Get().Key(key).Build()).AsInt64()
	if err != nil || int(n) != counts[http.StatusUnauthorized] {
		t.Fatalf("email and source counter = %d (%v), want %d: refused requests must be refunded", n, err, counts[http.StatusUnauthorized])
	}
}

func TestForgedForwardedHeaderFromUntrustedPeerIsIgnored(t *testing.T) {
	h := newHarness(t) // no trusted proxy: every request comes from one peer
	user := h.newUser("forged")
	for i := range maxLoginFailures {
		h.expect(h.loginFrom("198.51.100."+strconv.Itoa(100+i), user.Email, "wrong"), http.StatusUnauthorized, "unauthorized")
	}
	// A new claimed address does not give a new allowance.
	h.expect(h.loginFrom("198.51.100.200", user.Email, testPassword), http.StatusTooManyRequests, "")
}

func TestSignInAuditNamesTheClientAddress(t *testing.T) {
	h := newHarness(t)
	h.trustTestProxy()
	user := h.newUser("auditip")
	h.expect(h.loginFrom("198.51.100.60", user.Email, "wrong"), http.StatusUnauthorized, "unauthorized")
	h.expect(h.loginFrom("198.51.100.60", user.Email, testPassword), http.StatusOK, "")
	seen := map[string]bool{}
	for _, e := range h.auditEntries() {
		if (e.Action == "auth.login" || e.Action == "auth.login_failed") && strings.Contains(string(e.Detail), `"client_ip"`) && strings.Contains(string(e.Detail), "198.51.100.60") {
			seen[e.Action] = true
		}
	}
	if !seen["auth.login"] || !seen["auth.login_failed"] {
		t.Fatalf("audit entries naming the client address: %v", seen)
	}
}

func TestLoginKeysInValkeyHoldOnlyHashes(t *testing.T) {
	h := newHarness(t)
	h.trustTestProxy()
	user := h.newUser("hashonly")
	h.expect(h.loginFrom("198.51.100.70", user.Email, "wrong"), http.StatusUnauthorized, "unauthorized")
	keys, err := h.valkey.Do(context.Background(), h.valkey.B().Keys().Pattern(h.deps.KeyPrefix+"login-*").Build()).AsStrSlice()
	if err != nil || len(keys) != 3 {
		t.Fatalf("login keys = %v (%v), want the three counters", keys, err)
	}
	for _, k := range keys {
		if strings.Contains(k, "198.51.100.70") || strings.Contains(k, strings.ToLower(user.Email)) {
			t.Errorf("key %q holds a raw address or email", k)
		}
	}
}
