package api

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/mail"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/jackc/pgx/v5"
	valkey "github.com/valkey-io/valkey-go"

	"github.com/rcss-labs/yumdrake/internal/audit"
	"github.com/rcss-labs/yumdrake/internal/auth"
	"github.com/rcss-labs/yumdrake/internal/store"
)

const (
	maxNameLength      = 100
	maxGroupNameLength = 100
	maxIDPGroupLength  = 255
	defaultAuditLimit  = 50
	maxAuditLimit      = 200
)

// environmentPattern is what an environment name looks like in the inventory.
var environmentPattern = regexp.MustCompile(`^[a-z0-9][a-z0-9-]{0,62}$`)

// auditActionPattern is what an action= filter of the audit list may hold: an
// action name, or a prefix of one that ends in a dot.
var auditActionPattern = regexp.MustCompile(`^[a-z0-9_.]{1,100}$`)

// errUserHasHistory is returned when a user to delete is named by runs, approvals,
// freezes, schedules or audit entries.
var errUserHasHistory = errors.New("this user has history (runs, approvals, freezes, schedules or audit entries) and can only be disabled")

// errDeleteSelf is returned when an administrator tries to delete their own account.
var errDeleteSelf = errors.New("you cannot delete your own account")

// errLastAdmin is returned when a change would leave no enabled user in an
// admin group.
var errLastAdmin = errors.New("at least one enabled user must stay in an admin group")

// errAdminRequired is returned when a change touches administrator power and
// the caller is not a global administrator: manage_access alone is not enough.
var errAdminRequired = errors.New("only an administrator may change administrator access")

// isAdmin reports whether the request's principal is a global administrator.
func isAdmin(r *http.Request) bool {
	principal, ok := PrincipalFrom(r.Context())
	return ok && principal.Admin
}

// errGrantTooWide is returned when a non-admin would hand out (or take away, or
// pull someone into a group that holds) more than they hold themselves.
var errGrantTooWide = errors.New("you may only manage grants for an action and scope you hold yourself")

// adminOnlyGrantActions can be granted or revoked only by a global admin. The
// inventory actions are not listed: like the other ordinary global actions they
// can be handed out by a manage_access holder who holds them (manage_inventory
// covers view_inventory).
var adminOnlyGrantActions = map[string]bool{
	string(auth.ManageAccess): true, string(auth.ManageConnections): true, string(auth.ViewAudit): true,
	string(auth.ManageJobs): true, string(auth.ManageSecrets): true,
	string(auth.ViewSecrets): true, string(auth.UseAssistant): true,
}

// checkGrantAllowed is the rule for a caller without Admin: not an admin-only
// action, and an action and scope the caller holds (Principal.Can on the
// grant's own label, environment and folder, so a wider grant is refused).
func checkGrantAllowed(principal auth.Principal, g store.Grant) error {
	if principal.Admin {
		return nil
	}
	if adminOnlyGrantActions[g.Action] {
		return errAdminRequired
	}
	if !principal.Can(auth.Action(g.Action), auth.Target{Label: g.Label, Environment: g.Environment, FolderID: g.FolderID}) {
		return errGrantTooWide
	}
	return nil
}

// checkGroupWithinPower refuses a non-admin pulling anyone into a group (by
// membership or by an identity-provider mapping) whose grants exceed the
// caller's own: that would be the same as creating those grants.
func checkGroupWithinPower(ctx context.Context, db store.DBTX, principal auth.Principal, groupID int64) error {
	if principal.Admin {
		return nil
	}
	grants, err := store.ListGrants(ctx, db)
	if err != nil {
		return err
	}
	for _, g := range grants {
		if g.GroupID == groupID {
			if err := checkGrantAllowed(principal, g); err != nil {
				return errGrantTooWide
			}
		}
	}
	return nil
}

// adminGroupIDs returns the ids of the admin groups, read inside the caller's
// transaction (and so under its admin lock).
func adminGroupIDs(ctx context.Context, db store.DBTX) (map[int64]bool, error) {
	groups, err := store.ListGroups(ctx, db)
	if err != nil {
		return nil, err
	}
	out := map[int64]bool{}
	for _, g := range groups {
		if g.Admin {
			out[g.ID] = true
		}
	}
	return out, nil
}

// writeAccessError maps the store's sentinels to API answers. The messages of
// store.ErrInvalid describe a rule and never repeat a secret.
func (s *server) writeAccessError(w http.ResponseWriter, r *http.Request, err error, what string) {
	switch {
	case errors.Is(err, store.ErrNotFound):
		notFound(w, what)
	case errors.Is(err, errGrantTooWide):
		writeError(w, http.StatusForbidden, codeForbidden, errGrantTooWide.Error())
	case errors.Is(err, errAdminRequired):
		writeError(w, http.StatusForbidden, codeForbidden, errAdminRequired.Error())
	case errors.Is(err, errLastAdmin):
		writeError(w, http.StatusConflict, codeConflict, errLastAdmin.Error())
	case errors.Is(err, store.ErrUserHasHistory):
		writeError(w, http.StatusConflict, codeConflict, errUserHasHistory.Error())
	case errors.Is(err, errDeleteSelf):
		writeError(w, http.StatusConflict, codeConflict, errDeleteSelf.Error())
	case errors.Is(err, store.ErrDuplicate):
		writeError(w, http.StatusConflict, codeConflict, what+" already exists")
	case errors.Is(err, store.ErrInvalidReference):
		invalid(w, "the request names a group or folder that does not exist")
	case errors.Is(err, store.ErrInvalid):
		invalid(w, err.Error())
	default:
		s.internalError(w, r, err)
	}
}

