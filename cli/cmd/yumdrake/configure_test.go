package main

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"strings"
	"testing"
	"time"

	"github.com/rcss-labs/yumdrake/cli/internal/cli"
)

// interactive makes the harness a person at a terminal answering with answers.
func (h *harness) interactive(answers ...string) {
	h.stdinTerminal, h.terminal = true, true
	h.stdin = strings.Join(answers, "\n") + "\n"
}

func TestConfigureNonInteractiveSavesTheURLOnly(t *testing.T) {
	h := newHarness(t)
	code, stdout, stderr := h.run("configure", "--profile", "x", "--server", "https://example.invalid/")
	if code != 0 {
		t.Fatalf("exit %d: %s", code, stderr)
	}
	file := h.savedFile(t)
	if got := file.Profiles["x"]; got != (cli.Profile{Server: "https://example.invalid"}) || file.CurrentProfile != "x" {
		t.Errorf("file = %+v", file)
	}
	if lines := strings.Split(strings.TrimSpace(stdout), "\n"); len(lines) != 1 ||
		!strings.Contains(stdout, `Saved profile x (https://example.invalid)`) || !strings.Contains(stdout, "yumdrake login") {
		t.Errorf("stdout = %q, want one line saying what was saved and what to run", stdout)
	}
}

func TestConfigureWithoutAServerOrATerminalSaysWhichFlagsToPass(t *testing.T) {
	h := newHarness(t)
	code, stdout, stderr := h.run("configure", "--profile", "x")
	if code != 2 || stdout != "" || !strings.Contains(stderr, "--server") || !strings.Contains(stderr, "--profile") {
		t.Errorf("exit %d stdout %q stderr %q", code, stdout, stderr)
	}
	if _, err := h.configStat(); err == nil {
		t.Error("a config file was written")
	}
}

func TestConfigureRefusesABadServerAndSavesNothing(t *testing.T) {
	h := newHarness(t)
	for _, server := range []string{"ftp://x.example", "not a url", "http://yumdrake.example.com", "https://x.example/?a=b"} {
		if code, _, stderr := h.run("configure", "--profile", "x", "--server", server); code != 2 || stderr == "" {
			t.Errorf("%q: exit %d stderr %q", server, code, stderr)
		}
	}
	if _, err := h.configStat(); err == nil {
		t.Error("a config file was written")
	}
	// Plain http to a remote host needs --insecure-http, and the choice is kept in the profile.
	if code, _, stderr := h.run("configure", "--profile", "x", "--server", "http://yumdrake.example.com", "--insecure-http"); code != 0 {
		t.Fatalf("exit %d: %s", code, stderr)
	}
	if got := h.savedFile(t).Profiles["x"]; !got.InsecureHTTP || got.Server != "http://yumdrake.example.com" {
		t.Errorf("profile = %+v", got)
	}
}

func TestConfigureWithTokenVerifiesAndSavesIt(t *testing.T) {
	srv := newFakeServer(t)
	h := newHarness(t)
	h.stdin = testToken + "\n"
	code, stdout, stderr := h.run("configure", "--profile", "prod", "--server", srv.URL, "--with-token")
	if code != 0 {
		t.Fatalf("exit %d: %s", code, stderr)
	}
	if srv.meAuth != "Bearer "+testToken {
		t.Errorf("/me auth = %q", srv.meAuth)
	}
	if got := h.savedFile(t).Profiles["prod"]; got.Token != testToken || got.Server != srv.URL {
		t.Errorf("profile = %+v", got)
	}
	if !strings.Contains(stdout, "signed in as ada@example.com") {
		t.Errorf("stdout = %q", stdout)
	}
	assertNoToken(t, stdout, stderr)
}

