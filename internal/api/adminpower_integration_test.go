//go:build integration

package api

import (
	"context"
	"net/http"
	"net/url"
	"testing"

	"github.com/rcss-labs/yumdrake/internal/auth"
	"github.com/rcss-labs/yumdrake/internal/store"
)

// managerHarness has a non-admin who holds manage_access, the admin group, and
// a second administrator.
type managerHarness struct {
	*harness
	manager      store.User
	managerToken string
	adminGroup   int64
	otherAdmin   store.User
}

func newManagerHarness(t *testing.T) *managerHarness {
	h := newHarness(t)
	groups, err := store.GroupsOfUser(context.Background(), h.pool, h.admin.ID)
	if err != nil || len(groups) != 1 {
		t.Fatalf("admin groups = %v, %v", groups, err)
	}
	m := &managerHarness{harness: h, adminGroup: groups[0].ID}
	m.manager = h.newUser("manager")
	h.grant(m.manager.ID, "manage_access")
	m.managerToken, _ = h.newToken(m.manager.ID)
	m.otherAdmin = h.newUser("otheradmin")
	h.expect(h.asAdmin("PATCH", "/api/v1/admin/users/"+itoa(m.otherAdmin.ID), map[string]any{"group_ids": []int64{m.adminGroup}}), http.StatusOK, "")
	return m
}

func (m *managerHarness) asManager(method, path string, body any) int {
	m.t.Helper()
	rec := m.send(sent{method: method, path: path, bearer: m.managerToken, body: body})
	if rec.Code == http.StatusForbidden && errorCodeOf(rec) != "forbidden" {
		m.t.Errorf("%s %s: 403 with code %q, want forbidden", method, path, errorCodeOf(rec))
	}
	return rec.Code
}

func (m *managerHarness) memberOf(userID int64) map[int64]bool {
	m.t.Helper()
	groups, err := store.GroupsOfUser(context.Background(), m.pool, userID)
	if err != nil {
		m.t.Fatalf("GroupsOfUser: %v", err)
	}
	out := map[int64]bool{}
	for _, g := range groups {
		out[g.ID] = true
	}
	return out
}

// manage_access must not be a way to become an administrator or to act on one.
func TestManageAccessAloneCannotTouchAdminPower(t *testing.T) {
	m := newManagerHarness(t)
	forbidden := func(name string, code int) {
		t.Helper()
		if code != http.StatusForbidden {
			t.Errorf("%s: status %d, want 403", name, code)
		}
	}
	before := len(m.auditEntries())

	forbidden("create an admin group", m.asManager("POST", "/api/v1/admin/groups", map[string]any{"name": "sneaky-admins", "admin": true}))
	forbidden("join the admin group", m.asManager("PATCH", "/api/v1/admin/users/"+itoa(m.manager.ID), map[string]any{"group_ids": []int64{m.adminGroup}}))
	forbidden("remove an administrator from the admin group", m.asManager("PATCH", "/api/v1/admin/users/"+itoa(m.otherAdmin.ID), map[string]any{"group_ids": []int64{}}))
	forbidden("clear the admin flag", m.asManager("PATCH", "/api/v1/admin/groups/"+itoa(m.adminGroup), map[string]any{"admin": false}))
	forbidden("disable an administrator", m.asManager("PATCH", "/api/v1/admin/users/"+itoa(m.otherAdmin.ID), map[string]any{"disabled": true}))
	forbidden("map a provider group to the admin group", m.asManager("PUT", "/api/v1/admin/idp-mappings/dir-admins", map[string]any{"group_id": m.adminGroup}))

	if m.memberOf(m.manager.ID)[m.adminGroup] {
		t.Fatal("the manager became an administrator")
	}
	if got := len(m.auditEntries()); got != before {
		t.Errorf("refused changes left %d audit entries", got-before)
	}

	// Disabled administrators cannot be brought back by a manager either.
	m.expect(m.asAdmin("PATCH", "/api/v1/admin/users/"+itoa(m.otherAdmin.ID), map[string]any{"disabled": true}), http.StatusOK, "")
	forbidden("enable an administrator", m.asManager("PATCH", "/api/v1/admin/users/"+itoa(m.otherAdmin.ID), map[string]any{"disabled": false}))

	// An existing mapping to the admin group is not the manager's to change or remove.
	m.expect(m.asAdmin("PUT", "/api/v1/admin/idp-mappings/dir-admins", map[string]any{"group_id": m.adminGroup}), http.StatusOK, "")
	plain := m.createGroupVia("plain-"+uniqueEmail(t, "g"), false)
	forbidden("repoint a mapping of the admin group", m.asManager("PUT", "/api/v1/admin/idp-mappings/dir-admins", map[string]any{"group_id": plain}))
	forbidden("delete a mapping of the admin group", m.asManager("DELETE", "/api/v1/admin/idp-mappings/dir-admins", nil))
}

