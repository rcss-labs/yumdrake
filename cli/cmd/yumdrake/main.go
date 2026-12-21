// Command yumdrake is the command line tool of a Yumdrake server: it signs in,
// lists jobs, plans, runs and restores deployments and follows runs through the
// server's API.
package main

import (
	"fmt"
	"io"
	"os"
	"strings"

	"github.com/rcss-labs/yumdrake/cli/internal/version"
)

// Exit codes of the CLI's own handling; the full list is in the usage text.
const (
	exitOK    = 0
	exitUsage = 2
	// exitInterrupted is the usual 128+SIGINT.
	exitInterrupted = 130
)

// validateMovedText is what the retired validate command prints: the check needs the server's schema code, so it is a separate tool.
const validateMovedText = "yumdrake: validate has moved to yumdrake-validate, which is built from the Yumdrake repository (make build)\n"

const usageText = `usage: yumdrake [--profile NAME] <command>

Commands:
  configure [--profile NAME] [--server URL] [--with-token] [--use]
      Set up a profile: a server and how to sign in to it. Asks questions when
      run in a terminal. Also: configure list | use NAME | remove NAME.
  login [--server URL] [--no-browser] [--with-token]
      Sign in through the browser and save the token (mode 0600).
  logout
      Revoke the token on the server and remove it from the config file.
  whoami [-o json]
      Show who you are signed in as, what you may do, and what your token may do
      (full access or limited, read-only or not).
  jobs list [--folder NAME] | jobs show JOB
      List jobs, or show a job's groups, steps and problems.
  versions JOB --env ENV [--group G | --service S] | versions running [--service S] [--env E]
      List image versions for a job, or what is deployed now.
  plan JOB --env ENV --set GROUP=VERSION... [--only NAME,...] [--latest]
      Create a planned run and print its plan (exit 0, or 1 when a check failed).
  run JOB --env ENV --set GROUP=VERSION... [--yes] [--watch] [--logs] [--wait-for-approval]
      Plan, ask, start and optionally follow a run.
  runs list | show RUN | log RUN | start RUN | watch RUN | cancel RUN
      List, inspect, start, follow and cancel runs.
  runs rerun-failed RUN | reconcile RUN --leg ID --outcome succeeded|failed | check-again RUN --leg ID
      Re-run what failed, or settle a service whose outcome is not known.
  restore RUN [--service NAME]... [--yes] [--watch]
      Put the services a run changed back as they were.
  approvals list | approve RUN | reject RUN
      List runs waiting for approval, approve the plan you saw, or reject it.
  triggers list JOB | triggers enable JOB TRIGGER | triggers disable JOB TRIGGER
      List a job's triggers, or switch one on (you become its owner) or off.
  investigate run RUN [--print] [--dir DIR]
      Write what the server knows about a run into a folder and start Claude Code
      in the current directory with a prompt to find the root cause.
  version
      Print the version.

Profiles: each profile is one server with its own sign-in. --profile NAME goes
before the command or among the command's own flags; else YUMDRAKE_PROFILE,
else the current profile (configure use NAME), else "default".
Environment: YUMDRAKE_PROFILE, YUMDRAKE_SERVER, YUMDRAKE_TOKEN, NO_COLOR.
Exit codes: 0 ok (a run succeeded), 1 failed, 2 usage or configuration error,
3 partially succeeded, 4 cancelled, rejected, expired or invalidated, 5 the run
needs a person (approval, reconciliation, or planned and not started), 6 not
signed in or not permitted, 7 server unreachable or failing.
Every command takes -h for help with an example, and -o json for scripts.

Use -h to show this text.
`

func main() {
	os.Exit(run(os.Args[1:], os.Stdout, os.Stderr))
}

// run executes the command in args (without the program name) and returns the exit code.
func run(args []string, stdout, stderr io.Writer) int {
	return runEnv(args, stdout, stderr, defaultEnv(stdout))
}

// runEnv is run with the machine-dependent parts supplied, so tests can replace them.
func runEnv(args []string, stdout, stderr io.Writer, e env) int {
	if len(args) > 0 && (args[0] == "--profile" || strings.HasPrefix(args[0], "--profile=")) {
		profile, rest, ok := leadingProfile(args)
		if !ok {
			_, _ = fmt.Fprintf(stderr, "yumdrake: --profile needs a profile name\n\n%s", usageText)
			return exitUsage
		}
		e.Profile, args = profile, rest
	}
	if len(args) == 0 {
		_, _ = fmt.Fprint(stderr, usageText)
		return exitUsage
	}
	switch args[0] {
	case "-h", "--help", "help":
		_, _ = fmt.Fprint(stdout, usageText)
		return exitOK
	case "version":
		_, _ = fmt.Fprintln(stdout, version.String())
		return exitOK
	case "validate":
		_, _ = fmt.Fprint(stderr, validateMovedText)
		return exitUsage
	case "configure":
		return configureCmd(args[1:], stdout, stderr, e)
	case "login":
		return login(args[1:], stdout, stderr, e)
	case "logout":
		return logout(args[1:], stdout, stderr, e)
	case "whoami":
		return whoami(args[1:], stdout, stderr, e)
	case "plan":
		return planCmd(args[1:], stdout, stderr, e)
	case "run":
		return runCmd(args[1:], stdout, stderr, e)
	case "restore":
		return restoreCmd(args[1:], stdout, stderr, e)
	case "jobs":
		return jobsCmd(args[1:], stdout, stderr, e)
	case "versions":
		return versionsCmd(args[1:], stdout, stderr, e)
	case "runs":
		return runsCmd(args[1:], stdout, stderr, e)
	case "approvals":
		return approvalsCmd(args[1:], stdout, stderr, e)
	case "triggers":
		return triggersCmd(args[1:], stdout, stderr, e)
	case "investigate":
		return investigateCmd(args[1:], stdout, stderr, e)
	default:
		_, _ = fmt.Fprintf(stderr, "yumdrake: unknown command %q\n\n%s", args[0], usageText)
		return exitUsage
	}
}

// leadingProfile reads the global --profile NAME (or --profile=NAME) at the
// start of args and returns the name and what follows it.
func leadingProfile(args []string) (profile string, rest []string, ok bool) {
	if value, found := strings.CutPrefix(args[0], "--profile="); found {
		return value, args[1:], value != ""
	}
	if len(args) < 2 || args[1] == "" {
		return "", nil, false
	}
	return args[1], args[2:], true
}

// stringList is a repeatable string flag.
type stringList []string

func (l *stringList) String() string     { return strings.Join(*l, ",") }
func (l *stringList) Set(v string) error { *l = append(*l, v); return nil }