func TestConfigureWithABadTokenSavesNothing(t *testing.T) {
	srv := newFakeServer(t)
	srv.meCode = 401
	h := newHarness(t)
	h.stdin = testToken + "\n"
	code, stdout, stderr := h.run("configure", "--profile", "prod", "--server", srv.URL, "--with-token")
	if code != 6 || stdout != "" {
		t.Errorf("exit %d stdout %q stderr %q", code, stdout, stderr)
	}
	if _, err := h.configStat(); err == nil {
		t.Error("a config file was written after a bad token")
	}
	assertNoToken(t, stdout, stderr)

	// An existing profile keeps what it had.
	h.seedFile(t, cli.ConfigFile{CurrentProfile: "prod", Profiles: map[string]cli.Profile{"prod": {Server: srv.URL, Token: "old-token", TokenID: 3}}})
	h.stdin = testToken + "\n"
	if code, _, _ := h.run("configure", "--profile", "prod", "--with-token"); code != 6 {
		t.Errorf("exit %d", code)
	}
	if got := h.savedFile(t).Profiles["prod"]; got.Token != "old-token" || got.TokenID != 3 {
		t.Errorf("profile = %+v", got)
	}
}

func TestConfigureWithTokenOnAnExistingProfileKeepsItsServer(t *testing.T) {
	srv := newFakeServer(t)
	h := newHarness(t)
	h.seedFile(t, cli.ConfigFile{CurrentProfile: "prod", Profiles: map[string]cli.Profile{"prod": {Server: srv.URL}}})
	h.stdin = testToken + "\n"
	if code, _, stderr := h.run("configure", "--profile", "prod", "--with-token"); code != 0 {
		t.Fatalf("exit %d: %s", code, stderr)
	}
	if got := h.savedFile(t).Profiles["prod"]; got.Server != srv.URL || got.Token != testToken {
		t.Errorf("profile = %+v", got)
	}
}

func TestConfigureNewServerDropsTheTokenOfTheOldOne(t *testing.T) {
	h := newHarness(t)
	h.seedFile(t, cli.ConfigFile{CurrentProfile: "prod", Profiles: map[string]cli.Profile{"prod": {Server: "https://old.example", Token: "old-token", TokenID: 3}}})
	if code, _, stderr := h.run("configure", "--profile", "prod", "--server", "https://new.example"); code != 0 {
		t.Fatalf("exit %d: %s", code, stderr)
	}
	if got := h.savedFile(t).Profiles["prod"]; got != (cli.Profile{Server: "https://new.example"}) {
		t.Errorf("profile = %+v: the old token must not travel to the new server", got)
	}
	// The same server keeps its token.
	if code, _, _ := h.run("configure", "--profile", "prod", "--server", "https://new.example/"); code != 0 {
		t.Fatal("second configure failed")
	}
}

func TestConfigureUseMakesTheProfileCurrentOnlyOnRequest(t *testing.T) {
	h := newHarness(t)
	h.run("configure", "--profile", "first", "--server", "https://one.example")
	h.run("configure", "--profile", "second", "--server", "https://two.example")
	if got := h.savedFile(t).CurrentProfile; got != "first" {
		t.Errorf("current = %q, want first", got)
	}
	if code, stdout, _ := h.run("configure", "--profile", "second", "--server", "https://two.example"); code != 0 || !strings.Contains(stdout, "--profile second") {
		t.Errorf("exit %d stdout %q: a profile that is not current needs --profile in the next step", code, stdout)
	}
	h.run("configure", "--profile", "second", "--server", "https://two.example", "--use")
	if got := h.savedFile(t).CurrentProfile; got != "second" {
		t.Errorf("current = %q, want second", got)
	}
}

func TestConfigureInteractiveBrowserSignIn(t *testing.T) {
	srv := newFakeServer(t)
	h := newHarness(t)
	h.interactive(srv.URL, "1")
	code, stdout, stderr := h.run("configure", "--profile", "prod")
	if code != 0 {
		t.Fatalf("exit %d: %s", code, stderr)
	}
	for _, want := range []string{"Server URL", "1) in the browser now", "2) paste a CLI token", "3) later", "ABCD2345"} {
		if !strings.Contains(stderr, want) {
			t.Errorf("stderr lacks %q: %q", want, stderr)
		}
	}
	if got := h.savedFile(t).Profiles["prod"]; got.Server != srv.URL || got.Token != testToken || got.TokenID != 41 {
		t.Errorf("profile = %+v", got)
	}
	if len(h.opened) != 1 {
		t.Errorf("opened %v", h.opened)
	}
	if !strings.Contains(stdout, "signed in as ada@example.com") {
		t.Errorf("stdout = %q", stdout)
	}
	assertNoToken(t, stdout, stderr)
}

