package config

import (
	"reflect"
	"strings"
	"testing"
	"time"
)

const validMetricsToken = "test-metrics-token-0123456789abcdef0123"

func TestMetricsExportList(t *testing.T) {
	cases := []struct {
		value                string
		wantEMF, wantPromSet bool
	}{
		{"", false, false},
		{"emf", true, false},
		{"prometheus", false, true},
		{"emf,prometheus", true, true},
		{"prometheus,emf", true, true},
	}
	for _, tc := range cases {
		t.Run(tc.value, func(t *testing.T) {
			cfg, err := LoadOrchestrator(metricsEnv(map[string]string{"YUMDRAKE_METRICS": tc.value}))
			if err != nil {
				t.Fatalf("LoadOrchestrator() error = %v", err)
			}
			if cfg.Metrics.EMF != tc.wantEMF || cfg.Metrics.Prometheus != tc.wantPromSet {
				t.Errorf("Metrics = %+v, want EMF %v Prometheus %v", cfg.Metrics, tc.wantEMF, tc.wantPromSet)
			}
		})
	}
}

func TestMetricsExportRefusals(t *testing.T) {
	const wantMessage = `YUMDRAKE_METRICS: must be empty or a comma-separated list of "emf" and "prometheus"`
	for _, value := range []string{"EMF", "emf, prometheus", "emf,", ",emf", "emf,emf", "statsd"} {
		t.Run(value, func(t *testing.T) {
			_, err := LoadOrchestrator(metricsEnv(map[string]string{"YUMDRAKE_METRICS": value}))
			if err == nil || !strings.Contains(err.Error(), wantMessage) {
				t.Fatalf("LoadOrchestrator() error = %v, want it to contain %q", err, wantMessage)
			}
		})
	}
}

func TestMetricsListener(t *testing.T) {
	t.Run("default address with prometheus", func(t *testing.T) {
		cfg, err := LoadOrchestrator(metricsEnv(map[string]string{"YUMDRAKE_METRICS": "prometheus"}))
		if err != nil {
			t.Fatalf("LoadOrchestrator() error = %v", err)
		}
		if cfg.MetricsAddr != ":9464" {
			t.Errorf("MetricsAddr = %q, want :9464", cfg.MetricsAddr)
		}
	})
	t.Run("custom address", func(t *testing.T) {
		cfg, err := LoadOrchestrator(metricsEnv(map[string]string{
			"YUMDRAKE_METRICS":      "prometheus",
			"YUMDRAKE_METRICS_ADDR": "127.0.0.1:9100",
		}))
		if err != nil {
			t.Fatalf("LoadOrchestrator() error = %v", err)
		}
		if cfg.MetricsAddr != "127.0.0.1:9100" {
			t.Errorf("MetricsAddr = %q, want 127.0.0.1:9100", cfg.MetricsAddr)
		}
	})
	t.Run("address is not read without prometheus", func(t *testing.T) {
		cfg, err := LoadOrchestrator(metricsEnv(map[string]string{"YUMDRAKE_METRICS_ADDR": "not-an-address"}))
		if err != nil {
			t.Fatalf("LoadOrchestrator() error = %v", err)
		}
		if cfg.MetricsAddr != "" {
			t.Errorf("MetricsAddr = %q, want empty", cfg.MetricsAddr)
		}
	})
	t.Run("api port refused", func(t *testing.T) {
		_, err := LoadOrchestrator(metricsEnv(map[string]string{
			"YUMDRAKE_METRICS":      "prometheus",
			"YUMDRAKE_METRICS_ADDR": "127.0.0.1:8080",
			"YUMDRAKE_HTTP_ADDR":    ":8080",
		}))
		if err == nil || !strings.Contains(err.Error(), "YUMDRAKE_METRICS_ADDR: must not use the port of YUMDRAKE_HTTP_ADDR") {
			t.Fatalf("LoadOrchestrator() error = %v, want the API port refusal", err)
		}
	})
	t.Run("token shorter than 32 characters refused without echo", func(t *testing.T) {
		short := strings.Repeat("t", 31)
		_, err := LoadOrchestrator(metricsEnv(map[string]string{
			"YUMDRAKE_METRICS":       "prometheus",
			"YUMDRAKE_METRICS_TOKEN": short,
		}))
		if err == nil || !strings.Contains(err.Error(), "YUMDRAKE_METRICS_TOKEN: must be at least 32 characters") {
			t.Fatalf("LoadOrchestrator() error = %v, want the length refusal", err)
		}
		if strings.Contains(err.Error(), short) {
			t.Errorf("error %q echoes the token", err)
		}
	})
	t.Run("token without prometheus refused", func(t *testing.T) {
		_, err := LoadOrchestrator(metricsEnv(map[string]string{"YUMDRAKE_METRICS_TOKEN": validMetricsToken}))
		if err == nil || !strings.Contains(err.Error(), "YUMDRAKE_METRICS_TOKEN: needs prometheus in YUMDRAKE_METRICS") {
			t.Fatalf("LoadOrchestrator() error = %v, want the needs-prometheus refusal", err)
		}
	})
	t.Run("placeholder token refused", func(t *testing.T) {
		_, err := LoadOrchestrator(metricsEnv(map[string]string{
			"YUMDRAKE_METRICS":       "prometheus",
			"YUMDRAKE_METRICS_TOKEN": "<token>",
		}))
		if err == nil || !strings.Contains(err.Error(), "YUMDRAKE_METRICS_TOKEN: is still the <placeholder>") {
			t.Fatalf("LoadOrchestrator() error = %v, want the placeholder refusal", err)
		}
	})
}

