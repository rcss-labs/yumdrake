// Package config reads the assistant service's settings from the environment.
package config

import (
	"errors"
	"fmt"
	"net/url"
	"strings"
	"time"
	"unicode/utf8"
)

const redacted = "[redacted]"

// Secret is a value that must never be printed. Reveal returns it.
type Secret string

func (s Secret) String() string { return redacted }

func (s Secret) Format(f fmt.State, verb rune) { _, _ = fmt.Fprint(f, redacted) }

func (s Secret) Reveal() string { return string(s) }

type Config struct {
	HTTPAddr        string
	DatabaseURL     string
	SharedKey       Secret
	OrchestratorURL string
	SecretsPrefix   string
	Retention       time.Duration
	MigrateOnStart  bool
	AllowFake       bool
	AWSRegion       string
	AWSEndpointURL  string
	LogLevel        string
	// EnvKeys maps a provider name to its key from YUMDRAKE_ASSISTANT_<PROVIDER>_API_KEY.
	EnvKeys map[string]Secret
	// FakeScripts and FakeRecord are paths, read only when AllowFake is set.
	FakeScripts     string
	FakeRecord      string
	ShutdownTimeout time.Duration
}

var providerNames = []string{"anthropic", "openai", "gemini"}

var logLevels = []string{"debug", "info", "warn", "error"}

// Load reads the configuration with getenv. The error lists every problem by
// variable name and never includes a value.
func Load(getenv func(string) string) (Config, error) {
	var problems []string
	problem := func(format string, args ...any) {
		problems = append(problems, fmt.Sprintf(format, args...))
	}

	cfg := Config{
		HTTPAddr:        withDefault(getenv("YUMDRAKE_ASSISTANT_HTTP_ADDR"), ":8090"),
		DatabaseURL:     getenv("YUMDRAKE_ASSISTANT_DATABASE_URL"),
		OrchestratorURL: getenv("YUMDRAKE_ORCHESTRATOR_URL"),
		SecretsPrefix:   withDefault(getenv("YUMDRAKE_ASSISTANT_SECRETS_PREFIX"), "yumdrake/assistant/"),
		AWSRegion:       getenv("AWS_REGION"),
		AWSEndpointURL:  getenv("YUMDRAKE_AWS_ENDPOINT_URL"),
		LogLevel:        withDefault(getenv("YUMDRAKE_LOG_LEVEL"), "info"),
		EnvKeys:         map[string]Secret{},
	}

	if cfg.DatabaseURL == "" {
		problem("YUMDRAKE_ASSISTANT_DATABASE_URL is required")
	}
	if cfg.OrchestratorURL == "" {
		problem("YUMDRAKE_ORCHESTRATOR_URL is required")
	} else if err := checkOrchestratorURL(cfg.OrchestratorURL); err != nil {
		problem("YUMDRAKE_ORCHESTRATOR_URL %s", err)
	}

	sharedKey := getenv("YUMDRAKE_ASSISTANT_SHARED_KEY")
	switch {
	case sharedKey == "":
		problem("YUMDRAKE_ASSISTANT_SHARED_KEY is required")
	case utf8.RuneCountInString(sharedKey) < 32:
		problem("YUMDRAKE_ASSISTANT_SHARED_KEY must be at least 32 characters")
	}
	cfg.SharedKey = Secret(sharedKey)

	// The Bedrock SDK prefers this variable over SigV4, which would bypass the task role.
	if getenv("AWS_BEARER_TOKEN_BEDROCK") != "" {
		problem("AWS_BEARER_TOKEN_BEDROCK must not be set: the assistant calls Bedrock only with its IAM role")
	}

	if !strings.HasSuffix(cfg.SecretsPrefix, "/") {
		problem("YUMDRAKE_ASSISTANT_SECRETS_PREFIX must end in /")
	}

	cfg.Retention = parseDuration(getenv, "YUMDRAKE_ASSISTANT_RETENTION", "720h", problem)
	if cfg.Retention < time.Hour {
		problem("YUMDRAKE_ASSISTANT_RETENTION must be at least 1h")
	}
	cfg.ShutdownTimeout = parseDuration(getenv, "YUMDRAKE_SHUTDOWN_TIMEOUT", "20s", problem)

	cfg.MigrateOnStart = parseBool(getenv, "YUMDRAKE_ASSISTANT_MIGRATE_ON_START", problem)
	cfg.AllowFake = parseBool(getenv, "YUMDRAKE_ASSISTANT_ALLOW_FAKE", problem)

	if !contains(logLevels, cfg.LogLevel) {
		problem("YUMDRAKE_LOG_LEVEL must be one of debug, info, warn, error")
	}

	for _, provider := range providerNames {
		if key := getenv("YUMDRAKE_ASSISTANT_" + strings.ToUpper(provider) + "_API_KEY"); key != "" {
			cfg.EnvKeys[provider] = Secret(key)
		}
	}

	if cfg.AllowFake {
		cfg.FakeScripts = getenv("YUMDRAKE_ASSISTANT_FAKE_SCRIPTS")
		cfg.FakeRecord = getenv("YUMDRAKE_ASSISTANT_FAKE_RECORD")
	}

	if len(problems) > 0 {
		return Config{}, errors.New(strings.Join(problems, "; "))
	}
	return cfg, nil
}

func withDefault(value, fallback string) string {
	if value == "" {
		return fallback
	}
	return value
}

func contains(values []string, value string) bool {
	for _, candidate := range values {
		if candidate == value {
			return true
		}
	}
	return false
}

func parseDuration(getenv func(string) string, name, fallback string, problem func(string, ...any)) time.Duration {
	raw := withDefault(getenv(name), fallback)
	value, err := time.ParseDuration(raw)
	if err != nil {
		problem("%s must be a duration such as %s", name, fallback)
	}
	return value
}

func parseBool(getenv func(string) string, name string, problem func(string, ...any)) bool {
	switch getenv(name) {
	case "", "false":
		return false
	case "true":
		return true
	default:
		problem("%s must be true or false", name)
		return false
	}
}

func checkOrchestratorURL(raw string) error {
	parsed, err := url.Parse(raw)
	if err != nil {
		return errors.New("must be an absolute http or https URL")
	}
	if parsed.Scheme != "http" && parsed.Scheme != "https" {
		return errors.New("must use http or https")
	}
	if parsed.Host == "" {
		return errors.New("must name a host")
	}
	if parsed.Path != "" || parsed.RawQuery != "" || parsed.Fragment != "" {
		return errors.New("must have no path, query or fragment")
	}
	if parsed.User != nil {
		return errors.New("must not contain user information")
	}
	return nil
}
