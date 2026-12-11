//go:build integration

package store

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"
)

func groupNames(groups []Group) map[string]bool {
	out := map[string]bool{}
	for _, g := range groups {
		out[g.Name] = true
	}
	return out
}

func TestUserEmailIsCaseInsensitivelyUnique(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	pool := newPool(t)

	u, err := CreateLocalUser(ctx, pool, "Alice@Example.COM", "Alice", "local", "hash")
	if err != nil {
		t.Fatalf("CreateLocalUser: %v", err)
	}
	if u.Email != "alice@example.com" || u.Source != "local" {
		t.Fatalf("user = %+v, want lower-case email", u)
	}
	if _, err := CreateLocalUser(ctx, pool, "ALICE@example.com", "Other", "local", "hash"); !errors.Is(err, ErrDuplicate) {
		t.Fatalf("second create error = %v, want ErrDuplicate", err)
	}
	if _, err := UpsertSAMLUser(ctx, pool, "alice@EXAMPLE.com", "SAML Alice", time.Now()); !errors.Is(err, ErrDuplicate) {
		t.Fatalf("SAML upsert over a local user error = %v, want ErrDuplicate", err)
	}
	if _, err := CreateLocalUser(ctx, pool, "x@example.com", "X", "saml", "hash"); !errors.Is(err, ErrInvalid) {
		t.Fatalf("source saml error = %v, want ErrInvalid", err)
	}
	// The CHECK constraint refuses a mixed-case email even around the store.
	if _, err := pool.Exec(ctx, "INSERT INTO users (email, source) VALUES ('Mixed@Example.com', 'local')"); err == nil {
		t.Fatal("raw insert of a mixed-case email succeeded")
	}
	got, err := UserByEmail(ctx, pool, "ALICE@example.com")
	if err != nil || got.ID != u.ID {
		t.Fatalf("UserByEmail = %+v, %v", got, err)
	}
	if hash, err := PasswordHash(ctx, pool, u.ID); err != nil || hash != "hash" {
		t.Fatalf("PasswordHash = %q, %v", hash, err)
	}
}

func TestUpsertSAMLUserUpdatesNameAndLastLogin(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	pool := newPool(t)

	first := nanosecondNow()
	u, err := UpsertSAMLUser(ctx, pool, "Bob@Example.com", "Bob", first)
	if err != nil {
		t.Fatalf("first upsert: %v", err)
	}
	if u.Source != "saml" || u.LastLoginAt == nil || !u.LastLoginAt.Equal(micro(first)) {
		t.Fatalf("first user = %+v", u)
	}
	second := first.Add(time.Hour)
	again, err := UpsertSAMLUser(ctx, pool, "bob@example.com", "Robert", second)
	if err != nil {
		t.Fatalf("second upsert: %v", err)
	}
	if again.ID != u.ID || again.Name != "Robert" || !again.LastLoginAt.Equal(micro(second)) {
		t.Fatalf("second user = %+v", again)
	}
	if !again.CreatedAt.Equal(u.CreatedAt) {
		t.Fatalf("created_at changed: %v vs %v", again.CreatedAt, u.CreatedAt)
	}
	if _, err := PasswordHash(ctx, pool, u.ID); !errors.Is(err, ErrNotFound) {
		t.Fatalf("PasswordHash of SAML user = %v, want ErrNotFound", err)
	}
	if err := SetDisabled(ctx, pool, u.ID, true); err != nil {
		t.Fatalf("SetDisabled: %v", err)
	}
	// A disabled flag survives later logins.
	again, err = UpsertSAMLUser(ctx, pool, "bob@example.com", "Robert", second.Add(time.Hour))
	if err != nil || !again.Disabled {
		t.Fatalf("after login: %+v, %v", again, err)
	}
	if err := SetDisabled(ctx, pool, 999999, true); !errors.Is(err, ErrNotFound) {
		t.Fatalf("SetDisabled unknown = %v, want ErrNotFound", err)
	}
	users, err := ListUsers(ctx, pool)
	if err != nil || len(users) != 1 {
		t.Fatalf("ListUsers = %+v, %v", users, err)
	}
}

