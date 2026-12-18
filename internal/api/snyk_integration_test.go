//go:build integration

package api

import (
	"context"
	"errors"
	"net/http"
	"strings"
	"testing"

	"github.com/rcss-labs/yumdrake/internal/snyk"
)

const (
	snykOrg      = "0a1b2c3d-0a1b-0a1b-0a1b-0a1b2c3d4e5f"
	snykToken    = "snyk-secret-token-0123456789"
	snykNewToken = "snyk-rotated-token-9876543210"
	snykPath     = "/api/v1/admin/snyk-connection"
)

func snykBody(version int, region, token string) map[string]any {
	return map[string]any{"version": version, "region": region, "org_id": snykOrg, "token": token}
}

func withSnykProbe(h *harness, probe func(ctx context.Context, region, orgID, token string) (string, error)) {
	h.deps.SnykProbe = probe
	h.handler = New(h.deps)
}

func TestSnykConnectionLifecycle(t *testing.T) {
	h := newHarness(t)
	var probed struct{ region, org, token string }
	withSnykProbe(h, func(_ context.Context, region, orgID, token string) (string, error) {
		probed.region, probed.org, probed.token = region, orgID, token
		return "Acme Security", nil
	})

	if got := h.mustDo("GET", snykPath, nil, http.StatusOK); got["configured"] != false || len(got) != 1 {
		t.Fatalf("empty = %v; want only configured false", got)
	}
	if code, _ := h.do("POST", snykPath+"/test", nil); code != http.StatusNotFound {
		t.Fatalf("test without a connection = %d; want 404", code)
	}

	created := h.mustDo("PUT", snykPath, snykBody(0, "us", snykToken), http.StatusOK)
	if created["configured"] != true || created["region"] != "us" || created["org_id"] != snykOrg ||
		created["token_hint"] != "6789" || created["version"] != float64(1) || created["created_at"] == nil || created["updated_at"] == nil {
		t.Fatalf("created = %v", created)
	}
	if code, _ := h.do("PUT", snykPath, snykBody(0, "us", snykToken)); code != http.StatusConflict {
		t.Fatalf("second create = %d; want 409", code)
	}
	read := h.mustDo("GET", snykPath, nil, http.StatusOK)
	if read["configured"] != true || read["token_hint"] != "6789" {
		t.Fatalf("read = %v", read)
	}
	if _, has := read["token"]; has {
		t.Fatal("the read answer has a token field")
	}

	test := h.mustDo("POST", snykPath+"/test", nil, http.StatusOK)
	if test["ok"] != true || test["org_name"] != "Acme Security" || test["error_code"] != "" || probed.token != snykToken || probed.region != "us" || probed.org != snykOrg {
		t.Fatalf("test = %v, probed = %+v", test, probed)
	}

	// An edit without a token keeps the stored one.
	updated := h.mustDo("PUT", snykPath, snykBody(1, "US", ""), http.StatusOK)
	if updated["version"] != float64(2) || updated["token_hint"] != "6789" || updated["region"] != "us" {
		t.Fatalf("updated = %v", updated)
	}
	h.mustDo("POST", snykPath+"/test", nil, http.StatusOK)
	if probed.token != snykToken {
		t.Fatal("the stored token changed by an edit without a token")
	}
	if code, _ := h.do("PUT", snykPath, snykBody(1, "us", "")); code != http.StatusConflict {
		t.Fatalf("stale edit = %d; want 409", code)
	}

	// A region change needs the token again; with it, the token is replaced.
	code, body := h.do("PUT", snykPath, snykBody(2, "eu", ""))
	if code != http.StatusBadRequest || errorCode(t, body) != "invalid" || !strings.Contains(body["error"].(map[string]any)["message"].(string), "changing the region needs the token again") {
		t.Fatalf("region change without token = %d %v; want 400 naming the rule", code, body)
	}
	if got := h.mustDo("GET", snykPath, nil, http.StatusOK); got["region"] != "us" || got["version"] != float64(2) {
		t.Fatalf("a refused edit changed the row: %v", got)
	}
	moved := h.mustDo("PUT", snykPath, snykBody(2, "eu", snykNewToken), http.StatusOK)
	if moved["region"] != "eu" || moved["token_hint"] != "3210" || moved["version"] != float64(3) {
		t.Fatalf("moved = %v", moved)
	}
	h.mustDo("POST", snykPath+"/test", nil, http.StatusOK)
	if probed.token != snykNewToken || probed.region != "eu" {
		t.Fatalf("probe got %+v after the move", probed)
	}

	if code, _ := h.do("DELETE", snykPath+"?version=1", nil); code != http.StatusConflict {
		t.Fatalf("stale delete = %d; want 409", code)
	}
	if code, _ := h.do("DELETE", snykPath, nil); code != http.StatusBadRequest {
		t.Fatalf("delete without version = %d; want 400", code)
	}
	h.mustDo("DELETE", snykPath+"?version=3", nil, http.StatusNoContent)
	if code, _ := h.do("DELETE", snykPath+"?version=3", nil); code != http.StatusNotFound {
		t.Fatalf("second delete = %d; want 404", code)
	}
	if got := h.mustDo("GET", snykPath, nil, http.StatusOK); got["configured"] != false {
		t.Fatalf("after delete = %v", got)
	}
	if code, _ := h.do("PUT", snykPath, snykBody(5, "us", "")); code != http.StatusConflict {
		t.Fatalf("edit of a deleted connection = %d; want 409", code)
	}
}

