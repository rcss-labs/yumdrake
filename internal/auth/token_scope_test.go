package auth

import (
	"testing"

	"github.com/rcss-labs/yumdrake/internal/store"
)

func TestLimitedTokenNeedsBothTheOwnerAndItsOwnGrant(t *testing.T) {
	t.Parallel()
	dev := Target{Label: "dev", Environment: "dev-01", FolderID: 3}
	prod := Target{Label: "prod", Environment: "prod-01", FolderID: 3}
	grant := func(action, label string) store.Grant { return store.Grant{Action: action, Label: label} }
	limited := func(owner Principal, tokenGrants ...store.Grant) Principal {
		owner.Token = &TokenScope{Grants: tokenGrants}
		return owner
	}
	// What an administrator owner looks like to a limited token: Admin withheld, ownerAdmin kept.
	adminOwner := Principal{ownerAdmin: true}
	runnerOwner := Principal{Grants: []store.Grant{grant("run", "")}}

	tests := []struct {
		name      string
		principal Principal
		action    Action
		target    Target
		want      bool
	}{
		{"a token with no grants may still view", limited(runnerOwner), View, prod, true},
		{"a token with no grants may not run although its owner may", limited(runnerOwner), Run, dev, false},
		{"an administrator's token with no grants may do nothing but view", limited(adminOwner), ManageAccess, Target{}, false},
		{"a grant on the token the owner lacks does nothing", limited(Principal{}, grant("run", "")), Run, dev, false},
		{"both the owner and the token allow it", limited(runnerOwner, grant("run", "")), Run, dev, true},
		{"the token's scope narrows the owner's", limited(runnerOwner, grant("run", "dev")), Run, prod, false},
		{"inside the token's scope it works", limited(runnerOwner, grant("run", "dev")), Run, dev, true},
		{"an administrator's token is held to its grants", limited(adminOwner, grant("run", "dev")), Run, prod, false},
		{"an administrator's token may act inside its grants", limited(adminOwner, grant("run", "dev")), Run, dev, true},
		{"another action is not covered", limited(adminOwner, grant("run", "dev")), Cancel, dev, false},
		{"the token's own grant implies like a group's", limited(adminOwner, grant("manage_inventory", "")), ViewInventory, Target{}, true},
		{"an unknown action is refused", limited(adminOwner, grant("bogus", "")), Action("bogus"), Target{}, false},
		{"a full token acts as its owner", Principal{Token: &TokenScope{Full: true}, Grants: runnerOwner.Grants}, Run, prod, true},
		{"a full token of an administrator keeps admin power", Principal{Token: &TokenScope{Full: true}, Admin: true}, ManageAccess, Target{}, true},
		{"a full token does not gain what its owner lacks", Principal{Token: &TokenScope{Full: true}}, Run, dev, false},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			if got := tc.principal.Can(tc.action, tc.target); got != tc.want {
				t.Errorf("Can(%s, %+v) = %v, want %v", tc.action, tc.target, got, tc.want)
			}
		})
	}
}

func TestLimitedTokenGrantOnAFolderCoversTheFoldersBelow(t *testing.T) {
	t.Parallel()
	below := store.Grant{Action: "run", FolderID: 9} // the copy Resolve makes for a folder inside folder 3
	p := Principal{ownerAdmin: true, Token: &TokenScope{
		Grants:    []store.Grant{{Action: "run", FolderID: 3}},
		inherited: []store.Grant{below},
	}}
	if !p.Can(Run, Target{FolderID: 3}) || !p.Can(Run, Target{FolderID: 9}) {
		t.Errorf("a grant on folder 3 must cover folder 3 and the folder below it")
	}
	if p.Can(Run, Target{FolderID: 4}) {
		t.Errorf("a grant on folder 3 covers an unrelated folder")
	}
}

func TestCanSomewhereOfALimitedToken(t *testing.T) {
	t.Parallel()
	owner := Principal{ownerAdmin: true}
	none := owner
	none.Token = &TokenScope{}
	if none.CanSomewhere(Freeze) {
		t.Errorf("a limited token with no grants holds freeze somewhere")
	}
	if !none.CanSomewhere(View) {
		t.Errorf("view is held by every principal")
	}
	scoped := owner
	scoped.Token = &TokenScope{Grants: []store.Grant{{Action: "freeze", Label: "dev"}}}
	if !scoped.CanSomewhere(Freeze) || scoped.CanSomewhere(LiftFreeze) {
		t.Errorf("CanSomewhere must follow the token's own grants")
	}
	// The owner must hold it too.
	powerless := Principal{Token: &TokenScope{Grants: []store.Grant{{Action: "freeze"}}}}
	if powerless.CanSomewhere(Freeze) {
		t.Errorf("a token grant the owner lacks was honoured")
	}
}

func TestLimitedAndMayApproveRunStartedBy(t *testing.T) {
	t.Parallel()
	if (Principal{}).Limited() || (Principal{Token: &TokenScope{Full: true}}).Limited() {
		t.Errorf("a session and a full token are not limited")
	}
	if !(Principal{Token: &TokenScope{}}).Limited() {
		t.Errorf("a token that is not full is limited")
	}
	// An administrator's limited token has no administrator's right to approve its own run.
	p := Principal{UserID: 5, ownerAdmin: true, Token: &TokenScope{Grants: []store.Grant{{Action: "approve"}}}}
	if p.MayApproveRunStartedBy(5, Target{}) {
		t.Errorf("a limited token approved a run its owner started")
	}
	if !p.MayApproveRunStartedBy(6, Target{}) {
		t.Errorf("a limited token with approve could not approve someone else's run")
	}
}

func TestKnownAction(t *testing.T) {
	t.Parallel()
	for _, name := range []string{"run", "view", "manage_access", "lift_freeze"} {
		if !KnownAction(name) {
			t.Errorf("KnownAction(%q) = false", name)
		}
	}
	for _, name := range []string{"", "RUN", "delete_everything"} {
		if KnownAction(name) {
			t.Errorf("KnownAction(%q) = true", name)
		}
	}
}