// The bypasses a manager would try instead.
func TestManageAccessBypassesOfTheAdminRule(t *testing.T) {
	m := newManagerHarness(t)

	// A group made harmless and promoted afterwards.
	plain := m.createGroupVia("promote-me-"+uniqueEmail(t, "g"), false)
	if code := m.asManager("PATCH", "/api/v1/admin/groups/"+itoa(plain), map[string]any{"admin": true}); code != http.StatusForbidden {
		t.Errorf("promote a plain group: status %d, want 403", code)
	}
	// The same through a different group the manager made itself.
	own := decodeObject(t, m.send(sent{method: "POST", path: "/api/v1/admin/groups", bearer: m.managerToken, body: map[string]any{"name": "mine-" + uniqueEmail(t, "g")}}))
	if own["admin"] != false {
		t.Fatalf("a manager could not make a plain group: %v", own)
	}
	if code := m.asManager("PATCH", "/api/v1/admin/groups/"+itoa(int64(own["id"].(float64))), map[string]any{"admin": true}); code != http.StatusForbidden {
		t.Errorf("promote the manager's own group: status %d, want 403", code)
	}

	// A mixed list: the harmless group and the admin group together. Nothing is applied.
	if code := m.asManager("PATCH", "/api/v1/admin/users/"+itoa(m.manager.ID), map[string]any{"group_ids": []int64{plain, m.adminGroup}}); code != http.StatusForbidden {
		t.Errorf("mixed group list: status %d, want 403", code)
	}
	if m.memberOf(m.manager.ID)[plain] {
		t.Error("the harmless half of a refused request was applied")
	}

	// An administrator through the identity provider only (no manual membership).
	idpAdmin := m.newUser("idpadmin")
	if err := store.ReplaceIDPMemberships(context.Background(), m.pool, idpAdmin.ID, []int64{m.adminGroup}); err != nil {
		t.Fatalf("ReplaceIDPMemberships: %v", err)
	}
	if code := m.asManager("PATCH", "/api/v1/admin/users/"+itoa(idpAdmin.ID), map[string]any{"disabled": true}); code != http.StatusForbidden {
		t.Errorf("disable an administrator by provider group: status %d, want 403", code)
	}

	// A mapping name that differs only in how it is written still names the same row.
	m.expect(m.asAdmin("PUT", "/api/v1/admin/idp-mappings/"+url.PathEscape("Dir Admins"), map[string]any{"group_id": m.adminGroup}), http.StatusOK, "")
	if code := m.asManager("DELETE", "/api/v1/admin/idp-mappings/"+url.PathEscape("Dir Admins"), nil); code != http.StatusForbidden {
		t.Errorf("delete an escaped mapping name: status %d, want 403", code)
	}
}