// guardAdmins runs change under the admin lock and refuses it (so the
// transaction rolls back) when it takes the last enabled administrator away.
// The lock is held to the end of the transaction, so a concurrent change that
// could also remove an administrator waits and then counts afresh.
func guardAdmins(ctx context.Context, tx pgx.Tx, change func() error) error {
	if err := store.LockAdminChanges(ctx, tx); err != nil {
		return err
	}
	before, err := store.CountEnabledAdmins(ctx, tx)
	if err != nil {
		return err
	}
	if err := change(); err != nil {
		return err
	}
	after, err := store.CountEnabledAdmins(ctx, tx)
	if err != nil {
		return err
	}
	if before > 0 && after == 0 {
		return errLastAdmin
	}
	return nil
}

// ---- users ----

// groupRef is a group as listed on a user.
type groupRef struct {
	ID   int64  `json:"id"`
	Name string `json:"name"`
	// Source is "manual" when an administrator put the user in the group and
	// "idp" when only the identity provider did. A user in a group both ways
	// reports "manual": that membership survives removal at the provider, and
	// it is the one a PATCH of group_ids can change.
	Source string `json:"source"`
}

type groupView struct {
	ID          int64  `json:"id"`
	Name        string `json:"name"`
	Admin       bool   `json:"admin"`
	MemberCount int    `json:"member_count"`
}

func groupViewOf(g store.Group, members int) groupView {
	return groupView{ID: g.ID, Name: g.Name, Admin: g.Admin, MemberCount: members}
}

type userResponse struct {
	ID           int64      `json:"id"`
	Email        string     `json:"email"`
	Name         string     `json:"name"`
	Source       string     `json:"source"`
	Disabled     bool       `json:"disabled"`
	LastSignInAt *time.Time `json:"last_sign_in_at"`
	CreatedAt    time.Time  `json:"created_at"`
	Groups       []groupRef `json:"groups"`
	// SessionsRevoked is set by a PATCH that disables the user: false means
	// the sessions could not be deleted (Valkey is down). The user is refused
	// on every request regardless, so the disable stands.
	SessionsRevoked *bool `json:"sessions_revoked,omitempty"`
}

func (s *server) userView(ctx context.Context, u store.User) (userResponse, error) {
	groups, err := store.GroupsOfUser(ctx, s.Pool, u.ID)
	if err != nil {
		return userResponse{}, err
	}
	manualIDs, err := store.ManualGroupIDs(ctx, s.Pool, u.ID)
	if err != nil {
		return userResponse{}, err
	}
	manual := make(map[int64]bool, len(manualIDs))
	for _, id := range manualIDs {
		manual[id] = true
	}
	out := userResponse{ID: u.ID, Email: u.Email, Name: u.Name, Source: u.Source, Disabled: u.Disabled,
		LastSignInAt: u.LastLoginAt, CreatedAt: u.CreatedAt, Groups: []groupRef{}}
	for _, g := range groups {
		source := "idp"
		if manual[g.ID] {
			source = "manual"
		}
		out.Groups = append(out.Groups, groupRef{ID: g.ID, Name: g.Name, Source: source})
	}
	return out, nil
}

func (s *server) listUsers(w http.ResponseWriter, r *http.Request) {
	users, err := store.ListUsers(r.Context(), s.Pool)
	if err != nil {
		s.internalError(w, r, err)
		return
	}
	out := make([]userResponse, 0, len(users))
	for _, u := range users {
		view, err := s.userView(r.Context(), u)
		if err != nil {
			s.internalError(w, r, err)
			return
		}
		out = append(out, view)
	}
	writeJSON(w, http.StatusOK, map[string]any{"users": out})
}

func (s *server) createUser(w http.ResponseWriter, r *http.Request) {
	var req struct {
		Email    string `json:"email"`
		Name     string `json:"name"`
		Source   string `json:"source"`
		Password string `json:"password" text:"any"`
	}
	if !decodeBody(w, r, &req) {
		return
	}
	// A new account is a new identity: only an administrator may create one.
	if !isAdmin(r) {
		s.writeAccessError(w, r, errAdminRequired, "user")
		return
	}
	email := strings.ToLower(strings.TrimSpace(req.Email))
	name := strings.TrimSpace(req.Name)
	if parsed, err := mail.ParseAddress(email); err != nil || parsed.Address != email || len(email) > maxEmailLength {
		invalid(w, "email must be a plain email address")
		return
	}
	if name == "" || len(name) > maxNameLength {
		invalid(w, fmt.Sprintf("name is required and at most %d characters", maxNameLength))
		return
	}
	if req.Source != "local" && req.Source != "service" {
		invalid(w, `source must be "local" or "service"`)
		return
	}
	if len(req.Password) > maxPasswordLength {
		invalid(w, "password is too long")
		return
	}
	hash, err := auth.HashPassword(req.Password)
	if errors.Is(err, auth.ErrWeakPassword) {
		invalid(w, err.Error())
		return
	}
	if err != nil {
		s.internalError(w, r, err)
		return
	}
	var created store.User
	err = s.auditedWrite(r, func(ctx context.Context, tx pgx.Tx) (audit.Event, error) {
		var err error
		created, err = store.CreateLocalUser(ctx, tx, email, name, req.Source, hash)
		return audit.Event{Action: "user.create", TargetType: "user", TargetID: idString(created.ID),
			Detail: map[string]any{"email": email, "name": name, "source": req.Source}}, err
	})
	if err != nil {
		s.writeAccessError(w, r, err, fmt.Sprintf("user %q", email))
		return
	}
	view, err := s.userView(r.Context(), created)
	if err != nil {
		s.internalError(w, r, err)
		return
	}
	writeJSON(w, http.StatusCreated, view)
}

