package config

import (
	"strings"
	"testing"
)

func TestPromoteMaxBytes(t *testing.T) {
	t.Run("default is 10 GiB", func(t *testing.T) {
		cfg, err := LoadRunner(runnerEnvFrom(requiredEnv()))
		if err != nil {
			t.Fatal(err)
		}
		if cfg.PromoteMaxBytes != 10<<30 {
			t.Errorf("PromoteMaxBytes = %d", cfg.PromoteMaxBytes)
		}
	})
	t.Run("can be set", func(t *testing.T) {
		env := requiredEnv()
		env["YUMDRAKE_PROMOTE_MAX_BYTES"] = "1048576"
		cfg, err := LoadRunner(runnerEnvFrom(env))
		if err != nil || cfg.PromoteMaxBytes != 1<<20 {
			t.Fatalf("cfg = %d, err = %v", cfg.PromoteMaxBytes, err)
		}
	})
	for name, value := range map[string]string{"zero": "0", "text": "big", "negative": "-5"} {
		t.Run("refuses "+name, func(t *testing.T) {
			env := requiredEnv()
			env["YUMDRAKE_PROMOTE_MAX_BYTES"] = value
			if _, err := LoadRunner(runnerEnvFrom(env)); err == nil || !strings.Contains(err.Error(), "YUMDRAKE_PROMOTE_MAX_BYTES") {
				t.Errorf("err = %v", err)
			}
		})
	}
}
