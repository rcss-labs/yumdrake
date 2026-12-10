// Package cli holds what the yumdrake command line tool shares between
// commands: the configuration file, the API client and output helpers.
package cli

import (
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"runtime"
	"sort"
)

// ConfigVersion is the version of the config file this CLI writes.
const ConfigVersion = 2

// DefaultProfile is the profile used when nothing names another, and the name
// the old single-server file is read as.
const DefaultProfile = "default"

// maxProfileNameLength is the longest profile name.
const maxProfileNameLength = 32

// Profile is one Yumdrake server and how this machine signs in to it.
type Profile struct {
	Server string `json:"server,omitempty"`
	Token  string `json:"token,omitempty"`
	// TokenID is the server's id of Token, known when `yumdrake login` made it.
	// It lets logout revoke exactly this token.
	TokenID int64 `json:"token_id,omitempty"`
	// InsecureHTTP allows plain http:// to a non-local host for this profile.
	InsecureHTTP bool `json:"insecure_http,omitempty"`
}

// ConfigFile is the content of the config file: named profiles and which one
// is used when none is named.
type ConfigFile struct {
	Version        int                `json:"version"`
	CurrentProfile string             `json:"current_profile,omitempty"`
	Profiles       map[string]Profile `json:"profiles"`
}

// ProfileNames lists the profiles in alphabetical order.
func (f ConfigFile) ProfileNames() []string {
	names := make([]string, 0, len(f.Profiles))
	for name := range f.Profiles {
		names = append(names, name)
	}
	sort.Strings(names)
	return names
}

// Config is what one command uses: the selected profile with the environment
// and flags applied on top.
type Config struct {
	// Profile is the name of the selected profile.
	Profile string
	Server  string
	Token   string
	TokenID int64
	// TokenFromEnv is set when Token came from YUMDRAKE_TOKEN, not the file.
	TokenFromEnv bool
	// InsecureHTTP allows plain http:// to a non-local host.
	InsecureHTTP bool
}

// WithServer returns the config with server replaced by the --server flag
// value, when one was given.
func (c Config) WithServer(flagValue string) Config {
	if flagValue != "" {
		c.Server = flagValue
	}
	return c
}

// ValidateProfileName checks the naming rule: lowercase letters, digits, "-"
// and "_", starting with a letter or digit, at most 32 characters.
func ValidateProfileName(name string) error {
	valid := name != "" && len(name) <= maxProfileNameLength
	for i := 0; valid && i < len(name); i++ {
		c := name[i]
		isAlnum := (c >= 'a' && c <= 'z') || (c >= '0' && c <= '9')
		valid = isAlnum || (i > 0 && (c == '-' || c == '_'))
	}
	if !valid {
		return &ExitError{Code: ExitUsage, Message: fmt.Sprintf(
			"%q is not a valid profile name: use lowercase letters, digits, - and _, starting with a letter or digit, at most %d characters", name, maxProfileNameLength)}
	}
	return nil
}

// SelectProfile picks the profile to use: flagValue (--profile), else
// YUMDRAKE_PROFILE, else the file's current profile, else "default".
// explicit is true when the person named it (flag or environment), as opposed
// to it being a fallback that may not exist yet.
func SelectProfile(file ConfigFile, getenv func(string) string, flagValue string) (name string, explicit bool, err error) {
	switch {
	case flagValue != "":
		name, explicit = flagValue, true
	case getenv("YUMDRAKE_PROFILE") != "":
		name, explicit = getenv("YUMDRAKE_PROFILE"), true
	case file.CurrentProfile != "":
		name = file.CurrentProfile
	default:
		name = DefaultProfile
	}
	if err := ValidateProfileName(name); err != nil {
		return "", false, err
	}
	return name, explicit, nil
}

// ResolveConfig makes the Config of profile name: YUMDRAKE_SERVER and
// YUMDRAKE_TOKEN win over the profile. A profile that does not exist resolves
// as an empty one. The --server flag is applied by the caller with WithServer.
func ResolveConfig(file ConfigFile, name string, getenv func(string) string) Config {
	p := file.Profiles[name]
	cfg := Config{Profile: name, Server: p.Server, Token: p.Token, TokenID: p.TokenID, InsecureHTTP: p.InsecureHTTP}
	if v := getenv("YUMDRAKE_SERVER"); v != "" {
		cfg.Server = v
	}
	if v := getenv("YUMDRAKE_TOKEN"); v != "" {
		cfg.Token, cfg.TokenID, cfg.TokenFromEnv = v, 0, true
	}
	cfg.InsecureHTTP = cfg.InsecureHTTP || getenv("YUMDRAKE_INSECURE_HTTP") == "1"
	return cfg
}