func TestReplaceIDPMembershipsKeepsManualOnes(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	pool := newPool(t)

	u, err := UpsertSAMLUser(ctx, pool, "carol@example.com", "Carol", time.Now())
	if err != nil {
		t.Fatalf("user: %v", err)
	}
	var ids = map[string]int64{}
	for _, n := range []string{"A", "B", "C"} {
		g, err := CreateGroup(ctx, pool, n, false)
		if err != nil {
			t.Fatalf("CreateGroup %s: %v", n, err)
		}
		ids[n] = g.ID
	}
	if _, err := CreateGroup(ctx, pool, "a", false); !errors.Is(err, ErrDuplicate) {
		t.Fatalf("group name case-insensitive duplicate = %v, want ErrDuplicate", err)
	}
	if err := SetManualMembership(ctx, pool, u.ID, ids["A"], true); err != nil {
		t.Fatalf("manual A: %v", err)
	}
	if err := ReplaceIDPMemberships(ctx, pool, u.ID, []int64{ids["B"]}); err != nil {
		t.Fatalf("idp B: %v", err)
	}
	// Manual and idp membership of the same group coexist.
	if err := SetManualMembership(ctx, pool, u.ID, ids["B"], true); err != nil {
		t.Fatalf("manual B: %v", err)
	}
	if err := ReplaceIDPMemberships(ctx, pool, u.ID, []int64{ids["C"], ids["C"]}); err != nil {
		t.Fatalf("idp C: %v", err)
	}
	groups, err := GroupsOfUser(ctx, pool, u.ID)
	if err != nil {
		t.Fatalf("GroupsOfUser: %v", err)
	}
	got := groupNames(groups)
	if len(groups) != 3 || !got["A"] || !got["B"] || !got["C"] {
		t.Fatalf("groups = %+v, want A (manual), B (manual) and C (idp)", groups)
	}
	// Removing the manual B membership leaves no B because the idp one was replaced.
	if err := SetManualMembership(ctx, pool, u.ID, ids["B"], false); err != nil {
		t.Fatalf("unset manual B: %v", err)
	}
	if err := ReplaceIDPMemberships(ctx, pool, u.ID, nil); err != nil {
		t.Fatalf("idp none: %v", err)
	}
	groups, _ = GroupsOfUser(ctx, pool, u.ID)
	if got := groupNames(groups); len(groups) != 1 || !got["A"] {
		t.Fatalf("groups = %+v, want only A", groups)
	}
	if err := ReplaceIDPMemberships(ctx, pool, u.ID, []int64{424242}); !errors.Is(err, ErrInvalidReference) {
		t.Fatalf("unknown group = %v, want ErrInvalidReference", err)
	}

	if err := SetIDPMapping(ctx, pool, "idp-admins", ids["A"]); err != nil {
		t.Fatalf("SetIDPMapping: %v", err)
	}
	if err := SetIDPMapping(ctx, pool, "idp-admins", ids["B"]); err != nil {
		t.Fatalf("SetIDPMapping again: %v", err)
	}
	m, err := ListIDPMappings(ctx, pool)
	if err != nil || len(m) != 1 || m["idp-admins"] != ids["B"] {
		t.Fatalf("mappings = %v, %v", m, err)
	}
	if err := DeleteIDPMapping(ctx, pool, "idp-admins"); err != nil {
		t.Fatalf("DeleteIDPMapping: %v", err)
	}
	if err := DeleteIDPMapping(ctx, pool, "idp-admins"); !errors.Is(err, ErrNotFound) {
		t.Fatalf("second delete = %v, want ErrNotFound", err)
	}
	if err := SetGroupAdmin(ctx, pool, ids["A"], true); err != nil {
		t.Fatalf("SetGroupAdmin: %v", err)
	}
	all, _ := ListGroups(ctx, pool)
	if len(all) != 3 || !all[0].Admin || all[0].Name != "A" {
		t.Fatalf("ListGroups = %+v", all)
	}
}

