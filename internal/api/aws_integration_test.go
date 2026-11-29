//go:build integration

package api

import (
	"bytes"
	"context"
	"encoding/json"
	"net/http"
	"strings"
	"testing"

	"github.com/aws/aws-sdk-go-v2/aws"
	"github.com/aws/aws-sdk-go-v2/credentials"

	"github.com/rcss-labs/yumdrake/internal/store"
)

func awsRoleBody(name, account string) map[string]any {
	role := map[string]any{"method": "role", "role_arn": "arn:aws:iam::" + account + ":role/yumdrake"}
	return map[string]any{"name": name, "account_id": account, "discovery": role, "deploy": role}
}

func awsKeyCredential(keyID, secret string) map[string]any {
	return map[string]any{"method": "key", "access_key_id": keyID, "secret_access_key": secret}
}

func TestCreateAccountNeverReturnsSecretAndAudits(t *testing.T) {
	h := newHarness(t)
	const (
		discoveryKeyID  = "AKIADISCOVERYKEY0001"
		discoverySecret = "discovery/Secret+AccessKey/0123456789abcdef"
		deployKeyID     = "AKIADEPLOYKEYXXXX002"
		deploySecret    = "deploy/Secret+AccessKey/fedcba9876543210"
	)
	body := h.mustDo("POST", "/api/v1/admin/aws-accounts", map[string]any{
		"name": "prod", "account_id": "123456789012",
		"discovery": awsKeyCredential(discoveryKeyID, discoverySecret),
		"deploy":    awsKeyCredential(deployKeyID, deploySecret),
	}, http.StatusCreated)
	h.mustDo("GET", "/api/v1/admin/aws-accounts", nil, http.StatusOK)

	// The answer has the shape the web screen reads, and nothing more.
	if body["name"] != "prod" || body["account_id"] != "123456789012" || body["id"] == nil || body["created_at"] == nil {
		t.Fatalf("created account = %v", body)
	}
	discovery, _ := body["discovery"].(map[string]any)
	if len(discovery) != 4 || discovery["method"] != "key" || discovery["access_key_id_last4"] != "0001" ||
		discovery["role_arn"] != "" || discovery["external_id"] != "" {
		t.Errorf("discovery view = %v", discovery)
	}
	if envs, ok := body["environments"].([]any); !ok || len(envs) != 0 {
		t.Errorf("environments = %v, want []", body["environments"])
	}

	// No response and no audit detail holds a secret, or more of a key id than its last 4.
	var searched []string
	searched = append(searched, h.bodies...)
	searched = append(searched, h.logs.String())
	for _, e := range h.auditEntries() {
		searched = append(searched, e.Action+" "+e.TargetType+" "+e.TargetID+" "+string(e.Detail))
	}
	if len(h.bodies) != 2 || len(searched) < 4 {
		t.Fatalf("searched %d responses and %d texts, want 2 and at least 3", len(h.bodies), len(searched))
	}
	forbidden := []string{discoverySecret, deploySecret, discoveryKeyID, deployKeyID,
		discoveryKeyID[:len(discoveryKeyID)-4], deployKeyID[:len(deployKeyID)-4],
		strings.Split(discoverySecret, "/")[1], strings.Split(deploySecret, "/")[1]}
	for i, text := range searched {
		for _, bad := range forbidden {
			if strings.Contains(text, bad) {
				t.Errorf("text %d contains %q: %s", i, bad, text)
			}
		}
	}
	if h.auditCount("aws_account.create") != 1 {
		t.Errorf("audit actions = %v, want one aws_account.create", h.auditActions())
	}

	// What is stored is ciphertext that only decrypts under its own purpose.
	ctx := context.Background()
	storedDiscovery, err := store.DiscoverySecret(ctx, h.pool, "123456789012")
	if err != nil {
		t.Fatalf("DiscoverySecret: %v", err)
	}
	// The orchestrator code has no reader of this column (it is read only in
	// internal/awsx/deploy), so the test queries it directly.
	var storedDeploy []byte
	if err := h.pool.QueryRow(ctx, "SELECT deploy_secret_ciphertext FROM aws_accounts WHERE account_id = $1", "123456789012").Scan(&storedDeploy); err != nil {
		t.Fatalf("read the deploy ciphertext: %v", err)
	}
	if plain, err := h.cipher.Decrypt(ctx, "aws-discovery", storedDiscovery); err != nil || string(plain) != discoverySecret {
		t.Errorf("discovery ciphertext under aws-discovery = %q, %v", plain, err)
	}
	if plain, err := h.cipher.Decrypt(ctx, "aws-deploy", storedDeploy); err != nil || string(plain) != deploySecret {
		t.Errorf("deploy ciphertext under aws-deploy = %q, %v", plain, err)
	}
	if _, err := h.cipher.Decrypt(ctx, "aws-deploy", storedDiscovery); err == nil {
		t.Error("the discovery secret decrypts as a deployment secret")
	}
	if _, err := h.cipher.Decrypt(ctx, "aws-discovery", storedDeploy); err == nil {
		t.Error("the deployment secret decrypts as a discovery secret")
	}
	if strings.Contains(string(storedDiscovery), discoverySecret) || strings.Contains(string(storedDeploy), deploySecret) {
		t.Error("a stored secret is plaintext")
	}
}

