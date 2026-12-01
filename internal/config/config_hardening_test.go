package config

import (
	"net/netip"
	"strings"
	"testing"
)

func TestHardeningSettingsDefaults(t *testing.T) {
	t.Parallel()
	orch, run := loadBoth(t, requiredEnv())
	if orch.MigrateDatabaseURL != "" || orch.MigrateDatabasePassword.Reveal() != "" {
		t.Errorf("migration connection set by default: %q", orch.MigrateDatabaseURL)
	}
	if len(orch.TrustedProxies) != 0 {
		t.Errorf("TrustedProxies = %v, want none", orch.TrustedProxies)
	}
	if orch.MaxEventStreams != 200 || orch.MaxEventStreamsPerUser != 8 {
		t.Errorf("stream limits = %d/%d, want 200/8", orch.MaxEventStreams, orch.MaxEventStreamsPerUser)
	}
	if orch.ValkeyUsername != "" || run.ValkeyUsername != "" {
		t.Error("ValkeyUsername is set by default")
	}
}

func TestHardeningSettingsValid(t *testing.T) {
	t.Parallel()
	env := requiredEnv()
	env["YUMDRAKE_MIGRATE_DATABASE_URL"] = "postgres://migrator@db.example.com:5432/yumdrake"
	env["YUMDRAKE_MIGRATE_DATABASE_PASSWORD"] = "migrate-pw-do-not-print"
	env["YUMDRAKE_VALKEY_USERNAME"] = "yumdrake"
	env["YUMDRAKE_VALKEY_PASSWORD"] = testValkeyPassword
	env["YUMDRAKE_TRUSTED_PROXIES"] = "10.0.0.1, 192.168.0.0/16 ,2001:db8::/32"
	env["YUMDRAKE_MAX_EVENT_STREAMS"] = "10000"
	env["YUMDRAKE_MAX_EVENT_STREAMS_PER_USER"] = "100"
	orch, run := loadBoth(t, env)
	if orch.MigrateDatabaseURL != env["YUMDRAKE_MIGRATE_DATABASE_URL"] {
		t.Errorf("MigrateDatabaseURL = %q", orch.MigrateDatabaseURL)
	}
	if orch.MigrateDatabasePassword.Reveal() != "migrate-pw-do-not-print" {
		t.Error("MigrateDatabasePassword not carried over")
	}
	if orch.ValkeyUsername != "yumdrake" || run.ValkeyUsername != "yumdrake" {
		t.Error("ValkeyUsername not carried over to both services")
	}
	want := []netip.Prefix{netip.MustParsePrefix("10.0.0.1/32"), netip.MustParsePrefix("192.168.0.0/16"), netip.MustParsePrefix("2001:db8::/32")}
	if len(orch.TrustedProxies) != len(want) {
		t.Fatalf("TrustedProxies = %v, want %v", orch.TrustedProxies, want)
	}
	for i := range want {
		if orch.TrustedProxies[i] != want[i] {
			t.Errorf("TrustedProxies[%d] = %v, want %v", i, orch.TrustedProxies[i], want[i])
		}
	}
	if orch.MaxEventStreams != 10000 || orch.MaxEventStreamsPerUser != 100 {
		t.Errorf("stream limits = %d/%d", orch.MaxEventStreams, orch.MaxEventStreamsPerUser)
	}
}

func TestHardeningSettingsInvalid(t *testing.T) {
	t.Parallel()
	cases := []struct {
		name     string
		set      map[string]string
		variable string
	}{
		{"migrate url scheme", map[string]string{"YUMDRAKE_MIGRATE_DATABASE_URL": "mysql://x@h/db"}, "YUMDRAKE_MIGRATE_DATABASE_URL"},
		{"migrate password placeholder", map[string]string{"YUMDRAKE_MIGRATE_DATABASE_PASSWORD": "<password>"}, "YUMDRAKE_MIGRATE_DATABASE_PASSWORD"},
		{"valkey user without password", map[string]string{"YUMDRAKE_VALKEY_USERNAME": "yumdrake", "YUMDRAKE_VALKEY_PASSWORD": ""}, "YUMDRAKE_VALKEY_USERNAME"},
		{"proxy garbage", map[string]string{"YUMDRAKE_TRUSTED_PROXIES": "10.0.0.1,not-an-ip"}, "YUMDRAKE_TRUSTED_PROXIES"},
		{"proxy bad prefix", map[string]string{"YUMDRAKE_TRUSTED_PROXIES": "10.0.0.0/33"}, "YUMDRAKE_TRUSTED_PROXIES"},
		{"streams zero", map[string]string{"YUMDRAKE_MAX_EVENT_STREAMS": "0"}, "YUMDRAKE_MAX_EVENT_STREAMS"},
		{"streams too many", map[string]string{"YUMDRAKE_MAX_EVENT_STREAMS": "10001"}, "YUMDRAKE_MAX_EVENT_STREAMS"},
		{"streams not a number", map[string]string{"YUMDRAKE_MAX_EVENT_STREAMS": "many"}, "YUMDRAKE_MAX_EVENT_STREAMS"},
		{"per user zero", map[string]string{"YUMDRAKE_MAX_EVENT_STREAMS_PER_USER": "0"}, "YUMDRAKE_MAX_EVENT_STREAMS_PER_USER"},
		{"per user too many", map[string]string{"YUMDRAKE_MAX_EVENT_STREAMS_PER_USER": "101"}, "YUMDRAKE_MAX_EVENT_STREAMS_PER_USER"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			env := requiredEnv()
			for k, v := range tc.set {
				env[k] = v
			}
			_, err := LoadOrchestrator(envFrom(env))
			if err == nil || !strings.Contains(err.Error(), tc.variable+":") {
				t.Fatalf("err = %v, want one naming %s", err, tc.variable)
			}
		})
	}
}
