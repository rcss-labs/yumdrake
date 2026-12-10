package main

import (
	"encoding/json"
	"os"
	"runtime"
	"strings"
	"testing"

	"github.com/rcss-labs/yumdrake/cli/internal/cli"
)

const (
	prodToken = "ymd_prod-SECRET" //nolint:gosec // a fake token
	devToken  = "ymd_dev-SECRET"  //nolint:gosec // a fake token
)

// twoProfiles seeds profiles prod and dev on two fake servers, dev current.
func twoProfiles(t *testing.T, h *harness) (prod, dev *fakeServer) {
	t.Helper()
	prod, dev = newFakeServer(t), newFakeServer(t)
	h.seedFile(t, cli.ConfigFile{CurrentProfile: "dev", Profiles: map[string]cli.Profile{
		"prod": {Server: prod.URL, Token: prodToken, TokenID: 1},
		"dev":  {Server: dev.URL, Token: devToken, TokenID: 2},
	}})
	return prod, dev
}

func TestOldFlatConfigFileIsReadAsTheDefaultProfileAndRewrittenOnSave(t *testing.T) {
	srv := newFakeServer(t)
	h := newHarness(t)
	if err := os.MkdirAll(h.configPath[:strings.LastIndex(h.configPath, "/")], 0o700); err != nil {
		t.Fatal(err)
	}
	old := `{"server":"` + srv.URL + `","token":"` + testToken + `","token_id":41}`
	if err := os.WriteFile(h.configPath, []byte(old), 0o600); err != nil {
		t.Fatal(err)
	}
	if code, _, stderr := h.run("whoami"); code != 0 {
		t.Fatalf("whoami on the old file: exit %d: %s", code, stderr)
	}
	if srv.meAuth != "Bearer "+testToken {
		t.Errorf("auth = %q", srv.meAuth)
	}
	// Reading does not rewrite.
	if raw, _ := os.ReadFile(h.configPath); string(raw) != old {
		t.Errorf("whoami rewrote the file: %s", raw)
	}
	// Saving (here: logout) writes version 2.
	if code, _, stderr := h.run("logout"); code != 0 {
		t.Fatalf("logout: exit %d: %s", code, stderr)
	}
	var onDisk map[string]any
	raw, _ := os.ReadFile(h.configPath)
	if err := json.Unmarshal(raw, &onDisk); err != nil {
		t.Fatal(err)
	}
	if onDisk["version"] != float64(2) || onDisk["token"] != nil || onDisk["server"] != nil || onDisk["current_profile"] != "default" {
		t.Errorf("rewritten file = %s", raw)
	}
}

