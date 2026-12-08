package config

import (
	"strings"
	"testing"
)

func TestRunnerArtifactStoreChoice(t *testing.T) {
	cases := []struct {
		name        string
		unsetBucket bool
		dir         string // YUMDRAKE_ARTIFACT_DIR; empty leaves it unset
		wantDir     string
		wantErr     []string // substrings the error must all contain; empty means the load succeeds
	}{
		{name: "dir unset is empty"},
		{name: "absolute dir is carried over", unsetBucket: true, dir: "/var/lib/yumdrake/artifacts", wantDir: "/var/lib/yumdrake/artifacts"},
		{name: "relative dir is refused", unsetBucket: true, dir: "relative/dir", wantErr: []string{"YUMDRAKE_ARTIFACT_DIR"}},
		{name: "no store is refused", unsetBucket: true, wantErr: []string{"YUMDRAKE_ARTIFACT_BUCKET", "YUMDRAKE_ARTIFACT_DIR"}},
		{name: "bucket and dir both set are refused", dir: "/var/lib/yumdrake/artifacts", wantErr: []string{"cannot both be set"}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			env := requiredEnv()
			if tc.unsetBucket {
				delete(env, "YUMDRAKE_ARTIFACT_BUCKET")
			}
			if tc.dir != "" {
				env["YUMDRAKE_ARTIFACT_DIR"] = tc.dir
			}
			cfg, err := LoadRunner(runnerEnvFrom(env))
			if len(tc.wantErr) == 0 {
				if err != nil {
					t.Fatalf("LoadRunner: %v", err)
				}
				if cfg.ArtifactDir != tc.wantDir {
					t.Errorf("ArtifactDir = %q, want %q", cfg.ArtifactDir, tc.wantDir)
				}
				return
			}
			for _, want := range tc.wantErr {
				if err == nil || !strings.Contains(err.Error(), want) {
					t.Errorf("err = %v, want one containing %q", err, want)
				}
			}
		})
	}
}
