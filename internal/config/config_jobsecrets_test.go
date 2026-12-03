package config

import (
	"strings"
	"testing"
)

func TestJobSecretsSettings(t *testing.T) {
	t.Run("unset leaves the account empty and the prefix at its default", func(t *testing.T) {
		cfg, err := LoadOrchestrator(envFrom(requiredEnv()))
		if err != nil {
			t.Fatal(err)
		}
		if cfg.JobSecretsAccount != "" || cfg.JobSecretsPrefix != "yumdrake-jobs/" {
			t.Errorf("account %q, prefix %q", cfg.JobSecretsAccount, cfg.JobSecretsPrefix)
		}
	})

	t.Run("a set account and prefix are carried over", func(t *testing.T) {
		env := requiredEnv()
		env["YUMDRAKE_SECRETS_ACCOUNT"] = "123456789012"
		env["YUMDRAKE_SECRETS_PREFIX"] = "team-jobs/"
		cfg, err := LoadOrchestrator(envFrom(env))
		if err != nil {
			t.Fatal(err)
		}
		if cfg.JobSecretsAccount != "123456789012" || cfg.JobSecretsPrefix != "team-jobs/" {
			t.Errorf("account %q, prefix %q", cfg.JobSecretsAccount, cfg.JobSecretsPrefix)
		}
	})

	t.Run("a * prefix means any secret name and is carried over", func(t *testing.T) {
		env := requiredEnv()
		env["YUMDRAKE_SECRETS_ACCOUNT"] = "123456789012"
		env["YUMDRAKE_SECRETS_PREFIX"] = "*"
		cfg, err := LoadOrchestrator(envFrom(env))
		if err != nil {
			t.Fatal(err)
		}
		if cfg.JobSecretsPrefix != "*" {
			t.Errorf("prefix %q, want *", cfg.JobSecretsPrefix)
		}
	})

	for name, tc := range map[string]struct{ variable, value string }{
		"a prefix that only contains a *":  {"YUMDRAKE_SECRETS_PREFIX", "team-*/"},
		"two stars":                        {"YUMDRAKE_SECRETS_PREFIX", "**"},
		"an account that is not 12 digits": {"YUMDRAKE_SECRETS_ACCOUNT", "1234"},
		"an account with letters":          {"YUMDRAKE_SECRETS_ACCOUNT", "12345678901a"},
		"a prefix without a trailing /":    {"YUMDRAKE_SECRETS_PREFIX", "yumdrake-jobs"},
		"a prefix with a space":            {"YUMDRAKE_SECRETS_PREFIX", "my jobs/"},
	} {
		t.Run("refuses "+name, func(t *testing.T) {
			env := requiredEnv()
			env[tc.variable] = tc.value
			_, err := LoadOrchestrator(envFrom(env))
			if err == nil || !strings.Contains(err.Error(), tc.variable) {
				t.Fatalf("err = %v, want it to name %s", err, tc.variable)
			}
		})
	}
}
