//go:build integration

package auth

import (
	"context"
	"errors"
	"fmt"
	"testing"
	"time"

	"github.com/rcss-labs/yumdrake/internal/db"
	"github.com/rcss-labs/yumdrake/internal/store"
	"github.com/rcss-labs/yumdrake/internal/testutil/testdb"
)

func newPool(t *testing.T) store.DBTX {
	t.Helper()
	ctx := context.Background()
	url := testdb.New(t)
	if err := db.Migrate(ctx, url); err != nil {
		t.Fatalf("Migrate: %v", err)
	}
	pool, err := db.Open(ctx, url)
	if err != nil {
		t.Fatalf("Open: %v", err)
	}
	t.Cleanup(pool.Close)
	return pool
}

func TestResolve(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	pool := newPool(t)

	mustUser := func(email string) store.User {
		t.Helper()
		u, err := store.CreateLocalUser(ctx, pool, email, email, "local", "hash-not-for-principal")
		if err != nil {
			t.Fatalf("CreateLocalUser: %v", err)
		}
		return u
	}
	mustGroup := func(name string, admin bool) store.Group {
		t.Helper()
		g, err := store.CreateGroup(ctx, pool, name, admin)
		if err != nil {
			t.Fatalf("CreateGroup: %v", err)
		}
		return g
	}
	mustGrant := func(g store.Grant) {
		t.Helper()
		if _, err := store.CreateGrant(ctx, pool, g); err != nil {
			t.Fatalf("CreateGrant: %v", err)
		}
	}

	t.Run("unions grants from two groups", func(t *testing.T) {
		u := mustUser("two-groups@example.com")
		runners := mustGroup("runners", false)
		cancellers := mustGroup("cancellers", false)
		mustGrant(store.Grant{GroupID: runners.ID, Action: "run", Label: "dev"})
		mustGrant(store.Grant{GroupID: cancellers.ID, Action: "cancel"})
		if err := store.SetManualMembership(ctx, pool, u.ID, runners.ID, true); err != nil {
			t.Fatal(err)
		}
		// An IdP membership counts like a manual one.
		if err := store.ReplaceIDPMemberships(ctx, pool, u.ID, []int64{cancellers.ID}); err != nil {
			t.Fatal(err)
		}

		p, err := Resolve(ctx, pool, u.ID, "session")
		if err != nil {
			t.Fatalf("Resolve: %v", err)
		}
		if p.UserID != u.ID || p.Email != u.Email || p.Name != u.Name || p.Via != "session" || p.Admin {
			t.Fatalf("principal = %+v", p)
		}
		dev := Target{Label: "dev", Environment: "e", FolderID: 1}
		if !p.Can(Run, dev) || !p.Can(Cancel, dev) || p.Can(Approve, dev) || p.Can(Run, Target{Label: "prod"}) {
			t.Fatalf("grants not unioned correctly: %+v", p.Grants)
		}
	})

	t.Run("admin through an admin group", func(t *testing.T) {
		u := mustUser("admin@example.com")
		admins := mustGroup("admins", true)
		if err := store.SetManualMembership(ctx, pool, u.ID, admins.ID, true); err != nil {
			t.Fatal(err)
		}
		p, err := Resolve(ctx, pool, u.ID, "token")
		if err != nil {
			t.Fatalf("Resolve: %v", err)
		}
		if !p.Admin || p.Via != "token" || !p.Can(ManageAccess, Target{}) {
			t.Fatalf("principal = %+v, want admin", p)
		}
	})

	t.Run("disabled user", func(t *testing.T) {
		u := mustUser("disabled@example.com")
		if err := store.SetDisabled(ctx, pool, u.ID, true); err != nil {
			t.Fatal(err)
		}
		if _, err := Resolve(ctx, pool, u.ID, "session"); !errors.Is(err, ErrDisabled) {
			t.Fatalf("error = %v, want ErrDisabled", err)
		}
	})

	t.Run("unknown user", func(t *testing.T) {
		if _, err := Resolve(ctx, pool, 999999999, "session"); !errors.Is(err, store.ErrNotFound) {
			t.Fatalf("error = %v, want store.ErrNotFound", err)
		}
	})

	t.Run("a user with no groups only views", func(t *testing.T) {
		u := mustUser(fmt.Sprintf("plain-%d@example.com", time.Now().UnixNano()))
		p, err := Resolve(ctx, pool, u.ID, "session")
		if err != nil || p.Admin || len(p.Grants) != 0 || !p.Can(View, Target{}) || p.Can(Run, Target{}) {
			t.Fatalf("principal = %+v, err = %v", p, err)
		}
	})
}

