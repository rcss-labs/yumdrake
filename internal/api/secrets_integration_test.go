//go:build integration

package api

import (
	"context"
	"encoding/json"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/rcss-labs/yumdrake/internal/spec"
	"github.com/rcss-labs/yumdrake/internal/store"
)

const (
	secretsAccount = "123456789012"
	dbSecretARN    = "arn:aws:secretsmanager:eu-west-1:123456789012:secret:yumdrake-jobs/db-AbC123"
	apiSecretARN   = "arn:aws:secretsmanager:us-east-1:123456789012:secret:yumdrake-jobs/api/key-ZzY987"
)

// secretsHarness is a harness whose orchestrator runs in secretsAccount.
func secretsHarness(t *testing.T) *harness {
	t.Helper()
	h := newHarness(t)
	h.rebuild(func(d *Deps) { d.SecretsAccount, d.SecretsPrefix = secretsAccount, "yumdrake-jobs/" })
	return h
}

func (h *harness) createSecret(name, label, arn string) map[string]any {
	h.t.Helper()
	return h.mustDo("POST", "/api/v1/admin/secrets", map[string]any{"name": name, "label": label, "arn": arn}, http.StatusCreated)
}

func TestSecretsRequireManageSecrets(t *testing.T) {
	h := secretsHarness(t)
	plain := h.newUser("nosecrets")
	plainToken, _ := h.newToken(plain.ID)
	// manage_connections and manage_access do not open the secrets.
	other := h.newUser("othergrants")
	h.grant(other.ID, "manage_connections")
	h.grant(other.ID, "manage_access")
	otherToken, _ := h.newToken(other.ID)
	manager := h.newUser("secretsmanager")
	h.grant(manager.ID, "manage_secrets")
	managerToken, _ := h.newToken(manager.ID)

	for _, token := range []string{plainToken, otherToken} {
		for _, req := range []sent{
			{method: "GET", path: "/api/v1/admin/secrets"},
			{method: "POST", path: "/api/v1/admin/secrets", body: map[string]any{"name": "a", "label": "A", "arn": dbSecretARN}},
			{method: "PATCH", path: "/api/v1/admin/secrets/1", body: map[string]any{"label": "B"}},
			{method: "DELETE", path: "/api/v1/admin/secrets/1"},
		} {
			req.bearer = token
			if rec := h.send(req); rec.Code != http.StatusForbidden {
				t.Errorf("%s %s without manage_secrets: %s, want 403", req.method, req.path, failure(rec))
			}
		}
	}
	rec := h.send(sent{method: "POST", path: "/api/v1/admin/secrets", bearer: managerToken,
		body: map[string]any{"name": "db_password", "label": "Database", "arn": dbSecretARN}})
	if rec.Code != http.StatusCreated {
		t.Fatalf("create with manage_secrets: %s", failure(rec))
	}
	// A global admin always has it.
	h.createSecret("api_key", "API key", apiSecretARN)
}

func TestViewSecretsListsButCannotWrite(t *testing.T) {
	h := secretsHarness(t)
	h.createSecret("db_password", "Database", dbSecretARN)
	viewer := h.newUser("secretsviewer")
	h.grant(viewer.ID, "view_secrets")
	viewerToken, _ := h.newToken(viewer.ID)

	rec := h.send(sent{method: "GET", path: "/api/v1/admin/secrets", bearer: viewerToken})
	if rec.Code != http.StatusOK {
		t.Fatalf("list with view_secrets: %s, want 200", failure(rec))
	}
	for _, req := range []sent{
		{method: "POST", path: "/api/v1/admin/secrets", body: map[string]any{"name": "a", "label": "A", "arn": apiSecretARN}},
		{method: "PATCH", path: "/api/v1/admin/secrets/1", body: map[string]any{"label": "B"}},
		{method: "DELETE", path: "/api/v1/admin/secrets/1"},
	} {
		req.bearer = viewerToken
		if rec := h.send(req); rec.Code != http.StatusForbidden {
			t.Errorf("%s %s with only view_secrets: %s, want 403", req.method, req.path, failure(rec))
		}
	}
}

