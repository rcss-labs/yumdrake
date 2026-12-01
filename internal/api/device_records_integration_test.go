//go:build integration

package api

import (
	"context"
	"net/http"
	"strconv"
	"strings"
	"testing"
)

// Valkey is not trusted to say who confirmed a device sign-in: a confirmed
// record written by hand (no MAC) yields no token.
func TestAHandWrittenConfirmedDeviceRecordYieldsNoToken(t *testing.T) {
	h := newDeviceHarness(t)
	start := h.startDeviceLogin()
	deviceCode := start["device_code"].(string)
	key := (&server{Deps: h.deps}).deviceKey(deviceHash(deviceCode))
	forged := `{"state":"confirmed","user_id":` + strconv.FormatInt(h.admin.ID, 10) + `,"requested_from":"","user_agent":"","started_at":1}`
	if err := h.valkey.Do(context.Background(), h.valkey.B().Set().Key(key).Value(forged).Keepttl().Build()).Error(); err != nil {
		t.Fatalf("write forged record: %v", err)
	}
	rec := h.pollDevice(deviceCode)
	h.expect(rec, http.StatusBadRequest, "expired_token")
	if strings.Contains(rec.Body.String(), `"token"`) {
		t.Fatalf("the answer carries a token")
	}
}

// A genuine confirmed record copied under another device's key yields no token.
func TestAConfirmedDeviceRecordCopiedToAnotherKeyYieldsNoToken(t *testing.T) {
	h := newDeviceHarness(t)
	user := h.newUser("copier")
	sessionID := h.newSession(user.ID)
	s := &server{Deps: h.deps}

	confirmed := h.startDeviceLogin()
	h.expect(h.confirmDevice(sessionID, confirmed["user_code"].(string)), http.StatusNoContent, "")
	value, err := h.valkey.Do(context.Background(), h.valkey.B().Get().Key(s.deviceKey(deviceHash(confirmed["device_code"].(string)))).Build()).ToString()
	if err != nil {
		t.Fatalf("read confirmed record: %v", err)
	}

	victim := h.startDeviceLogin()
	victimKey := s.deviceKey(deviceHash(victim["device_code"].(string)))
	if err := h.valkey.Do(context.Background(), h.valkey.B().Set().Key(victimKey).Value(value).Keepttl().Build()).Error(); err != nil {
		t.Fatalf("copy record: %v", err)
	}
	h.expect(h.pollDevice(victim["device_code"].(string)), http.StatusBadRequest, "expired_token")
}
