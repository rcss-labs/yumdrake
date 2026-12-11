package store

import (
	"context"
	"encoding/json"
	"fmt"
	"time"
)

// Token is an API token. Only its hash is stored, so the secret is never here.
type Token struct {
	ID         int64
	UserID     int64
	Name       string
	CreatedAt  time.Time
	LastUsedAt *time.Time
	ExpiresAt  *time.Time
	RevokedAt  *time.Time
	// Kind is "personal" or "assistant" (the delegated token of one assistant
	// turn); AssistantRequestID is set only for the second.
	Kind               string
	AssistantRequestID *string
	TokenPermissions
}

// TokenPermissions is what a token may do. A full-access token acts as its
// owner and has no grants of its own. A limited one may do only what its owner
// may and one of Grants covers. ReadOnly refuses every request that is not a
// read, whichever kind the token is. Grants hold no group: GroupID is zero.
type TokenPermissions struct {
	FullAccess bool
	ReadOnly   bool
	Grants     []Grant
}

// maxTokenGrants bounds the grants of one token.
const maxTokenGrants = 100

const tokenColumns = "id, user_id, name, created_at, last_used_at, expires_at, revoked_at, full_access, read_only, kind, assistant_request_id::text" //nolint:gosec // column names, not a credential

func scanToken(r rowScanner) (Token, error) {
	var t Token
	err := r.Scan(&t.ID, &t.UserID, &t.Name, &t.CreatedAt, &t.LastUsedAt, &t.ExpiresAt, &t.RevokedAt, &t.FullAccess, &t.ReadOnly, &t.Kind, &t.AssistantRequestID)
	return t, err
}

// tokenWithGrantsColumns selects a token (from api_tokens aliased t) and its
// grants, as a JSON array in the order of the grants' ids, in one statement so
// the flags and the grants come from one snapshot.
const tokenWithGrantsColumns = "t.id, t.user_id, t.name, t.created_at, t.last_used_at, t.expires_at, t.revoked_at, t.full_access, t.read_only, t.kind, t.assistant_request_id::text, " + //nolint:gosec // column names, not a credential
	`coalesce((SELECT json_agg(json_build_object('id', g.id, 'action', g.action, 'label', g.label, 'environment', g.environment, 'folder_id', coalesce(g.folder_id, 0)) ORDER BY g.id)
		FROM api_token_grants g WHERE g.token_id = t.id), '[]'::json)`

// scanTokenWithGrants scans the columns of tokenWithGrantsColumns, then the
// extra destinations given (columns the caller selected after them).
func scanTokenWithGrants(r rowScanner, extra ...any) (Token, error) {
	var t Token
	var grantsJSON []byte
	dest := append([]any{&t.ID, &t.UserID, &t.Name, &t.CreatedAt, &t.LastUsedAt, &t.ExpiresAt, &t.RevokedAt, &t.FullAccess, &t.ReadOnly, &t.Kind, &t.AssistantRequestID, &grantsJSON}, extra...)
	if err := r.Scan(dest...); err != nil {
		return Token{}, err
	}
	var stored []struct {
		ID          int64  `json:"id"`
		Action      string `json:"action"`
		Label       string `json:"label"`
		Environment string `json:"environment"`
		FolderID    int64  `json:"folder_id"`
	}
	if err := json.Unmarshal(grantsJSON, &stored); err != nil {
		return Token{}, fmt.Errorf("token grants: %w", err)
	}
	t.Grants = make([]Grant, 0, len(stored))
	for _, g := range stored {
		t.Grants = append(t.Grants, Grant{ID: g.ID, Action: g.Action, Label: g.Label, Environment: g.Environment, FolderID: g.FolderID})
	}
	return t, nil
}

const tokenGrantColumns = "id, token_id, action, label, environment, coalesce(folder_id, 0)" //nolint:gosec // column names, not a credential

