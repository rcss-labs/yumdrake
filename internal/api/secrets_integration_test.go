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
		{method: "PATCH", path: "/api/v1/admin/secrets/1", body: map[string]any{"rotated": true}},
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
		if name == "another account" {
			if msg := errorMessage(got); !strings.Contains(msg, secretsAccount) || strings.Contains(msg, "999999999999") {
				t.Errorf("message %q, want the orchestrator's account and not an echo of the submitted one", msg)
			}
		}
	}
	if list := h.mustDo("GET", "/api/v1/admin/secrets", nil, http.StatusOK); len(list["secrets"].([]any)) != 0 {
		t.Errorf("a refused create stored something: %v", list)
	}
	if got := h.auditActions(); len(got) != 0 {
		t.Errorf("audit = %v, want nothing for refused creates", got)
	}

	// A name already in use is a conflict, not a validation failure.
	h.createSecret("db_password", "Database", dbSecretARN)
	code, got := h.do("POST", "/api/v1/admin/secrets", map[string]any{"name": "db_password", "label": "Other", "arn": apiSecretARN})
	if code != http.StatusConflict || errorCode(t, got) != "conflict" {
		t.Fatalf("duplicate: %d %v, want 409 conflict", code, got)
	}

	// With the prefix "*" any secret name in the account is accepted, another account still is not.
	h.rebuild(func(d *Deps) { d.SecretsAccount, d.SecretsPrefix = secretsAccount, "*" })
	h.createSecret("any_prefix", "Database", "arn:aws:secretsmanager:eu-west-1:123456789012:secret:prod/db-AbC123")
	list := h.mustDo("GET", "/api/v1/admin/secrets", nil, http.StatusOK)
	if list["prefix"] != "*" {
		t.Errorf("prefix = %v, want *", list["prefix"])
	}
	code, got = h.do("POST", "/api/v1/admin/secrets", map[string]any{"name": "other", "label": "L",
		"arn": "arn:aws:secretsmanager:eu-west-1:999999999999:secret:prod/db-AbC123"})
	if code != http.StatusBadRequest || errorCode(t, got) != "invalid" {
		t.Errorf("another account: %d %v, want 400 invalid", code, got)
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

	// Delete is final: the secret is gone, a second delete is a 404, and the name can be used again.
	if _, err := store.SecretByName(context.Background(), h.pool, "db_password"); err == nil {
		t.Error("the secret is still there after delete")
	}
	if code, _ := h.do("DELETE", path, nil); code != http.StatusNotFound {
		t.Errorf("second delete: %d, want 404", code)
	}
	h.createSecret("db_password", "Database again", dbSecretARN)
}

func jsonID(v any) string {
	f, _ := v.(float64)
	return idString(int64(f))
}

func TestSecretInAnInventoryAccountIsAcceptedOnCreateAndUpdate(t *testing.T) {
	const (
		envAccount      = "444455556666"
		readOnlyAccount = "777788889999"
		envJobARN       = "arn:aws:secretsmanager:eu-west-1:444455556666:secret:yumdrake-jobs/db-AbC123"
		readOnlyARN     = "arn:aws:secretsmanager:eu-west-1:777788889999:secret:yumdrake-jobs/db-AbC123"
	)
	h := secretsHarness(t)
	// No inventory is active yet: only Yumdrake's own account is allowed.
	code, got := h.do("POST", "/api/v1/admin/secrets", map[string]any{"name": "a", "label": "L", "arn": envJobARN})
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
	h.createSecret("a", "L", envJobARN)
	code, got = h.do("POST", "/api/v1/admin/secrets", map[string]any{"name": "b", "label": "L", "arn": readOnlyARN})
	if code != http.StatusBadRequest || !strings.Contains(errorMessage(got), envAccount) {
		t.Errorf("read-only account: %d %v, want 400 naming the allowed accounts", code, got)
	}
	own := h.createSecret("c", "L", dbSecretARN)
	path := "/api/v1/admin/secrets/" + jsonID(own["id"])
	h.mustDo("PATCH", path, map[string]any{"arn": envJobARN}, http.StatusOK)
	if code, got = h.do("PATCH", path, map[string]any{"arn": readOnlyARN}); code != http.StatusBadRequest {
		t.Errorf("update to a read-only account: %d %v, want 400", code, got)
	}
}