func TestCreateAccountValidatesInputAndRejectsDuplicates(t *testing.T) {
	h := newHarness(t)
	role := func(account string) map[string]any { return awsRoleBody("x", account)["discovery"].(map[string]any) }
	with := func(change func(map[string]any)) map[string]any {
		b := awsRoleBody("valid", "111111111111")
		change(b)
		return b
	}
	for name, body := range map[string]map[string]any{
		"no name":            with(func(b map[string]any) { b["name"] = " " }),
		"short account id":   with(func(b map[string]any) { b["account_id"] = "12345" }),
		"letters in account": with(func(b map[string]any) { b["account_id"] = "12345678901a" }),
		"unknown method":     with(func(b map[string]any) { b["discovery"] = map[string]any{"method": "sso"} }),
		"role without arn":   with(func(b map[string]any) { b["deploy"] = map[string]any{"method": "role"} }),
		"role arn not a role": with(func(b map[string]any) {
			b["deploy"] = map[string]any{"method": "role", "role_arn": "arn:aws:s3:::bucket"}
		}),
		"role with a key": with(func(b map[string]any) {
			b["discovery"] = map[string]any{"method": "role", "role_arn": role("111111111111")["role_arn"], "secret_access_key": "leak-check-secret"}
		}),
		"key id too short to hide": with(func(b map[string]any) {
			b["discovery"] = awsKeyCredential("AKIA12345", "s3cret-value")
		}),
		"key without secret": with(func(b map[string]any) {
			b["discovery"] = map[string]any{"method": "key", "access_key_id": "AKIAEXAMPLE0001"}
		}),
		"key with a role": with(func(b map[string]any) {
			b["discovery"] = map[string]any{"method": "key", "access_key_id": "AKIAEXAMPLE0002", "secret_access_key": "s3cret-value", "role_arn": "arn:aws:iam::111111111111:role/x"}
		}),
		"unknown field":        with(func(b map[string]any) { b["extra"] = true }),
		"unknown nested field": with(func(b map[string]any) { b["deploy"].(map[string]any)["session_token"] = "t" }),
		"control character":    with(func(b map[string]any) { b["name"] = "bad\x07name" }),
		"missing deploy":       with(func(b map[string]any) { delete(b, "deploy") }),
	} {
		code, got := h.do("POST", "/api/v1/admin/aws-accounts", body)
		if code != http.StatusBadRequest || errorCode(t, got) != "invalid" {
			t.Errorf("%s: POST = %d %v, want 400 invalid", name, code, got)
		}
	}
	for _, body := range h.bodies {
		if strings.Contains(body, "leak-check-secret") || strings.Contains(body, "s3cret-value") {
			t.Errorf("an error response repeats a submitted secret: %s", body)
		}
	}
	if len(h.auditActions()) != 0 {
		t.Errorf("refused requests were audited: %v", h.auditActions())
	}

	h.mustDo("POST", "/api/v1/admin/aws-accounts", awsRoleBody("one", "111111111111"), http.StatusCreated)
	for name, body := range map[string]map[string]any{
		"same name":       awsRoleBody("one", "222222222222"),
		"same account id": awsRoleBody("two", "111111111111"),
	} {
		code, got := h.do("POST", "/api/v1/admin/aws-accounts", body)
		if code != http.StatusConflict || errorCode(t, got) != "conflict" {
			t.Errorf("%s: POST = %d %v, want 409 conflict", name, code, got)
		}
	}
	if n := h.auditCount("aws_account.create"); n != 1 {
		t.Errorf("aws_account.create audited %d times, want 1 (a duplicate rolls its audit entry back)", n)
	}
}