// What a manager is meant to do still works.
func TestManageAccessStillManagesOrdinaryAccess(t *testing.T) {
	m := newManagerHarness(t)
	plainUser := m.newUser("plainuser")

	rec := m.send(sent{method: "POST", path: "/api/v1/admin/groups", bearer: m.managerToken, body: map[string]any{"name": "deployers-" + uniqueEmail(t, "g")}})
	m.expect(rec, http.StatusCreated, "")
	group := int64(decodeObject(t, rec)["id"].(float64))
	// What a manager may grant is limited to what they hold (see TestManagerCanGrantOnlyWhatTheyHold).
	if code := m.asManager("POST", "/api/v1/admin/grants", map[string]any{"group_id": group, "action": "run", "label": "dev"}); code != http.StatusForbidden {
		t.Errorf("grant an action they do not hold: status %d, want 403", code)
	}
	if code := m.asManager("PATCH", "/api/v1/admin/users/"+itoa(plainUser.ID), map[string]any{"group_ids": []int64{group}}); code != http.StatusOK {
		t.Errorf("add a user to a plain group: status %d, want 200", code)
	}
	if code := m.asManager("PATCH", "/api/v1/admin/users/"+itoa(plainUser.ID), map[string]any{"disabled": true}); code != http.StatusOK {
		t.Errorf("disable a plain user: status %d, want 200", code)
	}
	if code := m.asManager("PATCH", "/api/v1/admin/users/"+itoa(plainUser.ID), map[string]any{"disabled": false}); code != http.StatusForbidden {
		t.Errorf("enable a plain user: status %d, want 403 (administrators only)", code)
	}
	if code := m.asManager("PUT", "/api/v1/admin/idp-mappings/dir-devs", map[string]any{"group_id": group}); code != http.StatusOK {
		t.Errorf("map a provider group to a plain group: status %d, want 200", code)
	}
	if code := m.asManager("DELETE", "/api/v1/admin/idp-mappings/dir-devs", nil); code != http.StatusNoContent {
		t.Errorf("delete that mapping: status %d, want 204", code)
	}
	if code := m.asManager("PATCH", "/api/v1/admin/groups/"+itoa(group), map[string]any{"admin": false}); code != http.StatusOK {
		t.Errorf("a no-change patch of a plain group: status %d, want 200", code)
	}
	// Administrators can still do all of it.
	m.expect(m.asAdmin("POST", "/api/v1/admin/groups", map[string]any{"name": "more-admins-" + uniqueEmail(t, "g"), "admin": true}), http.StatusCreated, "")
}

// Whoever controls the identity provider can sign in as anyone, so changing
// the single sign-on settings is admin power; reading and testing are not.
func TestOnlyAnAdministratorChangesSSOSettings(t *testing.T) {
	m := newManagerHarness(t)
	idp := m.newIDP()
	before := len(m.auditEntries())
	body := map[string]any{"enabled": true, "idp_metadata_xml": idp.metadataXML()}

	rec := m.send(sent{method: "PUT", path: "/api/v1/admin/sso", bearer: m.managerToken, body: body})
	m.expect(rec, http.StatusForbidden, "forbidden")
	if got := len(m.auditEntries()); got != before {
		t.Errorf("a refused change left %d audit entries", got-before)
	}
	settings, err := auth.LoadSAMLSettings(context.Background(), m.pool)
	if err != nil || settings.Enabled || settings.IDPMetadataXML != "" {
		t.Fatalf("stored settings after the refused PUT = %+v, %v; want none", settings, err)
	}
	// Reading and testing stay open to manage_access.
	getRec := m.send(sent{method: "GET", path: "/api/v1/admin/sso", bearer: m.managerToken})
	m.expect(getRec, http.StatusOK, "")
	m.expect(m.send(sent{method: "POST", path: "/api/v1/admin/sso/test", bearer: m.managerToken}), http.StatusOK, "")

	// An administrator can, and the GET shape is the same as before.
	m.expect(m.asAdmin("PUT", "/api/v1/admin/sso", body), http.StatusOK, "")
	adminGet := decodeObject(t, m.asAdmin("GET", "/api/v1/admin/sso", nil))
	for _, key := range []string{"enabled", "idp_metadata_xml", "entity_id", "entity_id_default", "groups_attribute", "email_attribute", "name_attribute", "metadata_url", "acs_url"} {
		if _, ok := adminGet[key]; !ok {
			t.Errorf("GET /admin/sso lost the field %q", key)
		}
	}
	if len(adminGet) != 9 {
		t.Errorf("GET /admin/sso has %d fields, want the 9 of the web contract", len(adminGet))
	}
	// The manager sees the same document.
	if got := decodeObject(t, m.send(sent{method: "GET", path: "/api/v1/admin/sso", bearer: m.managerToken})); len(got) != 9 {
		t.Errorf("manager GET has %d fields, want 9", len(got))
	}
}

