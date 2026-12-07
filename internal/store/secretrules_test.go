package store

import (
	"strings"
	"testing"

	"github.com/rcss-labs/yumdrake/internal/spec"
)

func TestValidSecretName(t *testing.T) {
	t.Parallel()
	for name, want := range map[string]bool{
		"db_password":                 true,
		"a":                           true,
		"a1_b2":                       true,
		"a" + strings.Repeat("b", 62): true,
		"a" + strings.Repeat("b", 63): false,
		"":                            false,
		"1abc":                        false,
		"_abc":                        false,
		"Abc":                         false,
		"my-secret":                   false,
		"has space":                   false,
		"dot.ted":                     false,
		"line\nbreak":                 false,
		"trailing\n":                  false,
		"é":                           false,
	} {
		if got := ValidSecretName(name); got != want {
			t.Errorf("ValidSecretName(%q) = %v, want %v", name, got, want)
		}
	}
}

func TestSecretLabelProblem(t *testing.T) {
	t.Parallel()
	for label, ok := range map[string]bool{
		"Database password":      true,
		"x":                      true,
		strings.Repeat("é", 200): true,
		strings.Repeat("é", 201): false,
		"":                       false,
		"tab\there":              false,
		"new\nline":              false,
		"nul\x00":                false,
		"del\x7f":                false,
		"bad\xff":                false,
	} {
		if got := SecretLabelProblem(label) == ""; got != ok {
			t.Errorf("SecretLabelProblem(%q) ok = %v, want %v", label, got, ok)
		}
	}
}

func TestSecretARNProblemWithAnyName(t *testing.T) {
	t.Parallel()
	const account = "123456789012"
	for _, tc := range []struct {
		name, arn string
		wantText  string // "" means the ARN is accepted
	}{
		{"a name outside the default prefix", "arn:aws:secretsmanager:eu-west-1:123456789012:secret:prod/db-AbC123", ""},
		{"a plain name", "arn:aws:secretsmanager:us-east-1:123456789012:secret:db_password-AbC123", ""},
		{"another account", "arn:aws:secretsmanager:eu-west-1:999999999999:secret:prod/db-AbC123", "account 123456789012"},
		{"not an arn", "my-secret", "Secrets Manager"},
		{"not secrets manager", "arn:aws:ssm:eu-west-1:123456789012:parameter/x", "Secrets Manager"},
		{"other partition", "arn:aws-cn:secretsmanager:cn-north-1:123456789012:secret:x-AbC123", "Secrets Manager"},
	} {
		got := SecretARNProblem(tc.arn, account, "*")
		switch {
		case tc.wantText == "" && got != "":
			t.Errorf("%s: refused: %s", tc.name, got)
		case tc.wantText != "" && !strings.Contains(got, tc.wantText):
			t.Errorf("%s: problem %q, want it to mention %q", tc.name, got, tc.wantText)
		}
	}
}

func TestSecretARNProblem(t *testing.T) {
	t.Parallel()
	const account, prefix = "123456789012", "yumdrake-jobs/"
	good := "arn:aws:secretsmanager:eu-west-1:123456789012:secret:yumdrake-jobs/db/password-AbC123"
	for _, tc := range []struct {
		name, arn string
		wantText  string // "" means the ARN is accepted
	}{
		{"accepted", good, ""},
		{"another region", "arn:aws:secretsmanager:us-east-1:123456789012:secret:yumdrake-jobs/x-AbC123", ""},
		{"wrong account", "arn:aws:secretsmanager:eu-west-1:999999999999:secret:yumdrake-jobs/x-AbC123", "account 123456789012"},
		{"wrong prefix", "arn:aws:secretsmanager:eu-west-1:123456789012:secret:other/x-AbC123", "yumdrake-jobs/"},
		{"prefix only", "arn:aws:secretsmanager:eu-west-1:123456789012:secret:yumdrake-jobs/", "yumdrake-jobs/"},
		{"prefix not at the start", "arn:aws:secretsmanager:eu-west-1:123456789012:secret:x/yumdrake-jobs/y", "yumdrake-jobs/"},
		{"not secrets manager", "arn:aws:ssm:eu-west-1:123456789012:parameter/yumdrake-jobs/x", "Secrets Manager"},
		{"not an arn", "my-secret", "Secrets Manager"},
		{"empty", "", "Secrets Manager"},
		{"other partition", "arn:aws-cn:secretsmanager:cn-north-1:123456789012:secret:yumdrake-jobs/x-AbC123", "Secrets Manager"},
		{"missing region", "arn:aws:secretsmanager::123456789012:secret:yumdrake-jobs/x-AbC123", "Secrets Manager"},
		{"newline inside", good + "\nextra", "Secrets Manager"},
		{"space inside", "arn:aws:secretsmanager:eu-west-1:123456789012:secret:yumdrake-jobs/a b", "Secrets Manager"},
		{"too long", good + strings.Repeat("a", 2100), "Secrets Manager"},
	} {
		got := SecretARNProblem(tc.arn, account, prefix)
		switch {
		case tc.wantText == "" && got != "":
			t.Errorf("%s: refused: %s", tc.name, got)
		case tc.wantText != "" && !strings.Contains(got, tc.wantText):
			t.Errorf("%s: problem %q, want it to mention %q", tc.name, got, tc.wantText)
		}
	}
}

