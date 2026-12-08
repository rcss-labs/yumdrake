package config

import (
	"net/netip"
	"strings"
	"testing"
)

func TestVerifyURLLimits(t *testing.T) {
	t.Run("unset means no operator limits", func(t *testing.T) {
		cfg, err := LoadRunner(runnerEnvFrom(requiredEnv()))
		if err != nil {
			t.Fatal(err)
		}
		if !cfg.VerifyURLDeny.Empty() || !cfg.VerifyURLAllow.Empty() {
			t.Error("limits appeared out of nothing")
		}
	})

	t.Run("CIDRs, addresses, names and suffix patterns are read", func(t *testing.T) {
		env := requiredEnv()
		env["YUMDRAKE_VERIFY_URL_DENY"] = "10.20.0.0/16, db.internal, *.corp.example.com, 192.168.1.5"
		env["YUMDRAKE_VERIFY_URL_ALLOW"] = "*.example.com,203.0.113.0/24"
		cfg, err := LoadRunner(runnerEnvFrom(env))
		if err != nil {
			t.Fatal(err)
		}
		if !cfg.VerifyURLDeny.MatchAddr(netip.MustParseAddr("10.20.1.1")) || !cfg.VerifyURLDeny.MatchHost("a.corp.example.com") || !cfg.VerifyURLDeny.MatchHost("db.internal") {
			t.Error("the deny list was not read")
		}
		if !cfg.VerifyURLAllow.MatchHost("www.example.com") || !cfg.VerifyURLAllow.MatchAddr(netip.MustParseAddr("203.0.113.9")) {
			t.Error("the allow list was not read")
		}
	})

	t.Run("a bad entry is refused and named by its variable", func(t *testing.T) {
		for _, variable := range []string{"YUMDRAKE_VERIFY_URL_DENY", "YUMDRAKE_VERIFY_URL_ALLOW"} {
			env := requiredEnv()
			env[variable] = "10.0.0.0/8, http://nope"
			_, err := LoadRunner(runnerEnvFrom(env))
			if err == nil || !strings.Contains(err.Error(), variable) {
				t.Errorf("%s: err = %v", variable, err)
			}
		}
	})
}

func TestTempDir(t *testing.T) {
	cfg, err := LoadRunner(runnerEnvFrom(requiredEnv()))
	if err != nil || cfg.TempDir != "" {
		t.Fatalf("default = %q, %v; want the OS temp dir (empty)", cfg.TempDir, err)
	}
	env := requiredEnv()
	env["YUMDRAKE_TEMP_DIR"] = "/scratch"
	if cfg, err = LoadRunner(runnerEnvFrom(env)); err != nil || cfg.TempDir != "/scratch" {
		t.Errorf("TempDir = %q, %v", cfg.TempDir, err)
	}
	env["YUMDRAKE_TEMP_DIR"] = "relative/dir"
	if _, err = LoadRunner(runnerEnvFrom(env)); err == nil || !strings.Contains(err.Error(), "YUMDRAKE_TEMP_DIR") {
		t.Errorf("a relative path: err = %v", err)
	}
}

// The orchestrator sends the webhooks of jobs. Private networks are refused
// for them unless this setting lets some in; the verify lists are the runner's.
func TestOrchestratorReadsWebhookAllow(t *testing.T) {
	cfg, err := LoadOrchestrator(envFrom(requiredEnv()))
	if err != nil || !cfg.WebhookAllow.Empty() {
		t.Fatalf("unset: %v, %+v", err, cfg.WebhookAllow)
	}
	env := requiredEnv()
	env["YUMDRAKE_WEBHOOK_ALLOW"] = "10.20.0.0/16, *.corp.example.com"
	env["YUMDRAKE_VERIFY_URL_DENY"] = "10.0.0.0/8"
	cfg, err = LoadOrchestrator(envFrom(env))
	if err != nil {
		t.Fatal(err)
	}
	if !cfg.WebhookAllow.MatchAddr(netip.MustParseAddr("10.20.1.1")) || !cfg.WebhookAllow.MatchHost("hooks.corp.example.com") {
		t.Error("the allow list was not read")
	}
	env["YUMDRAKE_WEBHOOK_ALLOW"] = "http://nope"
	if _, err := LoadOrchestrator(envFrom(env)); err == nil || !strings.Contains(err.Error(), "YUMDRAKE_WEBHOOK_ALLOW") {
		t.Errorf("a bad entry: err = %v", err)
	}
}

func TestRunnerReadsHTTPRequestAllow(t *testing.T) {
	cfg, err := LoadRunner(runnerEnvFrom(requiredEnv()))
	if err != nil || !cfg.HTTPRequestAllow.Empty() {
		t.Fatalf("unset: %v, %+v", err, cfg.HTTPRequestAllow)
	}
	env := requiredEnv()
	env["YUMDRAKE_HTTP_REQUEST_ALLOW"] = "10.20.0.0/16, *.corp.example.com"
	cfg, err = LoadRunner(runnerEnvFrom(env))
	if err != nil {
		t.Fatal(err)
	}
	if !cfg.HTTPRequestAllow.MatchAddr(netip.MustParseAddr("10.20.1.1")) || !cfg.HTTPRequestAllow.MatchHost("hooks.corp.example.com") {
		t.Error("the allow list was not read")
	}
	env["YUMDRAKE_HTTP_REQUEST_ALLOW"] = "http://nope"
	if _, err := LoadRunner(runnerEnvFrom(env)); err == nil || !strings.Contains(err.Error(), "YUMDRAKE_HTTP_REQUEST_ALLOW") {
		t.Errorf("a bad entry: %v", err)
	}
}