func TestTracesOffReadsNothing(t *testing.T) {
	cfg, err := LoadOrchestrator(metricsEnv(map[string]string{
		"YUMDRAKE_TRACES":             "",
		"OTEL_EXPORTER_OTLP_PROTOCOL": "grpc",
		"OTEL_EXPORTER_OTLP_ENDPOINT": "://broken",
	}))
	if err != nil {
		t.Fatalf("LoadOrchestrator() error = %v", err)
	}
	if cfg.Traces.Enabled {
		t.Errorf("Traces.Enabled = true, want false")
	}
}

func TestTracesEndpoint(t *testing.T) {
	cases := []struct {
		name string
		env  map[string]string
		want string
	}{
		{"general endpoint gets the traces path", map[string]string{"OTEL_EXPORTER_OTLP_ENDPOINT": "http://collector:4318"}, "http://collector:4318/v1/traces"},
		{"trailing slash is not doubled", map[string]string{"OTEL_EXPORTER_OTLP_ENDPOINT": "http://collector:4318/"}, "http://collector:4318/v1/traces"},
		{"traces endpoint is used as it is and wins", map[string]string{
			"OTEL_EXPORTER_OTLP_ENDPOINT":        "http://general:4318",
			"OTEL_EXPORTER_OTLP_TRACES_ENDPOINT": "http://traces:4318/custom",
		}, "http://traces:4318/custom"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			env := map[string]string{"YUMDRAKE_TRACES": "otlp"}
			for k, v := range tc.env {
				env[k] = v
			}
			cfg, err := LoadOrchestrator(metricsEnv(env))
			if err != nil {
				t.Fatalf("LoadOrchestrator() error = %v", err)
			}
			if cfg.Traces.Endpoint != tc.want {
				t.Errorf("Traces.Endpoint = %q, want %q", cfg.Traces.Endpoint, tc.want)
			}
		})
	}
	t.Run("missing endpoint refused", func(t *testing.T) {
		_, err := LoadOrchestrator(metricsEnv(map[string]string{"YUMDRAKE_TRACES": "otlp"}))
		if err == nil || !strings.Contains(err.Error(), "YUMDRAKE_TRACES: needs OTEL_EXPORTER_OTLP_ENDPOINT or OTEL_EXPORTER_OTLP_TRACES_ENDPOINT") {
			t.Fatalf("LoadOrchestrator() error = %v, want the missing-endpoint refusal", err)
		}
	})
}