// loadTokenGrants fills Grants of every token in tokens, in the order of the
// grants' ids. A full-access token has none.
func loadTokenGrants(ctx context.Context, db DBTX, tokens []*Token) error {
	byID := make(map[int64]*Token, len(tokens))
	ids := make([]int64, 0, len(tokens))
	for _, t := range tokens {
		t.Grants = []Grant{}
		byID[t.ID] = t
		ids = append(ids, t.ID)
	}
	if len(ids) == 0 {
		return nil
	}
	grants, err := queryGrants(ctx, db, "token grants", "SELECT "+tokenGrantColumns+" FROM api_token_grants WHERE token_id = ANY($1) ORDER BY id", ids)
	if err != nil {
		return err
	}
	for _, g := range grants {
		// GroupID of a stored grant holds the token's id in this query; clear it.
		owner := byID[g.GroupID]
		g.GroupID = 0
		owner.Grants = append(owner.Grants, g)
	}
	return nil
}

// ValidateTokenGrants checks the grants wanted for a token with the rules of a
// group's grants (scope, label or environment, global-only actions) and
// returns them with duplicates removed, in the order given. knownAction is the
// caller's list of actions that may be held; "view" is refused here because
// everyone has it. There are at most 100 grants. The error wraps ErrInvalid.
func ValidateTokenGrants(grants []Grant, knownAction func(string) bool) ([]Grant, error) {
	seen := map[Grant]bool{}
	out := make([]Grant, 0, len(grants))
	for _, g := range grants {
		g.ID, g.GroupID = 0, 0
		switch {
		case g.Action == "view":
			return nil, fmt.Errorf("%w: every signed-in user has view, so it is not a grant", ErrInvalid)
		case !knownAction(g.Action):
			return nil, fmt.Errorf("%w: action %q cannot be granted", ErrInvalid, g.Action)
		}
		if err := validateGrantScope(g); err != nil {
			return nil, err
		}
		if !seen[g] {
			seen[g] = true
			out = append(out, g)
		}
	}
	if len(out) > maxTokenGrants {
		return nil, fmt.Errorf("%w: a token has at most %d grants", ErrInvalid, maxTokenGrants)
	}
	return out, nil
}

func insertTokenGrants(ctx context.Context, db DBTX, tokenID int64, grants []Grant) error {
	for _, g := range grants {
		var folder *int64
		if g.FolderID != 0 {
			folder = &g.FolderID
		}
		if _, err := db.Exec(ctx,
			"INSERT INTO api_token_grants (token_id, action, label, environment, folder_id) VALUES ($1, $2, $3, $4, $5)",
			tokenID, g.Action, g.Label, g.Environment, folder); err != nil {
			return fmt.Errorf("add token grant: %w", mapError(err))
		}
	}
	return nil
}

// CreateToken stores a token by its hash with the permissions given (the
// grants are stored as they are: validate them with ValidateTokenGrants, and
// pass none for a full-access token). A zero expiresAt means it does not
// expire. ErrDuplicate for a hash already stored, ErrInvalidReference for an
// unknown user or folder.
func CreateToken(ctx context.Context, db DBTX, userID int64, name string, hash []byte, expiresAt time.Time, perms TokenPermissions) (Token, error) {
	var expires *time.Time
	if !expiresAt.IsZero() {
		e := dbTime(expiresAt)
		expires = &e
	}
	// A transaction (a savepoint inside the caller's), so a refused grant leaves no token behind.
	tx, err := db.Begin(ctx)
	if err != nil {
		return Token{}, fmt.Errorf("create token: %w", err)
	}
	defer func() { _ = tx.Rollback(ctx) }()
	t, err := scanToken(tx.QueryRow(ctx,
		"INSERT INTO api_tokens (user_id, name, hash, expires_at, full_access, read_only) VALUES ($1, $2, $3, $4, $5, $6) RETURNING "+tokenColumns,
		userID, name, hash, expires, perms.FullAccess, perms.ReadOnly))
	if err != nil {
		return Token{}, fmt.Errorf("create token: %w", mapError(err))
	}
	if !perms.FullAccess {
		if err := insertTokenGrants(ctx, tx, t.ID, perms.Grants); err != nil {
			return Token{}, fmt.Errorf("create token: %w", err)
		}
	}
	if err := loadTokenGrants(ctx, tx, []*Token{&t}); err != nil {
		return Token{}, fmt.Errorf("create token: %w", err)
	}
	if err := tx.Commit(ctx); err != nil {
		return Token{}, fmt.Errorf("create token: %w", err)
	}
	return t, nil
}

