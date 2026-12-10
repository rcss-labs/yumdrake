package cli

import (
	"encoding/json"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
)

func envMap(m map[string]string) func(string) string {
	return func(k string) string { return m[k] }
}

func writeRaw(t *testing.T, content string) string {
	t.Helper()
	path := filepath.Join(t.TempDir(), "config.json")
	if err := os.WriteFile(path, []byte(content), 0o600); err != nil {
		t.Fatal(err)
	}
	return path
}

func TestReadConfigFileMissingFileIsEmpty(t *testing.T) {
	got, err := ReadConfigFile(filepath.Join(t.TempDir(), "none", "config.json"))
	if err != nil {
		t.Fatal(err)
	}
	if len(got.Profiles) != 0 || got.CurrentProfile != "" {
		t.Errorf("file = %+v, want empty", got)
	}
}

func TestReadConfigFileTakesTheOldFlatFileAsTheDefaultProfile(t *testing.T) {
	path := writeRaw(t, `{"server":"https://old.example","token":"old-token","token_id":9}`)
	got, err := ReadConfigFile(path)
	if err != nil {
		t.Fatal(err)
	}
	want := Profile{Server: "https://old.example", Token: "old-token", TokenID: 9}
	if len(got.Profiles) != 1 || got.Profiles["default"] != want || got.CurrentProfile != "default" {
		t.Errorf("file = %+v, want the old fields as profile default", got)
	}
	// An empty old file holds no profile.
	empty, err := ReadConfigFile(writeRaw(t, `{}`))
	if err != nil || len(empty.Profiles) != 0 {
		t.Errorf("empty old file = %+v, %v", empty, err)
	}
}

func TestWriteConfigFileWritesVersion2AndAnOldFileIsRewrittenOnSave(t *testing.T) {
	path := writeRaw(t, `{"server":"https://old.example","token":"old-token","token_id":9}`)
	file, err := ReadConfigFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if err := WriteConfigFile(path, file); err != nil {
		t.Fatal(err)
	}
	raw, err := os.ReadFile(path) //nolint:gosec // a path inside the test's own temporary directory
	if err != nil {
		t.Fatal(err)
	}
	var onDisk struct {
		Version        int                `json:"version"`
		CurrentProfile string             `json:"current_profile"`
		Profiles       map[string]Profile `json:"profiles"`
		Server         string             `json:"server"`
	}
	if err := json.Unmarshal(raw, &onDisk); err != nil {
		t.Fatal(err)
	}
	if onDisk.Version != 2 || onDisk.CurrentProfile != "default" || onDisk.Profiles["default"].Token != "old-token" || onDisk.Server != "" {
		t.Errorf("rewritten file = %s", raw)
	}
}

func TestReadConfigFileRefusesAnUnknownVersion(t *testing.T) {
	for _, content := range []string{`{"version":3,"profiles":{}}`, `{"version":1}`} {
		_, err := ReadConfigFile(writeRaw(t, content))
		if ExitCodeFor(err) != 2 || !strings.Contains(err.Error(), "version") {
			t.Errorf("%s: err = %v, want a usage error naming the version", content, err)
		}
	}
}

func TestReadConfigFileKeepsTheTokenOutOfErrors(t *testing.T) {
	_, err := ReadConfigFile(writeRaw(t, `{"version":2,"profiles":{"default":{"token":"super-secret"`))
	if ExitCodeFor(err) != 2 || strings.Contains(err.Error(), "super-secret") {
		t.Errorf("err = %v", err)
	}
}

func TestValidateProfileName(t *testing.T) {
	for _, ok := range []string{"default", "prod", "a", "0day", "eu-west_1", strings.Repeat("a", 32)} {
		if err := ValidateProfileName(ok); err != nil {
			t.Errorf("%q rejected: %v", ok, err)
		}
	}
	for _, bad := range []string{"", "Prod", "-x", "_x", "a b", "a/b", "a.b", "ünï", strings.Repeat("a", 33)} {
		err := ValidateProfileName(bad)
		if ExitCodeFor(err) != 2 || !strings.Contains(err.Error(), "lowercase") {
			t.Errorf("%q: err = %v, want a usage error naming the rule", bad, err)
		}
	}
}

func TestSelectProfilePrecedence(t *testing.T) {
	file := ConfigFile{CurrentProfile: "current", Profiles: map[string]Profile{"current": {}, "env": {}, "flag": {}, "default": {}}}
	cases := []struct {
		name     string
		flag     string
		environ  map[string]string
		file     ConfigFile
		want     string
		explicit bool
	}{
		{"flag wins", "flag", map[string]string{"YUMDRAKE_PROFILE": "env"}, file, "flag", true},
		{"env next", "", map[string]string{"YUMDRAKE_PROFILE": "env"}, file, "env", true},
		{"current next", "", nil, file, "current", false},
		{"default last", "", nil, ConfigFile{Profiles: file.Profiles}, "default", false},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got, explicit, err := SelectProfile(tc.file, envMap(tc.environ), tc.flag)
			if err != nil || got != tc.want || explicit != tc.explicit {
				t.Errorf("got %q explicit=%v err=%v, want %q explicit=%v", got, explicit, err, tc.want, tc.explicit)
			}
		})
	}
	if _, _, err := SelectProfile(file, envMap(map[string]string{"YUMDRAKE_PROFILE": "Bad Name"}), ""); ExitCodeFor(err) != 2 {
		t.Errorf("bad name from the environment: %v", err)
	}
}

