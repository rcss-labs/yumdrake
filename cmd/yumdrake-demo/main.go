// Command yumdrake-demo is the helper of the demo setup (deploy/compose/compose.demo.yaml). It is a
// development tool and is never part of the product images.
//
// It serves a fake GitHub holding the sample data, makes a fresh Yumdrake ready to try (an admin, a
// GitHub connection, the inventory source, folders, jobs, two more people with fewer permissions)
// and answers /healthz with 200 once that is done. Running it again changes nothing.
package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"io"
	"log/slog"
	"net"
	"net/http"
	"os"
	"os/signal"
	"path/filepath"
	"strconv"
	"sync/atomic"
	"syscall"
	"time"
)

const (
	exitOK      = 0
	exitFailure = 1
	exitUsage   = 2

	usage = `usage: yumdrake-demo [healthcheck | idle [ok | crash CODE] | crash CODE]

Serves a fake GitHub with the sample data, seeds the demo's local AWS (Floci) and prepares Yumdrake for the demo.
With "healthcheck" it asks the running helper whether it has finished (for the image HEALTHCHECK).
"idle" and "crash CODE" are what the demo's container images run inside the local AWS: sleep forever, or exit
with CODE at once (the demo's crashing version). A task started in those images (ecs-run-task) gets its command
appended: "idle ok" prints a line and exits 0, "idle crash CODE" exits with CODE.

Environment:
  YUMDRAKE_DEMO_LISTEN            address to listen on (default :9000)
  YUMDRAKE_DEMO_DATA              directory with the sample inventory and jobs (default /demo/platform)
  YUMDRAKE_DEMO_ORCHESTRATOR_URL  where the orchestrator answers, for example http://orchestrator:8080 (required)
  YUMDRAKE_DEMO_AWS_ENDPOINT      where the local AWS answers, for example http://floci:4566 (required)
  YUMDRAKE_DEMO_RUN_CODE_FILE     where to write the subnet and security group the runner's run-code steps use (optional)
  YUMDRAKE_PUBLIC_URL             the address people open (required)
  YUMDRAKE_DATABASE_URL, PGPASSWORD  the orchestrator's database (required)

Exit codes: 0 done (or healthy), 1 failure (or not ready), 2 usage; "crash" exits with CODE.
`
)

func main() {
	os.Exit(run(os.Args[1:], os.Getenv, os.Stdout, os.Stderr))
}

func run(args []string, getenv func(string) string, stdout, stderr io.Writer) int {
	flags := flag.NewFlagSet("yumdrake-demo", flag.ContinueOnError)
	flags.SetOutput(io.Discard)
	if err := flags.Parse(args); err != nil {
		if errors.Is(err, flag.ErrHelp) {
			_, _ = io.WriteString(stdout, usage)
			return exitOK
		}
		_, _ = io.WriteString(stderr, "yumdrake-demo: "+err.Error()+"\n\n"+usage)
		return exitUsage
	}
	listen := valueOr(getenv, "YUMDRAKE_DEMO_LISTEN", ":9000")
	switch flags.Arg(0) {
	case "":
		if flags.NArg() > 0 {
			break
		}
		return serve(getenv, listen, stdout, stderr)
	case "healthcheck":
		if flags.NArg() == 1 {
			return healthcheck(listen, stderr)
		}
	case "idle":
		if flags.NArg() == 1 {
			// The demo's images run this: a service that stays up. A bare select{} would end in Go's
			// "all goroutines are asleep" crash, which the local AWS reads as a crashed service.
			time.Sleep(time.Duration(1<<63 - 1))
		}
		// The local AWS appends a task's command to the image's entrypoint, so an ecs-run-task step arrives
		// as "idle <word>": the words below say how that task ends.
		if code, ok := taskCommand(flags.Args()[1:], stdout); ok {
			return code
		}
	case "crash":
		if code, ok := crashCode(flags.Args()[1:]); ok {
			return code
		}
	case "help":
		_, _ = io.WriteString(stdout, usage)
		return exitOK
	}
	_, _ = io.WriteString(stderr, "yumdrake-demo: unknown arguments\n\n"+usage)
	return exitUsage
}

// taskCommand carries out the command of a one-off task: "ok" prints a line and succeeds, "crash CODE" fails with CODE.
// ok is false for anything else.
func taskCommand(args []string, stdout io.Writer) (code int, ok bool) {
	switch {
	case len(args) == 1 && args[0] == "ok":
		_, _ = io.WriteString(stdout, "yumdrake-demo: the task ran and finished\n")
		return exitOK, true
	case len(args) > 0 && args[0] == "crash":
		return crashCode(args[1:])
	}
	return 0, false
}

// crashCode reads the one argument of "crash": an exit code from 1 to 255.
func crashCode(args []string) (code int, ok bool) {
	if len(args) != 1 {
		return 0, false
	}
	code, err := strconv.Atoi(args[0])
	return code, err == nil && code > 0 && code < 256
}

