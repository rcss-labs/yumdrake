package main

import (
	"bufio"
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"os/signal"
	"strings"
	"syscall"

	"github.com/rcss-labs/yumdrake/cli/internal/cli"
)

const configureHelp = `usage: yumdrake configure [--profile NAME] [--server URL] [--with-token] [--use]
       yumdrake configure list [-o json]
       yumdrake configure use NAME
       yumdrake configure remove NAME [--yes]

A profile is one Yumdrake server with its own sign-in. Profiles live in the
config file (mode 0600), so you can work with several servers and switch
between them. The profile a command uses is, in order: --profile NAME, the
environment variable YUMDRAKE_PROFILE, the current profile, else "default".
The old single-server config file is read as the profile "default".

configure sets a profile up (creating it when it does not exist). In a terminal
it asks for the server URL (the current one is the default), checks it, and asks
how to sign in: 1) in the browser now, 2) paste a CLI token, 3) later (only the
URL is saved). A pasted token is checked with the server before it is saved; it
is read without echo where the terminal allows, else it is shown as you type and
you are told so. When there is more than one profile it asks whether this one
becomes the current profile; the first profile always does.

With --server (or --with-token, or --use) it asks nothing:

  --profile NAME  the profile to set up (default: the one a command would use)
  --server URL    the Yumdrake server; without it the profile's own is kept
  --with-token    read a token from standard input (never from an argument),
                  check it with the server, and save it
  --use           make this profile the current one
  --insecure-http allow plain http:// to a host other than localhost; this is
                  saved in the profile (the token would be sent unencrypted)

If the server changes, the token saved for the old one is dropped, so it is never
sent to the new one. Without --with-token only the URL is saved; run
yumdrake login to sign in.

  list            show the profiles: the current one is marked, with its server
                  and whether you are signed in (never the token); -o json for
                  scripts
  use NAME        make NAME the current profile
  remove NAME     revoke the profile's token on the server (a failure is only
                  a warning) and delete the profile; it asks first unless you
                  pass --yes, which is required without a terminal. If it was
                  the current profile, "default" becomes current if it exists,
                  else the first profile by name

Examples:
  yumdrake configure
  echo "$TOKEN" | yumdrake configure --profile prod --server https://yumdrake.example.com --with-token --use
  yumdrake --profile prod runs list
`

// signInChoices are the answers to "how do you want to sign in".
const (
	signInBrowser = "1"
	signInPaste   = "2"
	signInLater   = "3"
)

func configureCmd(args []string, stdout, stderr io.Writer, e env) int {
	if len(args) > 0 {
		switch args[0] {
		case "list":
			return configureList(args[1:], stdout, stderr, e)
		case "use":
			return configureUse(args[1:], stdout, stderr, e)
		case "remove":
			return configureRemove(args[1:], stdout, stderr, e)
		}
	}
	return configure(args, stdout, stderr, e)
}

