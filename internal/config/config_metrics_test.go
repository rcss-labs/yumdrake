package config

import (
	"reflect"
	"strings"
	"testing"
	"time"
)

func metricsEnv(extra map[string]string) func(string) string {
	env := requiredEnv()
	for k, v := range extra {
		env[k] = v
	}
	return envFrom(env)
}

func TestLoadOrchestratorMetricsSettings(t *testing.T) {
	cases := []struct {
		name        string
		env         map[string]string
		wantMetrics string
		wantDims    map[string]string
	}{
		{"defaults to off with no dimensions", nil, "", nil},
		{
			"emf with dimensions",
			map[string]string{"YUMDRAKE_METRICS": "emf", "YUMDRAKE_METRICS_DIMENSIONS": "Environment=prod,Service.Name=yumdrake-api"},
			"emf",
			map[string]string{"Environment": "prod", "Service.Name": "yumdrake-api"},
		},
		// Terraform joins an empty map to an empty string.
		{"empty dimensions mean none", map[string]string{"YUMDRAKE_METRICS": "emf", "YUMDRAKE_METRICS_DIMENSIONS": ""}, "emf", nil},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			cfg, err := LoadOrchestrator(metricsEnv(tc.env))
			if err != nil {
				t.Fatalf("LoadOrchestrator() error = %v", err)
			}
			dimsMatch := len(cfg.MetricsDimensions) == len(tc.wantDims) && (len(tc.wantDims) == 0 || reflect.DeepEqual(cfg.MetricsDimensions, tc.wantDims))
			if cfg.Metrics.EMF != (tc.wantMetrics == "emf") || !dimsMatch {
				t.Errorf("Metrics.EMF = %v, MetricsDimensions = %v; want %q and %v", cfg.Metrics.EMF, cfg.MetricsDimensions, tc.wantMetrics, tc.wantDims)
			}
		})
	}
}

func TestLoadOrchestratorRejectsBadMetricsSettings(t *testing.T) {
	thirtyOne := make([]string, 31)
	for i := range thirtyOne {
		thirtyOne[i] = "d" + strings.Repeat("x", i) + "=v"
	}
	cases := []struct {
		name, variable, value, wantMessage string
	}{
		{"unknown mode", "YUMDRAKE_METRICS", "statsd", `YUMDRAKE_METRICS: must be empty or a comma-separated list of "emf" and "prometheus"`},
		{"mode is case sensitive", "YUMDRAKE_METRICS", "EMF", `YUMDRAKE_METRICS: must be empty or a comma-separated list of "emf" and "prometheus"`},
		{"pair without value", "YUMDRAKE_METRICS_DIMENSIONS", "Environment", "YUMDRAKE_METRICS_DIMENSIONS"},
		{"empty value", "YUMDRAKE_METRICS_DIMENSIONS", "Environment=", "YUMDRAKE_METRICS_DIMENSIONS"},
		{"empty name", "YUMDRAKE_METRICS_DIMENSIONS", "=prod", "YUMDRAKE_METRICS_DIMENSIONS"},
		{"bad name characters", "YUMDRAKE_METRICS_DIMENSIONS", "Env ironment=prod", "YUMDRAKE_METRICS_DIMENSIONS"},
		{"name too long", "YUMDRAKE_METRICS_DIMENSIONS", strings.Repeat("a", 256) + "=v", "YUMDRAKE_METRICS_DIMENSIONS"},
		{"duplicate name", "YUMDRAKE_METRICS_DIMENSIONS", "a=1,a=2", "YUMDRAKE_METRICS_DIMENSIONS"},
		{"trailing comma", "YUMDRAKE_METRICS_DIMENSIONS", "a=1,", "YUMDRAKE_METRICS_DIMENSIONS"},
		{"named like the EMF directive", "YUMDRAKE_METRICS_DIMENSIONS", "_aws=x", "YUMDRAKE_METRICS_DIMENSIONS"},
		{"named like a metric", "YUMDRAKE_METRICS_DIMENSIONS", "QueueDepth=x", "YUMDRAKE_METRICS_DIMENSIONS"},
		{"too many", "YUMDRAKE_METRICS_DIMENSIONS", strings.Join(thirtyOne, ","), "YUMDRAKE_METRICS_DIMENSIONS"},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			_, err := LoadOrchestrator(metricsEnv(map[string]string{c.variable: c.value}))
			if err == nil || !strings.Contains(err.Error(), c.wantMessage) {
				t.Fatalf("LoadOrchestrator() error = %v, want one mentioning %q", err, c.wantMessage)
			}
		})
	}
}

func TestLoadOrchestratorMetricsInterval(t *testing.T) {
	cases := []struct {
		name  string
		value string // empty means the variable is not set
		want  time.Duration
	}{
		{"defaults to a minute", "", time.Minute},
		{"10s is the fastest", "10s", 10 * time.Second},
		{"30s", "30s", 30 * time.Second},
		{"one minute", "60s", time.Minute},
		{"minutes spelled differently", "1m", time.Minute},
		{"a multiple of a minute", "5m", 5 * time.Minute},
		{"120s", "120s", 2 * time.Minute},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			env := map[string]string{}
			if c.value != "" {
				env["YUMDRAKE_METRICS_INTERVAL"] = c.value
			}
			cfg, err := LoadOrchestrator(metricsEnv(env))
			if err != nil {
				t.Fatalf("LoadOrchestrator() error = %v", err)
			}
			if cfg.MetricsInterval != c.want {
				t.Errorf("MetricsInterval = %v, want %v", cfg.MetricsInterval, c.want)
			}
		})
	}
}

func TestLoadOrchestratorRejectsBadMetricsInterval(t *testing.T) {
	const message = "YUMDRAKE_METRICS_INTERVAL: must be 10s, 30s or a multiple of 60s"
	for _, value := range []string{"1s", "5s", "15s", "20s", "45s", "90s", "61s", "150s", "0s", "-60s", "10", "soon"} {
		t.Run(value, func(t *testing.T) {
			_, err := LoadOrchestrator(metricsEnv(map[string]string{"YUMDRAKE_METRICS_INTERVAL": value}))
			if err == nil || !strings.Contains(err.Error(), message) {
				t.Fatalf("LoadOrchestrator() error = %v, want one saying %q", err, message)
			}
		})
	}
}