func valueOr(getenv func(string) string, name, fallback string) string {
	if v := getenv(name); v != "" {
		return v
	}
	return fallback
}

func healthcheck(listen string, stderr io.Writer) int {
	_, port, err := net.SplitHostPort(listen)
	if err != nil {
		_, _ = fmt.Fprintln(stderr, "yumdrake-demo: YUMDRAKE_DEMO_LISTEN is not host:port")
		return exitFailure
	}
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()
	if get(ctx, "http://"+net.JoinHostPort("127.0.0.1", port)+"/healthz") != http.StatusOK {
		_, _ = fmt.Fprintln(stderr, "yumdrake-demo: not ready")
		return exitFailure
	}
	return exitOK
}

func serve(getenv func(string) string, listen string, stdout, stderr io.Writer) int {
	log := slog.New(slog.NewTextHandler(stderr, nil))
	orchestratorURL, publicURL, databaseURL := getenv("YUMDRAKE_DEMO_ORCHESTRATOR_URL"), getenv("YUMDRAKE_PUBLIC_URL"), getenv("YUMDRAKE_DATABASE_URL")
	awsEndpoint := getenv("YUMDRAKE_DEMO_AWS_ENDPOINT")
	if orchestratorURL == "" || publicURL == "" || databaseURL == "" || awsEndpoint == "" {
		_, _ = io.WriteString(stderr, "yumdrake-demo: YUMDRAKE_DEMO_ORCHESTRATOR_URL, YUMDRAKE_DEMO_AWS_ENDPOINT, YUMDRAKE_PUBLIC_URL and YUMDRAKE_DATABASE_URL are required\n\n"+usage)
		return exitUsage
	}
	dataDir := filepath.Clean(valueOr(getenv, "YUMDRAKE_DEMO_DATA", "/demo/platform"))
	runCodeFile := getenv("YUMDRAKE_DEMO_RUN_CODE_FILE")
	features := featuresRequested(getenv)
	gh, err := newDemoGitHub(features)
	if err != nil {
		log.Error("fake GitHub", "error", err.Error())
		return exitFailure
	}

	var seeded atomic.Bool
	mux := http.NewServeMux()
	mux.HandleFunc("GET /healthz", func(w http.ResponseWriter, _ *http.Request) {
		if !seeded.Load() {
			http.Error(w, "seeding", http.StatusServiceUnavailable)
			return
		}
		_, _ = io.WriteString(w, "ok\n")
	})
	mux.Handle("GET /site/{env}/{file...}", siteHandler(awsEndpoint, demoAWS))
	mux.Handle("/", gh.Handler())
	// Listening first: the orchestrator reads the fake GitHub while the seeding waits for it.
	listener, err := net.Listen("tcp", listen)
	if err != nil {
		log.Error("listen", "error", err.Error())
		return exitFailure
	}
	server := &http.Server{Handler: mux, ReadHeaderTimeout: 10 * time.Second}
	serverDone := make(chan error, 1)
	go func() { serverDone <- server.Serve(listener) }()

	ctx, stop := signal.NotifyContext(context.Background(), syscall.SIGINT, syscall.SIGTERM)
	defer stop()
	seedDone := make(chan error, 1)
	go func() {
		seedDone <- seed(ctx, seedConfig{
			OrchestratorURL: orchestratorURL, PublicURL: publicURL, DatabaseURL: databaseURL, Log: log,
			AWSEndpoint: awsEndpoint, AWS: demoAWS, BinaryImages: true, Features: features, Assistant: true,
			OnAWS: func(frontend *frontendStack) error {
				if err := publishPlatform(gh, dataDir, frontend, features); err != nil {
					return err
				}
				if runCodeFile != "" {
					return writeRunCodeSettings(runCodeFile, frontend)
				}
				return nil
			},
		})
	}()

	code := exitOK
	for waiting := true; waiting; {
		select {
		case err := <-seedDone:
			if err != nil {
				log.Error("seeding failed", "error", err.Error())
				code, waiting = exitFailure, false
				break
			}
			seeded.Store(true)
			printSignIns(stdout, publicURL)
			seedDone = nil // finished: keep serving until told to stop
		case err := <-serverDone:
			log.Error("the fake GitHub stopped", "error", err.Error())
			code, waiting = exitFailure, false
		case <-ctx.Done():
			waiting = false
		}
	}
	shutdownCtx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	_ = server.Shutdown(shutdownCtx)
	return code
}

func printSignIns(w io.Writer, publicURL string) {
	_, _ = fmt.Fprintf(w, `
Yumdrake demo is ready: %s

  admin     %s   %s    everything
  deployer  %s   %s   run, restore and freeze in dev and qa, approve prod
  viewer    %s   %s     look only

These passwords are public. The demo works only on localhost.
`, publicURL,
		adminEmail, adminPassword, deployerEmail, deployerPassword, viewerEmail, viewerPassword)
}
