//go:build integration

package store

import (
	"context"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
)

// statementCounter counts the statements sent through it.
type statementCounter struct {
	DBTX
	statements int
}

func (c *statementCounter) Exec(ctx context.Context, sql string, args ...any) (pgconn.CommandTag, error) {
	c.statements++
	return c.DBTX.Exec(ctx, sql, args...)
}

func (c *statementCounter) Query(ctx context.Context, sql string, args ...any) (pgx.Rows, error) {
	c.statements++
	return c.DBTX.Query(ctx, sql, args...)
}

func (c *statementCounter) QueryRow(ctx context.Context, sql string, args ...any) pgx.Row {
	c.statements++
	return c.DBTX.QueryRow(ctx, sql, args...)
}

func TestTokenReadsTakeFlagsAndGrantsFromOneStatement(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	pool := newPool(t)
	owner, err := CreateLocalUser(ctx, pool, "snapshot-owner@example.com", "Owner", "local", "h")
	if err != nil {
		t.Fatalf("CreateLocalUser: %v", err)
	}
	folder := newFolder(t, pool, "snapshot-folder")
	cases := map[string]struct {
		hash  []byte
		perms TokenPermissions
		want  []Grant
	}{
		"no grants": {[]byte{41, 1}, TokenPermissions{ReadOnly: true}, []Grant{}},
		"one grant": {[]byte{41, 2}, TokenPermissions{Grants: []Grant{{Action: "run", Environment: "dev-01"}}},
			[]Grant{{Action: "run", Environment: "dev-01"}}},
		"several grants, one in a folder": {[]byte{41, 3}, TokenPermissions{Grants: []Grant{
			{Action: "run", Label: "dev"}, {Action: "cancel", FolderID: folder.ID}, {Action: "view_logs"}}},
			[]Grant{{Action: "run", Label: "dev"}, {Action: "cancel", FolderID: folder.ID}, {Action: "view_logs"}}},
	}
	ids := map[string]int64{}
	for name, tc := range cases {
		created, err := CreateToken(ctx, pool, owner.ID, name, tc.hash, time.Time{}, tc.perms)
		if err != nil {
			t.Fatalf("%s: CreateToken: %v", name, err)
		}
		ids[name] = created.ID
	}

	assertToken := func(name, via string, got Token, statements int) {
		t.Helper()
		tc := cases[name]
		if statements != 1 {
			t.Errorf("%s via %s: %d statements, want 1 so flags and grants share a snapshot", name, via, statements)
		}
		if got.ID != ids[name] || got.FullAccess || got.ReadOnly != tc.perms.ReadOnly || len(got.Grants) != len(tc.want) {
			t.Fatalf("%s via %s: token = %+v", name, via, got)
		}
		if len(tc.want) == 0 && got.Grants == nil {
			t.Errorf("%s via %s: Grants is nil, want an empty list", name, via)
		}
		for i, want := range tc.want {
			g := got.Grants[i]
			if g.ID == 0 || g.GroupID != 0 || g.Action != want.Action || g.Label != want.Label || g.Environment != want.Environment || g.FolderID != want.FolderID {
				t.Errorf("%s via %s: grant %d = %+v, want %+v (in insertion order)", name, via, i, g, want)
			}
		}
	}
	for name, tc := range cases {
		counter := &statementCounter{DBTX: pool}
		got, err := TokenByHash(ctx, counter, tc.hash)
		if err != nil {
			t.Fatalf("%s: TokenByHash: %v", name, err)
		}
		assertToken(name, "TokenByHash", got, counter.statements)

		counter = &statementCounter{DBTX: pool}
		if got, err = TokenByID(ctx, counter, ids[name]); err != nil {
			t.Fatalf("%s: TokenByID: %v", name, err)
		}
		assertToken(name, "TokenByID", got, counter.statements)
	}

	counter := &statementCounter{DBTX: pool}
	listed, err := ListTokens(ctx, counter, owner.ID)
	if err != nil || len(listed) != len(cases) {
		t.Fatalf("ListTokens = %+v, %v", listed, err)
	}
	if counter.statements != 1 {
		t.Errorf("ListTokens: %d statements, want 1", counter.statements)
	}
	for _, got := range listed {
		assertToken(got.Name, "ListTokens", got, 1)
	}

	counter = &statementCounter{DBTX: pool}
	active, err := ListActiveTokensWithOwners(ctx, counter)
	if err != nil {
		t.Fatalf("ListActiveTokensWithOwners: %v", err)
	}
	if counter.statements != 1 {
		t.Errorf("ListActiveTokensWithOwners: %d statements, want 1", counter.statements)
	}
	seen := 0
	for _, entry := range active {
		if _, ours := ids[entry.Name]; ours && entry.UserID == owner.ID {
			seen++
			assertToken(entry.Name, "ListActiveTokensWithOwners", entry.Token, 1)
			if entry.OwnerEmail != "snapshot-owner@example.com" {
				t.Errorf("owner email = %q", entry.OwnerEmail)
			}
		}
	}
	if seen != len(cases) {
		t.Errorf("ListActiveTokensWithOwners found %d of our %d tokens", seen, len(cases))
	}
}
