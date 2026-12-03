// Package auth holds the identity of the caller (Principal), the permission
// rule that decides what a Principal may do, and password hashing.
package auth

import (
	"time"

	"github.com/rcss-labs/yumdrake/internal/store"
)

// Action is something a principal may be allowed to do.
type Action string

const (
	View              Action = "view"
	ViewLogs          Action = "view_logs"
	Run               Action = "run"
	Cancel            Action = "cancel"
	Approve           Action = "approve"
	Restore           Action = "restore"
	ManageJobs        Action = "manage_jobs"
	ManageConnections Action = "manage_connections"
	ManageAccess      Action = "manage_access"
	ManageSecrets     Action = "manage_secrets"
	// ViewInventory shows the Inventory screen and the full inventory;
	// ManageInventory (sync it) implies it. ViewSecrets shows the Secrets screen;
	// ManageSecrets implies it. All four are global.
	ViewInventory   Action = "view_inventory"
	ManageInventory Action = "manage_inventory"
	ViewSecrets     Action = "view_secrets"
	// ManageSchedules is scoped like Run: by label, environment or folder.
	ManageSchedules Action = "manage_schedules"
	ViewAudit       Action = "view_audit"
	// Freeze and LiftFreeze are scoped by label or environment (never folder).
	Freeze     Action = "freeze"
	LiftFreeze Action = "lift_freeze"
)

// knownActions is the closed set of actions. Anything else is refused for
// everyone, admins included, so a typo can never be granted by accident.
var knownActions = map[Action]bool{
	View: true, ViewLogs: true, Run: true, Cancel: true, Approve: true, Restore: true,
	ManageJobs: true, ManageConnections: true, ManageAccess: true, ManageSecrets: true, ManageSchedules: true, ViewAudit: true,
	ViewInventory: true, ManageInventory: true, ViewSecrets: true,
	Freeze: true, LiftFreeze: true,
}

// impliedBy maps an action to the stronger action that includes it. It is the
// only place the implication lives, so every check (Can, CanSomewhere, the
// grant-delegation rule that uses Can) agrees.
var impliedBy = map[Action]Action{
	ViewInventory: ManageInventory,
	ViewSecrets:   ManageSecrets,
}

// grantIsFor reports whether the grant gives a, directly or through impliedBy.
func grantIsFor(g store.Grant, a Action) bool {
	return g.Action == string(a) || (impliedBy[a] != "" && g.Action == string(impliedBy[a]))
}

// Target is what an action is aimed at. The zero value is for actions that
// have no scope (managing access, viewing the audit log).
type Target struct {
	Label       string
	Environment string
	FolderID    int64
}

// Principal is an authenticated caller together with everything needed to
// authorise it. It never carries a password hash or a credential.
type Principal struct {
	UserID int64
	Email  string
	Name   string
	Admin  bool
	Grants []store.Grant
	Via    string // "session" or "token"
	// TokenID is the token that made the request (zero for a session).
	TokenID int64
	// Source is where the account comes from: "saml", "local" or "service".
	Source string
	// LastSignInAt is the user's last SSO sign-in (nil when they never signed in that way).
	LastSignInAt *time.Time
	// inherited holds a copy of each folder-scoped grant for every folder below
	// the grant's folder, so a grant on a folder covers its whole subtree. Resolve
	// fills it; it is never shown or stored.
	inherited []store.Grant
}

// Can reports whether the principal may perform a on t. An unknown action is
// refused for everyone.
func (p Principal) Can(a Action, t Target) bool {
	if !knownActions[a] {
		return false
	}
	if p.Admin || a == View {
		return true
	}
	for _, grants := range [][]store.Grant{p.Grants, p.inherited} {
		for _, g := range grants {
			if grantIsFor(g, a) && grantCovers(g, t) {
				return true
			}
		}
	}
	return false
}

// CanSomewhere reports whether the principal holds a for at least one target,
// whatever its scope. It is a coarse gate for routes whose exact target is only
// known inside the handler, which must still call Can.
func (p Principal) CanSomewhere(a Action) bool {
	if !knownActions[a] {
		return false
	}
	if p.Admin || a == View {
		return true
	}
	for _, grants := range [][]store.Grant{p.Grants, p.inherited} {
		for _, g := range grants {
			if grantIsFor(g, a) {
				return true
			}
		}
	}
	return false
}

// grantCovers reports whether every scope the grant sets matches the target.
// A scope the grant leaves empty matches anything.
func grantCovers(g store.Grant, t Target) bool {
	return (g.Label == "" || g.Label == t.Label) &&
		(g.Environment == "" || g.Environment == t.Environment) &&
		(g.FolderID == 0 || g.FolderID == t.FolderID)
}

// MayApproveRunStartedBy reports whether the principal may approve a run that
// userID started: it needs Approve on the target and, unless the principal is
// an admin, it must not be the person who started the run.
func (p Principal) MayApproveRunStartedBy(userID int64, t Target) bool {
	if !p.Can(Approve, t) {
		return false
	}
	return p.Admin || p.UserID != userID
}