func TestCreateSecretAndList(t *testing.T) {
	h := secretsHarness(t)
	created := h.createSecret("db_password", "  Database password  ", dbSecretARN)
	if created["name"] != "db_password" || created["label"] != "Database password" || created["arn"] != dbSecretARN {
		t.Fatalf("created = %v", created)
	}
	if created["id"] == nil || created["created_at"] == nil || created["updated_at"] == nil {
		t.Fatalf("created = %v, want id and timestamps", created)
	}
	h.createSecret("api_key", "API key", apiSecretARN)

	list := h.mustDo("GET", "/api/v1/admin/secrets", nil, http.StatusOK)
	secrets, _ := list["secrets"].([]any)
	if len(secrets) != 2 {
		t.Fatalf("list = %v, want 2 secrets", list)
	}
	first, _ := secrets[0].(map[string]any)
	if first["name"] != "api_key" {
		t.Errorf("first = %v, want secrets ordered by name", first)
	}
	if first["created_by_name"] == "" || first["updated_by_name"] == "" {
		t.Errorf("first = %v, want who created and updated it", first)
	}
	if list["account"] != secretsAccount || list["prefix"] != "yumdrake-jobs/" {
		t.Errorf("list = %v, want the account and prefix the page shows", list)
	}
	if got, err := store.SecretByName(context.Background(), h.pool, "db_password"); err != nil || got.ARN != dbSecretARN {
		t.Errorf("SecretByName = %+v, %v", got, err)
	}
}

func TestAnyNamePrefixAcceptsAnySecretNameInTheAccount(t *testing.T) {
	h := newHarness(t)
	h.rebuild(func(d *Deps) { d.SecretsAccount, d.SecretsPrefix = secretsAccount, "*" })
	h.createSecret("db_password", "Database", "arn:aws:secretsmanager:eu-west-1:123456789012:secret:prod/db-AbC123")
	list := h.mustDo("GET", "/api/v1/admin/secrets", nil, http.StatusOK)
	if list["prefix"] != "*" {
		t.Errorf("prefix = %v, want *", list["prefix"])
	}
	code, got := h.do("POST", "/api/v1/admin/secrets", map[string]any{"name": "other", "label": "L",
		"arn": "arn:aws:secretsmanager:eu-west-1:999999999999:secret:prod/db-AbC123"})
	if code != http.StatusBadRequest || errorCode(t, got) != "invalid" {
		t.Errorf("another account: %d %v, want 400 invalid", code, got)
	}
}

func TestEmptySecretsListIsAnArray(t *testing.T) {
	h := secretsHarness(t)
	list := h.mustDo("GET", "/api/v1/admin/secrets", nil, http.StatusOK)
	if secrets, ok := list["secrets"].([]any); !ok || len(secrets) != 0 {
		t.Fatalf("list = %v, want an empty array", list)
	}
}

func TestCreateSecretValidation(t *testing.T) {
	h := secretsHarness(t)
	for name, body := range map[string]map[string]any{
		"uppercase name":      {"name": "DbPassword", "label": "L", "arn": dbSecretARN},
		"name with a dash":    {"name": "db-password", "label": "L", "arn": dbSecretARN},
		"empty name":          {"name": "", "label": "L", "arn": dbSecretARN},
		"name too long":       {"name": "a" + strings.Repeat("b", 63), "label": "L", "arn": dbSecretARN},
		"empty label":         {"name": "a", "label": "  ", "arn": dbSecretARN},
		"long label":          {"name": "a", "label": strings.Repeat("x", 201), "arn": dbSecretARN},
		"control in label":    {"name": "a", "label": "x\u0007y", "arn": dbSecretARN},
		"not an arn":          {"name": "a", "label": "L", "arn": "hunter2"},
		"another account":     {"name": "a", "label": "L", "arn": "arn:aws:secretsmanager:eu-west-1:999999999999:secret:yumdrake-jobs/db-AbC123"},
		"another prefix":      {"name": "a", "label": "L", "arn": "arn:aws:secretsmanager:eu-west-1:123456789012:secret:prod/db-AbC123"},
		"prefix not at start": {"name": "a", "label": "L", "arn": "arn:aws:secretsmanager:eu-west-1:123456789012:secret:x/yumdrake-jobs/db-AbC123"},
		"unknown field":       {"name": "a", "label": "L", "arn": dbSecretARN, "value": "hunter2"},
	} {
		code, got := h.do("POST", "/api/v1/admin/secrets", body)
		if code != http.StatusBadRequest || errorCode(t, got) != "invalid" {
			t.Errorf("%s: %d %v, want 400 invalid", name, code, got)
		}
	}
	if list := h.mustDo("GET", "/api/v1/admin/secrets", nil, http.StatusOK); len(list["secrets"].([]any)) != 0 {
		t.Errorf("a refused create stored something: %v", list)
	}
	if got := h.auditActions(); len(got) != 0 {
		t.Errorf("audit = %v, want nothing for refused creates", got)
	}
}