func TestConfigureInteractiveShowsTheCurrentServerAsDefaultAndAsksAgainOnABadAnswer(t *testing.T) {
	srv := newFakeServer(t)
	h := newHarness(t)
	h.seedFile(t, cli.ConfigFile{CurrentProfile: "default", Profiles: map[string]cli.Profile{"default": {Server: srv.URL}}})
	// An empty answer keeps the URL; "9" and "x" are not choices; then "3" (later).
	h.interactive("", "9", "x", "3")
	code, _, stderr := h.run("configure")
	if code != 0 {
		t.Fatalf("exit %d: %s", code, stderr)
	}
	if !strings.Contains(stderr, "["+srv.URL+"]") {
		t.Errorf("the current server is not shown as the default: %q", stderr)
	}
	if got := h.savedFile(t).Profiles["default"]; got != (cli.Profile{Server: srv.URL}) {
		t.Errorf("profile = %+v", got)
	}

	// A URL the rules refuse is asked for again.
	h.interactive("http://yumdrake.example.com", srv.URL, "3")
	h.seedFile(t, cli.ConfigFile{})
	if code, _, stderr := h.run("configure", "--profile", "x"); code != 0 || !strings.Contains(stderr, "plain http") {
		t.Errorf("exit %d stderr %q", code, stderr)
	}
}

func TestConfigureInteractivePastedTokenIsVerifiedAndHiddenWhenPossible(t *testing.T) {
	srv := newFakeServer(t)
	h := newHarness(t)
	hidden, restored := 0, 0
	h.hideInput = func() (func(), error) { hidden++; return func() { restored++ }, nil }
	h.interactive(srv.URL, "2", testToken)
	code, stdout, stderr := h.run("configure", "--profile", "prod")
	if code != 0 {
		t.Fatalf("exit %d: %s", code, stderr)
	}
	if hidden != 1 || restored != 1 {
		t.Errorf("echo switched off %d times and restored %d times", hidden, restored)
	}
	if got := h.savedFile(t).Profiles["prod"]; got.Token != testToken || got.Server != srv.URL {
		t.Errorf("profile = %+v", got)
	}
	if strings.Contains(stderr, "visible") {
		t.Errorf("warned about a visible token although input was hidden: %q", stderr)
	}
	assertNoToken(t, stdout, stderr)
}

func TestConfigureInteractiveSaysSoWhenTheTokenCannotBeHidden(t *testing.T) {
	srv := newFakeServer(t)
	for name, hide := range map[string]func() (func(), error){
		"no support": nil,
		"fails":      func() (func(), error) { return nil, errors.New("no stty") },
	} {
		t.Run(name, func(t *testing.T) {
			h := newHarness(t)
			h.hideInput = hide
			h.interactive(srv.URL, "2", testToken)
			code, stdout, stderr := h.run("configure", "--profile", "prod")
			if code != 0 || !strings.Contains(stderr, "cannot hide") {
				t.Fatalf("exit %d stderr %q", code, stderr)
			}
			if h.savedFile(t).Profiles["prod"].Token != testToken {
				t.Error("token not saved")
			}
			assertNoToken(t, stdout, stderr)
		})
	}
}

func TestConfigureInteractiveBadPastedTokenIsNotSaved(t *testing.T) {
	srv := newFakeServer(t)
	srv.meCode = 401
	h := newHarness(t)
	h.interactive(srv.URL, "2", testToken)
	code, stdout, stderr := h.run("configure", "--profile", "prod")
	if code != 6 {
		t.Errorf("exit %d stderr %q", code, stderr)
	}
	if _, err := h.configStat(); err == nil {
		t.Error("a config file was written after a bad token")
	}
	assertNoToken(t, stdout, stderr)
}

func TestConfigureInteractiveLaterSavesTheURLOnly(t *testing.T) {
	h := newHarness(t)
	h.interactive("https://example.invalid", "3")
	code, stdout, stderr := h.run("configure", "--profile", "prod")
	if code != 0 {
		t.Fatalf("exit %d: %s", code, stderr)
	}
	if got := h.savedFile(t).Profiles["prod"]; got != (cli.Profile{Server: "https://example.invalid"}) {
		t.Errorf("profile = %+v", got)
	}
	if !strings.Contains(stdout, "yumdrake login") {
		t.Errorf("stdout = %q", stdout)
	}
}