// Other ways a manager might try to reach admin power: a new user placed in an
// admin group in the same request, or a field that sets an existing admin's
// identity or password. None of those exist; the requests are refused.
func TestManagerCannotReachAdminPowerThroughUsers(t *testing.T) {
	m := newManagerHarness(t)
	email := uniqueEmail(t, "planted")
	for name, body := range map[string]map[string]any{
		"new user with group_ids":  {"email": email, "name": "n", "source": "local", "password": shortPassword, "group_ids": []int64{m.adminGroup}},
		"new user with admin flag": {"email": email, "name": "n", "source": "local", "password": shortPassword, "admin": true},
	} {
		if rec := m.send(sent{method: "POST", path: "/api/v1/admin/users", bearer: m.managerToken, body: body}); rec.Code != http.StatusBadRequest {
			t.Errorf("%s: %s, want 400", name, failure(rec))
		}
	}
	for name, body := range map[string]map[string]any{
		"change an email":   {"email": "x@example.test"},
		"set a password":    {"password": shortPassword},
		"change the source": {"source": "saml"},
	} {
		if rec := m.send(sent{method: "PATCH", path: "/api/v1/admin/users/" + itoa(m.otherAdmin.ID), bearer: m.managerToken, body: body}); rec.Code != http.StatusBadRequest {
			t.Errorf("%s: %s, want 400", name, failure(rec))
		}
	}
	if _, err := store.UserByEmail(context.Background(), m.pool, email); err == nil {
		t.Error("a refused request created the user")
	}
}

// scopedManager is a manage_access holder who also holds `run` in dev.
func (m *managerHarness) scopedManager() (store.User, string) {
	m.t.Helper()
	user := m.newUser("scoped")
	m.grant(user.ID, "manage_access")
	group, err := store.CreateGroup(context.Background(), m.pool, "run-dev-"+uniqueEmail(m.t, "g"), false)
	if err != nil {
		m.t.Fatalf("CreateGroup: %v", err)
	}
	if err := store.SetManualMembership(context.Background(), m.pool, user.ID, group.ID, true); err != nil {
		m.t.Fatalf("SetManualMembership: %v", err)
	}
	if _, err := store.CreateGrant(context.Background(), m.pool, store.Grant{GroupID: group.ID, Action: "run", Label: "dev"}); err != nil {
		m.t.Fatalf("CreateGrant: %v", err)
	}
	token, _ := m.newToken(user.ID)
	return user, token
}

// A manage_access holder may hand out only what they hold themselves.
func TestManagerCanGrantOnlyWhatTheyHold(t *testing.T) {
	m := newManagerHarness(t)
	target := m.createGroupVia("targets-"+uniqueEmail(t, "g"), false)
	_, scopedToken := m.scopedManager()
	grant := func(token string, body map[string]any) int {
		body["group_id"] = target
		return m.send(sent{method: "POST", path: "/api/v1/admin/grants", bearer: token, body: body}).Code
	}
	// A manager with only manage_access holds no `run`.
	if code := grant(m.managerToken, map[string]any{"action": "run", "label": "dev"}); code != http.StatusForbidden {
		t.Errorf("grant run without holding it: %d, want 403", code)
	}
	for name, body := range map[string]map[string]any{
		"run in prod":           {"action": "run", "label": "prod"},
		"run unscoped":          {"action": "run"},
		"run in an environment": {"action": "run", "environment": "dev-eu"}, // not provably inside dev
		"view_logs":             {"action": "view_logs", "label": "dev"},
		"manage_access":         {"action": "manage_access"},
		"manage_connections":    {"action": "manage_connections"},
		"manage_secrets":        {"action": "manage_secrets"},
		"view_secrets":          {"action": "view_secrets"},
		"view_audit":            {"action": "view_audit"},
	} {
		if code := grant(scopedToken, body); code != http.StatusForbidden {
			t.Errorf("%s: %d, want 403", name, code)
		}
	}
	if code := grant(scopedToken, map[string]any{"action": "run", "label": "dev"}); code != http.StatusCreated {
		t.Errorf("grant what they hold: %d, want 201", code)
	}
	// An administrator can grant anything, including the three admin-only actions.
	for _, action := range []string{"manage_access", "manage_connections", "manage_secrets", "view_secrets", "view_audit", "run", "view_inventory", "manage_inventory"} {
		if rec := m.asAdmin("POST", "/api/v1/admin/grants", map[string]any{"group_id": target, "action": action}); rec.Code != http.StatusCreated {
			t.Errorf("admin grants %s: %d, want 201", action, rec.Code)
		}
	}
}