func TestSnykConnectionRefusesBadInput(t *testing.T) {
	h := newHarness(t)
	with := func(field string, value any) map[string]any {
		body := snykBody(0, "us", snykToken)
		body[field] = value
		return body
	}
	for name, body := range map[string]map[string]any{
		"unknown region":   with("region", "mars"),
		"empty region":     with("region", ""),
		"empty org":        with("org_id", ""),
		"org not a uuid":   with("org_id", "my-org"),
		"missing token":    with("token", ""),
		"short token":      with("token", "short"),
		"token with space": with("token", "has a space in it 123"),
		"negative version": with("version", -1),
	} {
		code, got := h.do("PUT", snykPath, body)
		if code != http.StatusBadRequest || errorCode(t, got) != "invalid" {
			t.Errorf("%s: = %d %v; want 400 invalid", name, code, got)
		}
	}
	if got := h.mustDo("GET", snykPath, nil, http.StatusOK); got["configured"] != false {
		t.Fatalf("a refused create stored a row: %v", got)
	}
}

func TestSnykTestWithoutProbeSaysItCannotRun(t *testing.T) {
	h := newHarness(t)
	h.mustDo("PUT", snykPath, snykBody(0, "us", snykToken), http.StatusOK)
	got := h.mustDo("POST", snykPath+"/test", nil, http.StatusOK)
	if got["ok"] != false || got["error_code"] != "error" || got["message"] == "" {
		t.Fatalf("test = %v", got)
	}
}

func TestSnykTestFailuresHaveACodeAndNoTokenOrSnykWords(t *testing.T) {
	h := newHarness(t)
	h.mustDo("PUT", snykPath, snykBody(0, "us", snykToken), http.StatusOK)
	for status, code := range map[int]string{401: "unauthorized", 403: "forbidden", 404: "not_found", 502: "error"} {
		withSnykProbe(h, func(context.Context, string, string, string) (string, error) {
			return "", &snyk.APIError{Method: "GET", Path: "/rest/orgs/x", Status: status, Detail: "echo " + snykToken}
		})
		got := h.mustDo("POST", snykPath+"/test", nil, http.StatusOK)
		if got["ok"] != false || got["error_code"] != code || got["org_name"] != "" {
			t.Errorf("status %d: test = %v; want error_code %q", status, got, code)
		}
	}
	withSnykProbe(h, func(context.Context, string, string, string) (string, error) {
		return "", errors.New("dial tcp: connection refused " + snykToken)
	})
	if got := h.mustDo("POST", snykPath+"/test", nil, http.StatusOK); got["error_code"] != "unreachable" {
		t.Fatalf("transport failure = %v; want unreachable", got)
	}
	for _, body := range h.bodies {
		if strings.Contains(body, snykToken) {
			t.Fatal("a response holds the token")
		}
	}
}

// The token never leaves: not in a response, an audit row or the log.
func TestSnykTokenNeverAppears(t *testing.T) {
	h := newHarness(t)
	withSnykProbe(h, func(context.Context, string, string, string) (string, error) { return "Org", nil })

	h.mustDo("PUT", snykPath, snykBody(0, "us", snykToken), http.StatusOK)
	h.mustDo("GET", snykPath, nil, http.StatusOK)
	h.mustDo("POST", snykPath+"/test", nil, http.StatusOK)
	h.mustDo("PUT", snykPath, snykBody(1, "us", snykNewToken), http.StatusOK)
	h.mustDo("POST", snykPath+"/test", nil, http.StatusOK)
	h.do("PUT", snykPath, snykBody(2, "us", "bad token"))
	h.mustDo("DELETE", snykPath+"?version=2", nil, http.StatusNoContent)

	for _, token := range []string{snykToken, snykNewToken, "bad token"} {
		for _, body := range h.bodies {
			if strings.Contains(body, token) {
				t.Errorf("a response body holds the token %q", token[:8])
			}
		}
		if strings.Contains(h.logs.String(), token) {
			t.Errorf("the log holds the token %q", token[:8])
		}
		rows, err := h.pool.Query(context.Background(), `SELECT COALESCE(detail::text, '') || COALESCE(target_id, '') || action FROM audit_log`)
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
			if strings.Contains(text, token) {
				t.Errorf("an audit row holds the token %q", token[:8])
			}
		}
		rows.Close()
		if n == 0 {
			t.Fatal("no audit rows were read")
		}
	}
	want := "snyk_connection.create,snyk_connection.test,snyk_connection.update,snyk_connection.test,snyk_connection.delete"
	var got []string
	for _, a := range h.auditActions() {
		if strings.HasPrefix(a, "snyk_connection.") {
			got = append(got, a)
		}
	}
	if strings.Join(got, ",") != want {
		t.Fatalf("audit actions = %v; want %s", got, want)
	}
}