func idString(n int64) string { return strconv.FormatInt(n, 10) }

func (s *server) updateUser(w http.ResponseWriter, r *http.Request) {
	id, ok := pathID(r)
	if !ok {
		notFound(w, "user")
		return
	}
	var req struct {
		Disabled       *bool    `json:"disabled"`
		ManualGroupIDs *[]int64 `json:"group_ids"`
	}
	if !decodeBody(w, r, &req) {
		return
	}
	if req.Disabled == nil && req.ManualGroupIDs == nil {
		invalid(w, "disabled or group_ids is required")
		return
	}
	err := s.auditedWrite(r, func(ctx context.Context, tx pgx.Tx) (audit.Event, error) {
		var event audit.Event
		err := guardAdmins(ctx, tx, func() error {
			user, err := store.UserByID(ctx, tx, id)
			if err != nil {
				return err
			}
			beforeManual, err := store.ManualGroupIDs(ctx, tx, id)
			if err != nil {
				return err
			}
			if !isAdmin(r) {
				if err := refuseAdminPowerInUserChange(ctx, tx, id, req.Disabled != nil, beforeManual, req.ManualGroupIDs); err != nil {
					return err
				}
				principal, _ := PrincipalFrom(ctx)
				if req.Disabled != nil && !*req.Disabled && user.Disabled {
					// Bringing a dormant account back hands the caller a second identity
					// (with a reset link, one that could approve their own runs), so only
					// an administrator may do it, as only an administrator creates users.
					return errAdminRequired
				}
				if req.Disabled != nil {
					// Disabling or enabling a user changes what they can do, so it needs the
					// same power as the groups they are in, whether put there by hand or by the provider.
					memberOf, err := store.GroupsOfUser(ctx, tx, id)
					if err != nil {
						return err
					}
					for _, g := range memberOf {
						if err := checkGroupWithinPower(ctx, tx, principal, g.ID); err != nil {
							return err
						}
					}
				}
				if req.ManualGroupIDs != nil {
					for _, groupID := range *req.ManualGroupIDs {
						if !slices.Contains(beforeManual, groupID) {
							if err := checkGroupWithinPower(ctx, tx, principal, groupID); err != nil {
								return err
							}
						}
					}
					// Taking someone out of a group weakens them as much as the group's grants allow.
					for _, groupID := range beforeManual {
						if !slices.Contains(*req.ManualGroupIDs, groupID) {
							if err := checkGroupWithinPower(ctx, tx, principal, groupID); err != nil {
								return err
							}
						}
					}
				}
			}
			before := map[string]any{"disabled": user.Disabled, "group_ids": beforeManual}
			after := map[string]any{"disabled": user.Disabled, "group_ids": beforeManual}
			if req.Disabled != nil {
				if err := store.SetDisabled(ctx, tx, id, *req.Disabled); err != nil {
					return err
				}
				after["disabled"] = *req.Disabled
				if *req.Disabled {
					// Revoked, not just refused: enabling the user again must not bring the tokens back.
					revoked, err := store.RevokeAllTokens(ctx, tx, id, s.Now())
					if err != nil {
						return err
					}
					after["cli_logins_revoked"] = revoked
					// Their schedules would run with an authority nobody can vouch for now.
					paused, err := store.PauseSchedulesOwnedBy(ctx, tx, id, pauseReasonOwnerDisabled)
					if err != nil {
						return err
					}
					for _, scheduleID := range paused {
						if err := audit.Record(ctx, tx, nil, s.Now(), audit.Event{Action: "schedule.pause", TargetType: "schedule",
							TargetID: idString(scheduleID), Detail: map[string]any{"reason": pauseReasonOwnerDisabled, "owner_id": id}}); err != nil {
							return err
						}
					}
					// Their triggers start runs as them, so they stop too.
					pausedTriggers, err := store.PauseTriggersOwnedBy(ctx, tx, id, pauseReasonOwnerDisabled)
					if err != nil {
						return err
					}
					for _, triggerID := range pausedTriggers {
						if err := audit.Record(ctx, tx, nil, s.Now(), audit.Event{Action: "trigger.pause", TargetType: "trigger",
							TargetID: idString(triggerID), Detail: map[string]any{"reason": pauseReasonOwnerDisabled, "owner_id": id}}); err != nil {
							return err
						}
					}
				}
			}
			if req.ManualGroupIDs != nil {
				wanted := slices.Clone(*req.ManualGroupIDs)
				slices.Sort(wanted)
				wanted = slices.Compact(wanted)
				for _, groupID := range wanted {
					if err := store.SetManualMembership(ctx, tx, id, groupID, true); err != nil {
						return err
					}
				}
				for _, groupID := range beforeManual {
					if !slices.Contains(wanted, groupID) {
						if err := store.SetManualMembership(ctx, tx, id, groupID, false); err != nil {
							return err
						}
					}
				}
				after["group_ids"] = wanted
			}
			event = audit.Event{Action: "user.update", TargetType: "user", TargetID: idString(id),
				Detail: map[string]any{"email": user.Email, "before": before, "after": after}}
			return nil
		})
		return event, err
	})
	if err != nil {
		s.writeAccessError(w, r, err, "user")
		return
	}
	// The disable is committed and enforced on every request (Resolve refuses
	// a disabled user), so sessions are deleted before anything that can fail
	// (reading the user back). A Valkey failure only leaves stale sessions that
	// can no longer be used: say so in the response, log without session ids,
	// and still answer 200.
	var sessionsDeleted *bool
	if req.Disabled != nil && *req.Disabled {
		deleted := s.deleteUserSessions(r, id)
		sessionsDeleted = &deleted
		s.dropConfirmedDeviceSignIns(r, id)
	}
	user, err := store.UserByID(r.Context(), s.Pool, id)
	if err != nil {
		s.internalError(w, r, err)
		return
	}
	view, err := s.userView(r.Context(), user)
	if err != nil {
		s.internalError(w, r, err)
		return
	}
	view.SessionsRevoked = sessionsDeleted
	writeJSON(w, http.StatusOK, view)
}

