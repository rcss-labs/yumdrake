// Command yumdrake-assistant is the AI assistant service. Only "version" works until the service task completes it.
package main

import (
	"fmt"
	"io"
	"os"

	"github.com/rcss-labs/yumdrake/assistant/internal/version"
)

const usage = "usage: yumdrake-assistant [serve|healthcheck|migrate|version]"

func main() {
	os.Exit(run(os.Args[1:], os.Stdout, os.Stderr))
}

func run(args []string, stdout, stderr io.Writer) int {
	if len(args) == 1 && args[0] == "version" {
		_, _ = fmt.Fprintln(stdout, version.String())
		return 0
	}
	_, _ = fmt.Fprintln(stderr, usage)
	return 2
}