func TestSavingADeployRoleFromAnotherAccountIsRefused(t *testing.T) {
	h := newHarness(t)
	for _, which := range []string{"discovery", "deploy"} {
		body := awsRoleBody("wrong-"+which, "111111111111")
		body[which] = map[string]any{"method": "role", "role_arn": "arn:aws:iam::999999999999:role/yumdrake"}
		code, got := h.do("POST", "/api/v1/admin/aws-accounts", body)
		if code != http.StatusUnprocessableEntity || errorCode(t, got) != "invalid" {
			t.Fatalf("%s role of another account: POST = %d %v, want 422 invalid", which, code, got)
		}
		problems, _ := got["error"].(map[string]any)["problems"].([]any)
		first, _ := problems[0].(map[string]any)
		message, _ := first["message"].(string)
		if len(problems) != 1 || first["file"] != which+".role_arn" || !strings.Contains(message, "999999999999") || !strings.Contains(message, "111111111111") {
			t.Errorf("%s problems = %v, want one problem on %s.role_arn naming both accounts", which, problems, which)
		}
	}
	if n := h.auditCount("aws_account.create"); n != 0 {
		t.Errorf("refused saves were audited %d times", n)
	}
	// A role of the connection's own account is fine.
	h.mustDo("POST", "/api/v1/admin/aws-accounts", awsRoleBody("right", "111111111111"), http.StatusCreated)
}

func TestListAccountsNamesTheEnvironmentsUsingEach(t *testing.T) {
	h := newHarness(t)
	h.pushInventory("c1")
	h.setInventorySource()
	// The fixture inventory has environments on 111111111111, 222222222222 (two) and 333333333333.
	h.mustDo("POST", "/api/v1/admin/aws-accounts", awsRoleBody("shared", "222222222222"), http.StatusCreated)
	h.mustDo("POST", "/api/v1/admin/aws-accounts", awsRoleBody("unused", "444444444444"), http.StatusCreated)

	_, raw := h.doRaw("GET", "/api/v1/admin/aws-accounts", h.adminToken, nil)
	var list struct {
		Accounts []struct {
			Name         string   `json:"name"`
			Environments []string `json:"environments"`
		} `json:"accounts"`
	}
	if err := json.Unmarshal(raw, &list); err != nil {
		t.Fatalf("decode: %v", err)
	}
	got := map[string][]string{}
	for _, a := range list.Accounts {
		got[a.Name] = a.Environments
	}
	if len(list.Accounts) != 2 || strings.Join(got["shared"], ",") != "dev-02,dev-03" || got["unused"] == nil || len(got["unused"]) != 0 {
		t.Errorf("accounts = %v, want shared: dev-02,dev-03 and unused: []", got)
	}
}

func TestTestConnectionOfAnUnknownAccountIsNotFound(t *testing.T) {
	h := newHarness(t)
	code, body := h.do("POST", "/api/v1/admin/aws-accounts/424242/test", nil)
	if code != http.StatusNotFound || errorCode(t, body) != "not_found" {
		t.Fatalf("test of an unknown account = %d %v, want 404", code, body)
	}
}