func TestGrantValidation(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	pool := newPool(t)
	g, err := CreateGroup(ctx, pool, "ops", false)
	if err != nil {
		t.Fatalf("CreateGroup: %v", err)
	}
	f, err := CreateFolder(ctx, pool, "payments")
	if err != nil {
		t.Fatalf("CreateFolder: %v", err)
	}

	invalid := map[string]Grant{
		"unknown action":            {GroupID: g.ID, Action: "destroy"},
		"malformed label":           {GroupID: g.ID, Action: "run", Label: "Bad Label"},
		"label and environment":     {GroupID: g.ID, Action: "run", Label: "dev", Environment: "eu"},
		"scoped manage_access":      {GroupID: g.ID, Action: "manage_access", Label: "dev"},
		"foldered manage_jobs":      {GroupID: g.ID, Action: "manage_jobs", FolderID: f.ID},
		"environment view_audit":    {GroupID: g.ID, Action: "view_audit", Environment: "eu"},
		"scoped manage_secrets":     {GroupID: g.ID, Action: "manage_secrets", Label: "dev"},
		"foldered manage_secrets":   {GroupID: g.ID, Action: "manage_secrets", FolderID: f.ID},
		"scoped view_inventory":     {GroupID: g.ID, Action: "view_inventory", Label: "dev"},
		"foldered manage_inventory": {GroupID: g.ID, Action: "manage_inventory", FolderID: f.ID},
		"scoped view_secrets":       {GroupID: g.ID, Action: "view_secrets", Environment: "eu"},
		"view is never a grant":     {GroupID: g.ID, Action: "view"},
		"empty action":              {GroupID: g.ID},
		"negative folder":           {GroupID: g.ID, Action: "run", FolderID: -1},
	}
	for name, grant := range invalid {
		if _, err := CreateGrant(ctx, pool, grant); !errors.Is(err, ErrInvalid) {
			t.Errorf("%s: error = %v, want ErrInvalid", name, err)
		}
	}
	// The store's own check names the label; the database CHECK would not.
	if err := validateGrant(Grant{GroupID: g.ID, Action: "run", Label: "Bad Label"}); !errors.Is(err, ErrInvalid) || !strings.Contains(err.Error(), `"Bad Label"`) {
		t.Errorf("validateGrant(Bad Label) = %v, want ErrInvalid naming the label", err)
	}
	// The CHECK constraints refuse the same rows when Go validation is bypassed.
	if _, err := pool.Exec(ctx, "INSERT INTO grants (group_id, action, label) VALUES ($1, 'manage_access', 'dev')", g.ID); err == nil {
		t.Error("raw scoped manage_access insert succeeded")
	}
	if _, err := pool.Exec(ctx, "INSERT INTO grants (group_id, action) VALUES ($1, 'view')", g.ID); err == nil {
		t.Error("raw view grant insert succeeded")
	}
	if _, err := pool.Exec(ctx, "INSERT INTO grants (group_id, action) VALUES ($1, 'manage_secrets')", g.ID); err != nil {
		t.Errorf("raw manage_secrets grant insert: %v", err)
	}
	if _, err := pool.Exec(ctx, "INSERT INTO grants (group_id, action, label) VALUES ($1, 'manage_secrets', 'dev')", g.ID); err == nil {
		t.Error("raw scoped manage_secrets insert succeeded")
	}
	if _, err := pool.Exec(ctx, "DELETE FROM grants WHERE group_id = $1 AND action = 'manage_secrets'", g.ID); err != nil {
		t.Fatalf("remove the raw manage_secrets grant: %v", err)
	}
	for _, action := range []string{"view_inventory", "manage_inventory", "view_secrets"} {
		if _, err := pool.Exec(ctx, "INSERT INTO grants (group_id, action) VALUES ($1, $2)", g.ID, action); err != nil {
			t.Errorf("raw %s grant insert: %v", action, err)
		}
		if _, err := pool.Exec(ctx, "INSERT INTO grants (group_id, action, label) VALUES ($1, $2, 'dev')", g.ID, action); err == nil {
			t.Errorf("raw scoped %s insert succeeded", action)
		}
	}
	if _, err := pool.Exec(ctx, "DELETE FROM grants WHERE group_id = $1 AND action IN ('view_inventory', 'manage_inventory', 'view_secrets')", g.ID); err != nil {
		t.Fatalf("remove the raw grants: %v", err)
	}

	for name, grant := range map[string]Grant{
		"unscoped manage_schedules":     {GroupID: g.ID, Action: "manage_schedules"},
		"label manage_schedules":        {GroupID: g.ID, Action: "manage_schedules", Label: "dev"},
		"environment manage_schedules":  {GroupID: g.ID, Action: "manage_schedules", Environment: "eu"},
		"foldered manage_schedules":     {GroupID: g.ID, Action: "manage_schedules", FolderID: f.ID},
		"label+folder manage_schedules": {GroupID: g.ID, Action: "manage_schedules", Label: "dev", FolderID: f.ID},
	} {
		created, err := CreateGrant(ctx, pool, grant)
		if err != nil {
			t.Errorf("%s: %v", name, err)
			continue
		}
		if err := DeleteGrant(ctx, pool, created.ID); err != nil {
			t.Fatalf("remove %s: %v", name, err)
		}
	}

	valid, err := CreateGrant(ctx, pool, Grant{GroupID: g.ID, Action: "run", Label: "dev", FolderID: f.ID})
	if err != nil {
		t.Fatalf("valid grant: %v", err)
	}
	if valid.ID == 0 || valid.Label != "dev" || valid.FolderID != f.ID || valid.Environment != "" {
		t.Fatalf("stored grant = %+v", valid)
	}
	if _, err := CreateGrant(ctx, pool, Grant{GroupID: g.ID, Action: "run", Label: "dev", FolderID: f.ID}); !errors.Is(err, ErrDuplicate) {
		t.Fatalf("duplicate grant = %v, want ErrDuplicate", err)
	}
	// Any well-formed label is saved, and '' still means any label.
	for _, label := range []string{"staging-eu", ""} {
		if saved, err := CreateGrant(ctx, pool, Grant{GroupID: g.ID, Action: "cancel", Label: label}); err != nil || saved.Label != label {
			t.Fatalf("grant with label %q = %+v, %v, want it saved", label, saved, err)
		}
	}
	// Two unscoped duplicates are also caught (NULL folder).
	if _, err := CreateGrant(ctx, pool, Grant{GroupID: g.ID, Action: "manage_jobs"}); err != nil {
		t.Fatalf("manage_jobs: %v", err)
	}
	if _, err := CreateGrant(ctx, pool, Grant{GroupID: g.ID, Action: "manage_jobs"}); !errors.Is(err, ErrDuplicate) {
		t.Fatalf("duplicate unscoped grant = %v, want ErrDuplicate", err)
	}
	if _, err := CreateGrant(ctx, pool, Grant{GroupID: g.ID, Action: "run", FolderID: 99999}); !errors.Is(err, ErrInvalidReference) {
		t.Fatalf("unknown folder = %v, want ErrInvalidReference", err)
	}
	if _, err := CreateGrant(ctx, pool, Grant{GroupID: 99999, Action: "run"}); !errors.Is(err, ErrInvalidReference) {
		t.Fatalf("unknown group = %v, want ErrInvalidReference", err)
	}
	if err := DeleteGrant(ctx, pool, valid.ID); err != nil {
		t.Fatalf("DeleteGrant: %v", err)
	}
	if err := DeleteGrant(ctx, pool, valid.ID); !errors.Is(err, ErrNotFound) {
		t.Fatalf("second delete = %v, want ErrNotFound", err)
	}
	// manage_jobs plus the two cancel grants saved above.
	if list, err := ListGrants(ctx, pool); err != nil || len(list) != 3 {
		t.Fatalf("ListGrants = %+v, %v", list, err)
	}
}

