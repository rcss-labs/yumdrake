// Command yumdrake-assistant is the AI assistant service. serve runs it; healthcheck, migrate and version
// are for the container and the operator.
package main

import (
	"context"
	"fmt"
	"io"
	"net"
	"net/http"
	"os"
	"os/signal"
	"syscall"
	"time"

	"github.com/rcss-labs/yumdrake/assistant/internal/convo"
	"github.com/rcss-labs/yumdrake/assistant/internal/version"
)

const (
	exitOK      = 0
	exitFailure = 1
	exitUsage   = 2

	usage           = "usage: yumdrake-assistant [serve|healthcheck|migrate|version]"
	httpAddrVar     = "YUMDRAKE_ASSISTANT_HTTP_ADDR"
	databaseURLVar  = "YUMDRAKE_ASSISTANT_DATABASE_URL"
	defaultHTTPAddr = ":8090"
	healthTimeout   = 3 * time.Second
)

func main() {
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	code := run(ctx, os.Args[1:], os.Getenv, os.Stdout, os.Stderr)
	stop()
	os.Exit(code)
}

// run executes the subcommand named by args (none means serve) and returns the exit code.
func run(ctx context.Context, args []string, getenv func(string) string, stdout, stderr io.Writer) int {
	if len(args) == 0 {
		return serve(ctx, getenv, stderr)
	}
	if len(args) > 1 {
		return usageError(stderr)
	}
	switch args[0] {
	case "serve":
		return serve(ctx, getenv, stderr)
	case "healthcheck":
		return healthcheck(ctx, getenv, stderr)
	case "migrate":
		return migrate(ctx, getenv, stdout, stderr)
	case "version":
		_, _ = fmt.Fprintln(stdout, version.String())
		return exitOK
	default:
		return usageError(stderr)
	}
}

func usageError(stderr io.Writer) int {
	_, _ = fmt.Fprintln(stderr, usage)
	return exitUsage
}

// healthcheck asks the running service on this machine for /healthz; it is the container's HEALTHCHECK.
func healthcheck(ctx context.Context, getenv func(string) string, stderr io.Writer) int {
	addr := getenv(httpAddrVar)
	if addr == "" {
		addr = defaultHTTPAddr
	}
	_, port, err := net.SplitHostPort(addr)
	if err != nil {
		_, _ = fmt.Fprintf(stderr, "%s must be an address such as :8090\n", httpAddrVar)
		return exitFailure
	}

	ctx, cancel := context.WithTimeout(ctx, healthTimeout)
	defer cancel()
	request, err := http.NewRequestWithContext(ctx, http.MethodGet, "http://"+net.JoinHostPort("127.0.0.1", port)+"/healthz", nil)
	if err != nil {
		_, _ = fmt.Fprintf(stderr, "healthcheck: %v\n", err)
		return exitFailure
	}
	response, err := http.DefaultClient.Do(request)
	if err != nil {
		_, _ = fmt.Fprintf(stderr, "healthcheck: %v\n", err)
		return exitFailure
	}
	defer func() { _ = response.Body.Close() }()
	if response.StatusCode != http.StatusOK {
		_, _ = fmt.Fprintf(stderr, "healthcheck: status %d\n", response.StatusCode)
		return exitFailure
	}
	return exitOK
}

func migrate(ctx context.Context, getenv func(string) string, stdout, stderr io.Writer) int {
	databaseURL := getenv(databaseURLVar)
	if databaseURL == "" {
		_, _ = fmt.Fprintf(stderr, "%s is required\n", databaseURLVar)
		return exitFailure
	}
	if err := convo.Migrate(ctx, databaseURL); err != nil {
		_, _ = fmt.Fprintf(stderr, "migrate: %v\n", err)
		return exitFailure
	}
	_, _ = fmt.Fprintln(stdout, "migrated")
	return exitOK
}