// A connection test that cannot reach AWS says so with a code, never with the
// secret it used, and is audited without it.
func TestTestConnectionFailureReportsACodeNotTheSecret(t *testing.T) {
	h := newHarness(t)
	const secret = "unreachable/Secret+Key/0123456789"
	cfg := aws.Config{Region: "us-east-1", BaseEndpoint: aws.String("http://127.0.0.1:1"), RetryMaxAttempts: 1,
		Credentials: credentials.NewStaticCredentialsProvider("base", "base", "")}
	h.rebuild(func(d *Deps) { d.AWSConfig = cfg })
	created := h.mustDo("POST", "/api/v1/admin/aws-accounts", map[string]any{
		"name": "down", "account_id": "123456789012",
		"discovery": awsKeyCredential("AKIAUNREACHABLE1234", secret), "deploy": awsKeyCredential("AKIADEPLOY0000005678", "other-secret-0000"),
	}, http.StatusCreated)

	result := h.mustDo("POST", "/api/v1/admin/aws-accounts/"+itoa(int64(created["id"].(float64)))+"/test", nil, http.StatusOK)
	if result["ok"] != false || result["error_code"] == "" || result["error_code"] == nil {
		t.Fatalf("result = %v, want ok false with an error code", result)
	}
	// The test records the outcome for the System health page: the code only.
	checks, err := store.ListConnectionChecks(context.Background(), h.pool)
	if err != nil {
		t.Fatalf("ListConnectionChecks: %v", err)
	}
	if len(checks) != 1 || checks[0].Kind != "aws" || checks[0].Ref != "123456789012" || checks[0].LastErrorAt == nil ||
		checks[0].LastErrorCode != result["error_code"] || checks[0].LastOKAt != nil {
		t.Errorf("connection checks = %+v, want one aws check for 123456789012 failed with %v", checks, result["error_code"])
	}
	// The discovery and the deployment credential are reported apart. The
	// orchestrator never holds deployment credentials, so it can only say what
	// the runner will check.
	discovery, _ := result["discovery"].(map[string]any)
	deploy, _ := result["deploy"].(map[string]any)
	if discovery["ok"] != false || discovery["error_code"] == "" || deploy["ok"] != true || deploy["message"] == "" {
		t.Errorf("discovery = %v, deploy = %v, want the discovery failure and a separate deploy result", discovery, deploy)
	}
	texts := append([]string{h.logs.String()}, h.bodies...)
	for _, e := range h.auditEntries() {
		texts = append(texts, string(e.Detail))
	}
	for i, text := range texts {
		for _, bad := range []string{secret, "AKIAUNREACHABLE1234", "other-secret-0000"} {
			if strings.Contains(text, bad) {
				t.Errorf("text %d contains %q: %s", i, bad, text)
			}
		}
	}
	if h.auditCount("aws_account.test") != 1 {
		t.Errorf("audit actions = %v, want one aws_account.test", h.auditActions())
	}
}

func TestAccountIDAndNameAreTrimmed(t *testing.T) {
	h := newHarness(t)
	body := awsRoleBody("  padded  ", "111111111111")
	body["account_id"] = " 111111111111 "
	got := h.mustDo("POST", "/api/v1/admin/aws-accounts", body, http.StatusCreated)
	if got["name"] != "padded" || got["account_id"] != "111111111111" {
		t.Errorf("created = %v, want trimmed name and account id", got)
	}
}

const wantStaleMessage = "This connection was changed by someone else since you opened it. Reload it and make your changes again."

const (
	editDiscoveryKeyID  = "AKIAEDITDISCOVERY001"
	editDiscoverySecret = "edit-discovery/Secret+Key/0123456789"
	editDeployKeyID     = "AKIAEDITDEPLOYKEY002"
	editDeploySecret    = "edit-deploy/Secret+Key/9876543210"
)

// newKeyAccount connects an account whose two credentials are keys and returns
// its row id.
func (h *harness) newKeyAccount() int64 {
	h.t.Helper()
	created := h.mustDo("POST", "/api/v1/admin/aws-accounts", map[string]any{
		"name": "prod", "account_id": "123456789012",
		"discovery": awsKeyCredential(editDiscoveryKeyID, editDiscoverySecret),
		"deploy":    awsKeyCredential(editDeployKeyID, editDeploySecret),
	}, http.StatusCreated)
	return int64(created["id"].(float64))
}

func awsEditBody(version int, name string, discovery, deploy map[string]any) map[string]any {
	return map[string]any{"version": version, "name": name, "discovery": discovery, "deploy": deploy}
}

