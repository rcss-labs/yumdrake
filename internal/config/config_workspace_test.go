package config

import (
	"strings"
	"testing"
)

func TestWorkspaceSettings(t *testing.T) {
	t.Run("unset means no workspace and the default limits", func(t *testing.T) {
		cfg, err := LoadRunner(runnerEnvFrom(requiredEnv()))
		if err != nil {
			t.Fatal(err)
		}
		if cfg.Workspace.Bucket != "" || cfg.Workspace.Configured() {
			t.Errorf("workspace = %+v, want none", cfg.Workspace)
		}
		if cfg.Workspace.MaxUnpackedBytes != 2<<30 || cfg.Workspace.MaxEntries != 100000 {
			t.Errorf("limits = %d bytes, %d entries", cfg.Workspace.MaxUnpackedBytes, cfg.Workspace.MaxEntries)
		}
	})

	t.Run("bucket and prefix are carried over, the prefix ends with a slash", func(t *testing.T) {
		env := requiredEnv()
		env["YUMDRAKE_WORKSPACE_BUCKET"] = "yd-workspace"
		env["YUMDRAKE_WORKSPACE_PREFIX"] = "prod/yumdrake"
		cfg, err := LoadRunner(runnerEnvFrom(env))
		if err != nil {
			t.Fatal(err)
		}
		if !cfg.Workspace.Configured() || cfg.Workspace.Bucket != "yd-workspace" || cfg.Workspace.Prefix != "prod/yumdrake/" {
			t.Errorf("workspace = %+v", cfg.Workspace)
		}
	})

	t.Run("limits can be set", func(t *testing.T) {
		env := requiredEnv()
		env["YUMDRAKE_WORKSPACE_MAX_UNPACKED_BYTES"] = "1048576"
		env["YUMDRAKE_WORKSPACE_MAX_ENTRIES"] = "50"
		cfg, err := LoadRunner(runnerEnvFrom(env))
		if err != nil {
			t.Fatal(err)
		}
		if cfg.Workspace.MaxUnpackedBytes != 1<<20 || cfg.Workspace.MaxEntries != 50 {
			t.Errorf("workspace = %+v", cfg.Workspace)
		}
	})

	refused := map[string]map[string]string{
		"a bad bucket name":         {"YUMDRAKE_WORKSPACE_BUCKET": "Bad_Bucket"},
		"a prefix with ..":          {"YUMDRAKE_WORKSPACE_BUCKET": "yd-workspace", "YUMDRAKE_WORKSPACE_PREFIX": "a/../b"},
		"a prefix with a leading /": {"YUMDRAKE_WORKSPACE_BUCKET": "yd-workspace", "YUMDRAKE_WORKSPACE_PREFIX": "/a"},
		"a prefix without a bucket": {"YUMDRAKE_WORKSPACE_PREFIX": "a/"},
		"a zero byte limit":         {"YUMDRAKE_WORKSPACE_MAX_UNPACKED_BYTES": "0"},
		"a text entry limit":        {"YUMDRAKE_WORKSPACE_MAX_ENTRIES": "many"},
	}
	for name, extra := range refused {
		t.Run("refuses "+name, func(t *testing.T) {
			env := requiredEnv()
			for k, v := range extra {
				env[k] = v
			}
			_, err := LoadRunner(runnerEnvFrom(env))
			if err == nil || !strings.Contains(err.Error(), "YUMDRAKE_WORKSPACE_") {
				t.Errorf("err = %v, want one naming a YUMDRAKE_WORKSPACE_ variable", err)
			}
		})
	}
}
