package db

import (
	"context"
	"crypto/hmac"
	"crypto/pbkdf2"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"errors"
	"fmt"
	"net/url"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/rcss-labs/yumdrake/internal/config"
)

// The login roles the services connect as. Migration 00015 creates them
// without a login; SetServicePasswords gives them one.
const (
	OrchestratorRole = "yumdrake_orchestrator"
	RunnerRole       = "yumdrake_runner"
	AssistantRole    = "yumdrake_assistant"
)

const (
	scramIterations = 4096
	scramSaltBytes  = 16
)

// WithPassword returns rawURL with password as the URL's password. An empty
// password returns rawURL unchanged.
func WithPassword(rawURL string, password config.Secret) (string, error) {
	if password.Reveal() == "" {
		return rawURL, nil
	}
	u, err := url.Parse(rawURL)
	if err != nil {
		return "", fmt.Errorf("parse database URL: invalid URL")
	}
	username := ""
	if u.User != nil {
		username = u.User.Username()
	}
	u.User = url.UserPassword(username, password.Reveal())
	return u.String(), nil
}

// SetServicePasswords gives the orchestrator, runner and assistant roles a
// password and the right to log in, using the owner connection in ownerURL. An
// empty secret leaves that role as it is. The password goes to the server as a
// SCRAM-SHA-256 verifier computed here, so the plain value is never in a
// statement the server could log. Only role names are ever logged or returned
// in errors.
func SetServicePasswords(ctx context.Context, ownerURL string, orchestrator, runner, assistant config.Secret) error {
	conn, err := pgx.Connect(ctx, ownerURL)
	if err != nil {
		return redactedError("connect as the database owner", ownerURL, err)
	}
	defer func() { _ = conn.Close(context.WithoutCancel(ctx)) }()

	for _, entry := range []struct {
		role     string
		password config.Secret
	}{{OrchestratorRole, orchestrator}, {RunnerRole, runner}, {AssistantRole, assistant}} {
		if entry.password.Reveal() == "" {
			continue
		}
		salt := make([]byte, scramSaltBytes)
		if _, err := rand.Read(salt); err != nil {
			return fmt.Errorf("generate a salt for role %s: %w", entry.role, err)
		}
		if err := execRoleStatement(ctx, conn, scramStatement(entry.role, entry.password, salt)); err != nil {
			return fmt.Errorf("set the password of role %s: %w", entry.role, err)
		}
	}
	return nil
}

// execRoleStatement runs a statement that updates a role. Two sessions
// altering the same cluster-wide role at once make PostgreSQL answer "tuple
// concurrently updated" (XX000); that is retried a few times.
func execRoleStatement(ctx context.Context, conn *pgx.Conn, statement string) error {
	var err error
	for attempt := 0; attempt < 20; attempt++ {
		if _, err = conn.Exec(ctx, statement); err == nil {
			return nil
		}
		var pgErr *pgconn.PgError
		if !errors.As(err, &pgErr) || pgErr.Code != "XX000" {
			return err
		}
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-time.After(25 * time.Millisecond):
		}
	}
	return err
}

// scramStatement returns the ALTER ROLE statement that sets role's password to
// the SCRAM-SHA-256 verifier of password. It does not contain the password.
func scramStatement(role string, password config.Secret, salt []byte) string {
	return "ALTER ROLE " + pgx.Identifier{role}.Sanitize() +
		" LOGIN PASSWORD '" + strings.ReplaceAll(scramVerifier(password.Reveal(), salt), "'", "''") + "'"
}

// scramVerifier builds the PostgreSQL "SCRAM-SHA-256$iterations:salt$StoredKey:ServerKey"
// secret for password (RFC 5802 and RFC 7677). The password is used as given,
// without SASLprep, which PostgreSQL also falls back to for a password it cannot
// normalise.
func scramVerifier(password string, salt []byte) string {
	salted, err := pbkdf2.Key(sha256.New, password, salt, scramIterations, sha256.Size)
	if err != nil {
		// Only an invalid key length or a hash size can fail, and both are fixed.
		panic("pbkdf2: " + err.Error())
	}
	clientKey := hmacSHA256(salted, "Client Key")
	storedKey := sha256.Sum256(clientKey)
	serverKey := hmacSHA256(salted, "Server Key")
	encode := base64.StdEncoding.EncodeToString
	return fmt.Sprintf("SCRAM-SHA-256$%d:%s$%s:%s", scramIterations, encode(salt), encode(storedKey[:]), encode(serverKey))
}

func hmacSHA256(key []byte, message string) []byte {
	mac := hmac.New(sha256.New, key)
	mac.Write([]byte(message))
	return mac.Sum(nil)
}

// CheckServiceRole refuses a connection that is more powerful than a service
// should be: a superuser, a member of the role that owns audit_log (the role
// that runs migrations), and, for service "runner", a role with INSERT on
// api_tokens or any privilege on users. The schema must be migrated.
func CheckServiceRole(ctx context.Context, pool *pgxpool.Pool, service string) error {
	if service != "orchestrator" && service != "runner" {
		return fmt.Errorf("unknown service %q", service)
	}
	var (
		role                        string
		superuser, ownsAudit        bool
		insertsTokens, touchesUsers bool
	)
	err := pool.QueryRow(ctx, `
SELECT current_user::text,
       (SELECT rolsuper FROM pg_roles WHERE rolname = current_user),
       pg_has_role(current_user, (SELECT relowner FROM pg_class WHERE oid = 'public.audit_log'::regclass), 'MEMBER'),
       has_table_privilege(current_user, 'public.api_tokens', 'INSERT')
         OR has_any_column_privilege(current_user, 'public.api_tokens', 'INSERT'),
       has_table_privilege(current_user, 'public.users', 'SELECT, INSERT, UPDATE, DELETE, TRUNCATE, REFERENCES, TRIGGER')
         OR has_any_column_privilege(current_user, 'public.users', 'SELECT, INSERT, UPDATE, REFERENCES')`).
		Scan(&role, &superuser, &ownsAudit, &insertsTokens, &touchesUsers)
	if err != nil {
		return fmt.Errorf("check the database role: %w", err)
	}
	switch {
	case superuser:
		return fmt.Errorf("database role %q is a superuser", role)
	case ownsAudit:
		return fmt.Errorf("database role %q owns the schema (or is a member of the role that does)", role)
	case service == "runner" && insertsTokens:
		return fmt.Errorf("database role %q can insert into api_tokens", role)
	case service == "runner" && touchesUsers:
		return fmt.Errorf("database role %q has privileges on users", role)
	}
	return nil
}
