//go:build integration

package auth

import (
	"context"
	"testing"
	"time"

	"github.com/rcss-labs/yumdrake/internal/store"
)

func TestResolveTokenLimitsAnAdministratorsTokenToItsGrants(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	pool := newPool(t)
	owner, err := store.CreateLocalUser(ctx, pool, "admin-owner@example.com", "Admin", "local", "hash")
	if err != nil {
		t.Fatalf("CreateLocalUser: %v", err)
	}
	admins, err := store.CreateGroup(ctx, pool, "admins", true)
	if err != nil {
		t.Fatalf("CreateGroup: %v", err)
	}
	if err := store.SetManualMembership(ctx, pool, owner.ID, admins.ID, true); err != nil {
		t.Fatalf("SetManualMembership: %v", err)
	}
	parent, err := store.CreateFolder(ctx, pool, "parent")
	if err != nil {
		t.Fatalf("CreateFolder: %v", err)
	}
	child, err := store.CreateFolderUnder(ctx, pool, "child", parent.ID)
	if err != nil {
		t.Fatalf("CreateFolderUnder: %v", err)
	}
	sibling, err := store.CreateFolder(ctx, pool, "sibling")
	if err != nil {
		t.Fatalf("CreateFolder: %v", err)
	}
	resolve := func(perms store.TokenPermissions) Principal {
		t.Helper()
		_, tok, err := NewToken(ctx, pool, owner.ID, "t", time.Hour, time.Now(), perms)
		if err != nil {
			t.Fatalf("NewToken: %v", err)
		}
		// The token as the request path reads it back from the database.
		stored, err := store.TokenByID(ctx, pool, tok.ID)
		if err != nil {
			t.Fatalf("TokenByID: %v", err)
		}
		p, err := ResolveToken(ctx, pool, stored)
		if err != nil {
			t.Fatalf("ResolveToken: %v", err)
		}
		return p
	}

	full := resolve(store.TokenPermissions{FullAccess: true})
	if !full.Admin || !full.Can(ManageAccess, Target{}) || full.Limited() || full.Via != "token" || full.TokenID == 0 {
		t.Errorf("full token principal = %+v", full)
	}

	limited := resolve(store.TokenPermissions{Grants: []store.Grant{{Action: "run", FolderID: parent.ID}}})
	if limited.Admin || !limited.Limited() || limited.Token.ReadOnly {
		t.Errorf("limited principal = %+v: Admin must be withheld", limited)
	}
	if !limited.Can(Run, Target{FolderID: parent.ID}) || !limited.Can(Run, Target{FolderID: child.ID}) {
		t.Errorf("a grant on a folder must cover the folder and the folders below it")
	}
	if limited.Can(Run, Target{FolderID: sibling.ID}) || limited.Can(Run, Target{}) || limited.Can(Cancel, Target{FolderID: parent.ID}) || limited.Can(ManageAccess, Target{}) {
		t.Errorf("a limited token reached beyond its grant")
	}
	if len(limited.Grants) != 0 {
		t.Errorf("the owner's grants = %v, want none (the administrator has no grants)", limited.Grants)
	}

	empty := resolve(store.TokenPermissions{ReadOnly: true})
	if empty.Can(Run, Target{}) || !empty.Can(View, Target{}) || !empty.Token.ReadOnly {
		t.Errorf("a limited token with no grants must hold view only: %+v", empty.Token)
	}
}