// deleteUser removes a user who has no history. It needs the same power as
// disabling one, so a caller without Admin is held to the same group checks.
func (s *server) deleteUser(w http.ResponseWriter, r *http.Request) {
	id, ok := pathID(r)
	if !ok {
		notFound(w, "user")
		return
	}
	principal, _ := PrincipalFrom(r.Context())
	if principal.UserID == id {
		s.writeAccessError(w, r, errDeleteSelf, "user")
		return
	}
	err := s.auditedWrite(r, func(ctx context.Context, tx pgx.Tx) (audit.Event, error) {
		var event audit.Event
		err := guardAdmins(ctx, tx, func() error {
			user, err := store.UserByID(ctx, tx, id)
			if err != nil {
				return err
			}
			if !isAdmin(r) {
				beforeManual, err := store.ManualGroupIDs(ctx, tx, id)
				if err != nil {
					return err
				}
				if err := refuseAdminPowerInUserChange(ctx, tx, id, true, beforeManual, nil); err != nil {
					return err
				}
				memberOf, err := store.GroupsOfUser(ctx, tx, id)
				if err != nil {
					return err
				}
				for _, g := range memberOf {
					if err := checkGroupWithinPower(ctx, tx, principal, g.ID); err != nil {
						return err
					}
				}
			}
			if err := store.DeleteUser(ctx, tx, id); err != nil {
				return err
			}
			event = audit.Event{Action: "user.delete", TargetType: "user", TargetID: idString(id),
				Detail: map[string]any{"email": user.Email}}
			return nil
		})
		return event, err
	})
	if err != nil {
		s.writeAccessError(w, r, err, "user")
		return
	}
	s.deleteUserSessions(r, id)
	s.dropConfirmedDeviceSignIns(r, id)
	if s.Assistant != nil {
		ctx, cancel := context.WithTimeout(context.WithoutCancel(r.Context()), 5*time.Second)
		if err := s.Assistant.DeleteUserConversations(ctx, id); err != nil {
			s.Log.Error("delete the assistant conversations of a deleted user", "user_id", id, "error", err.Error())
		}
		cancel()
	}
	w.WriteHeader(http.StatusNoContent)
}

// refuseAdminPowerInUserChange is the check a caller without Admin passes
// before a user change: it may not disable or enable someone who is in an admin
// group (through any source), nor add or remove a membership of an admin group.
func refuseAdminPowerInUserChange(ctx context.Context, tx pgx.Tx, userID int64, touchesDisabled bool, beforeManual []int64, wantedManual *[]int64) error {
	admins, err := adminGroupIDs(ctx, tx)
	if err != nil {
		return err
	}
	if touchesDisabled {
		memberOf, err := store.GroupsOfUser(ctx, tx, userID)
		if err != nil {
			return err
		}
		for _, g := range memberOf {
			if admins[g.ID] {
				return errAdminRequired
			}
		}
	}
	if wantedManual != nil {
		for _, groupID := range *wantedManual {
			if admins[groupID] && !slices.Contains(beforeManual, groupID) {
				return errAdminRequired
			}
		}
		for _, groupID := range beforeManual {
			if admins[groupID] && !slices.Contains(*wantedManual, groupID) {
				return errAdminRequired
			}
		}
	}
	return nil
}

// dropConfirmedDeviceSignIns deletes the device sign-ins this user confirmed
// and nobody collected yet, so a code confirmed before the disable cannot be
// collected after the user is enabled again. A pending sign-in belongs to no one
// yet and is left alone. Best effort, logged: Resolve refuses a disabled user
// at collection anyway.
func (s *server) dropConfirmedDeviceSignIns(r *http.Request, userID int64) {
	ctx, cancel := context.WithTimeout(context.WithoutCancel(r.Context()), 2*valkeyTimeout)
	defer cancel()
	want := idString(userID)
	var cursor uint64
	for {
		entry, err := s.Valkey.Do(ctx, s.Valkey.B().Scan().Cursor(cursor).Match(s.KeyPrefix+"device:*").Count(200).Build()).AsScanEntry()
		if err != nil {
			s.Log.Error("drop device sign-ins of a disabled user", "user_id", userID, "error", err.Error())
			return
		}
		for _, key := range entry.Elements {
			if err := dropConfirmedByScript.Exec(ctx, s.Valkey, []string{key}, []string{want}).Error(); err != nil && !isNil(err) {
				s.Log.Error("drop a device sign-in of a disabled user", "user_id", userID, "error", err.Error())
			}
		}
		if cursor = entry.Cursor; cursor == 0 {
			return
		}
	}
}