// listedSecret returns the row of name in the secrets list.
func (h *harness) listedSecret(name string) map[string]any {
	h.t.Helper()
	list := h.mustDo("GET", "/api/v1/admin/secrets", nil, http.StatusOK)
	for _, item := range list["secrets"].([]any) {
		if row, _ := item.(map[string]any); row["name"] == name {
			return row
		}
	}
	h.t.Fatalf("secret %s is not in the list %v", name, list)
	return nil
}

// latestAuditDetail returns the detail of the newest audit entry for action.
func (h *harness) latestAuditDetail(action string) map[string]any {
	h.t.Helper()
	for _, entry := range h.auditEntries() {
		if entry.Action != action {
			continue
		}
		var detail map[string]any
		if err := json.Unmarshal(entry.Detail, &detail); err != nil {
			h.t.Fatalf("%s detail: %v", action, err)
		}
		return detail
	}
	h.t.Fatalf("no %s audit entry", action)
	return nil
}

// setSecretColumns sets columns of the secret named name with direct SQL, for
// states the API cannot reach, such as a past rotate-by date.
func (h *harness) setSecretColumns(query string, args ...any) {
	h.t.Helper()
	if _, err := h.pool.Exec(context.Background(), query, args...); err != nil {
		h.t.Fatalf("exec %s: %v", query, err)
	}
}

func TestCreateSecretWithRotateByAndOwner(t *testing.T) {
	h := secretsHarness(t)
	rotateBy := time.Now().UTC().AddDate(0, 0, 30).Format(time.DateOnly)
	created := h.mustDo("POST", "/api/v1/admin/secrets", map[string]any{"name": "db_password", "label": "Database",
		"arn": dbSecretARN, "rotate_by": rotateBy, "owner": "#team-payments"}, http.StatusCreated)
	if created["rotate_by"] != rotateBy || created["owner"] != "#team-payments" || created["overdue"] != false {
		t.Errorf("created = %v, want rotate_by %s, owner #team-payments and not overdue", created, rotateBy)
	}
	if created["value_changed_at"] == nil {
		t.Errorf("created = %v, want value_changed_at set", created)
	}
	if detail := h.latestAuditDetail("secret.create"); detail["rotate_by"] != rotateBy || detail["owner"] != "#team-payments" {
		t.Errorf("secret.create detail = %v, want rotate_by and owner", detail)
	}

	listed := h.listedSecret("db_password")
	if listed["rotate_by"] != rotateBy || listed["owner"] != "#team-payments" || listed["overdue"] != false || listed["value_changed_at"] == nil {
		t.Errorf("listed = %v, want the same rotate_by, owner and value_changed_at", listed)
	}
}

func TestCreateSecretRefusesBadRotateByAndOwner(t *testing.T) {
	h := secretsHarness(t)
	past := time.Now().UTC().AddDate(0, 0, -10).Format(time.DateOnly)
	for name, body := range map[string]map[string]any{
		"rotate_by in the past": {"name": "a", "label": "L", "arn": dbSecretARN, "rotate_by": past},
		"rotate_by day first":   {"name": "a", "label": "L", "arn": dbSecretARN, "rotate_by": "31/12/2027"},
		"owner without a sign":  {"name": "a", "label": "L", "arn": dbSecretARN, "owner": "team-payments"},
		"owner too short":       {"name": "a", "label": "L", "arn": dbSecretARN, "owner": "U123"},
	} {
		code, got := h.do("POST", "/api/v1/admin/secrets", body)
		if code != http.StatusBadRequest || errorCode(t, got) != "invalid" {
			t.Errorf("%s: %d %v, want 400 invalid", name, code, got)
			continue
		}
		msg := errorMessage(got)
		owner, _ := body["owner"].(string)
		rotate, _ := body["rotate_by"].(string)
		for _, submitted := range []string{owner, rotate} {
			if submitted != "" && strings.Contains(msg, submitted) {
				t.Errorf("%s: message %q repeats the submitted %q", name, msg, submitted)
			}
		}
	}
	if list := h.mustDo("GET", "/api/v1/admin/secrets", nil, http.StatusOK); len(list["secrets"].([]any)) != 0 {
		t.Errorf("a refused create stored something: %v", list)
	}
	if got := h.auditActions(); len(got) != 0 {
		t.Errorf("audit = %v, want nothing for refused creates", got)
	}
}