// The same rule when removing a grant: a manager cannot delete a grant that is
// wider than their own, or one of the admin-only actions.
func TestManagerCanDeleteOnlyGrantsTheyCouldCreate(t *testing.T) {
	m := newManagerHarness(t)
	target := m.createGroupVia("deltargets-"+uniqueEmail(t, "g"), false)
	_, scopedToken := m.scopedManager()
	create := func(body map[string]any) int64 {
		body["group_id"] = target
		rec := m.asAdmin("POST", "/api/v1/admin/grants", body)
		m.expect(rec, http.StatusCreated, "")
		return int64(decodeObject(t, rec)["id"].(float64))
	}
	prod, audit, dev := create(map[string]any{"action": "run", "label": "prod"}), create(map[string]any{"action": "view_audit"}), create(map[string]any{"action": "run", "label": "dev"})
	for name, id := range map[string]int64{"run in prod": prod, "view_audit": audit} {
		if code := m.send(sent{method: "DELETE", path: "/api/v1/admin/grants/" + itoa(id), bearer: scopedToken}).Code; code != http.StatusForbidden {
			t.Errorf("delete %s: %d, want 403", name, code)
		}
	}
	if code := m.send(sent{method: "DELETE", path: "/api/v1/admin/grants/" + itoa(dev), bearer: scopedToken}).Code; code != http.StatusNoContent {
		t.Errorf("delete a grant they hold: %d, want 204", code)
	}
	if code := m.send(sent{method: "DELETE", path: "/api/v1/admin/grants/" + itoa(audit), bearer: m.managerToken}).Code; code != http.StatusForbidden {
		t.Errorf("delete view_audit as a plain manager: %d, want 403", code)
	}
	m.expect(m.asAdmin("DELETE", "/api/v1/admin/grants/"+itoa(audit), nil), http.StatusNoContent, "")
}

// The way round the grant rule: join, or map to, a group that already holds
// more than the manager does.
func TestManagerCannotJoinOrMapAGroupHoldingMoreThanTheirOwn(t *testing.T) {
	m := newManagerHarness(t)
	rich := m.createGroupVia("rich-"+uniqueEmail(t, "g"), false)
	m.expect(m.asAdmin("POST", "/api/v1/admin/grants", map[string]any{"group_id": rich, "action": "manage_connections"}), http.StatusCreated, "")
	modest := m.createGroupVia("modest-"+uniqueEmail(t, "g"), false)
	m.expect(m.asAdmin("POST", "/api/v1/admin/grants", map[string]any{"group_id": modest, "action": "run", "label": "dev"}), http.StatusCreated, "")
	scoped, scopedToken := m.scopedManager()

	if code := m.asManager("PATCH", "/api/v1/admin/users/"+itoa(m.manager.ID), map[string]any{"group_ids": []int64{rich}}); code != http.StatusForbidden {
		t.Errorf("join a group with manage_connections: %d, want 403", code)
	}
	if m.memberOf(m.manager.ID)[rich] {
		t.Error("the manager joined the richer group")
	}
	if code := m.send(sent{method: "PUT", path: "/api/v1/admin/idp-mappings/rich-idp", bearer: m.managerToken, body: map[string]any{"group_id": rich}}).Code; code != http.StatusForbidden {
		t.Errorf("map to that group: %d, want 403", code)
	}
	// Adding someone else counts the same.
	other := m.newUser("joiner")
	if code := m.asManager("PATCH", "/api/v1/admin/users/"+itoa(other.ID), map[string]any{"group_ids": []int64{rich}}); code != http.StatusForbidden {
		t.Errorf("add another user to it: %d, want 403", code)
	}
	// A group within their own power is fine, and so is leaving a group.
	if code := m.send(sent{method: "PATCH", path: "/api/v1/admin/users/" + itoa(other.ID), bearer: scopedToken, body: map[string]any{"group_ids": []int64{modest}}}).Code; code != http.StatusOK {
		t.Errorf("add a user to a group within their power: %d, want 200", code)
	}
	_ = scoped
}

