package main

import (
	"bytes"
	"context"
	"net"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/rcss-labs/yumdrake/assistant/internal/config"
)

const testSharedKey = "test-shared-key-0123456789abcdef0123456789"

func envOf(vars map[string]string) func(string) string {
	return func(name string) string { return vars[name] }
}

func TestUnknownSubcommand(t *testing.T) {
	var stdout, stderr bytes.Buffer
	if code := run(context.Background(), []string{"bogus"}, envOf(nil), &stdout, &stderr); code != exitUsage {
		t.Fatalf("exit code = %d, want %d", code, exitUsage)
	}
	if !strings.Contains(stderr.String(), "usage: yumdrake-assistant") {
		t.Fatalf("stderr = %q, want usage text", stderr.String())
	}
}

func TestMigrateTakesNoArguments(t *testing.T) {
	var stdout, stderr bytes.Buffer
	if code := run(context.Background(), []string{"migrate", "extra"}, envOf(nil), &stdout, &stderr); code != exitUsage {
		t.Fatalf("exit code = %d, want %d", code, exitUsage)
	}
}

func TestServeFailsOnBadConfiguration(t *testing.T) {
	t.Run("nothing set names the required variables", func(t *testing.T) {
		var stdout, stderr bytes.Buffer
		if code := run(context.Background(), nil, envOf(nil), &stdout, &stderr); code != exitFailure {
			t.Fatalf("exit code = %d, want %d", code, exitFailure)
		}
		for _, name := range []string{"YUMDRAKE_ASSISTANT_DATABASE_URL", "YUMDRAKE_ASSISTANT_SHARED_KEY", "YUMDRAKE_ORCHESTRATOR_URL"} {
			if !strings.Contains(stderr.String(), name) {
				t.Fatalf("stderr = %q, want it to name %s", stderr.String(), name)
			}
		}
	})

	t.Run("a bad value is named and its value is not printed", func(t *testing.T) {
		vars := map[string]string{
			"YUMDRAKE_ASSISTANT_DATABASE_URL": "postgres://yumdrake@localhost:5432/yumdrake",
			"YUMDRAKE_ASSISTANT_SHARED_KEY":   testSharedKey,
			"YUMDRAKE_ORCHESTRATOR_URL":       "http://o:8080/api",
		}
		var stdout, stderr bytes.Buffer
		if code := run(context.Background(), []string{"serve"}, envOf(vars), &stdout, &stderr); code != exitFailure {
			t.Fatalf("exit code = %d, want %d", code, exitFailure)
		}
		if !strings.Contains(stderr.String(), "YUMDRAKE_ORCHESTRATOR_URL") {
			t.Fatalf("stderr = %q, want it to name YUMDRAKE_ORCHESTRATOR_URL", stderr.String())
		}
		if strings.Contains(stderr.String(), testSharedKey) {
			t.Fatalf("stderr prints the shared key: %q", stderr.String())
		}
	})
}

func TestHealthcheck(t *testing.T) {
	t.Run("a 200 from /healthz exits 0", func(t *testing.T) {
		server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if r.URL.Path != "/healthz" {
				http.NotFound(w, r)
				return
			}
			w.WriteHeader(http.StatusOK)
		}))
		defer server.Close()

		if code := run(context.Background(), []string{"healthcheck"}, envOf(map[string]string{"YUMDRAKE_ASSISTANT_HTTP_ADDR": ":" + portOf(t, server.Listener.Addr())}), &bytes.Buffer{}, &bytes.Buffer{}); code != exitOK {
			t.Fatalf("exit code = %d, want %d", code, exitOK)
		}
	})

	t.Run("a non-200 exits 1", func(t *testing.T) {
		server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
			w.WriteHeader(http.StatusServiceUnavailable)
		}))
		defer server.Close()

		if code := run(context.Background(), []string{"healthcheck"}, envOf(map[string]string{"YUMDRAKE_ASSISTANT_HTTP_ADDR": ":" + portOf(t, server.Listener.Addr())}), &bytes.Buffer{}, &bytes.Buffer{}); code != exitFailure {
			t.Fatalf("exit code = %d, want %d", code, exitFailure)
		}
	})

	t.Run("a closed port exits 1", func(t *testing.T) {
		listener, err := net.Listen("tcp", "127.0.0.1:0")
		if err != nil {
			t.Fatal(err)
		}
		port := portOf(t, listener.Addr())
		if err := listener.Close(); err != nil {
			t.Fatal(err)
		}

		if code := run(context.Background(), []string{"healthcheck"}, envOf(map[string]string{"YUMDRAKE_ASSISTANT_HTTP_ADDR": ":" + port}), &bytes.Buffer{}, &bytes.Buffer{}); code != exitFailure {
			t.Fatalf("exit code = %d, want %d", code, exitFailure)
		}
	})
}

func TestStartLineHoldsNoSecret(t *testing.T) {
	cfg := config.Config{
		HTTPAddr:        ":8090",
		OrchestratorURL: "https://orchestrator.example.com",
		Retention:       720 * time.Hour,
		AllowFake:       true,
		LogLevel:        "info",
		SharedKey:       config.Secret(testSharedKey),
		EnvKeys:         map[string]config.Secret{"openai": "envkey-marker-value-0123456789"},
	}
	var buf bytes.Buffer
	logStart(newLogger(&buf, cfg.LogLevel), cfg)

	out := buf.String()
	for _, want := range []string{":8090", "orchestrator.example.com", "720h0m0s", "allow_fake=true"} {
		if !strings.Contains(out, want) {
			t.Fatalf("start line %q does not contain %q", out, want)
		}
	}
	for _, secret := range []string{testSharedKey, "envkey-marker-value"} {
		if strings.Contains(out, secret) {
			t.Fatalf("start line prints a secret: %q", out)
		}
	}
}

func portOf(t *testing.T, addr net.Addr) string {
	t.Helper()
	_, port, err := net.SplitHostPort(addr.String())
	if err != nil {
		t.Fatal(err)
	}
	return port
}