func TestGrantLabelFormatIsEnforcedByTheDatabase(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	pool := newPool(t)
	g, err := CreateGroup(ctx, pool, "ops", false)
	if err != nil {
		t.Fatalf("CreateGroup: %v", err)
	}
	if _, err := pool.Exec(ctx, "INSERT INTO grants (group_id, action, label) VALUES ($1, 'run', 'staging-eu')", g.ID); err != nil {
		t.Errorf("raw insert of a custom label: %v", err)
	}
	if _, err := pool.Exec(ctx, "INSERT INTO grants (group_id, action, label) VALUES ($1, 'run', 'Bad Label')", g.ID); err == nil {
		t.Error("raw insert of a malformed label succeeded")
	}
}

func TestGrantsOfUserUnionsGroupGrants(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	pool := newPool(t)
	u, _ := UpsertSAMLUser(ctx, pool, "dan@example.com", "Dan", time.Now())
	other, _ := UpsertSAMLUser(ctx, pool, "eve@example.com", "Eve", time.Now())
	a, _ := CreateGroup(ctx, pool, "a", false)
	b, _ := CreateGroup(ctx, pool, "b", false)
	c, _ := CreateGroup(ctx, pool, "c", false)
	for _, g := range []Grant{
		{GroupID: a.ID, Action: "run", Label: "dev"},
		{GroupID: b.ID, Action: "approve", Environment: "eu-prod"},
		{GroupID: b.ID, Action: "run", Label: "dev"}, // same rule as A's, different group
		{GroupID: c.ID, Action: "cancel"},
	} {
		if _, err := CreateGrant(ctx, pool, g); err != nil {
			t.Fatalf("CreateGrant %+v: %v", g, err)
		}
	}
	// u: manual in A, idp in B (and both in B manually, to prove no double rows).
	must := func(err error) {
		t.Helper()
		if err != nil {
			t.Fatal(err)
		}
	}
	must(SetManualMembership(ctx, pool, u.ID, a.ID, true))
	must(SetManualMembership(ctx, pool, u.ID, b.ID, true))
	must(ReplaceIDPMemberships(ctx, pool, u.ID, []int64{b.ID}))
	must(SetManualMembership(ctx, pool, other.ID, c.ID, true))

	grants, err := GrantsOfUser(ctx, pool, u.ID)
	if err != nil {
		t.Fatalf("GrantsOfUser: %v", err)
	}
	if len(grants) != 3 {
		t.Fatalf("grants = %+v, want 3 (A run, B approve, B run)", grants)
	}
	for _, g := range grants {
		if g.Action == "cancel" {
			t.Fatalf("got a grant of a group the user is not in: %+v", g)
		}
	}
	none, err := GrantsOfUser(ctx, pool, 12345)
	if err != nil || len(none) != 0 {
		t.Fatalf("unknown user grants = %+v, %v", none, err)
	}
}