func TestTracesRefusals(t *testing.T) {
	const endpoint = "http://collector:4318"
	cases := []struct {
		name, wantVariable string
		env                map[string]string
	}{
		{"grpc protocol", "OTEL_EXPORTER_OTLP_PROTOCOL", map[string]string{"OTEL_EXPORTER_OTLP_PROTOCOL": "grpc"}},
		{"http/protobuf protocol", "OTEL_EXPORTER_OTLP_PROTOCOL", map[string]string{"OTEL_EXPORTER_OTLP_PROTOCOL": "http/protobuf"}},
		{"endpoint with user info", "OTEL_EXPORTER_OTLP_ENDPOINT", map[string]string{"OTEL_EXPORTER_OTLP_ENDPOINT": "http://user:pass@collector:4318"}}, //nolint:gosec // test value
		{"header over plain http to a remote host", "OTEL_EXPORTER_OTLP_HEADERS", map[string]string{"OTEL_EXPORTER_OTLP_HEADERS": "X-Key=abc"}},
		{"timeout zero", "OTEL_EXPORTER_OTLP_TIMEOUT", map[string]string{"OTEL_EXPORTER_OTLP_TIMEOUT": "0"}},
		{"timeout not a number", "OTEL_EXPORTER_OTLP_TIMEOUT", map[string]string{"OTEL_EXPORTER_OTLP_TIMEOUT": "abc"}},
		{"compression zstd", "OTEL_EXPORTER_OTLP_COMPRESSION", map[string]string{"OTEL_EXPORTER_OTLP_COMPRESSION": "zstd"}},
		{"sampler jaeger_remote", "OTEL_TRACES_SAMPLER", map[string]string{"OTEL_TRACES_SAMPLER": "jaeger_remote"}},
		{"ratio above one", "OTEL_TRACES_SAMPLER_ARG", map[string]string{"OTEL_TRACES_SAMPLER": "traceidratio", "OTEL_TRACES_SAMPLER_ARG": "1.5"}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			env := map[string]string{"YUMDRAKE_TRACES": "otlp", "OTEL_EXPORTER_OTLP_ENDPOINT": endpoint}
			for k, v := range tc.env {
				env[k] = v
			}
			_, err := LoadOrchestrator(metricsEnv(env))
			if err == nil || !strings.Contains(err.Error(), tc.wantVariable) {
				t.Fatalf("LoadOrchestrator() error = %v, want one naming %s", err, tc.wantVariable)
			}
		})
	}
	t.Run("endpoint error does not echo the password", func(t *testing.T) {
		_, err := LoadOrchestrator(metricsEnv(map[string]string{ //nolint:gosec // test value
			"YUMDRAKE_TRACES":             "otlp",
			"OTEL_EXPORTER_OTLP_ENDPOINT": "http://user:hunter2pass@collector:4318",
		}))
		if err == nil || strings.Contains(err.Error(), "hunter2pass") {
			t.Fatalf("LoadOrchestrator() error = %v, want a refusal that omits the password", err)
		}
	})
}

func TestTracesHeaders(t *testing.T) {
	cfg, err := LoadOrchestrator(metricsEnv(map[string]string{
		"YUMDRAKE_TRACES":             "otlp",
		"OTEL_EXPORTER_OTLP_ENDPOINT": "http://localhost:4318",
		"OTEL_EXPORTER_OTLP_HEADERS":  "Authorization=Bearer%20test-traces-token-0123,X-Tenant=acme",
	}))
	if err != nil {
		t.Fatalf("LoadOrchestrator() error = %v", err)
	}
	if len(cfg.Traces.Headers) != 2 {
		t.Fatalf("len(Traces.Headers) = %d, want 2", len(cfg.Traces.Headers))
	}
	if got := cfg.Traces.Headers["Authorization"].Reveal(); got != "Bearer test-traces-token-0123" {
		t.Errorf("Authorization = %q, want the decoded value", got)
	}
	if got := cfg.Traces.Headers["X-Tenant"].Reveal(); got != "acme" {
		t.Errorf("X-Tenant = %q, want acme", got)
	}
}

func TestTracesHeaderErrorOmitsValue(t *testing.T) {
	_, err := LoadOrchestrator(metricsEnv(map[string]string{
		"YUMDRAKE_TRACES":             "otlp",
		"OTEL_EXPORTER_OTLP_ENDPOINT": "https://collector.example.com",
		"OTEL_EXPORTER_OTLP_HEADERS":  "X-Ok=fine,bad name=topsecretvalue",
	}))
	if err == nil {
		t.Fatal("LoadOrchestrator() error = nil, want a bad header refused")
	}
	if strings.Contains(err.Error(), "topsecretvalue") {
		t.Errorf("error %q echoes the header value", err)
	}
}