// Removing is the mirror of adding: a manager must not strip someone out of a
// group, or unmap an identity-provider group, when that group holds more than
// the manager does (that weakens other people's access).
func TestManagerCannotRemoveMembershipsOrMappingsOfAGroupHoldingMoreThanTheirOwn(t *testing.T) {
	m := newManagerHarness(t)
	rich := m.createGroupVia("richrm-"+uniqueEmail(t, "g"), false)
	m.expect(m.asAdmin("POST", "/api/v1/admin/grants", map[string]any{"group_id": rich, "action": "manage_connections"}), http.StatusCreated, "")
	modest := m.createGroupVia("modestrm-"+uniqueEmail(t, "g"), false)
	m.expect(m.asAdmin("POST", "/api/v1/admin/grants", map[string]any{"group_id": modest, "action": "run", "label": "dev"}), http.StatusCreated, "")
	_, scopedToken := m.scopedManager()

	member := m.newUser("member")
	m.expect(m.asAdmin("PATCH", "/api/v1/admin/users/"+itoa(member.ID), map[string]any{"group_ids": []int64{rich, modest}}), http.StatusOK, "")
	patch := func(token string, groupIDs []int64) int {
		return m.send(sent{method: "PATCH", path: "/api/v1/admin/users/" + itoa(member.ID), bearer: token, body: map[string]any{"group_ids": groupIDs}}).Code
	}
	if code := patch(m.managerToken, []int64{modest}); code != http.StatusForbidden {
		t.Errorf("remove a membership of a richer group: %d, want 403", code)
	}
	if code := patch(scopedToken, []int64{modest}); code != http.StatusForbidden {
		t.Errorf("scoped manager removes a membership of a richer group: %d, want 403", code)
	}
	if !m.memberOf(member.ID)[rich] {
		t.Error("the richer membership was removed")
		m.expect(m.asAdmin("PATCH", "/api/v1/admin/users/"+itoa(member.ID), map[string]any{"group_ids": []int64{rich, modest}}), http.StatusOK, "")
	}
	// A group within their power can be left.
	if code := patch(scopedToken, []int64{rich}); code != http.StatusOK {
		t.Errorf("remove a membership within their power: %d, want 200", code)
	}

	mapping := func(method, name, token string, body any) int {
		return m.send(sent{method: method, path: "/api/v1/admin/idp-mappings/" + name, bearer: token, body: body}).Code
	}
	m.expect(m.asAdmin("PUT", "/api/v1/admin/idp-mappings/rich-rm", map[string]any{"group_id": rich}), http.StatusOK, "")
	m.expect(m.asAdmin("PUT", "/api/v1/admin/idp-mappings/modest-rm", map[string]any{"group_id": modest}), http.StatusOK, "")
	if code := mapping("DELETE", "rich-rm", m.managerToken, nil); code != http.StatusForbidden {
		t.Errorf("delete a mapping to a richer group: %d, want 403", code)
	}
	if code := mapping("PUT", "rich-rm", scopedToken, map[string]any{"group_id": modest}); code != http.StatusForbidden {
		t.Errorf("repoint a mapping away from a richer group: %d, want 403", code)
	}
	if code := mapping("DELETE", "rich-rm", scopedToken, nil); code != http.StatusForbidden {
		t.Errorf("scoped manager deletes a mapping to a richer group: %d, want 403", code)
	}
	if code := mapping("DELETE", "modest-rm", scopedToken, nil); code != http.StatusNoContent {
		t.Errorf("delete a mapping within their power: %d, want 204", code)
	}
	if code := m.asAdmin("DELETE", "/api/v1/admin/idp-mappings/rich-rm", nil).Code; code != http.StatusNoContent {
		t.Errorf("admin deletes the mapping: %d, want 204", code)
	}
}