func TestTokenLifecycle(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	pool := newPool(t)
	u, _ := CreateLocalUser(ctx, pool, "svc@example.com", "svc", "service", "")
	other, _ := CreateLocalUser(ctx, pool, "o@example.com", "o", "local", "h")
	if _, err := PasswordHash(ctx, pool, u.ID); !errors.Is(err, ErrNotFound) {
		t.Fatalf("PasswordHash of service user without a password = %v, want ErrNotFound", err)
	}
	withPassword, _ := CreateLocalUser(ctx, pool, "svcpw@example.com", "svcpw", "service", "svc-hash")
	if hash, err := PasswordHash(ctx, pool, withPassword.ID); err != nil || hash != "svc-hash" {
		t.Fatalf("PasswordHash of service user with a password = %q, %v", hash, err)
	}

	hash := []byte{1, 2, 3, 4}
	expires := nanosecondNow().Add(24 * time.Hour)
	tok, err := CreateToken(ctx, pool, u.ID, "ci", hash, expires, TokenPermissions{FullAccess: true})
	if err != nil {
		t.Fatalf("CreateToken: %v", err)
	}
	if tok.ID == 0 || tok.ExpiresAt == nil || !tok.ExpiresAt.Equal(micro(expires)) || tok.RevokedAt != nil || tok.LastUsedAt != nil {
		t.Fatalf("token = %+v", tok)
	}
	if _, err := CreateToken(ctx, pool, u.ID, "dup", hash, expires, TokenPermissions{FullAccess: true}); !errors.Is(err, ErrDuplicate) {
		t.Fatalf("duplicate hash = %v, want ErrDuplicate", err)
	}
	found, err := TokenByHash(ctx, pool, hash)
	if err != nil || found.ID != tok.ID || found.UserID != u.ID {
		t.Fatalf("TokenByHash = %+v, %v", found, err)
	}
	if _, err := TokenByHash(ctx, pool, []byte{9}); !errors.Is(err, ErrNotFound) {
		t.Fatalf("unknown hash = %v, want ErrNotFound", err)
	}
	used := nanosecondNow()
	if err := TouchToken(ctx, pool, tok.ID, used); err != nil {
		t.Fatalf("TouchToken: %v", err)
	}
	if err := RevokeToken(ctx, pool, tok.ID, other.ID, time.Now()); !errors.Is(err, ErrNotFound) {
		t.Fatalf("revoke by another user = %v, want ErrNotFound", err)
	}
	if again, _ := TokenByHash(ctx, pool, hash); again.RevokedAt != nil {
		t.Fatal("another user's revoke took effect")
	}
	revoked := nanosecondNow()
	if err := RevokeToken(ctx, pool, tok.ID, u.ID, revoked); err != nil {
		t.Fatalf("RevokeToken: %v", err)
	}
	if err := RevokeToken(ctx, pool, tok.ID, u.ID, revoked.Add(time.Hour)); err != nil {
		t.Fatalf("second revoke: %v", err)
	}
	after, err := TokenByHash(ctx, pool, hash)
	if err != nil {
		t.Fatalf("TokenByHash after revoke: %v", err)
	}
	if after.RevokedAt == nil || !after.RevokedAt.Equal(micro(revoked)) {
		t.Fatalf("RevokedAt = %v, want first revoke time %v", after.RevokedAt, micro(revoked))
	}
	if after.LastUsedAt == nil || !after.LastUsedAt.Equal(micro(used)) {
		t.Fatalf("LastUsedAt = %v, want %v", after.LastUsedAt, micro(used))
	}
	list, err := ListTokens(ctx, pool, u.ID)
	if err != nil || len(list) != 1 || list[0].ID != tok.ID {
		t.Fatalf("ListTokens = %+v, %v", list, err)
	}
	if list, _ := ListTokens(ctx, pool, other.ID); len(list) != 0 {
		t.Fatalf("other user's tokens = %+v", list)
	}
}

