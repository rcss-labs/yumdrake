package db

import (
	"strings"
	"testing"

	"github.com/rcss-labs/yumdrake/internal/config"
)

func TestScramStatementHoldsNoPlainPassword(t *testing.T) {
	t.Parallel()
	const password = "correct horse battery staple"
	stmt := scramStatement("yumdrake_runner", config.Secret(password), []byte("0123456789abcdef"))

	if strings.Contains(stmt, password) {
		t.Fatalf("statement contains the plain password: %q", stmt)
	}
	const prefix = `ALTER ROLE "yumdrake_runner" LOGIN PASSWORD 'SCRAM-SHA-256$4096:`
	if !strings.HasPrefix(stmt, prefix) || !strings.HasSuffix(stmt, "'") {
		t.Fatalf("statement = %q, want it to start with %q and end with a quote", stmt, prefix)
	}
}

func TestScramStatementUsesTheSaltAndPassword(t *testing.T) {
	t.Parallel()
	salt := []byte("0123456789abcdef")
	a := scramStatement("yumdrake_runner", "one", salt)
	if a != scramStatement("yumdrake_runner", "one", salt) {
		t.Error("the same password and salt must give the same verifier")
	}
	if a == scramStatement("yumdrake_runner", "two", salt) {
		t.Error("a different password gave the same verifier")
	}
	if a == scramStatement("yumdrake_runner", "one", []byte("fedcba9876543210")) {
		t.Error("a different salt gave the same verifier")
	}
}

func TestWithPasswordSetsAndKeepsTheUser(t *testing.T) {
	t.Parallel()
	got, err := WithPassword("postgres://owner:old@db.example:5432/yumdrake?sslmode=disable", "p@ss/word") //nolint:gosec // a made-up URL
	if err != nil {
		t.Fatalf("WithPassword: %v", err)
	}
	if want := "postgres://owner:p%40ss%2Fword@db.example:5432/yumdrake?sslmode=disable"; got != want { //nolint:gosec // a made-up URL
		t.Errorf("got %q, want %q", got, want)
	}
	if same, _ := WithPassword("postgres://owner@db.example/x", ""); same != "postgres://owner@db.example/x" {
		t.Errorf("an empty password must leave the URL alone, got %q", same)
	}
}
