//go:build integration

package api

import (
	"context"
	"net/http"
	"strconv"
	"strings"
	"testing"
	"time"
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

// Someone who can write Valkey must not be able to point a victim's user code
// at a sign-in they started: the victim's confirmation would then approve the
// attacker's poll.
func TestARepointedUserCodeConfirmsNothingAndLeaksNoToken(t *testing.T) {
	h := newDeviceHarness(t)
	victimUser := h.newUser("victim")
	sessionID := h.newSession(victimUser.ID)
	s := &server{Deps: h.deps}
	ctx := context.Background()

	victim := h.startDeviceLogin()
	attacker := h.startDeviceLogin()
	victimCode := victim["user_code"].(string)
	attackerCode := attacker["user_code"].(string)
	attackerHash := deviceHash(attacker["device_code"].(string))

	repoint := func(t *testing.T, value string) {
		t.Helper()
		err := h.valkey.Do(ctx, h.valkey.B().Set().Key(s.deviceUserKey(victimCode)).Value(value).Keepttl().Build()).Error()
		if err != nil {
			t.Fatalf("repoint user code: %v", err)
		}
	}
	for name, value := range map[string]string{
		"a bare hash": attackerHash,
		// What a holder of another sealed value could copy: its key does not match.
		"the attacker's own sealed value": func() string {
			v, err := h.valkey.Do(ctx, h.valkey.B().Get().Key(s.deviceUserKey(attackerCode)).Build()).ToString()
			if err != nil {
				t.Fatalf("read attacker user code: %v", err)
			}
			return v
		}(),
		// Sealed for the victim's key but naming a record that belongs to another code.
		"a sealed value naming another sign-in": h.deps.Sessions.SealRecord(s.deviceUserKey(victimCode), []byte(attackerHash)),
	} {
		t.Run(name, func(t *testing.T) {
			repoint(t, value)
			h.expect(h.lookupDevice(sessionID, victimCode), http.StatusNotFound, "not_found")
			h.expect(h.confirmDevice(sessionID, victimCode), http.StatusNotFound, "not_found")
			time.Sleep(350 * time.Millisecond) // past the poll interval of the harness
			rec := h.pollDevice(attacker["device_code"].(string))
			if strings.Contains(rec.Body.String(), `"token"`) {
				t.Fatalf("the attacker's poll got a token")
			}
			h.expect(rec, http.StatusOK, "")
			if got := decodeObject(t, rec)["status"]; got != "pending" {
				t.Fatalf("poll status %v, want pending", got)
			}
		})
	}
}