func TestResolveConfigAppliesTheEnvironmentOverTheProfile(t *testing.T) {
	file := ConfigFile{Profiles: map[string]Profile{"prod": {Server: "https://file.example", Token: "file-token", TokenID: 4, InsecureHTTP: true}}}

	fromFile := ResolveConfig(file, "prod", envMap(nil))
	if fromFile.Profile != "prod" || fromFile.Server != "https://file.example" || fromFile.Token != "file-token" || fromFile.TokenID != 4 || !fromFile.InsecureHTTP || fromFile.TokenFromEnv {
		t.Errorf("file config = %+v", fromFile)
	}

	fromEnv := ResolveConfig(file, "prod", envMap(map[string]string{"YUMDRAKE_SERVER": "https://env.example", "YUMDRAKE_TOKEN": "env-token"}))
	if fromEnv.Server != "https://env.example" || fromEnv.Token != "env-token" || !fromEnv.TokenFromEnv || fromEnv.TokenID != 0 {
		t.Errorf("env config = %+v", fromEnv)
	}
	if got := fromEnv.WithServer("https://flag.example").Server; got != "https://flag.example" {
		t.Errorf("flag server = %q", got)
	}
	if got := fromEnv.WithServer("").Server; got != "https://env.example" {
		t.Errorf("empty flag changed the server to %q", got)
	}
	if insecure := ResolveConfig(ConfigFile{}, "default", envMap(map[string]string{"YUMDRAKE_INSECURE_HTTP": "1"})); !insecure.InsecureHTTP {
		t.Errorf("YUMDRAKE_INSECURE_HTTP=1 ignored: %+v", insecure)
	}
}

func TestWriteConfigFileModes(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("POSIX modes")
	}
	path := filepath.Join(t.TempDir(), "yumdrake", "config.json")
	if err := WriteConfigFile(path, ConfigFile{Profiles: map[string]Profile{"default": {Server: "https://x.example", Token: "secret"}}}); err != nil {
		t.Fatal(err)
	}
	file, err := os.Stat(path)
	if err != nil {
		t.Fatal(err)
	}
	if file.Mode().Perm() != 0o600 {
		t.Errorf("file mode = %v, want 0600", file.Mode().Perm())
	}
	dir, err := os.Stat(filepath.Dir(path))
	if err != nil {
		t.Fatal(err)
	}
	if dir.Mode().Perm() != 0o700 {
		t.Errorf("dir mode = %v, want 0700", dir.Mode().Perm())
	}
}

func TestReadConfigFileRefusesFileReadableByOthers(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("POSIX modes")
	}
	path := filepath.Join(t.TempDir(), "config.json")
	if err := os.WriteFile(path, []byte(`{"server":"https://x.example","token":"super-secret"}`), 0o644); err != nil { //nolint:gosec // the test needs a readable file
		t.Fatal(err)
	}
	_, err := ReadConfigFile(path)
	if err == nil {
		t.Fatal("want an error for a config file readable by others")
	}
	if ExitCodeFor(err) != 2 {
		t.Errorf("exit code = %d, want 2", ExitCodeFor(err))
	}
	if !strings.Contains(err.Error(), "chmod 600") || strings.Contains(err.Error(), "super-secret") {
		t.Errorf("message = %q, want a chmod hint and no token", err.Error())
	}
}

func TestDefaultConfigPath(t *testing.T) {
	got, err := DefaultConfigPath(envMap(map[string]string{"XDG_CONFIG_HOME": "/xdg"}))
	if err != nil || got != filepath.Join("/xdg", "yumdrake", "config.json") {
		t.Errorf("xdg path = %q, %v", got, err)
	}
	got, err = DefaultConfigPath(envMap(map[string]string{"HOME": "/home/me"}))
	if err != nil {
		t.Skip("no home directory resolvable in this environment")
	}
	if !strings.HasSuffix(got, filepath.Join(".config", "yumdrake", "config.json")) {
		t.Errorf("home path = %q", got)
	}
}

func TestReadConfigFileRefusesFileReadableByGroup(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("POSIX modes")
	}
	path := filepath.Join(t.TempDir(), "config.json")
	if err := os.WriteFile(path, []byte(`{}`), 0o640); err != nil { //nolint:gosec // the test needs a group-readable file
		t.Fatal(err)
	}
	if _, err := ReadConfigFile(path); ExitCodeFor(err) != 2 {
		t.Errorf("group-readable file accepted: %v", err)
	}
}

func TestWriteConfigFileTightensExistingDirectory(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("POSIX modes")
	}
	dir := filepath.Join(t.TempDir(), "yumdrake")
	if err := os.Mkdir(dir, 0o755); err != nil { //nolint:gosec // the test needs an open directory
		t.Fatal(err)
	}
	if err := os.Chmod(dir, 0o755); err != nil { //nolint:gosec // the test needs an open directory
		t.Fatal(err)
	}
	if err := WriteConfigFile(filepath.Join(dir, "config.json"), ConfigFile{}); err != nil {
		t.Fatal(err)
	}
	info, _ := os.Stat(dir)
	if info.Mode().Perm() != 0o700 {
		t.Errorf("dir mode = %v, want 0700", info.Mode().Perm())
	}
}
