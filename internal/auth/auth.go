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
	// UseAssistant is scoped like Run. It spends money, so only an admin hands it out.
	UseAssistant Action = "use_assistant"
)

// ViaAssistant is Principal.Via of a request made with the assistant's
// delegated token.
const ViaAssistant = "assistant"

// knownActions is the closed set of actions. Anything else is refused for
// everyone, admins included, so a typo can never be granted by accident.
var knownActions = map[Action]bool{
	View: true, ViewLogs: true, Run: true, Cancel: true, Approve: true, Restore: true,
	ManageJobs: true, ManageConnections: true, ManageAccess: true, ManageSecrets: true, ManageSchedules: true, ViewAudit: true,
	ViewInventory: true, ManageInventory: true, ViewSecrets: true,
	Freeze: true, LiftFreeze: true, UseAssistant: true,
}

// KnownAction reports whether name is an action this program knows. It is what
// a grant on a token is checked against, so a typo can never be stored.
func KnownAction(name string) bool { return knownActions[Action(name)] }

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
	// Admin is whether the caller has administrator power right now. A limited
	// token never has it, even when its owner does: the owner's admin power is
	// kept in ownerAdmin, which only Can and CanSomewhere read.
	Admin bool
	// Grants are the owner's grants, whatever the token's own limits are.
	Grants []store.Grant
	Via    string // "session", "token" or ViaAssistant
	// TokenID is the token that made the request (zero for a session).
	TokenID int64
	// Token is what the token that made the request may do; nil for a session.
	Token *TokenScope
	// AssistantRequestID is the assistant request the token belongs to; set only when Via is ViaAssistant.
	AssistantRequestID string
	// Source is where the account comes from: "saml", "local" or "service".
	Source string
	// LastSignInAt is the user's last SSO sign-in (nil when they never signed in that way).
	LastSignInAt *time.Time
	// inherited holds a copy of each folder-scoped grant for every folder below
	// the grant's folder, so a grant on a folder covers its whole subtree. Resolve
	// fills it; it is never shown or stored.
	inherited []store.Grant
	// ownerAdmin is the owner's admin flag when Admin is withheld from a limited token.
	ownerAdmin bool
}

// TokenScope is the permissions of the token behind a request.
type TokenScope struct {
	// Full is true for a token that acts as its owner.
	Full bool
	// ReadOnly is true for a token that may only read.
	ReadOnly bool
	// Grants are the token's own grants (none for a full-access token).
	Grants []store.Grant
	// inherited is Grants copied to the folders below each grant's folder.
	inherited []store.Grant
}

// Limited reports whether the request is made by a token that may do only what
// its own grants allow, in addition to what its owner may do.
func (p Principal) Limited() bool { return p.Token != nil && !p.Token.Full }

// covers reports whether one of the token's own grants gives a on t.
func (ts *TokenScope) covers(a Action, t Target) bool {
	for _, grants := range [][]store.Grant{ts.Grants, ts.inherited} {
		for _, g := range grants {
			if grantIsFor(g, a) && grantCovers(g, t) {
				return true
			}
		}
	}
	return false
}

// coversSomewhere is covers for any target.
func (ts *TokenScope) coversSomewhere(a Action) bool {
	for _, grants := range [][]store.Grant{ts.Grants, ts.inherited} {
		for _, g := range grants {
			if grantIsFor(g, a) {
				return true
			}
		}
	}
	return false
}

// Can reports whether the principal may perform a on t. An unknown action is
// refused for everyone. A limited token needs both its owner's permission and
// one of its own grants: its grants alone never exceed what the owner holds,
// and the owner's admin power does not reach past them.
func (p Principal) Can(a Action, t Target) bool {
	if !knownActions[a] {
		return false
	}
	if a == View {
		return true
	}
	if p.Limited() && !p.Token.covers(a, t) {
		return false
	}
	if p.Admin || p.ownerAdmin {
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
	if a == View {
		return true
	}
	if p.Limited() && !p.Token.coversSomewhere(a) {
		return false
	}
	if p.Admin || p.ownerAdmin {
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