func TestTracesSampler(t *testing.T) {
	cases := []struct {
		name string
		env  map[string]string
		want float64
	}{
		{"unset is always on", nil, 1},
		{"always_on", map[string]string{"OTEL_TRACES_SAMPLER": "always_on"}, 1},
		{"parentbased_always_on", map[string]string{"OTEL_TRACES_SAMPLER": "parentbased_always_on"}, 1},
		{"always_off", map[string]string{"OTEL_TRACES_SAMPLER": "always_off"}, 0},
		{"parentbased_always_off", map[string]string{"OTEL_TRACES_SAMPLER": "parentbased_always_off"}, 0},
		{"traceidratio with arg", map[string]string{"OTEL_TRACES_SAMPLER": "traceidratio", "OTEL_TRACES_SAMPLER_ARG": "0.25"}, 0.25},
		{"parentbased_traceidratio with arg", map[string]string{"OTEL_TRACES_SAMPLER": "parentbased_traceidratio", "OTEL_TRACES_SAMPLER_ARG": "0.5"}, 0.5},
		{"traceidratio default arg is one", map[string]string{"OTEL_TRACES_SAMPLER": "traceidratio"}, 1},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			env := map[string]string{"YUMDRAKE_TRACES": "otlp", "OTEL_EXPORTER_OTLP_ENDPOINT": "http://collector:4318"}
			for k, v := range tc.env {
				env[k] = v
			}
			cfg, err := LoadOrchestrator(metricsEnv(env))
			if err != nil {
				t.Fatalf("LoadOrchestrator() error = %v", err)
			}
			if cfg.Traces.SampleRatio != tc.want {
				t.Errorf("SampleRatio = %v, want %v", cfg.Traces.SampleRatio, tc.want)
			}
		})
	}
}

func TestTracesSDKDisabled(t *testing.T) {
	cfg, err := LoadOrchestrator(metricsEnv(map[string]string{
		"YUMDRAKE_TRACES":             "otlp",
		"OTEL_EXPORTER_OTLP_ENDPOINT": "http://collector:4318",
		"OTEL_SDK_DISABLED":           "true",
	}))
	if err != nil {
		t.Fatalf("LoadOrchestrator() error = %v", err)
	}
	if cfg.Traces.Enabled {
		t.Errorf("Traces.Enabled = true, want false with OTEL_SDK_DISABLED=true")
	}
}

func TestTracesServiceNameAndResourceAttributes(t *testing.T) {
	cfg, err := LoadOrchestrator(metricsEnv(map[string]string{
		"YUMDRAKE_TRACES":             "otlp",
		"OTEL_EXPORTER_OTLP_ENDPOINT": "http://collector:4318",
		"OTEL_SERVICE_NAME":           "custom-name",
		"OTEL_RESOURCE_ATTRIBUTES":    "deployment.environment=prod,team=a%20b",
	}))
	if err != nil {
		t.Fatalf("LoadOrchestrator() error = %v", err)
	}
	if cfg.Traces.ServiceName != "custom-name" {
		t.Errorf("ServiceName = %q, want custom-name", cfg.Traces.ServiceName)
	}
	want := map[string]string{"deployment.environment": "prod", "team": "a b"}
	if !reflect.DeepEqual(cfg.Traces.ResourceAttributes, want) {
		t.Errorf("ResourceAttributes = %v, want %v", cfg.Traces.ResourceAttributes, want)
	}
}

func TestRunnerLoadsTraces(t *testing.T) {
	env := requiredEnv()
	env["YUMDRAKE_TRACES"] = "otlp"
	env["OTEL_EXPORTER_OTLP_ENDPOINT"] = "http://collector:4318"
	cfg, err := LoadRunner(runnerEnvFrom(env))
	if err != nil {
		t.Fatalf("LoadRunner() error = %v", err)
	}
	if !cfg.Traces.Enabled {
		t.Fatal("Traces.Enabled = false, want true")
	}
	if cfg.Traces.ServiceName != "yumdrake-runner" {
		t.Errorf("ServiceName = %q, want yumdrake-runner", cfg.Traces.ServiceName)
	}
	if cfg.Traces.Timeout != 10*time.Second {
		t.Errorf("Timeout = %v, want 10s", cfg.Traces.Timeout)
	}
}
