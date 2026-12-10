package main

import (
	"bufio"
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"os/signal"
	"strings"
	"syscall"
	"time"

	"github.com/rcss-labs/yumdrake/cli/internal/cli"
)

const loginHelp = `usage: yumdrake login [--server URL] [--no-browser] [--with-token]

Sign in with a code you confirm in the browser, and save the token in the
config file (mode 0600). With --with-token the token is read from standard
input instead; the token is never accepted as an argument.

When you confirm the code in the browser you choose what the token may do:
full access (it acts as you), or only the permissions you pick, and whether it
may only read. Without a choice the token is limited and can only view. Run
yumdrake whoami to see what your token may do.

  --profile NAME  the profile to sign in (see yumdrake configure -h); with --server
                  it is created when it does not exist
  --server URL    the Yumdrake server (else YUMDRAKE_SERVER, else the profile's)
  --no-browser    do not try to open the browser
  --with-token    read a token from standard input
  --insecure-http allow plain http:// to a host other than localhost (the token
                  would be sent unencrypted; also YUMDRAKE_INSECURE_HTTP=1)
  -o json         print the signed-in user as JSON

The config file must not be readable by group or others; this check does not
apply on Windows, where file modes are not enforced.

Example:
  yumdrake login --server https://yumdrake.example.com
  echo "$TOKEN" | yumdrake login --with-token --server https://yumdrake.example.com
`

const logoutHelp = `usage: yumdrake logout

Revoke this machine's token on the server and remove it from the config file.

Example:
  yumdrake logout
`

const whoamiHelp = `usage: yumdrake whoami [-o json]

Show who you are signed in as and what you may do. For a token it also says
what the token itself may do: a full-access token acts as you, a limited one
only does what its own permissions allow (and only where you may too), and a
read-only one cannot change anything. Permissions are chosen when the token is
made, in the browser.

Example:
  yumdrake whoami
`

// defaultPollInterval is used when the server names no usable interval.
const defaultPollInterval = 5 * time.Second

// maxBackoff caps the wait after "polling too fast" answers.
const maxBackoff = 30 * time.Second

type meResponse struct {
	ID     int64       `json:"id"`
	Email  string      `json:"email"`
	Name   string      `json:"name"`
	Admin  bool        `json:"admin"`
	Grants []grantView `json:"grants"`
	// Token is what the token behind this request may do; the server leaves it out for a browser session.
	Token *tokenScope `json:"token,omitempty"`
}

// tokenScope is the permissions of an API token: access is "full" (acts as its
// owner) or "limited" (only its own grants, and only where the owner may too).
type tokenScope struct {
	ID       int64       `json:"id"`
	Access   string      `json:"access"`
	ReadOnly bool        `json:"read_only"`
	Grants   []grantView `json:"grants"`
}

type grantView struct {
	Action      string `json:"action"`
	Label       string `json:"label"`
	Environment string `json:"environment"`
	FolderID    int64  `json:"folder_id"`
}

type deviceStart struct {
	DeviceCode string `json:"device_code"`
	UserCode   string `json:"user_code"`
	VerifyURL  string `json:"verify_url"`
	Interval   int    `json:"interval"`
	ExpiresIn  int    `json:"expires_in"`
}

type devicePoll struct {
	Status   string `json:"status"`
	Token    string `json:"token"`
	TokenID  int64  `json:"token_id"`
	Interval int    `json:"interval"`
}

func login(args []string, stdout, stderr io.Writer, e env) int {
	flags := newCommandFlags("login", loginHelp, true)
	var server string
	var noBrowser, withToken bool
	flags.StringVar(&server, "server", "", "")
	flags.BoolVar(&noBrowser, "no-browser", false, "")
	flags.BoolVar(&withToken, "with-token", false, "")
	if code, done := flags.parse(args, stdout, stderr); done {
		return code
	}
	if flags.NArg() != 0 {
		_, _ = fmt.Fprintf(stderr, "yumdrake: login takes no arguments\n\n%s", loginHelp)
		return exitUsage
	}
	format, err := cli.ParseFormat(flags.output)
	if err != nil {
		return failSignIn(stderr, err)
	}
	state, err := e.loadProfile(flags, server, true)
	if err != nil {
		return failSignIn(stderr, err)
	}
	cfg := state.cfg
	// A token from the environment or the profile is replaced by the new one.
	cfg.Token, cfg.TokenID, cfg.TokenFromEnv = "", 0, false
	// What is saved keeps the profile's own insecure_http: only configure sets it.
	saveSignIn := func() error {
		profile := state.file.Profiles[state.name]
		profile.Server, profile.Token, profile.TokenID = cfg.Server, cfg.Token, cfg.TokenID
		return state.save(profile)
	}
	ctx, stop := signal.NotifyContext(e.context(), os.Interrupt, syscall.SIGTERM)
	defer stop()

	if withToken {
		token, err := readToken(e.Stdin)
		if err != nil {
			return failSignIn(stderr, err)
		}
		cfg.Token = token
		me, err := fetchMe(ctx, cfg)
		if err != nil {
			return failSignIn(stderr, err)
		}
		if err := saveSignIn(); err != nil {
			return failSignIn(stderr, err)
		}
		return printSignedIn(stdout, format, me)
	}

	client, err := cli.NewClient(cfg)
	if err != nil {
		return failSignIn(stderr, err)
	}
	token, tokenID, err := deviceSignIn(ctx, client, stderr, e, noBrowser)
	if err != nil {
		return failSignIn(stderr, err)
	}
	cfg.Token, cfg.TokenID = token, tokenID
	// Save before anything else can fail: the server issued this token once.
	if err := saveSignIn(); err != nil {
		return failSignIn(stderr, err)
	}
	me, err := fetchMe(ctx, cfg)
	if err != nil {
		return failSignIn(stderr, err)
	}
	return printSignedIn(stdout, format, me)
}