// The scope-width half of the removal rule: the group holds `run` in prod, which
// is not admin-only, but a manager scoped to dev does not hold it.
func TestScopedManagerCannotRemoveFromAGroupWiderInScopeThanTheirOwn(t *testing.T) {
	m := newManagerHarness(t)
	prod := m.createGroupVia("prodrm-"+uniqueEmail(t, "g"), false)
	m.expect(m.asAdmin("POST", "/api/v1/admin/grants", map[string]any{"group_id": prod, "action": "run", "label": "prod"}), http.StatusCreated, "")
	_, scopedToken := m.scopedManager()

	member := m.newUser("prodmember")
	m.expect(m.asAdmin("PATCH", "/api/v1/admin/users/"+itoa(member.ID), map[string]any{"group_ids": []int64{prod}}), http.StatusOK, "")
	if code := m.send(sent{method: "PATCH", path: "/api/v1/admin/users/" + itoa(member.ID), bearer: scopedToken, body: map[string]any{"group_ids": []int64{}}}).Code; code != http.StatusForbidden {
		t.Errorf("remove a membership of a prod group: %d, want 403", code)
	}
	if !m.memberOf(member.ID)[prod] {
		t.Error("the prod membership was removed")
	}

	m.expect(m.asAdmin("PUT", "/api/v1/admin/idp-mappings/prod-rm", map[string]any{"group_id": prod}), http.StatusOK, "")
	modest := m.createGroupVia("modestprod-"+uniqueEmail(t, "g"), false)
	m.expect(m.asAdmin("POST", "/api/v1/admin/grants", map[string]any{"group_id": modest, "action": "run", "label": "dev"}), http.StatusCreated, "")
	path := "/api/v1/admin/idp-mappings/prod-rm"
	if code := m.send(sent{method: "PUT", path: path, bearer: scopedToken, body: map[string]any{"group_id": modest}}).Code; code != http.StatusForbidden {
		t.Errorf("repoint a mapping away from a prod group: %d, want 403", code)
	}
	if code := m.send(sent{method: "DELETE", path: path, bearer: scopedToken}).Code; code != http.StatusForbidden {
		t.Errorf("delete a mapping to a prod group: %d, want 403", code)
	}
	mappings, err := store.ListIDPMappings(context.Background(), m.pool)
	if err != nil || mappings["prod-rm"] != prod {
		t.Errorf("mapping = %v, %v; want unchanged pointing at the prod group", mappings["prod-rm"], err)
	}
}

// Creating an account is administrator power: a manage_access holder could
// otherwise make a second identity for itself.
func TestManageAccessHolderCannotCreateAccounts(t *testing.T) {
	m := newManagerHarness(t)
	for _, source := range []string{"local", "service"} {
		email := uniqueEmail(t, "puppet-"+source)
		body := map[string]any{"email": email, "name": "Puppet", "source": source, "password": shortPassword}
		if code := m.asManager("POST", "/api/v1/admin/users", body); code != http.StatusForbidden {
			t.Errorf("create a %s account: status %d, want 403", source, code)
		}
		if _, err := store.UserByEmail(context.Background(), m.pool, email); err == nil {
			t.Errorf("a refused request created the %s user", source)
		}
	}
	// Control: an administrator still can.
	m.expect(m.asAdmin("POST", "/api/v1/admin/users", map[string]any{"email": uniqueEmail(t, "byadmin"), "name": "Made", "source": "local", "password": shortPassword}), http.StatusCreated, "")
}

