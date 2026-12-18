//go:build integration

package api

import (
	"context"
	"net/http"
	"strings"
	"testing"
)

const (
	helmReposPath    = "/api/v1/admin/helm-repositories"
	helmSettingsPath = "/api/v1/settings/helm"
	helmPassword     = "hp-secret-0123456789"
	helmNewPassword  = "hp-rotated-9876543210"
)

func helmRepoBody(name, url, password string) map[string]any {
	return map[string]any{"name": name, "url": url, "username": "robot", "password": password}
}

func helmRepoPath(created map[string]any) string {
	return helmReposPath + "/" + itoa(int64(created["id"].(float64)))
}

func helmSettingsBody() map[string]any {
	return map[string]any{
		"image":        "ghcr.io/example/helm@sha256:" + strings.Repeat("d", 64),
		"helm_version": "3.16.2", "diff_version": "3.9.11", "kubectl_version": "1.31.2",
		"clusters": []map[string]string{
			{"run_location": " prod-eu ", "cluster": " prod-1 "},
			{"run_location": "prod-eu", "cluster": "prod-2"},
		},
		"diff_timeout_seconds": 900, "approval_timeout_seconds": 86400, "helm_timeout_seconds": 600,
		"updated_by": "someone else",
	}
}

func TestHelmSettingsDefaultsThenPutAndGet(t *testing.T) {
	h := newHarness(t)
	got := h.mustDo("GET", helmSettingsPath, nil, http.StatusOK)
	if got["image"] != "" || len(got["clusters"].([]any)) != 0 || got["diff_timeout_seconds"] != float64(900) {
		t.Fatalf("defaults = %v", got)
	}
	put := h.mustDo("PUT", helmSettingsPath, helmSettingsBody(), http.StatusOK)
	if put["helm_version"] != "3.16.2" || put["diff_version"] != "3.9.11" || put["kubectl_version"] != "1.31.2" || put["updated_by"] == "someone else" {
		t.Fatalf("PUT = %v", put)
	}
	clusters := put["clusters"].([]any)
	first := clusters[0].(map[string]any)
	if len(clusters) != 2 || first["run_location"] != "prod-eu" || first["cluster"] != "prod-1" {
		t.Fatalf("clusters = %v, want two trimmed ones", clusters)
	}
	if actions := h.auditActions(); actions[len(actions)-1] != "settings.helm.update" {
		t.Fatalf("audit = %v, want a newest settings.helm.update", actions)
	}
}

func TestHelmSettingsRefuseInvalidValuesAndStoreNothing(t *testing.T) {
	h := newHarness(t)
	body := helmSettingsBody()
	body["image"] = "ghcr.io/example/helm:3.16"
	code, got := h.do("PUT", helmSettingsPath, body)
	const want = "image must be pinned by digest: repository@sha256:<64 hex characters>"
	if code != http.StatusBadRequest || errorCode(t, got) != "invalid" || errorMessage(got) != want {
		t.Fatalf("PUT = %d %v, want 400 invalid with %q", code, got, want)
	}
	if got := h.mustDo("GET", helmSettingsPath, nil, http.StatusOK); got["image"] != "" {
		t.Fatalf("a refused PUT stored something: %v", got)
	}
	for _, action := range h.auditActions() {
		if action == "settings.helm.update" {
			t.Fatal("a refused PUT wrote an audit entry")
		}
	}
}

func TestHelmRoutesNeedManageConnections(t *testing.T) {
	h := newHarness(t)
	created := h.mustDo("POST", helmReposPath, helmRepoBody("private", "https://charts.example.com", helmPassword), http.StatusCreated)
	user := h.newUser("viewer")
	token, _ := h.newToken(user.ID)
	for method, path := range map[string]string{
		"GET " + helmSettingsPath: helmSettingsPath, "PUT " + helmSettingsPath: helmSettingsPath,
		"GET " + helmReposPath: helmReposPath, "POST " + helmReposPath: helmReposPath,
		"PUT " + helmReposPath + "/{id}": helmRepoPath(created), "DELETE " + helmReposPath + "/{id}": helmRepoPath(created),
	} {
		verb := strings.SplitN(method, " ", 2)[0]
		var body any
		if verb == "PUT" || verb == "POST" {
			body = helmRepoBody("x", "https://x.example.com", helmPassword)
		}
		if code, _ := h.doRaw(verb, path, token, body); code != http.StatusForbidden {
			t.Errorf("%s as a user without manage_connections = %d, want 403", method, code)
		}
	}
}