func TestWrongAccountMessageNamesTheAccount(t *testing.T) {
	h := secretsHarness(t)
	_, got := h.do("POST", "/api/v1/admin/secrets", map[string]any{"name": "a", "label": "L",
		"arn": "arn:aws:secretsmanager:eu-west-1:999999999999:secret:yumdrake-jobs/db-AbC123"})
	if msg := errorMessage(got); !strings.Contains(msg, secretsAccount) || strings.Contains(msg, "999999999999") {
		t.Errorf("message %q, want the orchestrator's account and not an echo of the submitted one", msg)
	}
}

func TestCreateSecretRefusedWhileAccountUnset(t *testing.T) {
	h := newHarness(t) // no SecretsAccount
	code, got := h.do("POST", "/api/v1/admin/secrets", map[string]any{"name": "a", "label": "L", "arn": dbSecretARN})
	if code != http.StatusUnprocessableEntity {
		t.Fatalf("create without an account: %d %v, want 422", code, got)
	}
	if msg := errorMessage(got); !strings.Contains(msg, "YUMDRAKE_SECRETS_ACCOUNT") {
		t.Errorf("message %q, want it to name YUMDRAKE_SECRETS_ACCOUNT", msg)
	}
	// Listing still works so that the page can say what is missing.
	list := h.mustDo("GET", "/api/v1/admin/secrets", nil, http.StatusOK)
	if list["account"] != "" {
		t.Errorf("list = %v, want an empty account", list)
	}
}

func TestDuplicateSecretNameIs409(t *testing.T) {
	h := secretsHarness(t)
	h.createSecret("db_password", "Database", dbSecretARN)
	code, got := h.do("POST", "/api/v1/admin/secrets", map[string]any{"name": "db_password", "label": "Other", "arn": apiSecretARN})
	if code != http.StatusConflict || errorCode(t, got) != "conflict" {
		t.Fatalf("duplicate: %d %v, want 409 conflict", code, got)
	}
}

func TestUpdateSecretChangesLabelAndARNButNotName(t *testing.T) {
	h := secretsHarness(t)
	created := h.createSecret("db_password", "Database", dbSecretARN)
	path := "/api/v1/admin/secrets/" + jsonID(created["id"])

	updated := h.mustDo("PATCH", path, map[string]any{"label": "Primary database"}, http.StatusOK)
	if updated["label"] != "Primary database" || updated["arn"] != dbSecretARN || updated["name"] != "db_password" {
		t.Fatalf("label-only patch = %v", updated)
	}
	updated = h.mustDo("PATCH", path, map[string]any{"arn": apiSecretARN}, http.StatusOK)
	if updated["label"] != "Primary database" || updated["arn"] != apiSecretARN {
		t.Fatalf("arn-only patch = %v", updated)
	}

	for name, body := range map[string]map[string]any{
		"rename":        {"name": "renamed"},
		"empty":         {},
		"empty label":   {"label": ""},
		"bad arn":       {"arn": "nope"},
		"other account": {"arn": "arn:aws:secretsmanager:eu-west-1:999999999999:secret:yumdrake-jobs/db-AbC123"},
		"other prefix":  {"arn": "arn:aws:secretsmanager:eu-west-1:123456789012:secret:prod/db-AbC123"},
	} {
		if code, got := h.do("PATCH", path, body); code != http.StatusBadRequest {
			t.Errorf("%s: %d %v, want 400", name, code, got)
		}
	}
	// Even a name sent back unchanged is refused: the field does not exist for an edit.
	if code, _ := h.do("PATCH", path, map[string]any{"name": "db_password", "label": "x"}); code != http.StatusBadRequest {
		t.Errorf("patch naming the secret: %d, want 400", code)
	}
	if code, _ := h.do("PATCH", "/api/v1/admin/secrets/999999", map[string]any{"label": "x"}); code != http.StatusNotFound {
		t.Errorf("patch of an unknown secret: %d, want 404", code)
	}
	got, err := store.SecretByName(context.Background(), h.pool, "db_password")
	if err != nil || got.Label != "Primary database" || got.ARN != apiSecretARN {
		t.Errorf("stored = %+v, %v", got, err)
	}
	if got.UpdatedBy == nil || *got.UpdatedBy != h.admin.ID {
		t.Errorf("updated_by = %v, want the admin", got.UpdatedBy)
	}
}

