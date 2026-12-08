package config

import (
	"strings"
	"testing"
)

// Outside dev a Valkey without a password would let anyone who can reach it
// read and write sessions, so neither service starts without one.
func TestValkeyPasswordIsRequiredOutsideDev(t *testing.T) {
	t.Parallel()
	env := requiredEnv()
	delete(env, "YUMDRAKE_VALKEY_PASSWORD")
	for name, load := range map[string]func() error{
		"orchestrator": func() error { _, err := LoadOrchestrator(envFrom(env)); return err },
		"runner":       func() error { _, err := LoadRunner(runnerEnvFrom(env)); return err },
	} {
		err := load()
		if err == nil || !strings.Contains(err.Error(), "YUMDRAKE_VALKEY_PASSWORD") || !strings.Contains(err.Error(), "required") {
			t.Errorf("%s without a Valkey password: error = %v, want one naming YUMDRAKE_VALKEY_PASSWORD as required", name, err)
		}
	}
}