func inventoryWithAccounts() spec.Inventory {
	return spec.Inventory{
		Environments:     []spec.Environment{{Name: "prod-1", AWSAccount: "444455556666"}, {Name: "dev-1", AWSAccount: "111122223333"}},
		ReadOnlyAccounts: []string{"777788889999"},
	}
}

func TestSecretInInventoryAccountAccepted(t *testing.T) {
	t.Parallel()
	const own, prefix = "123456789012", "yumdrake-jobs/"
	inv := inventoryWithAccounts()
	arnIn := func(account, name string) string {
		return "arn:aws:secretsmanager:eu-west-1:" + account + ":secret:" + name + "-AbC123"
	}
	for _, tc := range []struct {
		name, arn string
		wantText  string // "" means accepted
	}{
		{"own account", arnIn(own, "yumdrake-jobs/db"), ""},
		{"environment account", arnIn("444455556666", "yumdrake-jobs/db"), ""},
		{"read-only account", arnIn("777788889999", "yumdrake-jobs/db"), "444455556666"},
		{"unknown account", arnIn("999999999999", "yumdrake-jobs/db"), "123456789012"},
		{"prefix applies in the environment account", arnIn("444455556666", "other/db"), "yumdrake-jobs/"},
	} {
		got := SecretARNProblemInInventory(tc.arn, own, prefix, inv)
		switch {
		case tc.wantText == "" && got != "":
			t.Errorf("%s: refused: %s", tc.name, got)
		case tc.wantText != "" && !strings.Contains(got, tc.wantText):
			t.Errorf("%s: problem %q, want it to mention %q", tc.name, got, tc.wantText)
		case tc.name != "own account" && strings.Contains(got, "999999999999"):
			t.Errorf("%s: problem %q echoes the submitted account", tc.name, got)
		}
	}
	if got := SecretARNProblemInInventory(arnIn("999999999999", "yumdrake-jobs/db"), own, prefix, spec.Inventory{}); !strings.Contains(got, own) {
		t.Errorf("no inventory: problem %q, want it to name the own account", got)
	}
	if SecretAccountAllowed("444455556666", own, spec.Inventory{}) {
		t.Error("an environment account is allowed without an inventory")
	}
}

func TestSecretTaskAccountProblem(t *testing.T) {
	t.Parallel()
	const own, env = "123456789012", "444455556666"
	for _, tc := range []struct {
		name, secretAccount, taskAccount, step, want string
	}{
		{"own account step", own, own, "build", ""},
		{"environment account step", env, env, "dump", ""},
		{"run_in step, own account secret", own, env, "dump", `secret "x" is in account 123456789012, but step "dump" runs in account 444455556666`},
		{"own account step, environment secret", env, own, "build", `secret "x" is in account 444455556666, but step "build" runs in Yumdrake's own account`},
	} {
		if got := SecretTaskAccountProblem("x", tc.secretAccount, tc.step, tc.taskAccount, own); got != tc.want {
			t.Errorf("%s: %q, want %q", tc.name, got, tc.want)
		}
	}
}
