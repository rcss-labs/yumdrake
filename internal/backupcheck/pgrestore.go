package backupcheck

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"net/url"
	"os"
	"os/exec"
	"strings"
)

// stderrTailBytes is how much of pg_restore's stderr is kept for an error.
const stderrTailBytes = 4096

// PgRestore restores with the PostgreSQL pg_restore program. Its major version
// must be at least the one of the pg_dump that wrote the archive.
type PgRestore struct {
	// Path is the program to run; "" means "pg_restore" looked up in PATH.
	Path string
}

// Restore implements Restorer.
func (p PgRestore) Restore(ctx context.Context, dumpPath, targetURL string) error {
	program := p.Path
	if program == "" {
		program = "pg_restore"
	}

	u, err := url.Parse(targetURL)
	if err != nil {
		return errors.New("pg_restore: invalid target database URL")
	}
	var password string
	hasPassword := false
	if u.User != nil {
		password, hasPassword = u.User.Password()
		u.User = url.User(u.User.Username())
	}
	query := u.Query()
	if !hasPassword && query.Get("password") != "" {
		password, hasPassword = query.Get("password"), true
	}
	u.RawQuery = libpqQuery(query).Encode()

	cmd := exec.CommandContext(ctx, program, //nolint:gosec // the operator's configured pg_restore; arguments are not shell-interpreted
		"--no-owner",
		"--no-privileges",
		"--exit-on-error",
		"--dbname="+u.String(),
		dumpPath,
	)
	cmd.Env = os.Environ()
	if hasPassword {
		cmd.Env = withPgPassword(cmd.Env, password)
	}
	tail := &tailBuffer{limit: stderrTailBytes}
	cmd.Stderr = tail

	err = cmd.Run()
	if err == nil {
		return nil
	}
	if ctx.Err() != nil {
		// The context killed pg_restore: the restore was stopped, not judged bad.
		return fmt.Errorf("pg_restore stopped: %w", ctx.Err())
	}
	var exitErr *exec.ExitError
	if errors.As(err, &exitErr) {
		text := strings.TrimSpace(string(tail.Bytes()))
		if password != "" {
			text = strings.ReplaceAll(text, password, "xxxxx")
		}
		return fmt.Errorf("%w: pg_restore exit %d: %s", ErrRestoreFailed, exitErr.ExitCode(), text)
	}
	return fmt.Errorf("pg_restore: %w", err)
}

// libpqQueryParams are the URL query parameters libpq accepts and that carry
// no secret. pgx-only parameters (pool_max_conns, search_path, ...) make
// pg_restore reject the URL; password and sslpassword must not reach argv.
var libpqQueryParams = map[string]bool{
	"sslmode": true, "sslrootcert": true, "sslcert": true, "sslkey": true,
	"connect_timeout": true, "application_name": true, "target_session_attrs": true,
	"options": true, "host": true, "port": true, "sslnegotiation": true, "channel_binding": true,
}

// libpqQuery returns the allowed parameters of query.
func libpqQuery(query url.Values) url.Values {
	kept := url.Values{}
	for key, values := range query {
		if libpqQueryParams[key] {
			kept[key] = values
		}
	}
	return kept
}

// withPgPassword returns env without any PGPASSWORD entry, plus PGPASSWORD set
// to password, so the secret reaches pg_restore only through its environment.
func withPgPassword(env []string, password string) []string {
	out := make([]string, 0, len(env)+1)
	for _, kv := range env {
		if !strings.HasPrefix(kv, "PGPASSWORD=") {
			out = append(out, kv)
		}
	}
	return append(out, "PGPASSWORD="+password)
}

// tailBuffer keeps the last limit bytes written to it.
type tailBuffer struct {
	limit int
	buf   bytes.Buffer
}

func (t *tailBuffer) Write(p []byte) (int, error) {
	n := len(p)
	t.buf.Write(p)
	if extra := t.buf.Len() - t.limit; extra > 0 {
		t.buf.Next(extra)
	}
	return n, nil
}

func (t *tailBuffer) Bytes() []byte {
	return t.buf.Bytes()
}
