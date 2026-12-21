package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"os/exec"
	"runtime"
	"time"

	"github.com/rcss-labs/yumdrake/cli/internal/cli"
)

// env is everything a command takes from the machine it runs on. Tests replace
// the parts that would touch the network, the terminal or the clock.
type env struct {
	Getenv           func(string) string
	Stdin            io.Reader
	StdoutIsTerminal bool
	// StdinIsTerminal is true when a person can answer a question.
	StdinIsTerminal bool
	// ConfigPath is the config file; empty means the default location.
	ConfigPath  string
	OpenBrowser func(url string) error
	// Wait sleeps for d or until ctx ends.
	Wait func(ctx context.Context, d time.Duration) error
	Now  func() time.Time
	// Ctx ends the command early; nil means the background context.
	Ctx context.Context
	// Profile is the global --profile given before the command word.
	Profile string
	// HideInput stops the terminal from echoing what is typed and returns what
	// puts it back. Nil, or an error, means the terminal cannot be asked to.
	HideInput func() (restore func(), err error)
	// TempRoot is where investigate puts its folder; empty means the system's temp folder.
	TempRoot string
	// LookPath finds a program on PATH.
	LookPath func(name string) (path string, err error)
	// RunClaude runs Claude Code with the prompt in the current directory, wired
	// to the terminal, and returns its exit code.
	RunClaude func(ctx context.Context, path, prompt string, stdin io.Reader, stdout, stderr io.Writer) (int, error)
}

func defaultEnv(stdout io.Writer) env {
	return env{
		Getenv:           os.Getenv,
		Stdin:            os.Stdin,
		StdoutIsTerminal: cli.IsTerminal(stdout),
		StdinIsTerminal:  cli.IsTerminal(os.Stdin),
		OpenBrowser:      openBrowser,
		HideInput:        hideInput,
		Wait:             sleepContext,
		Now:              time.Now,
		LookPath:         exec.LookPath,
		RunClaude:        runClaude,
	}
}

// runClaude starts Claude Code with the prompt as its first message, in the
// current directory so the person's repository is in reach.
func runClaude(ctx context.Context, path, prompt string, stdin io.Reader, stdout, stderr io.Writer) (int, error) {
	cmd := exec.CommandContext(ctx, path, prompt) //nolint:gosec // path comes from LookPath("claude"); the prompt is one argument, not a shell line
	cmd.Stdin, cmd.Stdout, cmd.Stderr = stdin, stdout, stderr
	err := cmd.Run()
	var exit *exec.ExitError
	if errors.As(err, &exit) {
		return exit.ExitCode(), nil
	}
	return 0, err
}

func sleepContext(ctx context.Context, d time.Duration) error {
	timer := time.NewTimer(d)
	defer timer.Stop()
	select {
	case <-timer.C:
		return nil
	case <-ctx.Done():
		return ctx.Err()
	}
}

// openBrowser starts the system's URL opener and does not wait for it.
func openBrowser(url string) error {
	var cmd *exec.Cmd
	switch runtime.GOOS {
	case "darwin":
		cmd = exec.Command("open", url) //nolint:gosec // url is checked to be http(s) by the caller
	case "windows":
		cmd = exec.Command("rundll32", "url.dll,FileProtocolHandler", url) //nolint:gosec // url is checked to be http(s) by the caller
	default:
		cmd = exec.Command("xdg-open", url) //nolint:gosec // url is checked to be http(s) by the caller
	}
	if err := cmd.Start(); err != nil {
		return err
	}
	go func() { _ = cmd.Wait() }()
	return nil
}

func (e env) configPath() (string, error) {
	if e.ConfigPath != "" {
		return e.ConfigPath, nil
	}
	return cli.DefaultConfigPath(e.Getenv)
}

// loadConfig is the configuration of the selected profile for a command that
// talks to the server: the environment and then serverFlag (--server) win over
// the profile.
func (e env) loadConfig(f *commandFlags, serverFlag string) (cli.Config, error) {
	state, err := e.loadProfile(f, serverFlag, false)
	if err != nil {
		return cli.Config{}, err
	}
	return state.cfg, nil
}

// signedInClient is a client for the commands that need a token.
func signedInClient(cfg cli.Config) (*cli.Client, error) {
	// The server is checked first: with no profile there is nothing to sign in to.
	client, err := cli.NewClient(cfg)
	if err != nil {
		return nil, err
	}
	if cfg.Token == "" {
		return nil, cli.NotSignedIn()
	}
	return client, nil
}

// commandFlags makes a flag set for one command: -h prints help (with its
// example) and -o/--output chooses the format.
type commandFlags struct {
	*flag.FlagSet
	output string
	help   string
	// insecure is --insecure-http: allow plain http:// to a remote host.
	insecure bool
	// profile is --profile NAME given after the command word; it wins over one
	// given before it.
	profile string
}

func newCommandFlags(name, help string, withOutput bool) *commandFlags {
	c := &commandFlags{FlagSet: flag.NewFlagSet(name, flag.ContinueOnError), help: help}
	c.SetOutput(io.Discard)
	c.BoolVar(&c.insecure, "insecure-http", false, "allow plain http:// to a remote server")
	c.StringVar(&c.profile, "profile", "", "the profile to use")
	if withOutput {
		c.StringVar(&c.output, "o", "text", "output format: text or json")
		c.StringVar(&c.output, "output", "text", "output format: text or json")
	}
	return c
}

// parse returns done=true when the command should return code now (help shown
// or a usage error printed).
func (c *commandFlags) parse(args []string, stdout, stderr io.Writer) (code int, done bool) {
	if err := c.Parse(args); err != nil {
		if errors.Is(err, flag.ErrHelp) {
			_, _ = fmt.Fprint(stdout, c.help)
			return exitOK, true
		}
		_, _ = fmt.Fprintf(stderr, "yumdrake: %v\n\n%s", err, c.help)
		return exitUsage, true
	}
	return 0, false
}

// context is the command's context: the caller's, or the background one.
func (e env) context() context.Context {
	if e.Ctx != nil {
		return e.Ctx
	}
	return context.Background()
}

// fail prints err for a person and returns its exit code. A cancelled command
// says "Stopped".
func fail(stderr io.Writer, err error) int {
	return failWith(stderr, err, "Stopped")
}

// failSignIn is fail for the login command, whose cancel message is its own.
func failSignIn(stderr io.Writer, err error) int {
	return failWith(stderr, err, "Sign-in cancelled")
}

func failWith(stderr io.Writer, err error, cancelled string) int {
	if errors.Is(err, context.Canceled) {
		_, _ = fmt.Fprintln(stderr, cancelled)
		return exitInterrupted
	}
	_, _ = fmt.Fprintf(stderr, "yumdrake: %s\n", err)
	return cli.ExitCodeFor(err)
}