func TestUpdateSecretRotationFieldsAreAudited(t *testing.T) {
	h := secretsHarness(t)
	created := h.createSecret("db_password", "Database", dbSecretARN)
	path := "/api/v1/admin/secrets/" + jsonID(created["id"])
	rotateBy := time.Now().UTC().AddDate(0, 0, 30).Format(time.DateOnly)

	updated := h.mustDo("PATCH", path, map[string]any{"rotate_by": rotateBy, "owner": "#team-payments"}, http.StatusOK)
	if updated["rotate_by"] != rotateBy || updated["owner"] != "#team-payments" {
		t.Fatalf("patch = %v, want rotate_by %s and owner #team-payments", updated, rotateBy)
	}
	detail := h.latestAuditDetail("secret.update")
	if detail["rotate_by"] != rotateBy || detail["owner"] != "#team-payments" {
		t.Errorf("secret.update detail = %v, want rotate_by and owner", detail)
	}
	if _, marked := detail["rotated"]; marked {
		t.Errorf("secret.update detail = %v, want no rotated for a patch without it", detail)
	}

	cleared := h.mustDo("PATCH", path, map[string]any{"rotate_by": "", "owner": ""}, http.StatusOK)
	if cleared["rotate_by"] != nil || cleared["owner"] != "" {
		t.Errorf("cleared = %v, want rotate_by null and owner empty", cleared)
	}
	if detail := h.latestAuditDetail("secret.update"); detail["rotate_by"] != "" || detail["owner"] != "" {
		t.Errorf("secret.update detail = %v, want empty rotate_by and owner", detail)
	}
}

func TestMarkSecretRotatedRecordsValueChange(t *testing.T) {
	h := secretsHarness(t)
	created := h.createSecret("db_password", "Database", dbSecretARN)
	path := "/api/v1/admin/secrets/" + jsonID(created["id"])
	h.setSecretColumns("UPDATE secrets SET value_changed_at = NULL WHERE name = $1", "db_password")
	if got := h.listedSecret("db_password")["value_changed_at"]; got != nil {
		t.Fatalf("value_changed_at = %v, want null for an older reference", got)
	}

	h.mustDo("PATCH", path, map[string]any{"label": "Primary"}, http.StatusOK)
	if got := h.listedSecret("db_password")["value_changed_at"]; got != nil {
		t.Errorf("a label-only change set value_changed_at to %v", got)
	}

	h.mustDo("PATCH", path, map[string]any{"rotated": true}, http.StatusOK)
	if got := h.listedSecret("db_password")["value_changed_at"]; got == nil {
		t.Errorf("marking rotated left value_changed_at null")
	}
	if detail := h.latestAuditDetail("secret.update"); detail["rotated"] != true {
		t.Errorf("secret.update detail = %v, want rotated true", detail)
	}

	// An old time set directly shows which changes move the value-changed time.
	h.setSecretColumns("UPDATE secrets SET value_changed_at = $1 WHERE name = $2", time.Date(2020, 1, 1, 0, 0, 0, 0, time.UTC), "db_password")
	h.mustDo("PATCH", path, map[string]any{"label": "Again"}, http.StatusOK)
	if got, _ := h.listedSecret("db_password")["value_changed_at"].(string); !strings.HasPrefix(got, "2020-01-01") {
		t.Errorf("a label-only change moved value_changed_at to %q", got)
	}
	h.mustDo("PATCH", path, map[string]any{"arn": apiSecretARN}, http.StatusOK)
	if got, _ := h.listedSecret("db_password")["value_changed_at"].(string); got == "" || strings.HasPrefix(got, "2020-01-01") {
		t.Errorf("an arn change left value_changed_at at %q", got)
	}
}