// dropConfirmedByScript deletes the key only while it holds a confirmed device
// record of the given user id; any other value is left alone. The record is
// "v1.<mac>.<json>" (see session.SealRecord); only the JSON is read here, and
// deleting on a forged record is harmless.
var dropConfirmedByScript = valkey.NewLuaScript(`
local v = redis.call('GET', KEYS[1])
if not v then return 0 end
local body = string.match(v, '^[^.]*%.[^.]*%.(.*)$') or v
local ok, d = pcall(cjson.decode, body)
if ok and type(d) == 'table' and d.state == 'confirmed' and d.user_id == tonumber(ARGV[1]) then
  return redis.call('DEL', KEYS[1])
end
return 0`)

func (s *server) deleteUserSessions(r *http.Request, userID int64) bool {
	ctx, cancel := context.WithTimeout(context.WithoutCancel(r.Context()), valkeyTimeout)
	defer cancel()
	if err := s.Sessions.DeleteAllForUser(ctx, userID); err != nil {
		s.Log.Error("delete sessions of a disabled user failed; the user is refused on every request anyway",
			"user_id", userID, "error", err.Error())
		return false
	}
	return true
}

// ---- groups ----

func (s *server) listGroups(w http.ResponseWriter, r *http.Request) {
	groups, err := store.ListGroups(r.Context(), s.Pool)
	if err == nil {
		var counts map[int64]int
		if counts, err = store.GroupMemberCounts(r.Context(), s.Pool); err == nil {
			out := make([]groupView, 0, len(groups))
			for _, g := range groups {
				out = append(out, groupViewOf(g, counts[g.ID]))
			}
			writeJSON(w, http.StatusOK, map[string]any{"groups": out})
			return
		}
	}
	s.internalError(w, r, err)
}

func (s *server) createGroup(w http.ResponseWriter, r *http.Request) {
	var req struct {
		Name  string `json:"name"`
		Admin bool   `json:"admin"`
	}
	if !decodeBody(w, r, &req) {
		return
	}
	name := strings.TrimSpace(req.Name)
	if name == "" || len(name) > maxGroupNameLength {
		invalid(w, fmt.Sprintf("name is required and at most %d characters", maxGroupNameLength))
		return
	}
	if req.Admin && !isAdmin(r) {
		s.writeAccessError(w, r, errAdminRequired, "group")
		return
	}
	var created store.Group
	err := s.auditedWrite(r, func(ctx context.Context, tx pgx.Tx) (audit.Event, error) {
		var err error
		created, err = store.CreateGroup(ctx, tx, name, req.Admin)
		return audit.Event{Action: "group.create", TargetType: "group", TargetID: idString(created.ID),
			Detail: map[string]any{"name": name, "admin": req.Admin}}, err
	})
	if err != nil {
		s.writeAccessError(w, r, err, fmt.Sprintf("group %q", name))
		return
	}
	writeJSON(w, http.StatusCreated, groupViewOf(created, 0))
}

func (s *server) updateGroup(w http.ResponseWriter, r *http.Request) {
	id, ok := pathID(r)
	if !ok {
		notFound(w, "group")
		return
	}
	var req struct {
		Admin *bool `json:"admin"`
	}
	if !decodeBody(w, r, &req) {
		return
	}
	if req.Admin == nil {
		invalid(w, "admin is required")
		return
	}
	var updated store.Group
	err := s.auditedWrite(r, func(ctx context.Context, tx pgx.Tx) (audit.Event, error) {
		var event audit.Event
		err := guardAdmins(ctx, tx, func() error {
			groups, err := store.ListGroups(ctx, tx)
			if err != nil {
				return err
			}
			index := slices.IndexFunc(groups, func(g store.Group) bool { return g.ID == id })
			if index < 0 {
				return store.ErrNotFound
			}
			updated = groups[index]
			if (updated.Admin || *req.Admin) && !isAdmin(r) {
				return errAdminRequired
			}
			if err := store.SetGroupAdmin(ctx, tx, id, *req.Admin); err != nil {
				return err
			}
			event = audit.Event{Action: "group.update", TargetType: "group", TargetID: idString(id),
				Detail: map[string]any{"name": updated.Name,
					"before": map[string]any{"admin": updated.Admin}, "after": map[string]any{"admin": *req.Admin}}}
			updated.Admin = *req.Admin
			return nil
		})
		return event, err
	})
	if err != nil {
		s.writeAccessError(w, r, err, "group")
		return
	}
	counts, err := store.GroupMemberCounts(r.Context(), s.Pool)
	if err != nil {
		s.internalError(w, r, err)
		return
	}
	writeJSON(w, http.StatusOK, groupViewOf(updated, counts[id]))
}

// ---- identity-provider group mappings ----

type mappingView struct {
	IDPGroup string `json:"idp_group"`
	GroupID  int64  `json:"group_id"`
}

func (s *server) listIDPMappings(w http.ResponseWriter, r *http.Request) {
	mappings, err := store.ListIDPMappings(r.Context(), s.Pool)
	if err != nil {
		s.internalError(w, r, err)
		return
	}
	out := make([]mappingView, 0, len(mappings))
	for name, groupID := range mappings {
		out = append(out, mappingView{IDPGroup: name, GroupID: groupID})
	}
	slices.SortFunc(out, func(a, b mappingView) int { return strings.Compare(a.IDPGroup, b.IDPGroup) })
	writeJSON(w, http.StatusOK, map[string]any{"mappings": out})
}

// idpGroupName reads and checks the {idpGroup} path value.
func idpGroupName(w http.ResponseWriter, r *http.Request) (string, bool) {
	name := r.PathValue("idpGroup")
	if name == "" || len(name) > maxIDPGroupLength {
		invalid(w, fmt.Sprintf("the identity-provider group name is required and at most %d characters", maxIDPGroupLength))
		return "", false
	}
	return name, true
}

