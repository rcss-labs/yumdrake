//go:build integration

package api

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"strings"
	"testing"
)

const (
	tdtKey    = "tdt_secretkey0123456789"
	tdtNewKey = "tdt_rotatedkey9876543210"
)

func tdtBody(name, key string) map[string]any {
	return map[string]any{"name": name, "url": "https://tdt.example.com", "key": key,
		"allowed_labels": []string{"prod", "dev", "prod"}}
}

func tdtPath(created map[string]any) string {
	return "/api/v1/admin/terraducktel-connections/" + itoa(int64(created["id"].(float64)))
}

// withTDTProbe rebuilds the handler with a probe stub that records the key it was given.
func withTDTProbe(h *harness, probe func(ctx context.Context, url, key string) (string, int, error)) {
	h.deps.TerraDuckTelProbe = probe
	h.handler = New(h.deps)
}

func TestTerraDuckTelConnectionsLifecycle(t *testing.T) {
	h := newHarness(t)
	const base = "/api/v1/admin/terraducktel-connections"
	var probedKey string
	withTDTProbe(h, func(_ context.Context, url, key string) (string, int, error) {
		probedKey = key
		return "1.2.3", 4, nil
	})

	created := h.mustDo("POST", base, tdtBody("prod-tdt", tdtKey), http.StatusCreated)
	if created["key_hint"] != "6789" || created["version"] != float64(1) || created["plan_timeout_seconds"] != float64(1800) ||
		created["approval_timeout_seconds"] != float64(86400) || created["apply_timeout_seconds"] != float64(3600) {
		t.Fatalf("created = %v", created)
	}
	if labels, _ := created["allowed_labels"].([]any); len(labels) != 2 || labels[0] != "dev" {
		t.Fatalf("labels = %v; want [dev prod]", created["allowed_labels"])
	}
	if code, _ := h.do("POST", base, tdtBody("prod-tdt", tdtKey)); code != http.StatusConflict {
		t.Fatalf("duplicate name = %d; want 409", code)
	}
	if list, _ := h.mustDo("GET", base, nil, http.StatusOK)["connections"].([]any); len(list) != 1 {
		t.Fatalf("list = %v", list)
	}

	path := tdtPath(created)
	test := h.mustDo("POST", path+"/test", nil, http.StatusOK)
	if test["ok"] != true || test["version"] != "1.2.3" || test["workspaces"] != float64(4) || probedKey != tdtKey {
		t.Fatalf("test = %v, probed key matches = %v", test, probedKey == tdtKey)
	}

	// An edit without a key keeps it; the name may be sent back.
	edit := map[string]any{"version": 1, "name": "prod-tdt", "url": "https://tdt.example.com", "allowed_labels": []string{"prod"},
		"plan_timeout_seconds": 60}
	updated := h.mustDo("PUT", path, edit, http.StatusOK)
	if updated["version"] != float64(2) || updated["key_hint"] != "6789" || updated["url"] != "https://tdt.example.com" || updated["plan_timeout_seconds"] != float64(60) {
		t.Fatalf("updated = %v", updated)
	}
	h.mustDo("POST", path+"/test", nil, http.StatusOK)
	if probedKey != tdtKey {
		t.Fatal("the stored key changed by an edit without a key")
	}
	if code, _ := h.do("PUT", path, edit); code != http.StatusConflict {
		t.Fatalf("stale edit = %d; want 409", code)
	}
	if code, _ := h.do("PUT", path, map[string]any{"version": 2, "name": "other", "url": "https://tdt.example.com"}); code != http.StatusBadRequest {
		t.Fatalf("rename = %d; want 400", code)
	}

	// A new key replaces the old one.
	rotated := h.mustDo("PUT", path, map[string]any{"version": 2, "url": "https://tdt.example.com", "key": tdtNewKey}, http.StatusOK)
	if rotated["key_hint"] != "3210" {
		t.Fatalf("rotated = %v", rotated)
	}
	h.mustDo("POST", path+"/test", nil, http.StatusOK)
	if probedKey != tdtNewKey {
		t.Fatalf("probe got the old key after rotation")
	}

	if code, _ := h.do("DELETE", path+"?version=1", nil); code != http.StatusConflict {
		t.Fatalf("stale delete = %d; want 409", code)
	}
	if code, _ := h.do("DELETE", path, nil); code != http.StatusBadRequest {
		t.Fatalf("delete without version = %d; want 400", code)
	}
	h.mustDo("DELETE", path+"?version=3", nil, http.StatusNoContent)
	if code, _ := h.do("DELETE", path+"?version=3", nil); code != http.StatusNotFound {
		t.Fatalf("second delete = %d; want 404", code)
	}
}

func TestTerraDuckTelConnectionsRefuseBadInput(t *testing.T) {
	h := newHarness(t)
	const base = "/api/v1/admin/terraducktel-connections"
	with := func(field string, value any) map[string]any {
		body := tdtBody("ok-name", tdtKey)
		body[field] = value
		return body
	}
	for name, body := range map[string]map[string]any{
		"bad name":              with("name", "Bad Name"),
		"empty name":            with("name", ""),
		"http to a remote host": with("url", "http://tdt.example.com"),
		"url with user info":    with("url", "https://u:p@tdt.example.com"),
		"missing key":           with("key", ""),
		"key without tdt_":      with("key", "abcdef0123456789"),
		"bad label":             with("allowed_labels", []string{"Prod"}),
		"negative timeout":      with("plan_timeout_seconds", -1),
		"timeout over 7 days":   with("apply_timeout_seconds", 7*24*3600+1),
	} {
		code, got := h.do("POST", base, body)
		if code != http.StatusBadRequest || errorCode(t, got) != "invalid" {
			t.Errorf("%s: = %d %v; want 400 invalid", name, code, got)
		}
	}
	if list, _ := h.mustDo("GET", base, nil, http.StatusOK)["connections"].([]any); len(list) != 0 {
		t.Fatalf("a refused create stored a row: %v", list)
	}
}

