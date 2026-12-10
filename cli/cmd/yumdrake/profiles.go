package main

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"os"
	"os/exec"
	"strings"

	"github.com/rcss-labs/yumdrake/cli/internal/cli"
)

// profileState is the config file and the profile a command works on.
type profileState struct {
	path string
	file cli.ConfigFile
	name string
	// exists is false when the profile is not in the file yet.
	exists bool
	// cfg is the profile with the environment, --server and --insecure-http
	// applied: what a request uses.
	cfg cli.Config
}

// loadProfile reads the config file and picks the profile: --profile (after or
// before the command word), YUMDRAKE_PROFILE, the file's current profile, then
// "default". A profile that was named but does not exist is a usage error,
// unless create is set (login and configure make it). Without a named profile
// a missing one is only a problem when nothing else says which server to use,
// so a pipeline with YUMDRAKE_SERVER and no file keeps working.
func (e env) loadProfile(f *commandFlags, serverFlag string, create bool) (*profileState, error) {
	path, err := e.configPath()
	if err != nil {
		return nil, err
	}
	file, err := cli.ReadConfigFile(path)
	if err != nil {
		return nil, err
	}
	requested := e.Profile
	if f.profile != "" {
		requested = f.profile
	}
	name, explicit, err := cli.SelectProfile(file, e.Getenv, requested)
	if err != nil {
		return nil, err
	}
	_, exists := file.Profiles[name]
	if !exists && explicit && !create {
		return nil, unknownProfileError(name, file)
	}
	cfg := cli.ResolveConfig(file, name, e.Getenv)
	cfg.InsecureHTTP = cfg.InsecureHTTP || f.insecure
	cfg = cfg.WithServer(serverFlag)
	if !exists && !create && cfg.Server == "" && len(file.Profiles) > 0 {
		return nil, unknownProfileError(name, file)
	}
	return &profileState{path: path, file: file, name: name, exists: exists, cfg: cfg}, nil
}

// unknownProfileError is the usage error for a profile that is not in the file.
func unknownProfileError(name string, file cli.ConfigFile) error {
	if len(file.Profiles) == 0 {
		return usageError("there is no profile %q; run yumdrake configure --profile %s to create it", name, name)
	}
	return usageError("there is no profile %q; the profiles are: %s (choose one with --profile NAME, or add one with yumdrake configure)", name, strings.Join(file.ProfileNames(), ", "))
}

// save stores profile under the selected name and writes the file. The first
// profile becomes the current one.
func (s *profileState) save(profile cli.Profile) error {
	if s.file.Profiles == nil {
		s.file.Profiles = map[string]cli.Profile{}
	}
	s.file.Profiles[s.name] = profile
	s.exists = true
	if _, ok := s.file.Profiles[s.file.CurrentProfile]; !ok {
		s.file.CurrentProfile = s.name
	}
	return cli.WriteConfigFile(s.path, s.file)
}

// revokeToken has the server revoke cfg's token. A 401 counts as done: the
// server no longer honours the token, so there is nothing to revoke. A token
// revokes itself through the logout route, so this also works for a token
// pasted in, whose id the CLI does not know.
func revokeToken(ctx context.Context, cfg cli.Config) error {
	client, err := cli.NewClient(cfg)
	if err != nil {
		return err
	}
	err = client.Do(ctx, http.MethodPost, "/api/v1/auth/logout", nil, nil)
	var apiErr *cli.ExitError
	if err != nil && errors.As(err, &apiErr) && apiErr.Status == http.StatusUnauthorized {
		return nil
	}
	return err
}

// hideInput turns terminal echo off with stty, which the standard library has
// no portable call for. It fails where there is no stty (Windows), and the
// caller then reads the line with echo on and says so.
func hideInput() (restore func(), err error) {
	saved, err := stty("-g")
	if err != nil {
		return nil, err
	}
	if _, err := stty("-echo"); err != nil {
		return nil, err
	}
	return func() { _, _ = stty(strings.TrimSpace(saved)) }, nil
}

func stty(args ...string) (string, error) {
	cmd := exec.Command("stty", args...) //nolint:gosec // fixed program; the arguments are stty's own flags or the state it printed
	cmd.Stdin = os.Stdin
	out, err := cmd.Output()
	if err != nil {
		return "", fmt.Errorf("stty: %w", err)
	}
	return string(out), nil
}
