package config

import (
	"fmt"
	"os"
	"strings"
	"testing"
	"time"
)

const (
	testDatabaseURL     = "postgres://yumdrake_assistant@db.internal:5432/yumdrake?sslmode=disable"
	testSharedKey       = "0123456789abcdef0123456789abcdef"
	testOrchestratorURL = "http://orchestrator:8080"
)

func fakeEnv(values map[string]string) func(string) string {
	return func(name string) string { return values[name] }
}

func requiredEnv() map[string]string {
	return map[string]string{
		"YUMDRAKE_ASSISTANT_DATABASE_URL": testDatabaseURL,
		"YUMDRAKE_ASSISTANT_SHARED_KEY":   testSharedKey,
		"YUMDRAKE_ORCHESTRATOR_URL":       testOrchestratorURL,
	}
}

func TestLoadDefaults(t *testing.T) {
	cfg, err := Load(fakeEnv(requiredEnv()))
	if err != nil {
		t.Fatalf("Load: %v", err)
	}
	if cfg.HTTPAddr != ":8090" {
		t.Errorf("HTTPAddr = %q, want %q", cfg.HTTPAddr, ":8090")
	}
	if cfg.DatabaseURL != testDatabaseURL {
		t.Errorf("DatabaseURL = %q", cfg.DatabaseURL)
	}
	if cfg.SharedKey.Reveal() != testSharedKey {
		t.Errorf("SharedKey does not hold the configured key")
	}
	if cfg.OrchestratorURL != testOrchestratorURL {
		t.Errorf("OrchestratorURL = %q", cfg.OrchestratorURL)
	}
	if cfg.SecretsPrefix != "yumdrake/assistant/" {
		t.Errorf("SecretsPrefix = %q", cfg.SecretsPrefix)
	}
	if cfg.Retention != 720*time.Hour {
		t.Errorf("Retention = %v, want 720h", cfg.Retention)
	}
	if cfg.MigrateOnStart || cfg.AllowFake {
		t.Errorf("MigrateOnStart and AllowFake default to false, got %v and %v", cfg.MigrateOnStart, cfg.AllowFake)
	}
	if cfg.AWSRegion != "" || cfg.AWSEndpointURL != "" {
		t.Errorf("AWS settings default to empty, got %q and %q", cfg.AWSRegion, cfg.AWSEndpointURL)
	}
	if cfg.LogLevel != "info" {
		t.Errorf("LogLevel = %q, want info", cfg.LogLevel)
	}
	if cfg.ShutdownTimeout != 20*time.Second {
		t.Errorf("ShutdownTimeout = %v, want 20s", cfg.ShutdownTimeout)
	}
	if len(cfg.EnvKeys) != 0 {
		t.Errorf("EnvKeys = %d entries, want none", len(cfg.EnvKeys))
	}
}

func TestLoadReportsEveryProblem(t *testing.T) {
	_, err := Load(fakeEnv(map[string]string{}))
	if err == nil {
		t.Fatal("Load with nothing set: no error")
	}
	for _, name := range []string{
		"YUMDRAKE_ASSISTANT_DATABASE_URL",
		"YUMDRAKE_ASSISTANT_SHARED_KEY",
		"YUMDRAKE_ORCHESTRATOR_URL",
	} {
		if !strings.Contains(err.Error(), name) {
			t.Errorf("error %q does not name %s", err, name)
		}
	}
}

func TestLoadRejectsBadValues(t *testing.T) {
	cases := []struct {
		name     string
		variable string
		value    string
	}{
		{"short key", "YUMDRAKE_ASSISTANT_SHARED_KEY", strings.Repeat("k", 31)},
		{"orchestrator with path", "YUMDRAKE_ORCHESTRATOR_URL", "http://o:8080/api"},
		{"prefix without slash", "YUMDRAKE_ASSISTANT_SECRETS_PREFIX", "yumdrake/assistant"},
		{"retention below an hour", "YUMDRAKE_ASSISTANT_RETENTION", "10m"},
		{"fake flag not true or false", "YUMDRAKE_ASSISTANT_ALLOW_FAKE", "1"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			env := requiredEnv()
			env[tc.variable] = tc.value
			_, err := Load(fakeEnv(env))
			if err == nil {
				t.Fatalf("%s=%q: no error", tc.variable, tc.value)
			}
			if !strings.Contains(err.Error(), tc.variable) {
				t.Errorf("error %q does not name %s", err, tc.variable)
			}
		})
	}
}

func TestEnvKeys(t *testing.T) {
	env := requiredEnv()
	env["YUMDRAKE_ASSISTANT_OPENAI_API_KEY"] = "k"
	cfg, err := Load(fakeEnv(env))
	if err != nil {
		t.Fatalf("Load: %v", err)
	}
	if got := cfg.EnvKeys["openai"].Reveal(); got != "k" {
		t.Errorf(`EnvKeys["openai"] = %q, want "k"`, got)
	}
}

func TestSecretsNeverPrint(t *testing.T) {
	const envKeyValue = "sk-env-key-marker-value"
	env := requiredEnv()
	env["YUMDRAKE_ASSISTANT_OPENAI_API_KEY"] = envKeyValue
	cfg, err := Load(fakeEnv(env))
	if err != nil {
		t.Fatalf("Load: %v", err)
	}
	out := fmt.Sprintf("%v %+v %s", cfg, cfg, cfg.SharedKey)
	for _, secret := range []string{testSharedKey, envKeyValue} {
		if strings.Contains(out, secret) {
			t.Errorf("formatted config holds a secret value: %q", out)
		}
	}
}

func TestLoadRefusesBedrockBearerToken(t *testing.T) {
	const bearerValue = "bedrock-bearer-marker-value"
	t.Setenv("AWS_BEARER_TOKEN_BEDROCK", bearerValue)
	env := fakeEnv(requiredEnv())
	process := func(name string) string {
		if name == "AWS_BEARER_TOKEN_BEDROCK" {
			return os.Getenv(name)
		}
		return env(name)
	}
	_, err := Load(process)
	if err == nil {
		t.Fatal("AWS_BEARER_TOKEN_BEDROCK set: no error")
	}
	const want = "AWS_BEARER_TOKEN_BEDROCK must not be set: the assistant calls Bedrock only with its IAM role"
	if !strings.Contains(err.Error(), want) {
		t.Errorf("error %q does not carry the refusal %q", err, want)
	}
	if strings.Contains(err.Error(), bearerValue) {
		t.Errorf("error %q holds the token value", err)
	}
}