func TestUpdateSecretAcceptsUnchangedPastRotateBy(t *testing.T) {
	h := secretsHarness(t)
	created := h.createSecret("db_password", "Database", dbSecretARN)
	path := "/api/v1/admin/secrets/" + jsonID(created["id"])
	past := time.Now().UTC().AddDate(0, 0, -10).Format(time.DateOnly)
	olderPast := time.Now().UTC().AddDate(0, 0, -20).Format(time.DateOnly)
	h.setSecretColumns("UPDATE secrets SET rotate_by = $1::date WHERE name = $2", past, "db_password")
	if got := h.listedSecret("db_password"); got["overdue"] != true || got["rotate_by"] != past {
		t.Fatalf("listed = %v, want overdue with rotate_by %s", got, past)
	}

	// The page sends back the date it showed, so an unchanged past date is accepted.
	h.mustDo("PATCH", path, map[string]any{"label": "x", "rotate_by": past}, http.StatusOK)
	if code, got := h.do("PATCH", path, map[string]any{"rotate_by": olderPast}); code != http.StatusBadRequest {
		t.Errorf("a different past date: %d %v, want 400", code, got)
	}
}

func TestMarkRotatedClearsAPassedRotateBy(t *testing.T) {
	h := secretsHarness(t)
	created := h.createSecret("db_password", "Database", dbSecretARN)
	path := "/api/v1/admin/secrets/" + jsonID(created["id"])
	past := time.Now().UTC().AddDate(0, 0, -10).Format(time.DateOnly)
	h.setSecretColumns("UPDATE secrets SET rotate_by = $1::date WHERE name = $2", past, "db_password")

	updated := h.mustDo("PATCH", path, map[string]any{"rotated": true}, http.StatusOK)
	if updated["rotate_by"] != nil || updated["overdue"] == true {
		t.Errorf("patch = %v, want rotate_by null and not overdue", updated)
	}
	if got := h.listedSecret("db_password"); got["rotate_by"] != nil || got["overdue"] == true {
		t.Errorf("listed = %v, want rotate_by null and not overdue", got)
	}
	detail := h.latestAuditDetail("secret.update")
	if detail["rotate_by"] != "" || detail["rotated"] != true {
		t.Errorf("secret.update detail = %v, want rotate_by empty and rotated true", detail)
	}
}

func TestMarkRotatedKeepsAFutureRotateBy(t *testing.T) {
	h := secretsHarness(t)
	created := h.createSecret("db_password", "Database", dbSecretARN)
	path := "/api/v1/admin/secrets/" + jsonID(created["id"])
	future := time.Now().UTC().AddDate(0, 0, 30).Format(time.DateOnly)
	h.mustDo("PATCH", path, map[string]any{"rotate_by": future}, http.StatusOK)

	updated := h.mustDo("PATCH", path, map[string]any{"rotated": true}, http.StatusOK)
	if updated["rotate_by"] != future {
		t.Errorf("patch = %v, want rotate_by %s kept", updated, future)
	}
}

func TestMarkRotatedWithANewRotateBy(t *testing.T) {
	h := secretsHarness(t)
	created := h.createSecret("db_password", "Database", dbSecretARN)
	path := "/api/v1/admin/secrets/" + jsonID(created["id"])
	past := time.Now().UTC().AddDate(0, 0, -10).Format(time.DateOnly)
	h.setSecretColumns("UPDATE secrets SET rotate_by = $1::date WHERE name = $2", past, "db_password")
	next := time.Now().UTC().AddDate(0, 0, 90).Format(time.DateOnly)

	updated := h.mustDo("PATCH", path, map[string]any{"rotated": true, "rotate_by": next}, http.StatusOK)
	if updated["rotate_by"] != next {
		t.Errorf("patch = %v, want rotate_by %s", updated, next)
	}
}

func TestUpdateSecretRefusesABadOwner(t *testing.T) {
	h := secretsHarness(t)
	created := h.createSecret("db_password", "Database", dbSecretARN)
	path := "/api/v1/admin/secrets/" + jsonID(created["id"])

	code, got := h.do("PATCH", path, map[string]any{"owner": "team-payments"})
	if code != http.StatusBadRequest || errorCode(t, got) != "invalid" {
		t.Fatalf("bad owner: %d %v, want 400 invalid", code, got)
	}
	if msg := errorMessage(got); strings.Contains(msg, "team-payments") {
		t.Errorf("message %q repeats the submitted owner", msg)
	}
}