func keepKeyCredential() map[string]any {
	return map[string]any{"method": "key", "access_key_id": "", "secret_access_key": ""}
}

func awsEditPath(id int64) string { return "/api/v1/admin/aws-accounts/" + itoa(id) }

// storedAWSAccount reads the row, the two ciphertexts included (the store has
// no reader for the deploy one on purpose, tests may query it directly).
func (h *harness) storedAWSAccount(id int64) (account store.AWSAccount, discovery, deploy []byte) {
	h.t.Helper()
	ctx := context.Background()
	account, err := store.AWSAccountByID(ctx, h.pool, id)
	if err != nil {
		h.t.Fatalf("AWSAccountByID: %v", err)
	}
	if err := h.pool.QueryRow(ctx, "SELECT discovery_secret_ciphertext, deploy_secret_ciphertext FROM aws_accounts WHERE id = $1", id).Scan(&discovery, &deploy); err != nil {
		h.t.Fatalf("read the ciphertexts: %v", err)
	}
	return account, discovery, deploy
}

func TestEditAWSAccountWithoutManageConnectionsIsForbidden(t *testing.T) {
	h := newHarness(t)
	id := h.newKeyAccount()
	user := h.newUser("plain")
	token, _ := h.newToken(user.ID)
	before, _, _ := h.storedAWSAccount(id)

	code, _ := h.doRaw("PUT", awsEditPath(id), token, awsEditBody(1, "renamed", keepKeyCredential(), keepKeyCredential()))
	if code != http.StatusForbidden {
		t.Fatalf("PUT without manage_connections = %d, want 403", code)
	}
	after, _, _ := h.storedAWSAccount(id)
	if after != before {
		t.Errorf("row = %+v, want it unchanged (%+v)", after, before)
	}
}

func TestEditAWSAccountCannotChangeAccountID(t *testing.T) {
	h := newHarness(t)
	id := h.newKeyAccount()
	before, _, _ := h.storedAWSAccount(id)
	body := awsEditBody(1, "prod", keepKeyCredential(), keepKeyCredential())
	body["account_id"] = "999999999999"
	code, got := h.do("PUT", awsEditPath(id), body)
	if code != http.StatusUnprocessableEntity || errorCode(t, got) != "invalid" || !strings.Contains(errorMessage(got), "account_id cannot change") {
		t.Fatalf("PUT = %d %v, want 422 invalid about account_id", code, got)
	}
	if after, _, _ := h.storedAWSAccount(id); after != before {
		t.Errorf("row = %+v, want it unchanged", after)
	}
	// The same account id, even padded, is accepted.
	body["account_id"] = " 123456789012 "
	h.mustDo("PUT", awsEditPath(id), body, http.StatusOK)
}

func TestEditAWSAccountWithEmptySecretKeepsTheStoredOne(t *testing.T) {
	h := newHarness(t)
	id := h.newKeyAccount()
	before, discoveryBefore, deployBefore := h.storedAWSAccount(id)

	got := h.mustDo("PUT", awsEditPath(id), awsEditBody(1, "production", keepKeyCredential(), keepKeyCredential()), http.StatusOK)
	if got["name"] != "production" || got["version"] != float64(2) {
		t.Fatalf("answer = %v, want the new name at version 2", got)
	}
	after, discoveryAfter, deployAfter := h.storedAWSAccount(id)
	if after.Version != 2 || after.Discovery.AccessKeyID != before.Discovery.AccessKeyID || after.Deploy.AccessKeyID != before.Deploy.AccessKeyID {
		t.Errorf("row = %+v, want version 2 and the stored key ids kept", after)
	}
	if !bytes.Equal(discoveryAfter, discoveryBefore) || !bytes.Equal(deployAfter, deployBefore) {
		t.Error("an empty secret replaced a stored ciphertext")
	}
	stored, err := store.DiscoverySecret(context.Background(), h.pool, "123456789012")
	if err != nil || !bytes.Equal(stored, discoveryBefore) {
		t.Errorf("DiscoverySecret = %x, %v; want it identical", stored, err)
	}
}