func TestHelmRepositoriesLifecycle(t *testing.T) {
	h := newHarness(t)
	created := h.mustDo("POST", helmReposPath, helmRepoBody("private", "https://charts.example.com/stable", helmPassword), http.StatusCreated)
	if created["name"] != "private" || created["username"] != "robot" || created["password_hint"] != "6789" || created["version"] != float64(1) {
		t.Fatalf("created = %v", created)
	}
	for _, field := range []string{"password", "password_ciphertext"} {
		if _, has := created[field]; has {
			t.Fatalf("created response has %q", field)
		}
	}
	if code, _ := h.do("POST", helmReposPath, helmRepoBody("private", "https://other.example.com", helmPassword)); code != http.StatusConflict {
		t.Fatalf("duplicate name = %d, want 409", code)
	}
	if code, _ := h.do("POST", helmReposPath, helmRepoBody("other", "https://charts.example.com/stable", helmPassword)); code != http.StatusConflict {
		t.Fatalf("duplicate url = %d, want 409", code)
	}
	if list, _ := h.mustDo("GET", helmReposPath, nil, http.StatusOK)["repositories"].([]any); len(list) != 1 {
		t.Fatalf("list = %v", list)
	}

	path := helmRepoPath(created)
	// No password: it is kept (username changes, hint stays).
	kept := h.mustDo("PUT", path, map[string]any{"version": 1, "url": "https://charts.example.com/stable", "username": "robot2"}, http.StatusOK)
	if kept["version"] != float64(2) || kept["username"] != "robot2" || kept["password_hint"] != "6789" {
		t.Fatalf("kept = %v", kept)
	}
	if code, _ := h.do("PUT", path, map[string]any{"version": 1, "url": "https://charts.example.com/stable"}); code != http.StatusConflict {
		t.Fatalf("stale edit = %d, want 409", code)
	}
	if code, _ := h.do("PUT", path, map[string]any{"url": "https://charts.example.com/stable"}); code != http.StatusBadRequest {
		t.Fatalf("edit without version = %d, want 400", code)
	}
	if code, _ := h.do("PUT", path, map[string]any{"version": 2, "name": "renamed", "url": "https://charts.example.com/stable"}); code != http.StatusBadRequest {
		t.Fatalf("rename = %d, want 400", code)
	}
	// A new URL would send the stored password to another host: the password must come with it.
	if code, body := h.do("PUT", path, map[string]any{"version": 2, "url": "https://attacker.example.com"}); code != http.StatusBadRequest ||
		!strings.Contains(errorMessage(body), "a new url needs the password sent again") {
		t.Fatalf("url change without password = %d %v, want 400 naming the rule", code, body)
	}
	rotated := h.mustDo("PUT", path, map[string]any{"version": 2, "url": "oci://registry.example.com/charts", "username": "robot", "password": helmNewPassword}, http.StatusOK)
	if rotated["password_hint"] != "3210" || rotated["url"] != "oci://registry.example.com/charts" || rotated["version"] != float64(3) {
		t.Fatalf("rotated = %v", rotated)
	}

	other := h.mustDo("POST", helmReposPath, helmRepoBody("second", "https://second.example.com", helmPassword), http.StatusCreated)
	if code, _ := h.do("PUT", helmRepoPath(other), map[string]any{"version": 1, "url": "oci://registry.example.com/charts", "password": helmPassword}); code != http.StatusConflict {
		t.Fatalf("url taken by another = %d, want 409", code)
	}
	if code, _ := h.do("PUT", helmReposPath+"/99999", map[string]any{"version": 1, "url": "https://x.example.com", "password": helmPassword}); code != http.StatusNotFound {
		t.Fatalf("unknown id = %d, want 404", code)
	}
	h.mustDo("DELETE", path, nil, http.StatusNoContent)
	if code, _ := h.do("DELETE", path, nil); code != http.StatusNotFound {
		t.Fatalf("second delete = %d, want 404", code)
	}
}

