package auth

import (
	"context"
	"fmt"

	"github.com/rcss-labs/yumdrake/internal/store"
)

// Resolve builds the Principal for a user from the database: admin if any of
// the user's groups (manual or from the identity provider) is an admin group,
// and the union of the grants of all those groups. It returns an error
// wrapping store.ErrNotFound for an unknown user and ErrDisabled for a
// disabled one. via records how the caller authenticated ("session"/"token").
func Resolve(ctx context.Context, db store.DBTX, userID int64, via string) (Principal, error) {
	user, err := store.UserByID(ctx, db, userID)
	if err != nil {
		return Principal{}, fmt.Errorf("resolve principal: %w", err)
	}
	if user.Disabled {
		return Principal{}, ErrDisabled
	}
	groups, err := store.GroupsOfUser(ctx, db, userID)
	if err != nil {
		return Principal{}, fmt.Errorf("resolve principal: %w", err)
	}
	grants, err := store.GrantsOfUser(ctx, db, userID)
	if err != nil {
		return Principal{}, fmt.Errorf("resolve principal: %w", err)
	}
	p := Principal{UserID: user.ID, Email: user.Email, Name: user.Name, Grants: grants, Via: via,
		Source: user.Source, LastSignInAt: user.LastLoginAt}
	for _, g := range groups {
		if g.Admin {
			p.Admin = true
			break
		}
	}
	if p.inherited, err = inheritedGrants(ctx, db, grants); err != nil {
		return Principal{}, fmt.Errorf("resolve principal: %w", err)
	}
	return p, nil
}

// ResolveToken builds the Principal for a request made with tok: the owner's
// principal, limited as the token says. A full-access token acts as its owner.
// A limited token never carries the owner's admin flag (Admin stays false, so
// no handler that reads it is fooled); Can and CanSomewhere still use it for
// the "the owner could do it" half. Errors are those of Resolve.
func ResolveToken(ctx context.Context, db store.DBTX, tok store.Token) (Principal, error) {
	// Never trust the kind alone: an assistant row that is not exactly the
	// read-only, limited credential it is minted as is refused.
	assistant := tok.Kind == "assistant"
	if assistant && (tok.FullAccess || !tok.ReadOnly || tok.AssistantRequestID == nil) {
		return Principal{}, ErrBadToken
	}
	via := "token"
	if assistant {
		via = ViaAssistant
	}
	p, err := Resolve(ctx, db, tok.UserID, via)
	if err != nil {
		return Principal{}, err
	}
	if assistant {
		p.AssistantRequestID = *tok.AssistantRequestID
	}
	p.TokenID = tok.ID
	p.Token = &TokenScope{Full: tok.FullAccess, ReadOnly: tok.ReadOnly, Grants: tok.Grants}
	if tok.FullAccess {
		p.Token.Grants = nil
		return p, nil
	}
	p.ownerAdmin, p.Admin = p.Admin, false
	if p.Token.inherited, err = inheritedGrants(ctx, db, tok.Grants); err != nil {
		return Principal{}, fmt.Errorf("resolve token principal: %w", err)
	}
	return p, nil
}

// inheritedGrants returns, for each grant limited to a folder, a copy of it for
// every folder below that folder. This is where a grant on a folder is made to
// cover the folders inside it.
func inheritedGrants(ctx context.Context, db store.DBTX, grants []store.Grant) ([]store.Grant, error) {
	var roots []int64
	for _, g := range grants {
		if g.FolderID != 0 {
			roots = append(roots, g.FolderID)
		}
	}
	if len(roots) == 0 {
		return nil, nil
	}
	below, err := store.FolderDescendants(ctx, db, roots)
	if err != nil {
		return nil, err
	}
	var out []store.Grant
	for _, g := range grants {
		for _, id := range below[g.FolderID] {
			copied := g
			copied.FolderID = id
			out = append(out, copied)
		}
	}
	return out, nil
}