func TestListActiveTokensWithOwnersAndRevokeByID(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	pool := newPool(t)
	svc, _ := CreateLocalUser(ctx, pool, "tokens-svc@example.com", "svc", "service", "")
	person, _ := CreateLocalUser(ctx, pool, "tokens-person@example.com", "person", "local", "h")
	expires := nanosecondNow().Add(24 * time.Hour)
	first, err := CreateToken(ctx, pool, svc.ID, "ci", []byte{21, 1}, expires, TokenPermissions{FullAccess: true})
	if err != nil {
		t.Fatalf("CreateToken: %v", err)
	}
	second, _ := CreateToken(ctx, pool, person.ID, "laptop", []byte{21, 2}, time.Time{}, TokenPermissions{FullAccess: true})
	gone, _ := CreateToken(ctx, pool, person.ID, "old", []byte{21, 3}, expires, TokenPermissions{FullAccess: true})
	if err := RevokeToken(ctx, pool, gone.ID, person.ID, nanosecondNow()); err != nil {
		t.Fatalf("RevokeToken: %v", err)
	}

	listed, err := ListActiveTokensWithOwners(ctx, pool)
	if err != nil {
		t.Fatalf("ListActiveTokensWithOwners: %v", err)
	}
	var ours []TokenWithOwner
	for _, entry := range listed {
		if entry.UserID == svc.ID || entry.UserID == person.ID {
			ours = append(ours, entry)
		}
		if entry.ID == gone.ID {
			t.Fatalf("a revoked token is listed")
		}
	}
	if len(ours) != 2 || ours[0].ID != second.ID || ours[1].ID != first.ID {
		t.Fatalf("listed = %+v, want the newest token first and the revoked one left out", ours)
	}
	if ours[0].OwnerName != "person" || ours[0].OwnerEmail != "tokens-person@example.com" || ours[0].OwnerSource != "local" ||
		ours[1].OwnerSource != "service" || ours[0].ExpiresAt != nil || ours[1].ExpiresAt == nil {
		t.Fatalf("owners or expiry wrong: %+v", ours)
	}

	if _, err := RevokeTokenByID(ctx, pool, 999999999, time.Now()); !errors.Is(err, ErrNotFound) {
		t.Fatalf("unknown id = %v, want ErrNotFound", err)
	}
	if _, err := RevokeTokenByID(ctx, pool, gone.ID, time.Now()); !errors.Is(err, ErrNotFound) {
		t.Fatalf("already revoked = %v, want ErrNotFound", err)
	}
	owner, err := RevokeTokenByID(ctx, pool, first.ID, nanosecondNow())
	if err != nil || owner != svc.ID {
		t.Fatalf("RevokeTokenByID = %d, %v; want the owner %d", owner, err, svc.ID)
	}
	if _, err := RevokeTokenByID(ctx, pool, first.ID, time.Now()); !errors.Is(err, ErrNotFound) {
		t.Fatalf("second revoke = %v, want ErrNotFound", err)
	}
	if again, _ := TokenByHash(ctx, pool, []byte{21, 1}); again.RevokedAt == nil {
		t.Fatal("the token is not revoked")
	}
}

func TestAuditIsNewestFirstWithKeysetPaging(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	pool := newPool(t)
	u, _ := CreateLocalUser(ctx, pool, "admin@example.com", "Admin", "local", "h")
	base := nanosecondNow()

	for i, e := range []AuditEntry{
		{At: base, ActorID: &u.ID, Actor: "admin@example.com", Action: "grant.create", TargetType: "grant", TargetID: "1", Detail: []byte(`{"n":1}`)},
		{At: base.Add(time.Second), Actor: "system", Action: "a2", Detail: nil},
		{At: base.Add(2 * time.Second), Actor: "system", Action: "a3", Detail: []byte{}},
		{At: base.Add(3 * time.Second), Actor: "system", Action: "a4"},
		{At: base.Add(4 * time.Second), Actor: "system", Action: "a5"},
	} {
		if err := InsertAudit(ctx, pool, e); err != nil {
			t.Fatalf("InsertAudit %d: %v", i, err)
		}
	}
	page1, err := ListAudit(ctx, pool, AuditFilter{Limit: 2})
	if err != nil || len(page1) != 2 || page1[0].Action != "a5" || page1[1].Action != "a4" {
		t.Fatalf("page1 = %+v, %v", page1, err)
	}
	page2, err := ListAudit(ctx, pool, AuditFilter{Before: page1[1].ID, Limit: 2})
	if err != nil || len(page2) != 2 || page2[0].Action != "a3" || page2[1].Action != "a2" {
		t.Fatalf("page2 = %+v, %v", page2, err)
	}
	if page2[0].Detail != nil {
		t.Fatalf("empty detail read back as %q, want nil", page2[0].Detail)
	}
	page3, err := ListAudit(ctx, pool, AuditFilter{Before: page2[1].ID, Limit: 2})
	if err != nil || len(page3) != 1 || page3[0].Action != "grant.create" {
		t.Fatalf("page3 = %+v, %v", page3, err)
	}
	first := page3[0]
	if first.ActorID == nil || *first.ActorID != u.ID || first.TargetType != "grant" || string(first.Detail) != `{"n": 1}` || !first.At.Equal(micro(base)) {
		t.Fatalf("first entry = %+v (detail %s)", first, first.Detail)
	}
	if err := InsertAudit(ctx, pool, AuditEntry{At: base, Actor: "x", Action: "bad", Detail: []byte("not json")}); err == nil {
		t.Fatal("invalid JSON detail accepted")
	}
	if _, err := ListAudit(ctx, pool, AuditFilter{Limit: 0}); !errors.Is(err, ErrInvalid) {
		t.Fatalf("limit 0 = %v, want ErrInvalid", err)
	}
}