func TestConfigureInteractiveAsksWhetherToMakeASecondProfileCurrent(t *testing.T) {
	h := newHarness(t)
	h.seedFile(t, cli.ConfigFile{CurrentProfile: "first", Profiles: map[string]cli.Profile{"first": {Server: "https://one.example"}}})

	h.interactive("https://two.example", "3", "n")
	if code, _, stderr := h.run("configure", "--profile", "second"); code != 0 || !strings.Contains(stderr, "current profile") {
		t.Fatalf("exit %d stderr %q", code, stderr)
	}
	if got := h.savedFile(t).CurrentProfile; got != "first" {
		t.Errorf("current = %q after answering no", got)
	}

	h.interactive("https://two.example", "3", "y")
	if code, _, stderr := h.run("configure", "--profile", "second"); code != 0 {
		t.Fatalf("exit %d: %s", code, stderr)
	}
	if got := h.savedFile(t).CurrentProfile; got != "second" {
		t.Errorf("current = %q after answering yes", got)
	}

	// The first profile of all becomes current without asking.
	h2 := newHarness(t)
	h2.interactive("https://one.example", "3")
	if code, _, stderr := h2.run("configure", "--profile", "first"); code != 0 || strings.Contains(stderr, "current profile") {
		t.Errorf("exit %d stderr %q", code, stderr)
	}
	if got := h2.savedFile(t).CurrentProfile; got != "first" {
		t.Errorf("current = %q", got)
	}
}

func TestConfigureInteractiveStopsOnInterruptWhileWaitingForAnAnswer(t *testing.T) {
	h := newHarness(t)
	reader, writer := io.Pipe()
	defer func() { _ = writer.Close() }()
	h.stdinTerminal, h.stdinReader = true, reader
	ctx, cancel := context.WithCancel(context.Background())
	time.AfterFunc(50*time.Millisecond, cancel)
	defer cancel()
	h.ctx = ctx
	code, _, stderr := h.run("configure", "--profile", "x")
	if code != 130 {
		t.Errorf("exit %d stderr %q, want 130", code, stderr)
	}
	if _, err := h.configStat(); err == nil {
		t.Error("a config file was written")
	}
}

func TestConfigureInteractiveEndOfInputIsAUsageError(t *testing.T) {
	h := newHarness(t)
	h.stdinTerminal, h.stdin = true, ""
	if code, _, stderr := h.run("configure", "--profile", "x"); code != 2 || !strings.Contains(stderr, "no answer") {
		t.Errorf("exit %d stderr %q", code, stderr)
	}
}

func TestConfigureListShowsProfilesWithoutTokens(t *testing.T) {
	h := newHarness(t)
	twoProfiles(t, h)
	h.seedFile(t, cli.ConfigFile{CurrentProfile: "dev", Profiles: map[string]cli.Profile{
		"prod":    {Server: "https://prod.example", Token: prodToken},
		"dev":     {Server: "https://dev.example", Token: devToken},
		"staging": {Server: "https://staging.example"},
	}})
	code, stdout, stderr := h.run("configure", "list")
	if code != 0 {
		t.Fatalf("exit %d: %s", code, stderr)
	}
	lines := strings.Split(strings.TrimSpace(stdout), "\n")
	if len(lines) != 4 {
		t.Fatalf("stdout = %q", stdout)
	}
	want := map[string][]string{
		"dev":     {"*", "https://dev.example", "yes"},
		"prod":    {"https://prod.example", "yes"},
		"staging": {"https://staging.example", "no"},
	}
	for _, line := range lines[1:] {
		fields := strings.Fields(line)
		name := fields[0]
		if name == "*" {
			name = fields[1]
		}
		for _, w := range want[name] {
			if !strings.Contains(line, w) {
				t.Errorf("line %q lacks %q", line, w)
			}
		}
		if name != "dev" && strings.Contains(line, "*") {
			t.Errorf("only the current profile has the marker: %q", line)
		}
	}
	for _, secret := range []string{prodToken, devToken} {
		if strings.Contains(stdout, secret) {
			t.Errorf("token in output: %q", stdout)
		}
	}

	code, stdout, _ = h.run("configure", "list", "-o", "json")
	var rows []map[string]any
	if err := json.Unmarshal([]byte(stdout), &rows); code != 0 || err != nil {
		t.Fatalf("exit %d, json error %v: %q", code, err, stdout)
	}
	if len(rows) != 3 || rows[0]["name"] != "dev" || rows[0]["current"] != true || rows[0]["signed_in"] != true ||
		rows[0]["server"] != "https://dev.example" || rows[2]["signed_in"] != false || rows[2]["current"] != false {
		t.Errorf("rows = %v", rows)
	}
	for _, secret := range []string{prodToken, devToken, "token"} {
		if strings.Contains(stdout, secret) {
			t.Errorf("token in JSON: %q", stdout)
		}
	}
}