func TestTerraDuckTelTestWithoutProbeSaysNotConfigured(t *testing.T) {
	h := newHarness(t)
	created := h.mustDo("POST", "/api/v1/admin/terraducktel-connections", tdtBody("tdt", tdtKey), http.StatusCreated)
	got := h.mustDo("POST", tdtPath(created)+"/test", nil, http.StatusOK)
	if got["ok"] != false || got["error_code"] != "NotConfigured" {
		t.Fatalf("test = %v", got)
	}
}

func TestTerraDuckTelProbeFailureIsAnswerWithoutTheServersWords(t *testing.T) {
	h := newHarness(t)
	withTDTProbe(h, func(context.Context, string, string) (string, int, error) {
		return "", 0, errors.New("dial tcp: connection refused with " + tdtKey)
	})
	created := h.mustDo("POST", "/api/v1/admin/terraducktel-connections", tdtBody("tdt", tdtKey), http.StatusCreated)
	got := h.mustDo("POST", tdtPath(created)+"/test", nil, http.StatusOK)
	if got["ok"] != false || got["error_code"] != "Unreachable" {
		t.Fatalf("test = %v", got)
	}
}

// The key never leaves: not in a response, an audit row or the log.
func TestTerraDuckTelKeyNeverAppears(t *testing.T) {
	h := newHarness(t)
	const base = "/api/v1/admin/terraducktel-connections"
	withTDTProbe(h, func(context.Context, string, string) (string, int, error) { return "1.0.0", 1, nil })

	created := h.mustDo("POST", base, tdtBody("tdt", tdtKey), http.StatusCreated)
	path := tdtPath(created)
	h.mustDo("GET", base, nil, http.StatusOK)
	h.mustDo("POST", path+"/test", nil, http.StatusOK)
	h.mustDo("PUT", path, map[string]any{"version": 1, "url": "https://tdt.example.com", "key": tdtNewKey}, http.StatusOK)
	h.mustDo("POST", path+"/test", nil, http.StatusOK)
	h.mustDo("GET", base, nil, http.StatusOK)
	h.do("POST", base, tdtBody("bad", "nope")) // a refused key is not echoed either
	h.mustDo("DELETE", path+"?version=2", nil, http.StatusNoContent)

	for _, key := range []string{tdtKey, tdtNewKey} {
		for _, body := range h.bodies {
			if strings.Contains(body, key) {
				t.Errorf("a response body holds the key %q", key[:8])
			}
		}
		if strings.Contains(h.logs.String(), key) {
			t.Errorf("the log holds the key %q", key[:8])
		}
		rows, err := h.pool.Query(context.Background(), `SELECT detail::text || target_id || action FROM audit_log`)
		if err != nil {
			t.Fatalf("read audit_log: %v", err)
		}
		n := 0
		for rows.Next() {
			var text string
			if err := rows.Scan(&text); err != nil {
				t.Fatal(err)
			}
			n++
			if strings.Contains(text, key) {
				t.Errorf("an audit row holds the key %q", key[:8])
			}
		}
		rows.Close()
		if n == 0 {
			t.Fatal("no audit rows were read")
		}
	}
	want := "terraducktel_connection.create,terraducktel_connection.test,terraducktel_connection.update,terraducktel_connection.test,terraducktel_connection.delete"
	var got []string
	for _, a := range h.auditActions() {
		if strings.HasPrefix(a, "terraducktel_connection.") {
			got = append(got, a)
		}
	}
	if strings.Join(got, ",") != want {
		t.Fatalf("audit actions = %v; want %s", got, want)
	}
}

// A new url needs the key sent again: otherwise a user who may manage
// connections could point the stored key at their own host and press Test.
func TestTerraDuckTelNewURLNeedsTheKeyAgain(t *testing.T) {
	h := newHarness(t)
	const base = "/api/v1/admin/terraducktel-connections"
	var probedURL, probedKey string
	withTDTProbe(h, func(_ context.Context, url, key string) (string, int, error) {
		probedURL, probedKey = url, key
		return "1.2.3", 1, nil
	})
	created := h.mustDo("POST", base, tdtBody("prod-tdt", tdtKey), http.StatusCreated)
	path := tdtPath(created)

	redirect := map[string]any{"version": 1, "name": "prod-tdt", "url": "https://attacker.example.com", "allowed_labels": []string{"prod"}}
	if code, body := h.do("PUT", path, redirect); code != http.StatusBadRequest || !strings.Contains(fmt.Sprint(body), "a new url needs the key sent again") {
		t.Fatalf("url change without key = %d %s; want 400 naming the rule", code, body)
	}
	h.mustDo("POST", path+"/test", nil, http.StatusOK)
	if probedURL != "https://tdt.example.com" || probedKey != tdtKey {
		t.Fatalf("probe saw url %q; the stored url must be unchanged", probedURL)
	}

	redirect["key"] = tdtNewKey
	h.mustDo("PUT", path, redirect, http.StatusOK)
}

func TestTerraDuckTelKeyRuleMatchesTheClient(t *testing.T) {
	h := newHarness(t)
	// A non-ASCII character is refused by the client, so the API refuses it too.
	if code, _ := h.do("POST", "/api/v1/admin/terraducktel-connections", tdtBody("prod-tdt", "tdt_secret\u00e9key01234")); code != http.StatusBadRequest {
		t.Fatalf("non-ascii key = %d; want 400", code)
	}
}