// SetTokenPermissions replaces the permissions of a token that is not revoked
// and belongs to ownerID (zero for any owner), and returns the token as it was
// before and as it is now. ErrNotFound for an unknown, revoked or someone
// else's token, so they cannot be told apart. The row is locked, so two
// changes take turns.
func SetTokenPermissions(ctx context.Context, db DBTX, id, ownerID int64, perms TokenPermissions) (before, after Token, err error) {
	// A transaction (a savepoint inside the caller's): a grant that is refused leaves the old ones.
	tx, err := db.Begin(ctx)
	if err != nil {
		return Token{}, Token{}, fmt.Errorf("set token permissions: %w", err)
	}
	defer func() { _ = tx.Rollback(ctx) }()
	before, err = scanToken(tx.QueryRow(ctx,
		"SELECT "+tokenColumns+" FROM api_tokens WHERE id = $1 AND kind = 'personal' AND revoked_at IS NULL AND ($2::bigint = 0 OR user_id = $2) FOR UPDATE", id, ownerID))
	if err != nil {
		return Token{}, Token{}, fmt.Errorf("set token permissions: %w", mapError(err))
	}
	if err := loadTokenGrants(ctx, tx, []*Token{&before}); err != nil {
		return Token{}, Token{}, fmt.Errorf("set token permissions: %w", err)
	}
	if _, err := tx.Exec(ctx, "DELETE FROM api_token_grants WHERE token_id = $1", id); err != nil {
		return Token{}, Token{}, fmt.Errorf("set token permissions: %w", mapError(err))
	}
	if !perms.FullAccess {
		if err := insertTokenGrants(ctx, tx, id, perms.Grants); err != nil {
			return Token{}, Token{}, fmt.Errorf("set token permissions: %w", err)
		}
	}
	after, err = scanToken(tx.QueryRow(ctx,
		"UPDATE api_tokens SET full_access = $2, read_only = $3 WHERE id = $1 RETURNING "+tokenColumns, id, perms.FullAccess, perms.ReadOnly))
	if err != nil {
		return Token{}, Token{}, fmt.Errorf("set token permissions: %w", mapError(err))
	}
	if err := loadTokenGrants(ctx, tx, []*Token{&after}); err != nil {
		return Token{}, Token{}, fmt.Errorf("set token permissions: %w", err)
	}
	if err := tx.Commit(ctx); err != nil {
		return Token{}, Token{}, fmt.Errorf("set token permissions: %w", err)
	}
	return before, after, nil
}

// TokenByID returns a token of any owner, revoked ones included, with its
// grants. ErrNotFound for an unknown id.
func TokenByID(ctx context.Context, db DBTX, id int64) (Token, error) {
	t, err := scanTokenWithGrants(db.QueryRow(ctx, "SELECT "+tokenWithGrantsColumns+" FROM api_tokens t WHERE t.id = $1", id))
	if err != nil {
		return Token{}, fmt.Errorf("token by id: %w", mapError(err))
	}
	return t, nil
}

// TokenByHash finds a token (with its grants) including revoked and expired
// ones; the caller decides what those mean. ErrNotFound when no token has the hash.
func TokenByHash(ctx context.Context, db DBTX, hash []byte) (Token, error) {
	t, err := scanTokenWithGrants(db.QueryRow(ctx, "SELECT "+tokenWithGrantsColumns+" FROM api_tokens t WHERE t.hash = $1", hash))
	if err != nil {
		return Token{}, fmt.Errorf("token by hash: %w", mapError(err))
	}
	return t, nil
}

func TouchToken(ctx context.Context, db DBTX, id int64, at time.Time) error {
	tag, err := db.Exec(ctx, "UPDATE api_tokens SET last_used_at = $2 WHERE id = $1", id, dbTime(at))
	if err != nil {
		return fmt.Errorf("touch token: %w", mapError(err))
	}
	if tag.RowsAffected() == 0 {
		return fmt.Errorf("touch token: %w", ErrNotFound)
	}
	return nil
}