func TestConfigureListWithNoProfiles(t *testing.T) {
	h := newHarness(t)
	code, stdout, _ := h.run("configure", "list")
	if code != 0 || !strings.Contains(stdout, "yumdrake configure") {
		t.Errorf("exit %d stdout %q", code, stdout)
	}
	if code, stdout, _ = h.run("configure", "list", "-o", "json"); code != 0 || strings.TrimSpace(stdout) != "[]" {
		t.Errorf("exit %d stdout %q, want []", code, stdout)
	}
}

func TestConfigureUse(t *testing.T) {
	h := newHarness(t)
	twoProfiles(t, h)
	if code, stdout, stderr := h.run("configure", "use", "prod"); code != 0 || !strings.Contains(stdout, "prod") {
		t.Fatalf("exit %d stdout %q stderr %q", code, stdout, stderr)
	}
	if got := h.savedFile(t).CurrentProfile; got != "prod" {
		t.Errorf("current = %q", got)
	}
	for name, args := range map[string][]string{
		"unknown": {"configure", "use", "nope"},
		"none":    {"configure", "use"},
		"two":     {"configure", "use", "dev", "prod"},
		"bad":     {"configure", "use", "Bad"},
	} {
		if code, _, stderr := h.run(args...); code != 2 || stderr == "" {
			t.Errorf("%s: exit %d stderr %q", name, code, stderr)
		}
	}
	if code, _, stderr := h.run("configure", "use", "nope"); !strings.Contains(stderr, "dev, prod") || code != 2 {
		t.Errorf("unknown profile does not list the others: %q", stderr)
	}
	if got := h.savedFile(t).CurrentProfile; got != "prod" {
		t.Errorf("a failed use changed current to %q", got)
	}
}

func TestConfigureRemoveAsksToConfirm(t *testing.T) {
	h := newHarness(t)
	prod, _ := twoProfiles(t, h)

	h.interactive("n")
	code, _, stderr := h.run("configure", "remove", "prod")
	if code != 1 || !strings.Contains(stderr, "Nothing was removed") || prod.revokeCalls != 0 {
		t.Errorf("declined: exit %d stderr %q revokes %d", code, stderr, prod.revokeCalls)
	}
	if _, ok := h.savedFile(t).Profiles["prod"]; !ok {
		t.Error("the profile was removed although the answer was no")
	}

	h.interactive("y")
	if code, stdout, stderr := h.run("configure", "remove", "prod"); code != 0 || !strings.Contains(stdout, "Removed") {
		t.Fatalf("exit %d stdout %q stderr %q", code, stdout, stderr)
	}
	if prod.revokeCalls != 1 || prod.revokeAuth != "Bearer "+prodToken {
		t.Errorf("revoke calls %d auth %q", prod.revokeCalls, prod.revokeAuth)
	}
	if _, ok := h.savedFile(t).Profiles["prod"]; ok {
		t.Error("the profile is still there")
	}
}

func TestConfigureRemoveWithoutATerminalNeedsYes(t *testing.T) {
	h := newHarness(t)
	prod, _ := twoProfiles(t, h)
	if code, _, stderr := h.run("configure", "remove", "prod"); code != 2 || !strings.Contains(stderr, "--yes") {
		t.Errorf("exit %d stderr %q", code, stderr)
	}
	if prod.revokeCalls != 0 || len(h.savedFile(t).Profiles) != 2 {
		t.Error("something was removed without confirmation")
	}
	if code, _, stderr := h.run("configure", "remove", "prod", "--yes"); code != 0 {
		t.Fatalf("exit %d: %s", code, stderr)
	}
	if prod.revokeCalls != 1 {
		t.Errorf("revoke calls %d", prod.revokeCalls)
	}
}