func TestDeleteSecret(t *testing.T) {
	h := secretsHarness(t)
	created := h.createSecret("db_password", "Database", dbSecretARN)
	path := "/api/v1/admin/secrets/" + jsonID(created["id"])
	h.mustDo("DELETE", path, nil, http.StatusNoContent)
	if _, err := store.SecretByName(context.Background(), h.pool, "db_password"); err == nil {
		t.Error("the secret is still there after delete")
	}
	if code, _ := h.do("DELETE", path, nil); code != http.StatusNotFound {
		t.Errorf("second delete: %d, want 404", code)
	}
	// The name can be used again.
	h.createSecret("db_password", "Database again", dbSecretARN)
}

func TestSecretWritesAreAudited(t *testing.T) {
	h := secretsHarness(t)
	created := h.createSecret("db_password", "Database", dbSecretARN)
	path := "/api/v1/admin/secrets/" + jsonID(created["id"])
	h.mustDo("PATCH", path, map[string]any{"label": "Primary", "arn": apiSecretARN}, http.StatusOK)
	h.mustDo("DELETE", path, nil, http.StatusNoContent)

	want := []string{"secret.create", "secret.update", "secret.delete"}
	got := h.auditActions()
	if strings.Join(got, ",") != strings.Join(want, ",") {
		t.Fatalf("audit actions = %v, want %v", got, want)
	}
	entries := h.auditEntries() // newest first
	for i, wantDetail := range []map[string]string{
		{"name": "db_password", "label": "Database", "arn": dbSecretARN},
		{"name": "db_password", "label": "Primary", "arn": apiSecretARN},
		{"name": "db_password", "label": "Primary", "arn": apiSecretARN},
	} {
		entry := entries[len(entries)-1-i]
		if entry.TargetType != "secret" || entry.TargetID != jsonID(created["id"]) {
			t.Errorf("%s target = %s/%s", entry.Action, entry.TargetType, entry.TargetID)
		}
		var detail map[string]any
		if err := json.Unmarshal(entry.Detail, &detail); err != nil {
			t.Fatalf("%s detail: %v", entry.Action, err)
		}
		for key, value := range wantDetail {
			if detail[key] != value {
				t.Errorf("%s detail %s = %v, want %q (detail %v)", entry.Action, key, detail[key], value, detail)
			}
		}
	}
}

func jsonID(v any) string {
	f, _ := v.(float64)
	return idString(int64(f))
}

func TestSecretInAnInventoryAccountIsAcceptedOnCreateAndUpdate(t *testing.T) {
	const (
		envAccount      = "444455556666"
		readOnlyAccount = "777788889999"
		envSecretARN    = "arn:aws:secretsmanager:eu-west-1:444455556666:secret:yumdrake-jobs/db-AbC123"
		readOnlyARN     = "arn:aws:secretsmanager:eu-west-1:777788889999:secret:yumdrake-jobs/db-AbC123"
	)
	h := secretsHarness(t)
	// No inventory is active yet: only Yumdrake's own account is allowed.
	code, got := h.do("POST", "/api/v1/admin/secrets", map[string]any{"name": "a", "label": "L", "arn": envSecretARN})
	if code != http.StatusBadRequest {
		t.Fatalf("without an active inventory: %d %v, want 400", code, got)
	}
	inventory := spec.Inventory{
		Environments:     []spec.Environment{{Name: "prod-eu", Label: "prod", AWSAccount: envAccount}},
		ReadOnlyAccounts: []string{readOnlyAccount},
		Services:         map[string]spec.Service{},
	}
	if _, err := store.ActivateSnapshot(context.Background(), h.pool, "inv1", mustMarshal(t, inventory), nil, time.Now()); err != nil {
		t.Fatalf("ActivateSnapshot: %v", err)
	}
	h.createSecret("a", "L", envSecretARN)
	code, got = h.do("POST", "/api/v1/admin/secrets", map[string]any{"name": "b", "label": "L", "arn": readOnlyARN})
	if code != http.StatusBadRequest || !strings.Contains(errorMessage(got), envAccount) {
		t.Errorf("read-only account: %d %v, want 400 naming the allowed accounts", code, got)
	}
	own := h.createSecret("c", "L", dbSecretARN)
	path := "/api/v1/admin/secrets/" + jsonID(own["id"])
	h.mustDo("PATCH", path, map[string]any{"arn": envSecretARN}, http.StatusOK)
	if code, got = h.do("PATCH", path, map[string]any{"arn": readOnlyARN}); code != http.StatusBadRequest {
		t.Errorf("update to a read-only account: %d %v, want 400", code, got)
	}
}