func TestAuditIsAppendOnly(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	pool := newPool(t)
	if err := InsertAudit(ctx, pool, AuditEntry{At: nanosecondNow(), Actor: "system", Action: "keep.me"}); err != nil {
		t.Fatalf("InsertAudit: %v", err)
	}
	for name, statement := range map[string]string{
		"update":   "UPDATE audit_log SET action = 'changed'",
		"delete":   "DELETE FROM audit_log",
		"truncate": "TRUNCATE audit_log",
	} {
		if _, err := pool.Exec(ctx, statement); err == nil {
			t.Errorf("%s on the audit table succeeded, want it refused", name)
		}
	}
	entries, err := ListAudit(ctx, pool, AuditFilter{Limit: 10})
	if err != nil || len(entries) != 1 || entries[0].Action != "keep.me" {
		t.Fatalf("entries after attempted changes = %+v, %v", entries, err)
	}
}

func TestInsertAuditInvalidJSONIsErrInvalidWithoutServerText(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	pool := newPool(t)
	err := InsertAudit(ctx, pool, AuditEntry{At: nanosecondNow(), Actor: "x", Action: "bad", Detail: []byte(`{"k": fragment-marker-42`)})
	if !errors.Is(err, ErrInvalid) {
		t.Fatalf("error = %v, want ErrInvalid", err)
	}
	if strings.Contains(err.Error(), "fragment-marker-42") || strings.Contains(err.Error(), "SQLSTATE") {
		t.Fatalf("error text carries server message: %q", err.Error())
	}
}

func TestUpsertSAMLUserReportsWhetherItCreated(t *testing.T) {
	pool := newPool(t)
	ctx := context.Background()
	_, created, err := UpsertSAMLUserCreated(ctx, pool, "created-flag@example.com", "A", time.Now())
	if err != nil || !created {
		t.Fatalf("first upsert: created = %v, %v; want true", created, err)
	}
	_, created, err = UpsertSAMLUserCreated(ctx, pool, "Created-Flag@example.com", "B", time.Now())
	if err != nil || created {
		t.Fatalf("second upsert: created = %v, %v; want false", created, err)
	}
}