func TestResolvedGrantOnAFolderCoversTheFoldersBelowItOnly(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	pool := newPool(t)
	backend, err := store.CreateFolder(ctx, pool, "Backend")
	if err != nil {
		t.Fatal(err)
	}
	payments, err := store.CreateFolderUnder(ctx, pool, "Payments", backend.ID)
	if err != nil {
		t.Fatal(err)
	}
	cards, err := store.CreateFolderUnder(ctx, pool, "Cards", payments.ID)
	if err != nil {
		t.Fatal(err)
	}
	frontend, err := store.CreateFolder(ctx, pool, "Frontend")
	if err != nil {
		t.Fatal(err)
	}

	principalWith := func(email string, grants ...store.Grant) Principal {
		t.Helper()
		u, err := store.CreateLocalUser(ctx, pool, email, email, "local", "hash")
		if err != nil {
			t.Fatal(err)
		}
		g, err := store.CreateGroup(ctx, pool, "g-"+email, false)
		if err != nil {
			t.Fatal(err)
		}
		if err := store.SetManualMembership(ctx, pool, u.ID, g.ID, true); err != nil {
			t.Fatal(err)
		}
		for _, grant := range grants {
			grant.GroupID = g.ID
			if _, err := store.CreateGrant(ctx, pool, grant); err != nil {
				t.Fatal(err)
			}
		}
		p, err := Resolve(ctx, pool, u.ID, "session")
		if err != nil {
			t.Fatal(err)
		}
		return p
	}
	in := func(f store.Folder) Target { return Target{Label: "dev", Environment: "e1", FolderID: f.ID} }

	for _, action := range []Action{Run, Cancel, Restore, Approve, ViewLogs, ManageJobs} {
		parentHolder := principalWith("parent-"+string(action)+"@example.com", store.Grant{Action: string(action), FolderID: backend.ID})
		for name, folder := range map[string]store.Folder{"the folder": backend, "a child": payments, "a grandchild": cards} {
			if !parentHolder.Can(action, in(folder)) {
				t.Errorf("%s on Backend does not cover %s", action, name)
			}
		}
		if parentHolder.Can(action, in(frontend)) {
			t.Errorf("%s on Backend covers the sibling folder Frontend", action)
		}
	}

	childHolder := principalWith("child@example.com", store.Grant{Action: "run", FolderID: payments.ID})
	if childHolder.Can(Run, in(backend)) {
		t.Error("a run grant on Backend/Payments covers the parent Backend")
	}
	if !childHolder.Can(Run, in(cards)) || !childHolder.Can(Run, in(payments)) {
		t.Error("a run grant on Backend/Payments does not cover itself and its child")
	}

	// manage_jobs on a folder reaches that folder's subtree and nothing unscoped.
	manager := principalWith("manager@example.com", store.Grant{Action: "manage_jobs", FolderID: backend.ID})
	if !manager.Can(ManageJobs, Target{FolderID: payments.ID}) || manager.Can(ManageJobs, Target{FolderID: frontend.ID}) || manager.Can(ManageJobs, Target{}) {
		t.Error("manage_jobs on Backend must cover Backend/Payments, not Frontend and not the unscoped target")
	}
}