func configure(args []string, stdout, stderr io.Writer, e env) int {
	flags := newCommandFlags("configure", configureHelp, false)
	var server string
	var withToken, use bool
	flags.StringVar(&server, "server", "", "")
	flags.BoolVar(&withToken, "with-token", false, "")
	flags.BoolVar(&use, "use", false, "")
	if code, done := flags.parse(args, stdout, stderr); done {
		return code
	}
	if flags.NArg() != 0 {
		_, _ = fmt.Fprintf(stderr, "yumdrake: configure takes no arguments, only list, use and remove are words\n\n%s", configureHelp)
		return exitUsage
	}
	state, err := e.loadProfile(flags, "", true)
	if err != nil {
		return failSignIn(stderr, err)
	}
	asksNothing := server != "" || withToken || use
	if !asksNothing && !e.StdinIsTerminal {
		return failSignIn(stderr, usageError("there is no terminal to ask on: pass the answers as flags, for example: yumdrake configure --profile %s --server URL [--with-token] [--use]", state.name))
	}
	ctx, stop := signal.NotifyContext(e.context(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	c := &configurer{e: e, stdout: stdout, stderr: stderr, state: state, previous: state.file.Profiles[state.name]}
	c.insecure = flags.insecure || c.previous.InsecureHTTP
	var runErr error
	if asksNothing {
		runErr = c.fromFlags(ctx, server, withToken, use)
	} else {
		runErr = c.fromQuestions(ctx)
	}
	if runErr != nil {
		return failSignIn(stderr, runErr)
	}
	return exitOK
}

// configurer sets one profile up.
type configurer struct {
	e              env
	stdout, stderr io.Writer
	state          *profileState
	previous       cli.Profile
	// insecure is what the profile will say about plain http://.
	insecure bool
}

// checkServer applies the client's rules for a server address; the
// environment's YUMDRAKE_INSECURE_HTTP=1 allows plain http:// here as it does
// for every command, but is not saved in the profile.
func (c *configurer) checkServer(server string) (string, error) {
	return cli.CheckServer(server, c.insecure || c.e.Getenv("YUMDRAKE_INSECURE_HTTP") == "1")
}

// profileFor is the profile with server set. A token belongs to one server, so
// it is dropped when the server changes.
func (c *configurer) profileFor(server string) cli.Profile {
	profile := c.previous
	profile.InsecureHTTP = c.insecure
	if !strings.EqualFold(profile.Server, server) {
		if profile.Token != "" {
			_, _ = fmt.Fprintf(c.stderr, "The token saved for %s was removed: it belongs to the old server (it was not revoked there).\n", profile.Server)
		}
		profile.Token, profile.TokenID = "", 0
	}
	profile.Server = server
	return profile
}

func (c *configurer) clientConfig(profile cli.Profile) cli.Config {
	return cli.Config{Profile: c.state.name, Server: profile.Server, Token: profile.Token, TokenID: profile.TokenID,
		InsecureHTTP: c.insecure || c.e.Getenv("YUMDRAKE_INSECURE_HTTP") == "1"}
}

func (c *configurer) fromFlags(ctx context.Context, serverFlag string, withToken, use bool) error {
	server := serverFlag
	if server == "" {
		server = c.previous.Server
	}
	if server == "" {
		return usageError("the profile %q has no server yet: pass --server URL", c.state.name)
	}
	server, err := c.checkServer(server)
	if err != nil {
		return err
	}
	profile := c.profileFor(server)
	var email string
	if withToken {
		token, err := readToken(c.e.Stdin)
		if err != nil {
			return err
		}
		if email, err = c.verifiedToken(ctx, &profile, token); err != nil {
			return err
		}
	}
	if use {
		c.state.file.CurrentProfile = c.state.name
	}
	if err := c.state.save(profile); err != nil {
		return err
	}
	c.report(profile, email)
	return nil
}

// verifiedToken checks token with the server and stores it in profile; a token
// the server refuses is an error and nothing is saved.
func (c *configurer) verifiedToken(ctx context.Context, profile *cli.Profile, token string) (email string, err error) {
	profile.Token, profile.TokenID = token, 0
	me, err := fetchMe(ctx, c.clientConfig(*profile))
	if err != nil {
		return "", err
	}
	return me.Email, nil
}

func (c *configurer) fromQuestions(ctx context.Context) error {
	ask := &prompter{ctx: ctx, in: bufio.NewReader(io.LimitReader(c.e.Stdin, 1<<16)), out: c.stderr}
	var server string
	for server == "" {
		answer, err := ask.line(c.serverQuestion())
		if err != nil {
			return err
		}
		if answer == "" {
			answer = c.previous.Server
		}
		if answer == "" {
			_, _ = fmt.Fprintln(c.stderr, "A server URL is needed.")
			continue
		}
		checked, err := c.checkServer(answer)
		if err != nil {
			_, _ = fmt.Fprintf(c.stderr, "yumdrake: %s\n", err)
			continue
		}
		server = checked
	}
	profile := c.profileFor(server)
	choice, err := c.askSignInChoice(ask)
	if err != nil {
		return err
	}
	var email string
	switch choice {
	case signInBrowser:
		client, err := cli.NewClient(c.clientConfig(profile))
		if err != nil {
			return err
		}
		token, tokenID, err := deviceSignIn(ctx, client, c.stderr, c.e, false)
		if err != nil {
			return err
		}
		profile.Token, profile.TokenID = token, tokenID
		// Saved before anything else can fail: the server issued this token once.
		if err := c.state.save(profile); err != nil {
			return err
		}
		me, err := fetchMe(ctx, c.clientConfig(profile))
		if err != nil {
			return err
		}
		email = me.Email
	case signInPaste:
		token, err := c.askToken(ask)
		if err != nil {
			return err
		}
		if email, err = c.verifiedToken(ctx, &profile, token); err != nil {
			return err
		}
		if err := c.state.save(profile); err != nil {
			return err
		}
	default:
		if err := c.state.save(profile); err != nil {
			return err
		}
	}
	if err := c.askToMakeCurrent(ask); err != nil {
		return err
	}
	c.report(profile, email)
	return nil
}

func (c *configurer) serverQuestion() string {
	if c.previous.Server != "" {
		return fmt.Sprintf("Server URL [%s]: ", c.previous.Server)
	}
	return "Server URL: "
}

func (c *configurer) askSignInChoice(ask *prompter) (string, error) {
	_, _ = fmt.Fprint(c.stderr, "How do you want to sign in?\n  1) in the browser now\n  2) paste a CLI token\n  3) later\n")
	for {
		answer, err := ask.line("Choice [1]: ")
		if err != nil {
			return "", err
		}
		switch answer {
		case "", signInBrowser:
			return signInBrowser, nil
		case signInPaste, signInLater:
			return answer, nil
		}
		_, _ = fmt.Fprintln(c.stderr, "Answer 1, 2 or 3.")
	}
}

// askToken reads a pasted token, without echo when the terminal allows it.
func (c *configurer) askToken(ask *prompter) (string, error) {
	var restore func()
	if c.e.HideInput != nil {
		var err error
		if restore, err = c.e.HideInput(); err != nil {
			restore = nil
		}
	}
	if restore == nil {
		_, _ = fmt.Fprintln(c.stderr, "Note: this terminal cannot hide what you type, so the token will be visible. Clear the screen afterwards.")
	} else {
		defer restore()
	}
	for {
		answer, err := ask.line("CLI token: ")
		if restore != nil {
			// The Enter key was not echoed.
			_, _ = fmt.Fprintln(c.stderr)
		}
		if err != nil {
			return "", err
		}
		if answer != "" {
			return answer, nil
		}
		_, _ = fmt.Fprintln(c.stderr, "No token was entered.")
	}
}

// askToMakeCurrent asks whether this profile becomes the current one when
// there are other profiles and it is not current already.
func (c *configurer) askToMakeCurrent(ask *prompter) error {
	file := c.state.file
	if len(file.Profiles) < 2 || file.CurrentProfile == c.state.name {
		return nil
	}
	answer, err := ask.line(fmt.Sprintf("Make %s the current profile? [y/N]: ", c.state.name))
	if err != nil {
		return err
	}
	if answer = strings.ToLower(answer); answer != "y" && answer != "yes" {
		return nil
	}
	c.state.file.CurrentProfile = c.state.name
	return cli.WriteConfigFile(c.state.path, c.state.file)
}

// report prints the one line that ends configure: what was saved and what to
// run next.
func (c *configurer) report(profile cli.Profile, email string) {
	name := c.state.name
	flag := ""
	if c.state.file.CurrentProfile != name {
		flag = " --profile " + name
	}
	switch {
	case email != "":
		_, _ = fmt.Fprintf(c.stdout, "Saved profile %s (%s), signed in as %s. Next: yumdrake jobs list%s\n", name, profile.Server, email, flag)
	case profile.Token != "":
		_, _ = fmt.Fprintf(c.stdout, "Saved profile %s (%s), still signed in. Next: yumdrake whoami%s\n", name, profile.Server, flag)
	default:
		_, _ = fmt.Fprintf(c.stdout, "Saved profile %s (%s), not signed in. Next: yumdrake login%s\n", name, profile.Server, flag)
	}
}

// prompter asks questions on out and reads the answers from in. A read waits in
// its own goroutine so an interrupt ends the question at once.
type prompter struct {
	ctx context.Context
	in  *bufio.Reader
	out io.Writer
}

// line prints question and returns the answer without its line ending.
func (p *prompter) line(question string) (string, error) {
	_, _ = fmt.Fprint(p.out, question)
	type answer struct {
		text string
		err  error
	}
	done := make(chan answer, 1)
	go func() {
		text, err := p.in.ReadString('\n')
		done <- answer{text, err}
	}()
	select {
	case <-p.ctx.Done():
		return "", p.ctx.Err()
	case a := <-done:
		text := strings.TrimSpace(a.text)
		if a.err != nil && text == "" {
			_, _ = fmt.Fprintln(p.out)
			if errors.Is(a.err, io.EOF) {
				return "", usageError("no answer: the input ended")
			}
			return "", usageError("could not read the answer")
		}
		return text, nil
	}
}

type profileRow struct {
	Name     string `json:"name"`
	Server   string `json:"server"`
	SignedIn bool   `json:"signed_in"`
	Current  bool   `json:"current"`
}

func configureList(args []string, stdout, stderr io.Writer, e env) int {
	flags := newCommandFlags("configure list", configureHelp, true)
	if code, done := flags.parse(args, stdout, stderr); done {
		return code
	}
	format, err := cli.ParseFormat(flags.output)
	if err != nil {
		return fail(stderr, err)
	}
	if flags.NArg() != 0 {
		_, _ = fmt.Fprintf(stderr, "yumdrake: configure list takes no arguments\n\n%s", configureHelp)
		return exitUsage
	}
	file, _, err := e.readConfigFile()
	if err != nil {
		return fail(stderr, err)
	}
	rows := make([]profileRow, 0, len(file.Profiles))
	for _, name := range file.ProfileNames() {
		p := file.Profiles[name]
		rows = append(rows, profileRow{Name: name, Server: p.Server, SignedIn: p.Token != "", Current: name == file.CurrentProfile})
	}
	if format == cli.FormatJSON {
		_ = cli.WriteJSON(stdout, rows)
		return exitOK
	}
	if len(rows) == 0 {
		_, _ = fmt.Fprintln(stdout, "No profiles. Run yumdrake configure.")
		return exitOK
	}
	table := cli.NewTable(stdout)
	table.Row("CURRENT", "NAME", "SERVER", "SIGNED IN")
	for _, r := range rows {
		marker, signedIn := "", "no"
		if r.Current {
			marker = "*"
		}
		if r.SignedIn {
			signedIn = "yes"
		}
		table.Row(marker, r.Name, r.Server, signedIn)
	}
	_ = table.Flush()
	return exitOK
}

// readConfigFile reads the config file for the commands that work on the file
// itself, not on one profile.
func (e env) readConfigFile() (cli.ConfigFile, string, error) {
	path, err := e.configPath()
	if err != nil {
		return cli.ConfigFile{}, "", err
	}
	file, err := cli.ReadConfigFile(path)
	return file, path, err
}

// profileArgument reads the one NAME of use and remove and finds it in the file.
func profileArgument(flags *commandFlags, args []string, stdout, stderr io.Writer, e env, command string) (name string, file cli.ConfigFile, path string, code int, ok bool) {
	positional, code, done := flags.parseArgs(args, stdout, stderr)
	if done {
		return "", file, "", code, false
	}
	if code, ok := needArgs(flags, positional, stderr, 1, command+" needs one profile NAME"); !ok {
		return "", file, "", code, false
	}
	name = positional[0]
	if err := cli.ValidateProfileName(name); err != nil {
		return "", file, "", fail(stderr, err), false
	}
	file, path, err := e.readConfigFile()
	if err != nil {
		return "", file, "", fail(stderr, err), false
	}
	if _, exists := file.Profiles[name]; !exists {
		return "", file, "", fail(stderr, unknownProfileError(name, file)), false
	}
	return name, file, path, 0, true
}

func configureUse(args []string, stdout, stderr io.Writer, e env) int {
	flags := newCommandFlags("configure use", configureHelp, false)
	name, file, path, code, ok := profileArgument(flags, args, stdout, stderr, e, "configure use")
	if !ok {
		return code
	}
	file.CurrentProfile = name
	if err := cli.WriteConfigFile(path, file); err != nil {
		return fail(stderr, err)
	}
	if other := e.Getenv("YUMDRAKE_PROFILE"); other != "" && other != name {
		_, _ = fmt.Fprintf(stderr, "Note: YUMDRAKE_PROFILE=%s is set and takes precedence over the current profile.\n", other)
	}
	_, _ = fmt.Fprintf(stdout, "The current profile is now %s\n", name)
	return exitOK
}

func configureRemove(args []string, stdout, stderr io.Writer, e env) int {
	flags := newCommandFlags("configure remove", configureHelp, false)
	var yes bool
	flags.BoolVar(&yes, "yes", false, "")
	name, file, path, code, ok := profileArgument(flags, args, stdout, stderr, e, "configure remove")
	if !ok {
		return code
	}
	profile := file.Profiles[name]
	if !yes {
		if !e.StdinIsTerminal {
			return fail(stderr, usageError("there is no terminal to ask on: pass --yes to remove the profile %s", name))
		}
		ctx, stop := signal.NotifyContext(e.context(), os.Interrupt, syscall.SIGTERM)
		defer stop()
		ask := &prompter{ctx: ctx, in: bufio.NewReader(io.LimitReader(e.Stdin, 1<<16)), out: stderr}
		answer, err := ask.line(fmt.Sprintf("Remove the profile %s (%s) and revoke its token? [y/N]: ", name, profile.Server))
		if err != nil {
			return fail(stderr, err)
		}
		if answer = strings.ToLower(answer); answer != "y" && answer != "yes" {
			_, _ = fmt.Fprintln(stderr, "Nothing was removed.")
			return cli.ExitFailed
		}
	}
	if profile.Token != "" {
		cfg := cli.Config{Profile: name, Server: profile.Server, Token: profile.Token,
			InsecureHTTP: profile.InsecureHTTP || e.Getenv("YUMDRAKE_INSECURE_HTTP") == "1"}
		if err := revokeToken(e.context(), cfg); err != nil {
			if errors.Is(err, context.Canceled) {
				return fail(stderr, err)
			}
			_, _ = fmt.Fprintf(stderr, "Warning: could not revoke the token of %s on %s (%s); removing the profile anyway. Revoke it on the CLI page of Yumdrake.\n", name, profile.Server, err)
		}
	}
	delete(file.Profiles, name)
	if file.CurrentProfile == name {
		file.CurrentProfile = nextCurrentProfile(file)
	}
	if err := cli.WriteConfigFile(path, file); err != nil {
		return fail(stderr, err)
	}
	_, _ = fmt.Fprintf(stdout, "Removed the profile %s\n", name)
	return exitOK
}

func hasProfile(file cli.ConfigFile, name string) bool {
	_, ok := file.Profiles[name]
	return ok
}

// nextCurrentProfile is "default" when it exists, else the first profile by
// name, else nothing.
func nextCurrentProfile(file cli.ConfigFile) string {
	if hasProfile(file, cli.DefaultProfile) {
		return cli.DefaultProfile
	}
	if names := file.ProfileNames(); len(names) > 0 {
		return names[0]
	}
	return ""
}