func readToken(r io.Reader) (string, error) {
	line, err := bufio.NewReader(io.LimitReader(r, 4096)).ReadString('\n')
	if err != nil && !errors.Is(err, io.EOF) {
		return "", &cli.ExitError{Code: cli.ExitUsage, Message: "could not read the token from standard input"}
	}
	token := strings.TrimSpace(line)
	if token == "" {
		return "", &cli.ExitError{Code: cli.ExitUsage, Message: "no token on standard input"}
	}
	return token, nil
}

func fetchMe(ctx context.Context, cfg cli.Config) (meResponse, error) {
	client, err := cli.NewClient(cfg)
	if err != nil {
		return meResponse{}, err
	}
	var me meResponse
	if err := client.Do(ctx, http.MethodGet, "/api/v1/me", nil, &me); err != nil {
		return meResponse{}, err
	}
	return me, nil
}

func printSignedIn(stdout io.Writer, format cli.Format, me meResponse) int {
	if format == cli.FormatJSON {
		_ = cli.WriteJSON(stdout, map[string]any{"email": me.Email, "name": me.Name})
		return exitOK
	}
	_, _ = fmt.Fprintf(stdout, "Signed in as %s\n", me.Email)
	return exitOK
}

// deviceSignIn runs the device flow and returns the token and its id. The
// prompts go to stderr so that stdout stays for the result.
func deviceSignIn(ctx context.Context, client *cli.Client, stderr io.Writer, e env, noBrowser bool) (string, int64, error) {
	var start deviceStart
	if err := client.Do(ctx, http.MethodPost, "/api/v1/cli/login", struct{}{}, &start); err != nil {
		return "", 0, err
	}
	_, _ = fmt.Fprintf(stderr, "To sign in, open:\n  %s\nand type this code when the page asks for it:\n\n  %s\n\nOnly confirm it if you started this sign-in yourself.\n", start.VerifyURL, start.UserCode)
	if e.StdoutIsTerminal && !noBrowser && e.OpenBrowser != nil && isWebURL(start.VerifyURL) {
		// Failing to open a browser is fine: the URL is printed above.
		_ = e.OpenBrowser(start.VerifyURL)
	}
	_, _ = fmt.Fprintln(stderr, "Waiting for you to confirm...")

	interval := pollInterval(start.Interval)
	wait := interval
	deadline := e.Now().Add(time.Duration(start.ExpiresIn) * time.Second)
	expired := &cli.ExitError{Code: cli.ExitNotSignIn, Message: "The sign-in expired before it was confirmed. Run yumdrake login again."}
	for {
		if start.ExpiresIn > 0 && !e.Now().Before(deadline) {
			return "", 0, expired
		}
		if err := e.Wait(ctx, wait); err != nil {
			return "", 0, err
		}
		var poll devicePoll
		err := client.Do(ctx, http.MethodPost, "/api/v1/cli/login/token", map[string]string{"device_code": start.DeviceCode}, &poll)
		var apiErr *cli.ExitError
		switch {
		case errors.As(err, &apiErr) && apiErr.APICode == "expired_token":
			return "", 0, expired
		case errors.As(err, &apiErr) && apiErr.Status == http.StatusTooManyRequests:
			// Polled too early: obey Retry-After, else back off up to 30s.
			if apiErr.RetryAfter > 0 {
				wait = apiErr.RetryAfter
			} else {
				interval = min(interval*2, maxBackoff)
				wait = interval
			}
			continue
		case err != nil:
			return "", 0, err
		}
		switch poll.Status {
		case "complete":
			if poll.Token == "" {
				return "", 0, &cli.ExitError{Code: cli.ExitServer, Message: "the server confirmed the sign-in without a token"}
			}
			return poll.Token, poll.TokenID, nil
		case "pending":
			if poll.Interval > 0 {
				interval = pollInterval(poll.Interval)
			}
			wait = interval
		default:
			return "", 0, &cli.ExitError{Code: cli.ExitServer, Message: "the server's answer was not understood"}
		}
	}
}

func pollInterval(seconds int) time.Duration {
	if seconds <= 0 {
		return defaultPollInterval
	}
	return time.Duration(seconds) * time.Second
}