func (s *server) getIDPMapping(w http.ResponseWriter, r *http.Request) {
	name, ok := idpGroupName(w, r)
	if !ok {
		return
	}
	mappings, err := store.ListIDPMappings(r.Context(), s.Pool)
	if err != nil {
		s.internalError(w, r, err)
		return
	}
	groupID, found := mappings[name]
	if !found {
		notFound(w, "mapping")
		return
	}
	writeJSON(w, http.StatusOK, mappingView{IDPGroup: name, GroupID: groupID})
}

func (s *server) putIDPMapping(w http.ResponseWriter, r *http.Request) {
	name, ok := idpGroupName(w, r)
	if !ok {
		return
	}
	var req struct {
		GroupID int64 `json:"group_id"`
	}
	if !decodeBody(w, r, &req) {
		return
	}
	if req.GroupID <= 0 {
		invalid(w, "group_id is required")
		return
	}
	err := s.auditedWrite(r, func(ctx context.Context, tx pgx.Tx) (audit.Event, error) {
		// A mapping decides who becomes an administrator at the next sign-in, so
		// it changes under the same lock as the other admin-affecting writes.
		if err := store.LockAdminChanges(ctx, tx); err != nil {
			return audit.Event{}, err
		}
		mappings, err := store.ListIDPMappings(ctx, tx)
		if err != nil {
			return audit.Event{}, err
		}
		principal, _ := PrincipalFrom(ctx)
		if !principal.Admin {
			if err := checkGroupWithinPower(ctx, tx, principal, req.GroupID); err != nil {
				return audit.Event{}, err
			}
			// Repointing a mapping also removes it from the group it pointed at.
			if previous, had := mappings[name]; had {
				if err := checkGroupWithinPower(ctx, tx, principal, previous); err != nil {
					return audit.Event{}, err
				}
			}
		}
		if !principal.Admin {
			admins, err := adminGroupIDs(ctx, tx)
			if err != nil {
				return audit.Event{}, err
			}
			// Neither the group it points to now nor the one it will point to may be an admin group.
			if previous, had := mappings[name]; admins[req.GroupID] || (had && admins[previous]) {
				return audit.Event{}, errAdminRequired
			}
		}
		before := any(nil)
		if previous, had := mappings[name]; had {
			before = previous
		}
		err = store.SetIDPMapping(ctx, tx, name, req.GroupID)
		return audit.Event{Action: "idp_mapping.set", TargetType: "idp_mapping", TargetID: name,
			Detail: map[string]any{"before": map[string]any{"group_id": before}, "after": map[string]any{"group_id": req.GroupID}}}, err
	})
	if err != nil {
		s.writeAccessError(w, r, err, "mapping")
		return
	}
	writeJSON(w, http.StatusOK, mappingView{IDPGroup: name, GroupID: req.GroupID})
}