func TestTokenPermissionsAreStoredReadAndReplaced(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	pool := newPool(t)
	owner, err := CreateLocalUser(ctx, pool, "perm-owner@example.com", "Owner", "local", "h")
	if err != nil {
		t.Fatalf("CreateLocalUser: %v", err)
	}
	other, err := CreateLocalUser(ctx, pool, "perm-other@example.com", "Other", "local", "h")
	if err != nil {
		t.Fatalf("CreateLocalUser: %v", err)
	}
	folder, err := CreateFolder(ctx, pool, "perm-folder")
	if err != nil {
		t.Fatalf("CreateFolder: %v", err)
	}
	grants := []Grant{{Action: "run", Label: "dev"}, {Action: "cancel", FolderID: folder.ID}}
	created, err := CreateToken(ctx, pool, owner.ID, "scoped", []byte{31, 1}, time.Time{}, TokenPermissions{ReadOnly: true, Grants: grants})
	if err != nil {
		t.Fatalf("CreateToken: %v", err)
	}
	if created.FullAccess || !created.ReadOnly || len(created.Grants) != 2 || created.Grants[1].FolderID != folder.ID || created.Grants[0].GroupID != 0 {
		t.Fatalf("created = %+v", created)
	}
	byHash, err := TokenByHash(ctx, pool, []byte{31, 1})
	if err != nil || len(byHash.Grants) != 2 || byHash.Grants[0].Label != "dev" {
		t.Fatalf("TokenByHash = %+v, %v", byHash, err)
	}
	// A full-access token keeps no grants even when handed some.
	full, err := CreateToken(ctx, pool, owner.ID, "full", []byte{31, 2}, time.Time{}, TokenPermissions{FullAccess: true, Grants: grants})
	if err != nil || !full.FullAccess || len(full.Grants) != 0 {
		t.Fatalf("full token = %+v, %v", full, err)
	}
	if _, err := CreateToken(ctx, pool, owner.ID, "bad folder", []byte{31, 3}, time.Time{}, TokenPermissions{Grants: []Grant{{Action: "run", FolderID: 999999}}}); !errors.Is(err, ErrInvalidReference) {
		t.Errorf("a grant on an unknown folder: %v, want ErrInvalidReference", err)
	}

	listed, err := ListTokens(ctx, pool, owner.ID)
	if err != nil || len(listed) != 2 || len(listed[1].Grants) != 2 || listed[0].Grants == nil {
		t.Fatalf("ListTokens = %+v, %v", listed, err)
	}
	withOwners, err := ListActiveTokensWithOwners(ctx, pool)
	if err != nil || len(withOwners) != 2 || len(withOwners[1].Grants) != 2 || !withOwners[0].FullAccess {
		t.Fatalf("ListActiveTokensWithOwners = %+v, %v", withOwners, err)
	}

	before, after, err := SetTokenPermissions(ctx, pool, created.ID, owner.ID, TokenPermissions{Grants: []Grant{{Action: "approve"}}})
	if err != nil {
		t.Fatalf("SetTokenPermissions: %v", err)
	}
	if len(before.Grants) != 2 || !before.ReadOnly || len(after.Grants) != 1 || after.Grants[0].Action != "approve" || after.ReadOnly || after.FullAccess {
		t.Errorf("before = %+v, after = %+v", before, after)
	}
	if _, _, err := SetTokenPermissions(ctx, pool, created.ID, owner.ID, TokenPermissions{FullAccess: true}); err != nil {
		t.Fatalf("to full: %v", err)
	}
	if got, err := TokenByID(ctx, pool, created.ID); err != nil || !got.FullAccess || len(got.Grants) != 0 {
		t.Errorf("after widening to full = %+v, %v; want no grants kept", got, err)
	}
	// Someone else's token, any owner (zero) and a revoked token.
	if _, _, err := SetTokenPermissions(ctx, pool, created.ID, other.ID, TokenPermissions{}); !errors.Is(err, ErrNotFound) {
		t.Errorf("another user's token: %v, want ErrNotFound", err)
	}
	if _, _, err := SetTokenPermissions(ctx, pool, created.ID, 0, TokenPermissions{}); err != nil {
		t.Errorf("any owner: %v", err)
	}
	if err := RevokeToken(ctx, pool, created.ID, owner.ID, time.Now()); err != nil {
		t.Fatalf("RevokeToken: %v", err)
	}
	if _, _, err := SetTokenPermissions(ctx, pool, created.ID, owner.ID, TokenPermissions{}); !errors.Is(err, ErrNotFound) {
		t.Errorf("a revoked token: %v, want ErrNotFound", err)
	}
	if _, _, err := SetTokenPermissions(ctx, pool, 999999, 0, TokenPermissions{}); !errors.Is(err, ErrNotFound) {
		t.Errorf("an unknown token: %v, want ErrNotFound", err)
	}
	// A failed replacement leaves the old grants.
	kept, err := CreateToken(ctx, pool, owner.ID, "kept", []byte{31, 4}, time.Time{}, TokenPermissions{Grants: grants})
	if err != nil {
		t.Fatalf("CreateToken: %v", err)
	}
	tx, err := pool.Begin(ctx)
	if err != nil {
		t.Fatalf("Begin: %v", err)
	}
	if _, _, err := SetTokenPermissions(ctx, tx, kept.ID, owner.ID, TokenPermissions{Grants: []Grant{{Action: "run", FolderID: 999999}}}); !errors.Is(err, ErrInvalidReference) {
		t.Errorf("replacement with an unknown folder: %v, want ErrInvalidReference", err)
	}
	_ = tx.Rollback(ctx)
	if got, err := TokenByID(ctx, pool, kept.ID); err != nil || len(got.Grants) != 2 {
		t.Errorf("after the rolled-back replacement = %+v, %v; want the old grants", got, err)
	}
}