func TestHelmRepositoriesRefuseBadInput(t *testing.T) {
	h := newHarness(t)
	with := func(field string, value any) map[string]any {
		body := helmRepoBody("ok-name", "https://charts.example.com", helmPassword)
		body[field] = value
		return body
	}
	for name, body := range map[string]map[string]any{
		"bad name":              with("name", "Bad Name"),
		"http url":              with("url", "http://charts.example.com"),
		"url with user info":    with("url", "https://u:p@charts.example.com"),
		"oci url with a tag":    with("url", "oci://registry.example.com/charts:1.0"),
		"missing password":      with("password", ""),
		"password over 4096":    with("password", strings.Repeat("p", 4097)),
		"password with newline": with("password", "a\nb"),
		"username over 256":     with("username", strings.Repeat("u", 257)),
		"username with newline": with("username", "a\nb"),
	} {
		code, got := h.do("POST", helmReposPath, body)
		if code != http.StatusBadRequest || errorCode(t, got) != "invalid" {
			t.Errorf("%s: = %d %v, want 400 invalid", name, code, got)
		}
	}
	if list, _ := h.mustDo("GET", helmReposPath, nil, http.StatusOK)["repositories"].([]any); len(list) != 0 {
		t.Fatalf("a refused create stored a row: %v", list)
	}
}

// The password never leaves: not in a response, an audit row, the log or the
// database in the clear, and an error never repeats the URL's user info.
func TestHelmRepositoryPasswordNeverAppears(t *testing.T) {
	h := newHarness(t)
	created := h.mustDo("POST", helmReposPath, helmRepoBody("private", "https://charts.example.com", helmPassword), http.StatusCreated)
	path := helmRepoPath(created)
	h.mustDo("GET", helmReposPath, nil, http.StatusOK)
	h.mustDo("PUT", path, map[string]any{"version": 1, "url": "https://charts.example.com", "password": helmNewPassword}, http.StatusOK)
	h.mustDo("GET", helmReposPath, nil, http.StatusOK)
	h.do("POST", helmReposPath, helmRepoBody("bad", "https://admin:hunter2@charts.example.com", helmPassword))
	h.do("POST", helmReposPath, helmRepoBody("bad2", "https://charts.example.com", ""))
	h.mustDo("DELETE", path, nil, http.StatusNoContent)

	h.mustDo("POST", helmReposPath, helmRepoBody("again", "https://again.example.com", helmPassword), http.StatusCreated)
	var stored []byte
	if err := h.pool.QueryRow(context.Background(), `SELECT password_ciphertext FROM helm_repositories WHERE name = 'again'`).Scan(&stored); err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(stored), helmPassword) {
		t.Error("the stored password is not encrypted")
	}

	for _, secret := range []string{helmPassword, helmNewPassword, "hunter2"} {
		for _, body := range h.bodies {
			if strings.Contains(body, secret) {
				t.Errorf("a response body holds %q", secret[:6])
			}
		}
		if strings.Contains(h.logs.String(), secret) {
			t.Errorf("the log holds %q", secret[:6])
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
			if strings.Contains(text, secret) {
				t.Errorf("an audit row holds %q", secret[:6])
			}
		}
		rows.Close()
		if n == 0 {
			t.Fatal("no audit rows were read")
		}
	}
	var got []string
	for _, a := range h.auditActions() {
		if strings.HasPrefix(a, "helm_repository.") {
			got = append(got, a)
		}
	}
	if want := "helm_repository.create,helm_repository.update,helm_repository.delete,helm_repository.create"; strings.Join(got, ",") != want {
		t.Fatalf("audit actions = %v, want %s", got, want)
	}
}