func (s *server) deleteIDPMapping(w http.ResponseWriter, r *http.Request) {
	name, ok := idpGroupName(w, r)
	if !ok {
		return
	}
	err := s.auditedWrite(r, func(ctx context.Context, tx pgx.Tx) (audit.Event, error) {
		if err := store.LockAdminChanges(ctx, tx); err != nil {
			return audit.Event{}, err
		}
		mappings, err := store.ListIDPMappings(ctx, tx)
		if err != nil {
			return audit.Event{}, err
		}
		if principal, _ := PrincipalFrom(ctx); !principal.Admin {
			admins, err := adminGroupIDs(ctx, tx)
			if err != nil {
				return audit.Event{}, err
			}
			if previous, had := mappings[name]; had && admins[previous] {
				return audit.Event{}, errAdminRequired
			}
			// Only what you hold: removing a mapping to a richer group weakens its members.
			if previous, had := mappings[name]; had {
				if err := checkGroupWithinPower(ctx, tx, principal, previous); err != nil {
					return audit.Event{}, err
				}
			}
		}
		if err := store.DeleteIDPMapping(ctx, tx, name); err != nil {
			return audit.Event{}, err
		}
		return audit.Event{Action: "idp_mapping.delete", TargetType: "idp_mapping", TargetID: name,
			Detail: map[string]any{"before": map[string]any{"group_id": mappings[name]}}}, nil
	})
	if err != nil {
		s.writeAccessError(w, r, err, "mapping")
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

// ---- grants ----

type grantResponse struct {
	ID          int64  `json:"id"`
	GroupID     int64  `json:"group_id"`
	Action      string `json:"action"`
	Label       string `json:"label"`
	Environment string `json:"environment"`
	FolderID    int64  `json:"folder_id"`
}

func grantResponseOf(g store.Grant) grantResponse {
	return grantResponse{ID: g.ID, GroupID: g.GroupID, Action: g.Action, Label: g.Label, Environment: g.Environment, FolderID: g.FolderID}
}

func grantDetail(g store.Grant) map[string]any {
	return map[string]any{"group_id": g.GroupID, "action": g.Action, "label": g.Label, "environment": g.Environment, "folder_id": g.FolderID}
}

func (s *server) listGrants(w http.ResponseWriter, r *http.Request) {
	grants, err := store.ListGrants(r.Context(), s.Pool)
	if err != nil {
		s.internalError(w, r, err)
		return
	}
	out := make([]grantResponse, 0, len(grants))
	for _, g := range grants {
		out = append(out, grantResponseOf(g))
	}
	writeJSON(w, http.StatusOK, map[string]any{"grants": out})
}

func (s *server) createGrant(w http.ResponseWriter, r *http.Request) {
	var req grantResponse
	if !decodeBody(w, r, &req) {
		return
	}
	if req.ID != 0 {
		invalid(w, "id is assigned by the server")
		return
	}
	if req.Environment != "" && !environmentPattern.MatchString(req.Environment) {
		invalid(w, "environment must be an environment name: lower case letters, digits and hyphens, at most 63 characters")
		return
	}
	var created store.Grant
	wanted := store.Grant{GroupID: req.GroupID, Action: req.Action, Label: req.Label, Environment: req.Environment, FolderID: req.FolderID}
	principal, _ := PrincipalFrom(r.Context())
	if err := checkGrantAllowed(principal, wanted); err != nil {
		s.writeAccessError(w, r, err, "grant")
		return
	}
	err := s.auditedWrite(r, func(ctx context.Context, tx pgx.Tx) (audit.Event, error) {
		var err error
		created, err = store.CreateGrant(ctx, tx, wanted)
		return audit.Event{Action: "grant.create", TargetType: "grant", TargetID: idString(created.ID), Detail: grantDetail(created)}, err
	})
	if err != nil {
		s.writeAccessError(w, r, err, "grant")
		return
	}
	writeJSON(w, http.StatusCreated, grantResponseOf(created))
}

func (s *server) deleteGrant(w http.ResponseWriter, r *http.Request) {
	id, ok := pathID(r)
	if !ok {
		notFound(w, "grant")
		return
	}
	err := s.auditedWrite(r, func(ctx context.Context, tx pgx.Tx) (audit.Event, error) {
		grants, err := store.ListGrants(ctx, tx)
		if err != nil {
			return audit.Event{}, err
		}
		index := slices.IndexFunc(grants, func(g store.Grant) bool { return g.ID == id })
		if index < 0 {
			return audit.Event{}, store.ErrNotFound
		}
		principal, _ := PrincipalFrom(ctx)
		if err := checkGrantAllowed(principal, grants[index]); err != nil {
			return audit.Event{}, err
		}
		if err := store.DeleteGrant(ctx, tx, id); err != nil {
			return audit.Event{}, err
		}
		return audit.Event{Action: "grant.delete", TargetType: "grant", TargetID: idString(id),
			Detail: map[string]any{"before": grantDetail(grants[index])}}, nil
	})
	if err != nil {
		s.writeAccessError(w, r, err, "grant")
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

// ---- audit log ----

type auditEntryResponse struct {
	ID         int64           `json:"id"`
	At         time.Time       `json:"at"`
	ActorID    *int64          `json:"actor_id"`
	Actor      string          `json:"actor"`
	Action     string          `json:"action"`
	TargetType string          `json:"target_type"`
	TargetID   string          `json:"target_id"`
	Detail     json.RawMessage `json:"detail,omitempty"`
}

// listAudit pages through the log, newest first. before is the id of the last
// entry of the previous page; a limit above 200 is capped to 200. dir=asc lists
// oldest first and pages with after instead of before. actor and target_type may
// repeat (any of the values); q searches actor, action, target type and target id.
// total counts the entries matching the filters, whatever the page.
func (s *server) listAudit(w http.ResponseWriter, r *http.Request) {
	query := r.URL.Query()
	var before, after int64
	for name, into := range map[string]*int64{"before": &before, "after": &after} {
		if raw := query.Get(name); raw != "" {
			parsed, err := strconv.ParseInt(raw, 10, 64)
			if err != nil || parsed < 0 {
				invalid(w, name+" must be a non-negative entry id")
				return
			}
			*into = parsed
		}
	}
	oldest := false
	switch query.Get("dir") {
	case "", "desc":
	case "asc":
		oldest = true
	default:
		invalid(w, "dir must be asc or desc")
		return
	}
	if oldest && before != 0 {
		invalid(w, "before pages the newest-first order; use after with dir=asc")
		return
	}
	if !oldest && after != 0 {
		invalid(w, "after pages the oldest-first order; use dir=asc")
		return
	}
	limit := defaultAuditLimit
	if raw := query.Get("limit"); raw != "" {
		parsed, err := strconv.Atoi(raw)
		if err != nil || parsed < 1 {
			invalid(w, "limit must be a positive number")
			return
		}
		limit = min(parsed, maxAuditLimit)
	}
	filter := store.AuditFilter{Before: before, After: after, Oldest: oldest, Limit: limit + 1, TargetType: query.Get("target_type"), TargetID: query.Get("target_id")}
	if raw := query.Get("action"); raw != "" {
		if !auditActionPattern.MatchString(raw) {
			invalid(w, "action must be up to 100 lower-case letters, digits, dots or underscores")
			return
		}
		filter.Action = raw
	}
	if raw := query.Get("actor"); raw != "" {
		if utf8.RuneCountInString(raw) > 320 {
			invalid(w, "actor must be at most 320 characters")
			return
		}
		filter.Actor = raw
	}
	// A repeated actor or target_type narrows to any of the values; the single value stays in Actor and
	// TargetType, which a request with one value of each has always used.
	if values := query["actor"]; len(values) > 1 {
		filter.Actor = ""
		for _, v := range values {
			if v == "" {
				continue
			}
			if utf8.RuneCountInString(v) > 320 {
				invalid(w, "actor must be at most 320 characters")
				return
			}
			filter.Actors = append(filter.Actors, v)
		}
	}
	if values := query["target_type"]; len(values) > 1 {
		filter.TargetType = ""
		for _, v := range values {
			if v != "" {
				filter.TargetTypes = append(filter.TargetTypes, v)
			}
		}
	}
	if len(filter.Actors) > maxFilterValues || len(filter.TargetTypes) > maxFilterValues {
		invalid(w, fmt.Sprintf("actor and target_type may each be given at most %d times", maxFilterValues))
		return
	}
	if raw := query.Get("q"); raw != "" {
		if utf8.RuneCountInString(raw) > 200 {
			invalid(w, "q must be at most 200 characters")
			return
		}
		filter.Query = raw
	}
	if raw := query.Get("since"); raw != "" {
		since, err := parseSince(raw, time.Now())
		if err != nil {
			invalid(w, err.Error())
			return
		}
		filter.Since = since
	}
	// One row more than asked for tells whether a further page exists.
	entries, err := store.ListAudit(r.Context(), s.Pool, filter)
	if err != nil {
		s.internalError(w, r, err)
		return
	}
	hasMore := len(entries) > limit
	if hasMore {
		entries = entries[:limit]
	}
	// The first page without a further one already tells the total; the count query runs only otherwise.
	var total int
	if before == 0 && after == 0 && !hasMore {
		total = len(entries)
	} else if total, err = store.CountAudit(r.Context(), s.Pool, filter); err != nil {
		s.internalError(w, r, err)
		return
	}
	out := make([]auditEntryResponse, 0, len(entries))
	for _, e := range entries {
		out = append(out, auditEntryResponse{ID: e.ID, At: e.At, ActorID: e.ActorID, Actor: e.Actor, Action: e.Action,
			TargetType: e.TargetType, TargetID: e.TargetID, Detail: e.Detail})
	}
	// next_before (newest first) and next_after (oldest first) are null on the last page and in the other order.
	var nextBefore, nextAfter *int64
	if hasMore {
		last := entries[len(entries)-1].ID
		if oldest {
			nextAfter = &last
		} else {
			nextBefore = &last
		}
	}
	body := map[string]any{"entries": out, "next_before": nextBefore, "next_after": nextAfter, "total": total}
	writeJSON(w, http.StatusOK, body)
}

type auditFiltersResponse struct {
	Actors      []string `json:"actors"`
	TargetTypes []string `json:"target_types"`
}

// listAuditFilters answers GET /api/v1/admin/audit/filters: the actors and target types in the log.
func (s *server) listAuditFilters(w http.ResponseWriter, r *http.Request) {
	values, err := store.ListAuditFilterValues(r.Context(), s.Pool)
	if err != nil {
		s.internalError(w, r, err)
		return
	}
	writeJSON(w, http.StatusOK, auditFiltersResponse{Actors: values.Actors, TargetTypes: values.TargetTypes})
}

// accessRoutes lists the access administration, token and device sign-in
// routes of the authenticated mux. Each states the action it needs.
func (s *server) accessRoutes() []routeDef {
	return []routeDef{
		{"GET /api/v1/admin/users", auth.ManageAccess, s.listUsers},
		{"POST /api/v1/admin/users", auth.ManageAccess, s.createUser},
		{"PATCH /api/v1/admin/users/{id}", auth.ManageAccess, s.updateUser},
		{"DELETE /api/v1/admin/users/{id}", auth.ManageAccess, s.deleteUser},
		{"POST /api/v1/admin/users/{id}/tokens", auth.ManageAccess, s.createServiceToken},
		{"PATCH /api/v1/admin/tokens/{id}", auth.ManageAccess, s.updateServiceToken},
		{"POST /api/v1/admin/users/{id}/password-reset", auth.ManageAccess, s.createPasswordReset},
		{"GET /api/v1/admin/groups", auth.ManageAccess, s.listGroups},
		{"POST /api/v1/admin/groups", auth.ManageAccess, s.createGroup},
		{"PATCH /api/v1/admin/groups/{id}", auth.ManageAccess, s.updateGroup},
		{"GET /api/v1/admin/idp-mappings", auth.ManageAccess, s.listIDPMappings},
		{"GET /api/v1/admin/idp-mappings/{idpGroup}", auth.ManageAccess, s.getIDPMapping},
		{"PUT /api/v1/admin/idp-mappings/{idpGroup}", auth.ManageAccess, s.putIDPMapping},
		{"DELETE /api/v1/admin/idp-mappings/{idpGroup}", auth.ManageAccess, s.deleteIDPMapping},
		{"GET /api/v1/admin/grants", auth.ManageAccess, s.listGrants},
		{"POST /api/v1/admin/grants", auth.ManageAccess, s.createGrant},
		{"DELETE /api/v1/admin/grants/{id}", auth.ManageAccess, s.deleteGrant},
		{"GET /api/v1/admin/tokens", auth.ManageAccess, s.listAllTokens},
		{"DELETE /api/v1/admin/tokens/{id}", auth.ManageAccess, s.revokeAnyToken},
		{"GET /api/v1/admin/audit", auth.ViewAudit, s.listAudit},
		{"GET /api/v1/admin/audit/filters", auth.ViewAudit, s.listAuditFilters},
		// Every signed-in principal has View; these touch only the caller's own data.
		{"GET /api/v1/tokens", auth.View, s.listTokens},
		{"POST /api/v1/me/password", auth.View, s.changePassword},
		{"POST /api/v1/tokens", auth.View, s.createToken},
		{"PATCH /api/v1/tokens/{id}", auth.View, s.updateToken},
		{"DELETE /api/v1/tokens/{id}", auth.View, s.revokeToken},
		// Session principals only: the handler answers 403 to a bearer token.
		{"POST /api/v1/cli/login/confirm", auth.View, s.confirmDeviceLogin},
		{"GET /api/v1/cli/login/request", auth.View, s.lookupDeviceRequest},
	}
}