// RevokeToken revokes a token owned by userID. A token of another user is
// ErrNotFound, indistinguishable from an unknown one. Revoking twice keeps the
// first revocation time.
func RevokeToken(ctx context.Context, db DBTX, id, userID int64, at time.Time) error {
	tag, err := db.Exec(ctx,
		"UPDATE api_tokens SET revoked_at = coalesce(revoked_at, $3) WHERE id = $1 AND user_id = $2 AND kind = 'personal'",
		id, userID, dbTime(at))
	if err != nil {
		return fmt.Errorf("revoke token: %w", mapError(err))
	}
	if tag.RowsAffected() == 0 {
		return fmt.Errorf("revoke token: %w", ErrNotFound)
	}
	return nil
}

// ListTokens returns the user's tokens, newest first.
func ListTokens(ctx context.Context, db DBTX, userID int64) ([]Token, error) {
	rows, err := db.Query(ctx, "SELECT "+tokenWithGrantsColumns+" FROM api_tokens t WHERE t.user_id = $1 AND t.kind = 'personal' ORDER BY t.id DESC", userID)
	if err != nil {
		return nil, fmt.Errorf("list tokens: %w", err)
	}
	defer rows.Close()
	var out []Token
	for rows.Next() {
		t, err := scanTokenWithGrants(rows)
		if err != nil {
			return nil, fmt.Errorf("scan token: %w", err)
		}
		out = append(out, t)
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	return out, nil
}

// RevokeAllTokens revokes every token of the user that is not revoked yet and
// returns how many it revoked. Earlier revocation times are kept.
func RevokeAllTokens(ctx context.Context, db DBTX, userID int64, at time.Time) (int64, error) {
	tag, err := db.Exec(ctx, "UPDATE api_tokens SET revoked_at = $2 WHERE user_id = $1 AND revoked_at IS NULL", userID, dbTime(at))
	if err != nil {
		return 0, fmt.Errorf("revoke all tokens: %w", mapError(err))
	}
	return tag.RowsAffected(), nil
}

// TokenWithOwner is an active token with the account it belongs to.
type TokenWithOwner struct {
	Token
	OwnerName   string
	OwnerEmail  string
	OwnerSource string
}

// ListActiveTokensWithOwners returns every token that is not revoked (expired
// ones included, so an administrator can still clear them), newest first.
func ListActiveTokensWithOwners(ctx context.Context, db DBTX) ([]TokenWithOwner, error) {
	rows, err := db.Query(ctx, "SELECT "+tokenWithGrantsColumns+`, u.name, u.email, u.source
		FROM api_tokens t JOIN users u ON u.id = t.user_id
		WHERE t.revoked_at IS NULL AND t.kind = 'personal' ORDER BY t.id DESC`)
	if err != nil {
		return nil, fmt.Errorf("list active tokens: %w", err)
	}
	defer rows.Close()
	var out []TokenWithOwner
	for rows.Next() {
		var entry TokenWithOwner
		token, err := scanTokenWithGrants(rows, &entry.OwnerName, &entry.OwnerEmail, &entry.OwnerSource)
		if err != nil {
			return nil, fmt.Errorf("scan token: %w", err)
		}
		entry.Token = token
		out = append(out, entry)
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	return out, nil
}

// RevokeTokenByID revokes any user's token that is not revoked yet and returns
// its owner. ErrNotFound for an unknown or already revoked token.
func RevokeTokenByID(ctx context.Context, db DBTX, id int64, at time.Time) (ownerID int64, err error) {
	err = db.QueryRow(ctx,
		"UPDATE api_tokens SET revoked_at = $2 WHERE id = $1 AND kind = 'personal' AND revoked_at IS NULL RETURNING user_id",
		id, dbTime(at)).Scan(&ownerID)
	if err != nil {
		return 0, fmt.Errorf("revoke token by id: %w", mapError(err))
	}
	return ownerID, nil
}