func TestEditAWSAccountWithNewSecretReplacesIt(t *testing.T) {
	h := newHarness(t)
	id := h.newKeyAccount()
	_, discoveryBefore, deployBefore := h.storedAWSAccount(id)
	const newDiscovery, newDeploy = "replacement-discovery/Secret+Key/1", "replacement-deploy/Secret+Key/2"

	// Discovery: a new secret under the stored key id. Deploy: a new key id and secret.
	discovery := map[string]any{"method": "key", "access_key_id": "", "secret_access_key": newDiscovery}
	deploy := awsKeyCredential("AKIAREPLACEDDEPLOY03", newDeploy)
	h.mustDo("PUT", awsEditPath(id), awsEditBody(1, "prod", discovery, deploy), http.StatusOK)

	after, discoveryAfter, deployAfter := h.storedAWSAccount(id)
	ctx := context.Background()
	if bytes.Equal(discoveryAfter, discoveryBefore) || bytes.Equal(deployAfter, deployBefore) {
		t.Fatal("a ciphertext was not replaced")
	}
	if plain, err := h.cipher.Decrypt(ctx, "aws-discovery", discoveryAfter); err != nil || string(plain) != newDiscovery {
		t.Errorf("discovery ciphertext decrypts to %q, %v", plain, err)
	}
	if plain, err := h.cipher.Decrypt(ctx, "aws-deploy", deployAfter); err != nil || string(plain) != newDeploy {
		t.Errorf("deploy ciphertext decrypts to %q, %v", plain, err)
	}
	if after.Discovery.AccessKeyID != editDiscoveryKeyID || after.Deploy.AccessKeyID != "AKIAREPLACEDDEPLOY03" {
		t.Errorf("key ids = %q and %q; want the stored discovery id kept and the new deploy id", after.Discovery.AccessKeyID, after.Deploy.AccessKeyID)
	}
	// A new key id with no new secret would pair the old secret with it.
	code, _ := h.do("PUT", awsEditPath(id), awsEditBody(2, "prod", map[string]any{"method": "key", "access_key_id": "AKIAANOTHERKEYID004"}, keepKeyCredential()))
	if code != http.StatusUnprocessableEntity {
		t.Errorf("new key id without a secret = %d, want 422", code)
	}
}

func TestEditAWSAccountWithAWrongAccountRoleChangesNothing(t *testing.T) {
	h := newHarness(t)
	id := h.newKeyAccount()
	before, discoveryBefore, deployBefore := h.storedAWSAccount(id)
	wrong := map[string]any{"method": "role", "role_arn": "arn:aws:iam::999999999999:role/other"}
	code, got := h.do("PUT", awsEditPath(id), awsEditBody(1, "renamed", wrong, keepKeyCredential()))
	if code != http.StatusUnprocessableEntity || errorCode(t, got) != "invalid" {
		t.Fatalf("PUT = %d %v, want 422 invalid", code, got)
	}
	if !strings.Contains(string(mustJSON(t, got)), "discovery.role_arn") {
		t.Errorf("answer %v does not name discovery.role_arn", got)
	}
	after, discoveryAfter, deployAfter := h.storedAWSAccount(id)
	if after != before || !bytes.Equal(discoveryAfter, discoveryBefore) || !bytes.Equal(deployAfter, deployBefore) {
		t.Errorf("row = %+v, want it, version included, unchanged (%+v)", after, before)
	}
}

func mustJSON(t *testing.T, v any) []byte {
	t.Helper()
	raw, err := json.Marshal(v)
	if err != nil {
		t.Fatal(err)
	}
	return raw
}