// Disabling or enabling a user follows the group rule: a non-admin may do it
// only when every group the user is in holds no more than the caller does.
func TestManageAccessHolderCannotToggleUsersWithMorePower(t *testing.T) {
	m := newManagerHarness(t)
	victim := m.newUser("victim")
	m.grant(victim.ID, "manage_connections")
	m.grant(victim.ID, "view_audit")
	victimToken, _ := m.newToken(victim.ID)
	path := "/api/v1/admin/users/" + itoa(victim.ID)

	if code := m.asManager("PATCH", path, map[string]any{"disabled": true}); code != http.StatusForbidden {
		t.Errorf("disable a user with more power: status %d, want 403", code)
	}
	user, err := store.UserByID(context.Background(), m.pool, victim.ID)
	if err != nil || user.Disabled {
		t.Errorf("the refused request disabled the user (err %v)", err)
	}
	tokens, err := store.ListTokens(context.Background(), m.pool, victim.ID)
	if err != nil {
		t.Fatalf("ListTokens: %v", err)
	}
	for _, tok := range tokens {
		if tok.RevokedAt != nil {
			t.Error("the refused request revoked the user's tokens")
		}
	}
	if code := m.send(sent{method: "GET", path: "/api/v1/me", bearer: victimToken}).Code; code != http.StatusOK {
		t.Errorf("the victim's token after the refused disable: status %d, want 200", code)
	}

	// An administrator disables it; the manager still cannot enable it again.
	m.expect(m.asAdmin("PATCH", path, map[string]any{"disabled": true}), http.StatusOK, "")
	if code := m.asManager("PATCH", path, map[string]any{"disabled": false}); code != http.StatusForbidden {
		t.Errorf("enable a user with more power: status %d, want 403", code)
	}
	if user, err := store.UserByID(context.Background(), m.pool, victim.ID); err != nil || !user.Disabled {
		t.Errorf("the refused request enabled the user (err %v)", err)
	}

	// The group rule counts memberships that come from the identity provider too.
	idpUser := m.newUser("idpmember")
	idpGroup := m.createGroupVia("idp-rich-"+uniqueEmail(t, "g"), false)
	m.expect(m.asAdmin("POST", "/api/v1/admin/grants", map[string]any{"group_id": idpGroup, "action": "manage_connections"}), http.StatusCreated, "")
	if err := store.ReplaceIDPMemberships(context.Background(), m.pool, idpUser.ID, []int64{idpGroup}); err != nil {
		t.Fatalf("ReplaceIDPMemberships: %v", err)
	}
	idpPath := "/api/v1/admin/users/" + itoa(idpUser.ID)
	if code := m.asManager("PATCH", idpPath, map[string]any{"disabled": true}); code != http.StatusForbidden {
		t.Errorf("disable a user whose extra power comes from the provider: status %d, want 403", code)
	}
	m.expect(m.asAdmin("PATCH", idpPath, map[string]any{"disabled": true}), http.StatusOK, "")
	if code := m.asManager("PATCH", idpPath, map[string]any{"disabled": false}); code != http.StatusForbidden {
		t.Errorf("enable a user whose extra power comes from the provider: status %d, want 403", code)
	}

	// Allowed: a user whose groups are all within the manager's power.
	plain := m.newUser("plainmember")
	plainPath := "/api/v1/admin/users/" + itoa(plain.ID)
	if code := m.asManager("PATCH", plainPath, map[string]any{"disabled": true}); code != http.StatusOK {
		t.Errorf("disable a user with no extra power: status %d, want 200", code)
	}
	if code := m.asManager("PATCH", plainPath, map[string]any{"disabled": false}); code != http.StatusForbidden {
		t.Errorf("enable it again: status %d, want 403 (administrators only)", code)
	}
}

// manage_jobs is handed out by administrators only; approve stays within the
// caller's own power.
func TestManageJobsGrantIsAdminOnly(t *testing.T) {
	m := newManagerHarness(t)
	// The manager holds manage_jobs itself, so only the admin-only rule can refuse.
	m.grant(m.manager.ID, "manage_jobs")
	target := m.createGroupVia("jobs-"+uniqueEmail(t, "g"), false)
	if code := m.asManager("POST", "/api/v1/admin/grants", map[string]any{"group_id": target, "action": "manage_jobs"}); code != http.StatusForbidden {
		t.Errorf("create a manage_jobs grant: status %d, want 403", code)
	}
	rec := m.asAdmin("POST", "/api/v1/admin/grants", map[string]any{"group_id": target, "action": "manage_jobs"})
	m.expect(rec, http.StatusCreated, "")
	id := int64(decodeObject(t, rec)["id"].(float64))
	if code := m.asManager("DELETE", "/api/v1/admin/grants/"+itoa(id), nil); code != http.StatusForbidden {
		t.Errorf("delete a manage_jobs grant: status %d, want 403", code)
	}
	m.expect(m.asAdmin("DELETE", "/api/v1/admin/grants/"+itoa(id), nil), http.StatusNoContent, "")
}

// Re-enabling a user is an administrator's act: a manager who could bring a
// dormant account back would have a second identity to approve their own runs.
func TestOnlyAdministratorsReEnableUsers(t *testing.T) {
	m := newManagerHarness(t)
	user := m.newUser("dormant")
	path := "/api/v1/admin/users/" + itoa(user.ID)
	m.expect(m.asAdmin("PATCH", path, map[string]any{"disabled": true}), http.StatusOK, "")
	if code := m.asManager("PATCH", path, map[string]any{"disabled": false}); code != http.StatusForbidden {
		t.Errorf("manager enables a disabled user: status %d, want 403", code)
	}
	if got, err := store.UserByID(context.Background(), m.pool, user.ID); err != nil || !got.Disabled {
		t.Errorf("the refused request enabled the user (err %v)", err)
	}
	m.expect(m.asAdmin("PATCH", path, map[string]any{"disabled": false}), http.StatusOK, "")
}
