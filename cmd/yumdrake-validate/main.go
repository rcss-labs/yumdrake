// Command yumdrake-validate checks inventory and job YAML offline, with the
// same schema code the server uses, so a file that passes here is accepted
// by a sync. It needs no database, network or token.
package main

import (
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"strings"

	"github.com/rcss-labs/yumdrake/internal/spec"
)

// Exit codes: 0 valid, 1 problems found, 2 usage error.
const (
	exitOK      = 0
	exitProblem = 1
	exitUsage   = 2
)

const usageText = `usage: yumdrake-validate <inventory-dir> [--job <file>]...

Check accounts.yaml, services/*.yaml and any job files.
Prints problems as file:line: message on stderr and a summary on stdout.
Job files that spell one folder differently (for example Preprod and PreProd)
are reported as warnings; a warning does not change the exit code.
Exit 0 when valid, 1 when problems are found, 2 on a usage error.

Use -h to show this text.
`

func main() {
	os.Exit(run(os.Args[1:], os.Stdout, os.Stderr))
}

// stringList is a repeatable string flag.
type stringList []string

func (l *stringList) String() string     { return strings.Join(*l, ",") }
func (l *stringList) Set(v string) error { *l = append(*l, v); return nil }

// run validates the inventory and job files named in args (without the program name) and returns the exit code.
func run(args []string, stdout, stderr io.Writer) int {
	var jobs stringList
	flags := flag.NewFlagSet("yumdrake-validate", flag.ContinueOnError)
	flags.SetOutput(io.Discard)
	flags.Var(&jobs, "job", "job file to validate (repeatable)")

	// The directory may come before or after --job, so parse again after each positional.
	var positional []string
	for {
		if err := flags.Parse(args); err != nil {
			if errors.Is(err, flag.ErrHelp) {
				_, _ = fmt.Fprint(stdout, usageText)
				return exitOK
			}
			_, _ = fmt.Fprintf(stderr, "yumdrake-validate: %v\n\n%s", err, usageText)
			return exitUsage
		}
		if flags.NArg() == 0 {
			break
		}
		positional = append(positional, flags.Arg(0))
		args = flags.Args()[1:]
	}
	if len(positional) != 1 {
		_, _ = fmt.Fprintf(stderr, "yumdrake-validate: needs exactly one inventory directory\n\n%s", usageText)
		return exitUsage
	}

	inv, loadedJobs, problems := spec.LoadDir(positional[0], jobs)
	for _, problem := range problems {
		line := spec.Problems{problem}.Error()
		if problem.Warning {
			line = "warning: " + line
		}
		_, _ = fmt.Fprintln(stderr, line)
	}
	// A warning does not fail the check: the server accepts such a file too.
	warnings := len(problems) - len(problems.WithoutWarnings())
	if failures := len(problems) - warnings; failures > 0 {
		_, _ = fmt.Fprintf(stdout, "FAILED: %d problems\n", failures)
		return exitProblem
	}
	summary := fmt.Sprintf("OK: %d environments, %d services, %d jobs", len(inv.Environments), len(inv.Services), len(loadedJobs))
	if warnings > 0 {
		summary += fmt.Sprintf(" (%d warnings)", warnings)
	}
	_, _ = fmt.Fprintln(stdout, summary)
	return exitOK
}