func TestEditAWSAccountWithAStaleVersionIsConflict(t *testing.T) {
	h := newHarness(t)
	id := h.newKeyAccount()
	h.mustDo("PUT", awsEditPath(id), awsEditBody(1, "first", keepKeyCredential(), keepKeyCredential()), http.StatusOK)

	code, got := h.do("PUT", awsEditPath(id), awsEditBody(1, "second", keepKeyCredential(), keepKeyCredential()))
	if code != http.StatusConflict || errorCode(t, got) != "conflict" || errorMessage(got) != wantStaleMessage {
		t.Fatalf("PUT with the old version = %d %v, want 409 conflict with the stale message", code, got)
	}
	if after, _, _ := h.storedAWSAccount(id); after.Name != "first" || after.Version != 2 {
		t.Errorf("row = %+v, want the first edit kept", after)
	}
	for name, version := range map[string]any{"missing": nil, "zero": 0} {
		body := awsEditBody(1, "third", keepKeyCredential(), keepKeyCredential())
		delete(body, "version")
		if version != nil {
			body["version"] = version
		}
		code, got := h.do("PUT", awsEditPath(id), body)
		if code != http.StatusBadRequest || errorCode(t, got) != "invalid" || errorMessage(got) != "version is required" {
			t.Errorf("%s version = %d %v, want 400 invalid \"version is required\"", name, code, got)
		}
	}
}

func TestEditAWSAccountAuditHoldsNoSecret(t *testing.T) {
	h := newHarness(t)
	id := h.newKeyAccount()
	const newSecret, newKeyID = "audit-check/Secret+Key/4242424242", "AKIAAUDITCHECKKEY005"
	h.mustDo("PUT", awsEditPath(id), awsEditBody(1, "renamed",
		map[string]any{"method": "key", "access_key_id": "", "secret_access_key": newSecret},
		awsKeyCredential(newKeyID, newSecret+"-deploy")), http.StatusOK)

	var detail string
	for _, e := range h.auditEntries() {
		if e.Action == "aws_account.update" {
			detail = string(e.Detail)
		}
	}
	if detail == "" {
		t.Fatalf("no aws_account.update audit entry; actions = %v", h.auditActions())
	}
	for _, bad := range []string{newSecret, newKeyID, newKeyID[:len(newKeyID)-4], editDiscoveryKeyID, editDeployKeyID} {
		if strings.Contains(detail, bad) {
			t.Errorf("audit detail %s contains %q", detail, bad)
		}
	}
	var parsed struct {
		AccountID string   `json:"account_id"`
		Changed   []string `json:"changed"`
	}
	if err := json.Unmarshal([]byte(detail), &parsed); err != nil || parsed.AccountID != "123456789012" {
		t.Fatalf("detail = %s, %v", detail, err)
	}
	want := []string{"deploy.access_key_id", "deploy.secret_access_key", "discovery.secret_access_key", "name"}
	if strings.Join(parsed.Changed, ",") != strings.Join(want, ",") {
		t.Errorf("changed = %v, want %v", parsed.Changed, want)
	}
	for i, body := range h.bodies {
		if strings.Contains(body, newSecret) {
			t.Errorf("response %d contains the new secret", i)
		}
	}
}

func TestEditAWSDeployKeyToRoleClearsTheSecret(t *testing.T) {
	h := newHarness(t)
	id := h.newKeyAccount()
	role := map[string]any{"method": "role", "role_arn": "arn:aws:iam::123456789012:role/deploy"}
	got := h.mustDo("PUT", awsEditPath(id), awsEditBody(1, "prod", keepKeyCredential(), role), http.StatusOK)
	if deploy, _ := got["deploy"].(map[string]any); deploy["method"] != "role" || deploy["access_key_id_last4"] != "" {
		t.Errorf("deploy view = %v", deploy)
	}
	account, _, deployAfter := h.storedAWSAccount(id)
	if deployAfter != nil || account.Deploy.AccessKeyID != "" {
		t.Errorf("deploy ciphertext %x and key id %q, want NULL and empty", deployAfter, account.Deploy.AccessKeyID)
	}
	// And back to a key needs the new key's secret.
	code, _ := h.do("PUT", awsEditPath(id), awsEditBody(2, "prod", keepKeyCredential(), keepKeyCredential()))
	if code != http.StatusUnprocessableEntity {
		t.Errorf("role to key without a key = %d, want 422", code)
	}
}

func TestEditAWSAccountUnknownIDIsNotFound(t *testing.T) {
	h := newHarness(t)
	code, got := h.do("PUT", awsEditPath(424242), awsEditBody(1, "x", keepKeyCredential(), keepKeyCredential()))
	if code != http.StatusNotFound || errorCode(t, got) != "not_found" {
		t.Fatalf("PUT unknown id = %d %v, want 404 not_found", code, got)
	}
}
