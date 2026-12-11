//go:build e2e

// Package assistantproc builds the assistant service once per test binary and runs it as a process. The root
// module does not import the assistant module; the tests talk to the binary over HTTP, as the orchestrator does.
package assistantproc

import (
	"bytes"
	"context"
	"fmt"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"sync"
	"syscall"
	"testing"
	"time"
)

var (
	buildOnce sync.Once
	buildDir  string
	buildPath string
	buildErr  error
)

// Binary builds the assistant (once) and returns the path of the executable.
func Binary(t testing.TB) string {
	t.Helper()
	buildOnce.Do(func() {
		_, here, _, _ := runtime.Caller(0)
		module := filepath.Join(filepath.Dir(here), "..", "..", "..", "assistant")
		if buildDir, buildErr = os.MkdirTemp("", "yumdrake-assistant-e2e-"); buildErr != nil {
			return
		}
		buildPath = filepath.Join(buildDir, "yumdrake-assistant")
		out, err := exec.Command("go", "build", "-C", module, "-o", buildPath, "./cmd/yumdrake-assistant").CombinedOutput() //nolint:gosec // fixed arguments
		if err != nil {
			buildErr = fmt.Errorf("build the assistant: %w\n%s", err, out)
		}
	})
	if buildErr != nil {
		t.Fatalf("%v", buildErr)
	}
	return buildPath
}

// Cleanup removes the built binary; call it from TestMain after the tests ran.
func Cleanup() {
	if buildDir != "" {
		_ = os.RemoveAll(buildDir)
	}
}

// Process is a running assistant.
type Process struct {
	URL  string
	cmd  *exec.Cmd
	logs *lockedBuffer
	done chan struct{}
}

type lockedBuffer struct {
	mu  sync.Mutex
	buf bytes.Buffer
}

func (b *lockedBuffer) Write(p []byte) (int, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.buf.Write(p)
}

func (b *lockedBuffer) String() string {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.buf.String()
}

// Start runs `yumdrake-assistant serve` with exactly the environment given (the test's own is not passed on),
// waits for /readyz, and stops the process when the test ends. addr is the listen address (host:port) and must
// match YUMDRAKE_ASSISTANT_HTTP_ADDR in env.
func Start(t *testing.T, addr string, env map[string]string) *Process {
	t.Helper()
	cmd := exec.Command(Binary(t), "serve") //nolint:gosec // the binary this package built
	for k, v := range env {
		cmd.Env = append(cmd.Env, k+"="+v)
	}
	logs := &lockedBuffer{}
	cmd.Stdout, cmd.Stderr = logs, logs
	if err := cmd.Start(); err != nil {
		t.Fatalf("start the assistant: %v", err)
	}
	p := &Process{URL: "http://" + addr, cmd: cmd, logs: logs, done: make(chan struct{})}
	go func() {
		_ = cmd.Wait()
		close(p.done)
	}()
	t.Cleanup(func() { p.stop(t) })

	deadline := time.Now().Add(60 * time.Second)
	for time.Now().Before(deadline) {
		select {
		case <-p.done:
			t.Fatalf("the assistant exited while starting; its log:\n%s", p.Logs())
		default:
		}
		if p.ready() {
			return p
		}
		time.Sleep(100 * time.Millisecond)
	}
	t.Fatalf("the assistant was not ready within 60s; its log:\n%s", p.Logs())
	return nil
}

func (p *Process) ready() bool {
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, p.URL+"/readyz", nil)
	if err != nil {
		return false
	}
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		return false
	}
	_ = resp.Body.Close()
	return resp.StatusCode == http.StatusOK
}

// Logs is everything the process wrote to stdout and stderr so far.
func (p *Process) Logs() string { return p.logs.String() }

func (p *Process) stop(t *testing.T) {
	select {
	case <-p.done:
		return
	default:
	}
	_ = p.cmd.Process.Signal(syscall.SIGTERM)
	select {
	case <-p.done:
	case <-time.After(25 * time.Second):
		_ = p.cmd.Process.Kill()
		<-p.done
		t.Errorf("the assistant did not stop within 25s of SIGTERM")
	}
}
