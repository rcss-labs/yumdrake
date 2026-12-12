//go:build integration

package api

import (
	"context"
	"net/http"
	"strings"
	"testing"
	"time"
)

func (h *harness) deviceKeys() []string {
	h.t.Helper()
	var all []string
	for _, kind := range []string{"device:*", "device-user:*", "device-poll:*"} {
		keys, err := h.valkey.Do(context.Background(), h.valkey.B().Keys().Pattern(h.deps.KeyPrefix+kind).Build()).AsStrSlice()
		if err != nil {
			h.t.Fatalf("list device keys: %v", err)
		}
		all = append(all, keys...)
	}
	return all
}

func (h *harness) startDeviceFrom(remote string) *http.Response {
	h.t.Helper()
	return h.requestFrom(sent{method: "POST", path: "/api/v1/cli/login"}, remote, nil).Result()
}

// Starting a device sign-in needs no credentials, so one source may start only
// a few: each start writes keys to Valkey that live for ten minutes.
func TestDeviceLoginStartsAreLimitedPerSource(t *testing.T) {
	h := newDeviceHarness(t)
	for i := range maxDeviceStartsPerSource {
		resp := h.startDeviceFrom("192.0.2.10:4000")
		got := resp.StatusCode
		_ = resp.Body.Close()
		if got != http.StatusOK {
			t.Fatalf("start %d = %d, want 200", i+1, got)
		}
	}
	rec := h.requestFrom(sent{method: "POST", path: "/api/v1/cli/login"}, "192.0.2.10:4001", nil)
	h.expect(rec, http.StatusTooManyRequests, "too_many_requests")
	if rec.Header().Get("Retry-After") == "" {
		t.Errorf("the 429 has no Retry-After")
	}
	resp := h.startDeviceFrom("192.0.2.11:4000")
	got := resp.StatusCode
	_ = resp.Body.Close()
	if got != http.StatusOK {
		t.Errorf("a different source = %d, want 200", got)
	}
	// Its own counter: password sign-in is not locked out by the starts.
	login := h.send(sent{method: "POST", path: "/api/v1/auth/login", origin: publicURL,
		body: map[string]any{"email": "nobody@example.com", "password": "wrong-password"}})
	h.expect(login, http.StatusUnauthorized, "")
}

// Many sources together may not hold more than the cap of pending sign-ins.
func TestDeviceLoginPendingCapAcrossSources(t *testing.T) {
	h := newDeviceHarness(t)
	h.rebuild(func(d *Deps) { d.MaxPendingDeviceLogins = 3 })
	remotes := []string{"192.0.2.20:1", "192.0.2.21:1", "192.0.2.22:1", "192.0.2.23:1"}
	for _, remote := range remotes[:3] {
		resp := h.startDeviceFrom(remote)
		got := resp.StatusCode
		_ = resp.Body.Close()
		if got != http.StatusOK {
			t.Fatalf("start from %s = %d, want 200", remote, got)
		}
	}
	before := len(h.deviceKeys())
	rec := h.requestFrom(sent{method: "POST", path: "/api/v1/cli/login"}, remotes[3], nil)
	h.expect(rec, http.StatusServiceUnavailable, "")
	if rec.Header().Get("Retry-After") == "" {
		t.Errorf("the refusal has no Retry-After")
	}
	if after := len(h.deviceKeys()); after != before {
		t.Errorf("a refused start left device keys behind: %d before, %d after", before, after)
	}
}

// A poll with a code that has no pending record must not create a key.
func TestPollOfAnUnknownDeviceCodeLeavesNoKey(t *testing.T) {
	h := newDeviceHarness(t)
	before := len(h.deviceKeys())
	h.expect(h.pollDevice(strings.Repeat("A", 43)), http.StatusBadRequest, "expired_token")
	h.expect(h.pollDevice(strings.Repeat("B", 43)), http.StatusBadRequest, "expired_token")
	if after := h.deviceKeys(); len(after) != before {
		t.Errorf("polling unknown codes left keys behind: %v", after)
	}
}

// A sign-in that was collected no longer counts as pending, so its slot is
// free for the next start without waiting out the ten minutes.
func TestCollectingADeviceSignInFreesItsPendingSlot(t *testing.T) {
	h := newDeviceHarness(t)
	h.rebuild(func(d *Deps) { d.MaxPendingDeviceLogins = 1 })
	user := h.newUser("slotuser")
	sessionID := h.newSession(user.ID)

	start := h.startDeviceLogin()
	h.expect(h.requestFrom(sent{method: "POST", path: "/api/v1/cli/login"}, "192.0.2.50:1", nil), http.StatusServiceUnavailable, "")

	h.expect(h.confirmDevice(sessionID, start["user_code"].(string)), http.StatusNoContent, "")
	time.Sleep(350 * time.Millisecond)
	if rec := h.pollDevice(start["device_code"].(string)); !strings.Contains(rec.Body.String(), `"token"`) {
		t.Fatalf("collect = %d %s, want a token", rec.Code, rec.Body.String())
	}
	resp := h.startDeviceFrom("192.0.2.51:1")
	got := resp.StatusCode
	_ = resp.Body.Close()
	if got != http.StatusOK {
		t.Errorf("start after the slot was collected = %d, want 200", got)
	}
}