func TestConfigureRemoveOnlyWarnsWhenTheTokenCannotBeRevoked(t *testing.T) {
	h := newHarness(t)
	prod, _ := twoProfiles(t, h)
	prod.revokeCode = 500
	code, stdout, stderr := h.run("configure", "remove", "prod", "--yes")
	if code != 0 || !strings.Contains(stderr, "could not revoke") {
		t.Errorf("exit %d stdout %q stderr %q", code, stdout, stderr)
	}
	if _, ok := h.savedFile(t).Profiles["prod"]; ok {
		t.Error("the profile is still there")
	}
	assertNoToken(t, stdout, stderr)

	// An unreachable server is also only a warning.
	srv := newFakeServer(t)
	url := srv.URL
	srv.Close()
	h.seedFile(t, cli.ConfigFile{Profiles: map[string]cli.Profile{"gone": {Server: url, Token: testToken}}})
	if code, _, stderr := h.run("configure", "remove", "gone", "--yes"); code != 0 || !strings.Contains(stderr, "could not revoke") {
		t.Errorf("unreachable: exit %d stderr %q", code, stderr)
	}
}

func TestConfigureRemoveWithoutATokenDoesNotCallTheServer(t *testing.T) {
	srv := newFakeServer(t)
	h := newHarness(t)
	h.seedFile(t, cli.ConfigFile{Profiles: map[string]cli.Profile{"a": {Server: srv.URL}}})
	h.environ["YUMDRAKE_TOKEN"] = testToken // the environment's token is not the profile's
	if code, _, stderr := h.run("configure", "remove", "a", "--yes"); code != 0 {
		t.Fatalf("exit %d: %s", code, stderr)
	}
	if srv.revokeCalls != 0 {
		t.Errorf("revoke calls %d", srv.revokeCalls)
	}
}

func TestConfigureRemoveReassignsTheCurrentProfile(t *testing.T) {
	cases := []struct {
		name     string
		profiles []string
		current  string
		remove   string
		want     string
	}{
		{"default wins", []string{"default", "alpha", "zeta"}, "zeta", "zeta", "default"},
		{"alphabetical first without default", []string{"mid", "alpha", "zeta"}, "mid", "mid", "alpha"},
		{"last one leaves none", []string{"only"}, "only", "only", ""},
		{"removing another keeps current", []string{"default", "alpha"}, "alpha", "default", "alpha"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			h := newHarness(t)
			file := cli.ConfigFile{CurrentProfile: tc.current, Profiles: map[string]cli.Profile{}}
			for _, name := range tc.profiles {
				file.Profiles[name] = cli.Profile{Server: "https://" + name + ".example"}
			}
			h.seedFile(t, file)
			if code, _, stderr := h.run("configure", "remove", tc.remove, "--yes"); code != 0 {
				t.Fatalf("exit %d: %s", code, stderr)
			}
			if got := h.savedFile(t).CurrentProfile; got != tc.want {
				t.Errorf("current = %q, want %q", got, tc.want)
			}
		})
	}
}

func TestConfigureRemoveUnknownProfile(t *testing.T) {
	h := newHarness(t)
	twoProfiles(t, h)
	code, _, stderr := h.run("configure", "remove", "nope", "--yes")
	if code != 2 || !strings.Contains(stderr, "dev, prod") {
		t.Errorf("exit %d stderr %q", code, stderr)
	}
}

func TestConfigureHelpAndUsage(t *testing.T) {
	h := newHarness(t)
	for _, args := range [][]string{{"configure", "-h"}, {"configure", "list", "-h"}, {"configure", "use", "-h"}, {"configure", "remove", "-h"}} {
		code, stdout, _ := h.run(args...)
		if code != 0 || !strings.Contains(stdout, "usage: yumdrake configure") {
			t.Errorf("%v: exit %d stdout %q", args, code, stdout)
		}
	}
	code, stdout, _ := h.run("-h")
	if code != 0 {
		t.Fatal(code)
	}
	for _, want := range []string{"configure", "--profile", "YUMDRAKE_PROFILE"} {
		if !strings.Contains(stdout, want) {
			t.Errorf("usage text lacks %q", want)
		}
	}
}
