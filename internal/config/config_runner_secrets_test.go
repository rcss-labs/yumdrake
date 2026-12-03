package config

import (
	"strings"
	"testing"
)

func TestRunnerJobSecretsSettings(t *testing.T) {
	cfg, err := LoadRunner(runnerEnvFrom(requiredEnv()))
	if err != nil {
		t.Fatal(err)
	}
	if cfg.JobSecretsAccount != "" || cfg.JobSecretsPrefix != "yumdrake-jobs/" {
		t.Errorf("unset: account %q, prefix %q", cfg.JobSecretsAccount, cfg.JobSecretsPrefix)
	}
	env := requiredEnv()
	env["YUMDRAKE_SECRETS_ACCOUNT"] = "123456789012"
	env["YUMDRAKE_SECRETS_PREFIX"] = "team-jobs/"
	cfg, err = LoadRunner(runnerEnvFrom(env))
	if err != nil || cfg.JobSecretsAccount != "123456789012" || cfg.JobSecretsPrefix != "team-jobs/" {
		t.Errorf("set: account %q, prefix %q, err %v", cfg.JobSecretsAccount, cfg.JobSecretsPrefix, err)
	}
	env["YUMDRAKE_SECRETS_PREFIX"] = "*"
	cfg, err = LoadRunner(runnerEnvFrom(env))
	if err != nil || cfg.JobSecretsPrefix != "*" {
		t.Errorf("any name: prefix %q, err %v", cfg.JobSecretsPrefix, err)
	}
	env["YUMDRAKE_SECRETS_PREFIX"] = "team-*/"
	if _, err := LoadRunner(runnerEnvFrom(env)); err == nil || !strings.Contains(err.Error(), "YUMDRAKE_SECRETS_PREFIX") {
		t.Errorf("garbage prefix err = %v", err)
	}
	env["YUMDRAKE_SECRETS_PREFIX"] = "team-jobs/"
	env["YUMDRAKE_SECRETS_ACCOUNT"] = "12"
	if _, err := LoadRunner(runnerEnvFrom(env)); err == nil || !strings.Contains(err.Error(), "YUMDRAKE_SECRETS_ACCOUNT") {
		t.Errorf("bad account err = %v", err)
	}
}