func TestAConfigFileOfAHigherVersionIsRefused(t *testing.T) {
	h := newHarness(t)
	if err := os.MkdirAll(h.configPath[:strings.LastIndex(h.configPath, "/")], 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(h.configPath, []byte(`{"version":3,"profiles":{}}`), 0o600); err != nil {
		t.Fatal(err)
	}
	code, _, stderr := h.run("whoami")
	if code != 2 || !strings.Contains(stderr, "version 3") {
		t.Errorf("exit %d stderr %q", code, stderr)
	}
}

func TestProfileSelectionFlagThenEnvThenCurrentThenDefault(t *testing.T) {
	h := newHarness(t)
	prod, dev := twoProfiles(t, h)
	use := func(srv *fakeServer, token string, args ...string) {
		t.Helper()
		srv.meAuth = ""
		if code, _, stderr := h.run(args...); code != 0 {
			t.Fatalf("%v: exit %d: %s", args, code, stderr)
		}
		if srv.meAuth != "Bearer "+token {
			t.Errorf("%v: reached the wrong server (auth %q)", args, srv.meAuth)
		}
	}
	use(dev, devToken, "whoami") // current_profile
	h.environ["YUMDRAKE_PROFILE"] = "prod"
	use(prod, prodToken, "whoami") // environment beats current_profile
	use(dev, devToken, "--profile", "dev", "whoami")
	use(dev, devToken, "--profile=dev", "whoami") // flag beats environment
	use(dev, devToken, "whoami", "--profile", "dev")
	delete(h.environ, "YUMDRAKE_PROFILE")
	use(prod, prodToken, "--profile", "prod", "whoami")
	use(prod, prodToken, "whoami", "--profile", "prod")

	// With no current_profile the profile named default is used.
	def := newFakeServer(t)
	h.seedFile(t, cli.ConfigFile{Profiles: map[string]cli.Profile{
		"default": {Server: def.URL, Token: testToken}, "other": {Server: prod.URL, Token: prodToken},
	}})
	use(def, testToken, "whoami")
}

func TestProfileFlagWorksOnApiCommandsToo(t *testing.T) {
	h := newHarness(t)
	prod, _ := twoProfiles(t, h)
	prod.meAuth = ""
	if code, _, stderr := h.run("--profile", "prod", "whoami", "-o", "json"); code != 0 {
		t.Fatalf("exit %d: %s", code, stderr)
	}
	if prod.meAuth != "Bearer "+prodToken {
		t.Errorf("auth = %q", prod.meAuth)
	}
}

func TestUnknownProfileIsAUsageErrorListingTheOnesThatExist(t *testing.T) {
	h := newHarness(t)
	twoProfiles(t, h)
	for name, args := range map[string][]string{
		"flag before": {"--profile", "nope", "whoami"},
		"flag after":  {"whoami", "--profile", "nope"},
	} {
		code, stdout, stderr := h.run(args...)
		if code != 2 || stdout != "" || !strings.Contains(stderr, `"nope"`) || !strings.Contains(stderr, "dev, prod") {
			t.Errorf("%s: exit %d stdout %q stderr %q", name, code, stdout, stderr)
		}
	}
	h.environ["YUMDRAKE_PROFILE"] = "nope"
	if code, _, stderr := h.run("whoami"); code != 2 || !strings.Contains(stderr, "dev, prod") {
		t.Errorf("environment: exit %d stderr %q", code, stderr)
	}
}

func TestInvalidProfileNameIsAUsageErrorNamingTheRule(t *testing.T) {
	h := newHarness(t)
	twoProfiles(t, h)
	for _, args := range [][]string{{"--profile", "Prod", "whoami"}, {"--profile", "a b", "whoami"}, {"configure", "--profile", "-x", "--server", "https://x.example"}} {
		code, _, stderr := h.run(args...)
		if code != 2 || !strings.Contains(stderr, "lowercase letters, digits") {
			t.Errorf("%v: exit %d stderr %q", args, code, stderr)
		}
	}
}

func TestProfileFlagNeedsAValueAndACommand(t *testing.T) {
	h := newHarness(t)
	for _, args := range [][]string{{"--profile"}, {"--profile", "prod"}} {
		if code, _, stderr := h.run(args...); code != 2 || !strings.Contains(stderr, "usage") {
			t.Errorf("%v: exit %d stderr %q", args, code, stderr)
		}
	}
}

func TestEnvironmentServerAndTokenStillOverrideTheProfile(t *testing.T) {
	h := newHarness(t)
	_, dev := twoProfiles(t, h)
	other := newFakeServer(t)
	h.environ["YUMDRAKE_SERVER"] = other.URL
	h.environ["YUMDRAKE_TOKEN"] = "ymd_env-SECRET" //nolint:gosec // a fake token
	if code, _, stderr := h.run("whoami"); code != 0 {
		t.Fatalf("exit %d: %s", code, stderr)
	}
	if other.meAuth != "Bearer ymd_env-SECRET" || dev.meAuth != "" {
		t.Errorf("env server auth %q, profile server auth %q", other.meAuth, dev.meAuth)
	}
}

func TestAnEnvironmentServerAndTokenWorkWithoutAnyConfigFile(t *testing.T) {
	srv := newFakeServer(t)
	h := newHarness(t)
	h.environ["YUMDRAKE_SERVER"], h.environ["YUMDRAKE_TOKEN"] = srv.URL, testToken
	if code, _, stderr := h.run("whoami"); code != 0 {
		t.Fatalf("exit %d: %s", code, stderr)
	}
}

func TestWithoutAProfileCommandsSayToRunConfigure(t *testing.T) {
	h := newHarness(t)
	code, stdout, stderr := h.run("whoami")
	if code != 2 || stdout != "" || !strings.Contains(stderr, "yumdrake configure") {
		t.Errorf("exit %d stdout %q stderr %q", code, stdout, stderr)
	}
	// Other profiles exist but the fallback one does not, and nothing else names a server.
	twoProfilesWithoutCurrent := cli.ConfigFile{Profiles: map[string]cli.Profile{"prod": {Server: "https://p.example", Token: prodToken}}}
	h.seedFile(t, twoProfilesWithoutCurrent)
	code, _, stderr = h.run("whoami")
	if code != 2 || !strings.Contains(stderr, "prod") || !strings.Contains(stderr, "--profile") {
		t.Errorf("exit %d stderr %q", code, stderr)
	}
}

func TestWhoamiNamesTheProfileAndItsServer(t *testing.T) {
	h := newHarness(t)
	_, dev := twoProfiles(t, h)
	code, stdout, stderr := h.run("whoami")
	if code != 0 {
		t.Fatalf("exit %d: %s", code, stderr)
	}
	if !strings.Contains(stdout, "Profile: dev ("+dev.URL+")") {
		t.Errorf("stdout = %q", stdout)
	}
	code, stdout, _ = h.run("whoami", "-o", "json")
	var doc map[string]any
	if err := json.Unmarshal([]byte(stdout), &doc); code != 0 || err != nil {
		t.Fatalf("exit %d, json error %v: %q", code, err, stdout)
	}
	if doc["profile"] != "dev" || doc["server"] != dev.URL || doc["email"] != "ada@example.com" {
		t.Errorf("json = %v", doc)
	}
	assertNoToken(t, stdout)
}

func TestLogoutActsOnlyOnTheSelectedProfile(t *testing.T) {
	h := newHarness(t)
	prod, dev := twoProfiles(t, h)
	code, _, stderr := h.run("logout", "--profile", "prod")
	if code != 0 {
		t.Fatalf("exit %d: %s", code, stderr)
	}
	if prod.revokeCalls != 1 || prod.revokeAuth != "Bearer "+prodToken || dev.revokeCalls != 0 {
		t.Errorf("revoke calls prod=%d dev=%d auth %q", prod.revokeCalls, dev.revokeCalls, prod.revokeAuth)
	}
	file := h.savedFile(t)
	if file.Profiles["prod"].Token != "" || file.Profiles["prod"].Server != prod.URL || file.Profiles["dev"].Token != devToken || file.CurrentProfile != "dev" {
		t.Errorf("file after logout = %+v", file)
	}
}

func TestLoginSignsInTheSelectedProfileOnly(t *testing.T) {
	h := newHarness(t)
	prod, dev := twoProfiles(t, h)
	h.stdin = testToken + "\n"
	if code, _, stderr := h.run("login", "--with-token", "--profile", "prod"); code != 0 {
		t.Fatalf("exit %d: %s", code, stderr)
	}
	file := h.savedFile(t)
	if file.Profiles["prod"].Token != testToken || file.Profiles["prod"].Server != prod.URL || file.Profiles["dev"] != (cli.Profile{Server: dev.URL, Token: devToken, TokenID: 2}) {
		t.Errorf("file = %+v", file)
	}
}

func TestLoginWithServerCreatesTheSelectedProfile(t *testing.T) {
	srv := newFakeServer(t)
	h := newHarness(t)
	if code, _, stderr := h.run("login", "--profile", "staging", "--server", srv.URL); code != 0 {
		t.Fatalf("exit %d: %s", code, stderr)
	}
	file := h.savedFile(t)
	if got := file.Profiles["staging"]; got.Server != srv.URL || got.Token != testToken {
		t.Errorf("staging = %+v", got)
	}
	if file.CurrentProfile != "staging" {
		t.Errorf("the first profile did not become current: %+v", file)
	}
	// A second profile does not take over.
	other := newFakeServer(t)
	if code, _, stderr := h.run("login", "--profile", "qa", "--server", other.URL); code != 0 {
		t.Fatalf("exit %d: %s", code, stderr)
	}
	if file := h.savedFile(t); file.CurrentProfile != "staging" || len(file.Profiles) != 2 {
		t.Errorf("file = %+v", file)
	}
}

func TestLoginForAnUnknownProfileWithoutAServerSaysSo(t *testing.T) {
	h := newHarness(t)
	twoProfiles(t, h)
	if code, _, stderr := h.run("login", "--profile", "new"); code != 2 || !strings.Contains(stderr, "--server") {
		t.Errorf("exit %d stderr %q", code, stderr)
	}
}

func TestConfigFileModeStaysPrivate(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("POSIX modes")
	}
	h := newHarness(t)
	h.run("configure", "--profile", "x", "--server", "https://example.invalid")
	info, err := os.Stat(h.configPath)
	if err != nil || info.Mode().Perm() != 0o600 {
		t.Errorf("config file: %v, %v", info, err)
	}
}