// DefaultConfigPath is $XDG_CONFIG_HOME/yumdrake/config.json, else
// ~/.config/yumdrake/config.json.
func DefaultConfigPath(getenv func(string) string) (string, error) {
	if dir := getenv("XDG_CONFIG_HOME"); dir != "" {
		return filepath.Join(dir, "yumdrake", "config.json"), nil
	}
	home, err := os.UserHomeDir()
	if err != nil {
		return "", &ExitError{Code: ExitUsage, Message: "cannot find the home directory; set XDG_CONFIG_HOME"}
	}
	return filepath.Join(home, ".config", "yumdrake", "config.json"), nil
}

// ReadConfigFile reads the file at path (the default path when empty). A
// missing file is an empty config. The old single-server file (server, token
// and token_id at the top level) is returned as one profile named "default";
// it becomes a version 2 file the next time WriteConfigFile saves it. A file
// with a version this CLI does not know is refused, and so is one that other
// users can read, since it holds tokens.
func ReadConfigFile(path string) (ConfigFile, error) {
	file := ConfigFile{Version: ConfigVersion, Profiles: map[string]Profile{}}
	info, err := os.Stat(path)
	switch {
	case errors.Is(err, fs.ErrNotExist):
		return file, nil
	case err != nil:
		return ConfigFile{}, &ExitError{Code: ExitUsage, Message: fmt.Sprintf("cannot read the config file %s: %v", path, errors.Unwrap(err))}
	}
	if runtime.GOOS != "windows" && info.Mode().Perm()&0o077 != 0 {
		return ConfigFile{}, &ExitError{Code: ExitUsage, Message: fmt.Sprintf(
			"the config file %s can be read by other users and holds your token; run: chmod 600 %s", path, path)}
	}
	data, err := os.ReadFile(path) //nolint:gosec // the user's own config path
	if err != nil {
		return ConfigFile{}, &ExitError{Code: ExitUsage, Message: fmt.Sprintf("cannot read the config file %s", path)}
	}
	// The old file's fields sit beside the new ones so one decode reads both.
	var raw struct {
		ConfigFile
		Profile
	}
	if err := json.Unmarshal(data, &raw); err != nil {
		// The decoder's message can quote file content, which holds tokens.
		return ConfigFile{}, &ExitError{Code: ExitUsage, Message: fmt.Sprintf("the config file %s is not valid JSON", path)}
	}
	switch raw.Version {
	case 0:
		if raw.Profile != (Profile{}) {
			file.Profiles[DefaultProfile] = raw.Profile
			file.CurrentProfile = DefaultProfile
		}
	case ConfigVersion:
		file.CurrentProfile = raw.CurrentProfile
		for name, p := range raw.Profiles {
			file.Profiles[name] = p
		}
	default:
		return ConfigFile{}, &ExitError{Code: ExitUsage, Message: fmt.Sprintf(
			"the config file %s has version %d, which this yumdrake does not understand (it knows version %d); update yumdrake", path, raw.Version, ConfigVersion)}
	}
	return file, nil
}

// WriteConfigFile writes the file to path as version 2 with mode 0600,
// creating the directory with mode 0700. The write goes through a temporary file so a crash never
// leaves half a file.
func WriteConfigFile(path string, file ConfigFile) error {
	dir := filepath.Dir(path)
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return &ExitError{Code: ExitUsage, Message: fmt.Sprintf("cannot create %s: %v", dir, errors.Unwrap(err))}
	}
	// A directory made earlier with looser modes holds the token file: tighten
	// it when we own it (chmod fails otherwise, and then we leave it alone).
	if info, err := os.Stat(dir); err == nil && info.Mode().Perm()&0o077 != 0 {
		_ = os.Chmod(dir, 0o700) //nolint:gosec // a directory needs the execute bit
	}
	file.Version = ConfigVersion
	if file.Profiles == nil {
		file.Profiles = map[string]Profile{}
	}
	data, err := json.MarshalIndent(file, "", "  ")
	if err != nil {
		return err
	}
	tmp, err := os.CreateTemp(dir, ".config-*")
	if err != nil {
		return &ExitError{Code: ExitUsage, Message: fmt.Sprintf("cannot write in %s", dir)}
	}
	defer func() { _ = os.Remove(tmp.Name()) }()
	if err := tmp.Chmod(0o600); err != nil {
		_ = tmp.Close()
		return err
	}
	if _, err := tmp.Write(append(data, '\n')); err != nil {
		_ = tmp.Close()
		return err
	}
	if err := tmp.Close(); err != nil {
		return err
	}
	if err := os.Rename(tmp.Name(), path); err != nil {
		return &ExitError{Code: ExitUsage, Message: fmt.Sprintf("cannot write %s", path)}
	}
	return nil
}