func logout(args []string, stdout, stderr io.Writer, e env) int {
	flags := newCommandFlags("logout", logoutHelp, false)
	if code, done := flags.parse(args, stdout, stderr); done {
		return code
	}
	state, err := e.loadProfile(flags, "", false)
	if err != nil {
		return fail(stderr, err)
	}
	cfg := state.cfg
	if cfg.Token == "" {
		_, _ = fmt.Fprintln(stderr, "Not signed in.")
		return exitOK
	}
	if cfg.TokenFromEnv {
		_, _ = fmt.Fprintln(stderr, "The token comes from YUMDRAKE_TOKEN; unset it to sign out. Nothing was changed.")
		return exitOK
	}
	if err := revokeToken(e.context(), cfg); err != nil {
		if errors.Is(err, context.Canceled) {
			return fail(stderr, err)
		}
		_, _ = fmt.Fprintln(stderr, "yumdrake: could not revoke the token; it was kept in the config file so you can try again")
		return fail(stderr, err)
	}
	profile := state.file.Profiles[state.name]
	profile.Token, profile.TokenID = "", 0
	if err := state.save(profile); err != nil {
		return fail(stderr, err)
	}
	_, _ = fmt.Fprintln(stdout, "Signed out")
	return exitOK
}

func whoami(args []string, stdout, stderr io.Writer, e env) int {
	flags := newCommandFlags("whoami", whoamiHelp, true)
	if code, done := flags.parse(args, stdout, stderr); done {
		return code
	}
	format, err := cli.ParseFormat(flags.output)
	if err != nil {
		return fail(stderr, err)
	}
	cfg, err := e.loadConfig(flags, "")
	if err != nil {
		return fail(stderr, err)
	}
	client, err := signedInClient(cfg)
	if err != nil {
		return fail(stderr, err)
	}
	var me meResponse
	if err := client.Do(e.context(), http.MethodGet, "/api/v1/me", nil, &me); err != nil {
		return fail(stderr, err)
	}
	if format == cli.FormatJSON {
		_ = cli.WriteJSON(stdout, struct {
			meResponse
			Profile string `json:"profile"`
			Server  string `json:"server"`
		}{me, cfg.Profile, cfg.Server})
		return exitOK
	}
	_, _ = fmt.Fprintf(stdout, "Profile: %s (%s)\nName:    %s\nEmail:   %s\n", cfg.Profile, cfg.Server, me.Name, me.Email)
	if line := tokenLine(me); line != "" {
		_, _ = fmt.Fprintln(stdout, line)
	}
	_, _ = fmt.Fprintln(stdout, "Permissions:")
	for _, line := range permissionLines(me) {
		_, _ = fmt.Fprintf(stdout, "  %s\n", line)
	}
	return exitOK
}

var actionWords = map[string]string{
	"view":               "view jobs and runs",
	"view_logs":          "read run logs",
	"run":                "start runs",
	"cancel":             "cancel runs",
	"approve":            "approve or reject runs",
	"restore":            "restore a service to an earlier version",
	"manage_jobs":        "manage jobs",
	"manage_connections": "manage connections",
	"manage_access":      "manage users, groups and grants",
	"manage_secrets":     "manage secret references",
	"manage_schedules":   "manage scheduled runs",
	"view_audit":         "read the audit log",
}

// permissionLines describes the access of whoever is signed in, in words. For a
// limited token that is what the token's own grants allow, not the owner's.
func permissionLines(me meResponse) []string {
	grants := me.Grants
	if me.Token != nil && me.Token.Access != "full" {
		grants = me.Token.Grants
	} else if me.Admin {
		return []string{"Administrator: can do everything everywhere"}
	}
	lines := []string{"Can " + actionWords["view"] + " (everyone can)"}
	for _, g := range grants {
		words, ok := actionWords[g.Action]
		if !ok {
			words = g.Action
		}
		scope := "everywhere"
		switch {
		case g.Environment != "":
			scope = "in environment " + g.Environment
		case g.Label != "":
			scope = "in environments labelled " + g.Label
		}
		if g.FolderID != 0 {
			scope += fmt.Sprintf(", folder %d only", g.FolderID)
		}
		lines = append(lines, fmt.Sprintf("Can %s %s", words, scope))
	}
	return lines
}

// tokenLine says in words what kind of token is signed in, or "" for a session.
func tokenLine(me meResponse) string {
	if me.Token == nil {
		return ""
	}
	line := "Token: limited to the permissions below, and only where you may do them too"
	if me.Token.Access == "full" {
		line = "Token: full access (acts as you)"
	}
	if me.Token.ReadOnly {
		line += "; read-only (it cannot change anything)"
	}
	return line
}

// isWebURL guards the browser opener: only http and https URLs are opened,
// whatever the server sent.
func isWebURL(raw string) bool {
	u, err := url.Parse(raw)
	return err == nil && (u.Scheme == "http" || u.Scheme == "https") && u.Host != ""
}
