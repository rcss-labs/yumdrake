package api

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"math/big"
	"net/http"
	"slices"
	"strconv"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"

	"github.com/jackc/pgx/v5"
	valkey "github.com/valkey-io/valkey-go"

	"github.com/rcss-labs/yumdrake/internal/audit"
	"github.com/rcss-labs/yumdrake/internal/auth"
	"github.com/rcss-labs/yumdrake/internal/session"
	"github.com/rcss-labs/yumdrake/internal/store"
)

const (
	maxTokenNameLength        = 100
	maxTokenDays              = 365
	defaultDevicePollInterval = 5 * time.Second

	// deviceTTL is how long a device sign-in can be completed.
	deviceTTL = 10 * time.Minute
	// maxDeviceStartsPerSource starts of a device sign-in from one source
	// within deviceTTL are answered; later ones get 429 until the window ends.
	maxDeviceStartsPerSource = 10
	// defaultMaxPendingDeviceLogins bounds the pending sign-ins of all sources
	// together, so many sources cannot fill Valkey either.
	defaultMaxPendingDeviceLogins = 5000
	// userCodeAlphabet leaves out 0, O, 1, I and L, which are easily mixed up.
	userCodeAlphabet = "ABCDEFGHJKMNPQRSTUVWXYZ23456789"
	userCodeLength   = 8
	deviceCodeBytes  = 32
	deviceCodeLength = 43 // base64url (unpadded) length of deviceCodeBytes
)

// ---- the caller's own tokens ----

type tokenResponse struct {
	ID         int64      `json:"id"`
	Name       string     `json:"name"`
	CreatedAt  time.Time  `json:"created_at"`
	LastUsedAt *time.Time `json:"last_used_at"`
	ExpiresAt  *time.Time `json:"expires_at"`
	// Access is "full" (acts as its owner) or "limited" (only what Grants allow, and only
	// where the owner may too). Grants is always an array and empty for a full token.
	Access   string      `json:"access"`
	ReadOnly bool        `json:"read_only"`
	Grants   []grantView `json:"grants"`
}

const (
	accessFull    = "full"
	accessLimited = "limited"
)

func accessName(full bool) string {
	if full {
		return accessFull
	}
	return accessLimited
}

func grantViews(grants []store.Grant) []grantView {
	out := make([]grantView, 0, len(grants))
	for _, g := range grants {
		out = append(out, grantView{Action: g.Action, Label: g.Label, Environment: g.Environment, FolderID: g.FolderID})
	}
	return out
}

func tokenView(t store.Token) tokenResponse {
	return tokenResponse{ID: t.ID, Name: t.Name, CreatedAt: t.CreatedAt, LastUsedAt: t.LastUsedAt, ExpiresAt: t.ExpiresAt,
		Access: accessName(t.FullAccess), ReadOnly: t.ReadOnly, Grants: grantViews(t.Grants)}
}

// permissionsDetail is what the audit log keeps of a token's permissions.
func permissionsDetail(perms store.TokenPermissions) map[string]any {
	return map[string]any{"access": accessName(perms.FullAccess), "read_only": perms.ReadOnly, "grants": grantViews(perms.Grants)}
}

// TokenPermissionFields are the permission fields of a request that makes or
// changes a token. The name is exported so that the text check of request
// bodies looks inside it.
type TokenPermissionFields struct {
	Access   *string      `json:"access"`
	ReadOnly *bool        `json:"read_only"`
	Grants   *[]grantView `json:"grants"`
}

// tokenPermissionsFrom checks the permission fields and returns the permissions
// they ask for, or a message for a 400. A field that is not given is the
// default (limited, not read-only, no grants) unless required is set, when
// all three must be given: a change replaces the whole of what the token may do.
//
// The owner is deliberately not asked to hold the grants now: a limited token
// may do only what its owner may as well as what its grants say, so a grant the
// owner lacks does nothing, and one the owner is given later takes effect then.
func tokenPermissionsFrom(f TokenPermissionFields, required bool) (store.TokenPermissions, string) {
	if required && (f.Access == nil || f.ReadOnly == nil || f.Grants == nil) {
		return store.TokenPermissions{}, "access, read_only and grants are all required"
	}
	var perms store.TokenPermissions
	switch {
	case f.Access == nil || *f.Access == accessLimited:
	case *f.Access == accessFull:
		perms.FullAccess = true
	default:
		return store.TokenPermissions{}, `access must be "full" or "limited"`
	}
	if f.ReadOnly != nil {
		perms.ReadOnly = *f.ReadOnly
	}
	var wanted []store.Grant
	if f.Grants != nil {
		for _, g := range *f.Grants {
			if g.Environment != "" && !environmentPattern.MatchString(g.Environment) {
				return store.TokenPermissions{}, "environment must be an environment name: lower case letters, digits and hyphens, at most 63 characters"
			}
			wanted = append(wanted, store.Grant{Action: g.Action, Label: g.Label, Environment: g.Environment, FolderID: g.FolderID})
		}
	}
	if perms.FullAccess {
		if len(wanted) > 0 {
			return store.TokenPermissions{}, `grants cannot be given with access "full": a full token acts as its owner`
		}
		return perms, ""
	}
	grants, err := store.ValidateTokenGrants(wanted, auth.KnownAction)
	if err != nil {
		return store.TokenPermissions{}, err.Error()
	}
	perms.Grants = grants
	return perms, ""
}

func (s *server) listTokens(w http.ResponseWriter, r *http.Request) {
	principal, _ := PrincipalFrom(r.Context())
	tokens, err := store.ListTokens(r.Context(), s.Pool, principal.UserID)
	if err != nil {
		s.internalError(w, r, err)
		return
	}
	out := make([]tokenResponse, 0, len(tokens))
	for _, t := range tokens {
		if t.RevokedAt != nil {
			continue // a revoked token is gone as far as the owner is concerned
		}
		out = append(out, tokenView(t))
	}
	writeJSON(w, http.StatusOK, map[string]any{"tokens": out})
}

// createToken makes a token for the caller. Its plaintext is in this response
// and nowhere else. Only a browser session may do it: a token that could mint
// tokens would renew itself for ever and outlive its owner's removal.
func (s *server) createToken(w http.ResponseWriter, r *http.Request) {
	principal, _ := PrincipalFrom(r.Context())
	if principal.Via != viaSession {
		writeError(w, http.StatusForbidden, codeForbidden, messageTokensNeedSession)
		return
	}
	var req struct {
		Name          string `json:"name"`
		ExpiresInDays int    `json:"ttl_days"`
		TokenPermissionFields
	}
	if !decodeBody(w, r, &req) {
		return
	}
	name := strings.TrimSpace(req.Name)
	if name == "" || len(name) > maxTokenNameLength {
		invalid(w, fmt.Sprintf("name is required and at most %d characters", maxTokenNameLength))
		return
	}
	if req.ExpiresInDays < 0 || req.ExpiresInDays > maxTokenDays {
		invalid(w, fmt.Sprintf("ttl_days must be between 0 (the default, 90) and %d", maxTokenDays))
		return
	}
	perms, problem := tokenPermissionsFrom(req.TokenPermissionFields, false)
	if problem != "" {
		invalid(w, problem)
		return
	}
	plaintext, created, err := s.issueToken(r, principal, name, time.Duration(req.ExpiresInDays)*24*time.Hour, perms)
	if errors.Is(err, store.ErrInvalidReference) {
		invalid(w, "a grant names a folder that does not exist")
		return
	}
	if err != nil {
		s.internalError(w, r, err)
		return
	}
	body := struct {
		tokenResponse
		Plaintext string `json:"plaintext"`
	}{tokenView(created), plaintext}
	writeJSON(w, http.StatusCreated, body)
}

// createServiceToken mints a token for a service account, which has no browser
// to do it from. Global admins only, and only from a browser session (a token
// that could mint tokens could renew admin power for ever); the audit entry
// names the token and never its value. The plaintext is in this response only.
func (s *server) createServiceToken(w http.ResponseWriter, r *http.Request) {
	principal, _ := PrincipalFrom(r.Context())
	if principal.Via != viaSession {
		writeError(w, http.StatusForbidden, codeForbidden, messageTokensNeedSession)
		return
	}
	if !principal.Admin {
		s.writeAccessError(w, r, errAdminRequired, "token")
		return
	}
	id, ok := pathID(r)
	if !ok {
		notFound(w, "user")
		return
	}
	var req struct {
		Name          string `json:"name"`
		ExpiresInDays int    `json:"ttl_days"`
		TokenPermissionFields
	}
	if !decodeBody(w, r, &req) {
		return
	}
	name := strings.TrimSpace(req.Name)
	if name == "" || len(name) > maxTokenNameLength {
		invalid(w, fmt.Sprintf("name is required and at most %d characters", maxTokenNameLength))
		return
	}
	if req.ExpiresInDays < 0 || req.ExpiresInDays > maxTokenDays {
		invalid(w, fmt.Sprintf("ttl_days must be between 0 (the default, 90) and %d", maxTokenDays))
		return
	}
	perms, problem := tokenPermissionsFrom(req.TokenPermissionFields, false)
	if problem != "" {
		invalid(w, problem)
		return
	}
	var plaintext string
	var created store.Token
	err := s.auditedWrite(r, func(ctx context.Context, tx pgx.Tx) (audit.Event, error) {
		user, err := store.UserByID(ctx, tx, id)
		if err != nil {
			return audit.Event{}, err
		}
		if user.Source != "service" {
			return audit.Event{}, fmt.Errorf("%w: tokens are minted here only for service accounts", store.ErrInvalid)
		}
		if user.Disabled {
			return audit.Event{}, fmt.Errorf("%w: no token is minted for a disabled account", store.ErrInvalid)
		}
		plaintext, created, err = auth.NewToken(ctx, tx, id, name, time.Duration(req.ExpiresInDays)*24*time.Hour, s.Now(), perms)
		if err != nil {
			return audit.Event{}, err
		}
		detail := map[string]any{"name": name, "user_id": id, "email": user.Email, "permissions": permissionsDetail(perms)}
		if created.ExpiresAt != nil {
			detail["expires_at"] = created.ExpiresAt.UTC().Format(time.RFC3339)
		}
		return audit.Event{Action: "token.create", TargetType: "token", TargetID: idString(created.ID), Detail: detail}, nil
	})
	if errors.Is(err, store.ErrInvalid) {
		writeError(w, http.StatusUnprocessableEntity, codeInvalid, "tokens are minted here only for enabled service accounts")
		return
	}
	if errors.Is(err, store.ErrInvalidReference) {
		invalid(w, "a grant names a folder that does not exist")
		return
	}
	if err != nil {
		s.writeAccessError(w, r, err, "user")
		return
	}
	body := struct {
		tokenResponse
		Plaintext string `json:"plaintext"`
	}{tokenView(created), plaintext}
	writeJSON(w, http.StatusCreated, body)
}

// issueToken creates a token for principal and its audit entry in one
// transaction, attributed to principal (who need not be the request's caller:
// the device sign-in issues it for the user who confirmed).
func (s *server) issueToken(r *http.Request, principal auth.Principal, name string, ttl time.Duration, perms store.TokenPermissions) (string, store.Token, error) {
	ctx := r.Context()
	tx, err := s.Pool.Begin(ctx)
	if err != nil {
		return "", store.Token{}, fmt.Errorf("begin: %w", err)
	}
	defer func() { _ = tx.Rollback(ctx) }()
	now := s.Now()
	plaintext, created, err := auth.NewToken(ctx, tx, principal.UserID, name, ttl, now, perms)
	if err != nil {
		return "", store.Token{}, err
	}
	// The detail names the token, never its secret.
	detail := map[string]any{"name": name, "permissions": permissionsDetail(perms)}
	if created.ExpiresAt != nil {
		detail["expires_at"] = created.ExpiresAt.UTC().Format(time.RFC3339)
	}
	if err := audit.Record(ctx, tx, &principal, now, audit.Event{
		Action: "token.create", TargetType: "token", TargetID: idString(created.ID), Detail: detail}); err != nil {
		return "", store.Token{}, fmt.Errorf("record audit entry: %v", err) //nolint:errorlint // keep the chain short
	}
	if err := tx.Commit(ctx); err != nil {
		return "", store.Token{}, fmt.Errorf("commit: %w", err)
	}
	return plaintext, created, nil
}

// revokeToken revokes one of the caller's own tokens (from a browser session),
// or the token that makes the request. A token of someone else is a 404, the same as an
// unknown id, so its existence is not revealed.
func (s *server) revokeToken(w http.ResponseWriter, r *http.Request) {
	principal, _ := PrincipalFrom(r.Context())
	id, ok := pathID(r)
	if !ok && principal.Via == viaSession {
		notFound(w, "token")
		return
	}
	// A token may give up its own power and nothing else; any other id (a
	// sibling, a stranger's, an unknown one) is refused alike.
	if principal.Via != viaSession && (!ok || id != principal.TokenID) {
		writeError(w, http.StatusForbidden, codeForbidden, messageTokenRevokesItself)
		return
	}
	err := s.auditedWrite(r, func(ctx context.Context, tx pgx.Tx) (audit.Event, error) {
		err := store.RevokeToken(ctx, tx, id, principal.UserID, s.Now())
		return audit.Event{Action: "token.revoke", TargetType: "token", TargetID: idString(id)}, err
	})
	if err != nil {
		s.writeAccessError(w, r, err, "token")
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

// updateToken replaces what one of the caller's own tokens may do, from a
// browser session only: a token that could widen itself would make its limits
// pointless. Someone else's, an unknown and a revoked token are alike a 404.
// The very next request made with the token is judged by the new permissions.
func (s *server) updateToken(w http.ResponseWriter, r *http.Request) {
	principal, _ := PrincipalFrom(r.Context())
	if principal.Via != viaSession {
		writeError(w, http.StatusForbidden, codeForbidden, messageTokensNeedSession)
		return
	}
	id, ok := pathID(r)
	if !ok {
		notFound(w, "token")
		return
	}
	s.changeTokenPermissions(w, r, id, principal.UserID, false)
}

// updateServiceToken is updateToken for a token of a service account, by an
// administrator: such a token has no browser session to be edited from.
func (s *server) updateServiceToken(w http.ResponseWriter, r *http.Request) {
	principal, _ := PrincipalFrom(r.Context())
	if principal.Via != viaSession {
		writeError(w, http.StatusForbidden, codeForbidden, messageTokensNeedSession)
		return
	}
	if !principal.Admin {
		s.writeAccessError(w, r, errAdminRequired, "token")
		return
	}
	id, ok := pathID(r)
	if !ok {
		notFound(w, "token")
		return
	}
	s.changeTokenPermissions(w, r, id, 0, true)
}

// changeTokenPermissions reads the three permission fields of the body (all
// required) and applies them to the token. ownerID limits it to one owner's
// tokens (zero: any owner); serviceOnly refuses, and rolls back, a token whose
// owner is not a service account.
func (s *server) changeTokenPermissions(w http.ResponseWriter, r *http.Request, id, ownerID int64, serviceOnly bool) {
	var req TokenPermissionFields
	if !decodeBody(w, r, &req) {
		return
	}
	perms, problem := tokenPermissionsFrom(req, true)
	if problem != "" {
		invalid(w, problem)
		return
	}
	var updated store.Token
	err := s.auditedWrite(r, func(ctx context.Context, tx pgx.Tx) (audit.Event, error) {
		before, after, err := store.SetTokenPermissions(ctx, tx, id, ownerID, perms)
		if err != nil {
			return audit.Event{}, err
		}
		detail := map[string]any{"name": after.Name, "before": permissionsDetail(before.TokenPermissions), "after": permissionsDetail(after.TokenPermissions)}
		if serviceOnly {
			owner, err := store.UserByID(ctx, tx, after.UserID)
			if err != nil {
				return audit.Event{}, err
			}
			if owner.Source != "service" {
				return audit.Event{}, fmt.Errorf("%w: only the tokens of service accounts are changed here", store.ErrInvalid)
			}
			detail["user_id"], detail["email"] = owner.ID, owner.Email
		}
		updated = after
		return audit.Event{Action: "token.update", TargetType: "token", TargetID: idString(id), Detail: detail}, nil
	})
	switch {
	case errors.Is(err, store.ErrInvalid) && serviceOnly:
		writeError(w, http.StatusUnprocessableEntity, codeInvalid, "only the tokens of service accounts are changed here")
		return
	case errors.Is(err, store.ErrInvalidReference):
		invalid(w, "a grant names a folder that does not exist")
		return
	case err != nil:
		s.writeAccessError(w, r, err, "token")
		return
	}
	writeJSON(w, http.StatusOK, tokenView(updated))
}

// ---- every user's tokens, for administrators ----

type tokenOwnerResponse struct {
	ID     int64  `json:"id"`
	Name   string `json:"name"`
	Email  string `json:"email"`
	Source string `json:"source"`
	// Admin is whether the owner is in an admin group: only an administrator may revoke their tokens.
	Admin bool `json:"admin"`
}

type adminTokenResponse struct {
	tokenResponse
	Expired bool               `json:"expired"`
	Owner   tokenOwnerResponse `json:"owner"`
}

// listAllTokens shows every token that is not revoked, whoever owns it. A
// browser session only: a token must never be able to survey other people's.
func (s *server) listAllTokens(w http.ResponseWriter, r *http.Request) {
	principal, _ := PrincipalFrom(r.Context())
	if principal.Via != viaSession {
		writeError(w, http.StatusForbidden, codeForbidden, messageTokensNeedSession)
		return
	}
	tokens, err := store.ListActiveTokensWithOwners(r.Context(), s.Pool)
	if err != nil {
		s.internalError(w, r, err)
		return
	}
	adminGroups, err := adminGroupIDs(r.Context(), s.Pool)
	if err != nil {
		s.internalError(w, r, err)
		return
	}
	ownerIsAdmin := map[int64]bool{}
	for _, t := range tokens {
		if _, seen := ownerIsAdmin[t.UserID]; seen {
			continue
		}
		groups, err := store.GroupsOfUser(r.Context(), s.Pool, t.UserID)
		if err != nil {
			s.internalError(w, r, err)
			return
		}
		ownerIsAdmin[t.UserID] = slices.ContainsFunc(groups, func(g store.Group) bool { return adminGroups[g.ID] })
	}
	now := s.Now()
	out := make([]adminTokenResponse, 0, len(tokens))
	for _, t := range tokens {
		out = append(out, adminTokenResponse{
			tokenResponse: tokenView(t.Token),
			Expired:       t.ExpiresAt != nil && !t.ExpiresAt.After(now),
			Owner:         tokenOwnerResponse{ID: t.UserID, Name: t.OwnerName, Email: t.OwnerEmail, Source: t.OwnerSource, Admin: ownerIsAdmin[t.UserID]},
		})
	}
	writeJSON(w, http.StatusOK, map[string]any{"tokens": out})
}

// revokeAnyToken revokes one token of any user (browser session only). An
// unknown or already revoked token is a 404. As with changing an
// administrator's account, only an administrator may revoke the token of
// someone in an admin group, and a manager may revoke only the token of a user
// whose groups are within their own power: the refusal rolls the revoke back and is not audited.
func (s *server) revokeAnyToken(w http.ResponseWriter, r *http.Request) {
	principal, _ := PrincipalFrom(r.Context())
	if principal.Via != viaSession {
		writeError(w, http.StatusForbidden, codeForbidden, messageTokensNeedSession)
		return
	}
	id, ok := pathID(r)
	if !ok {
		notFound(w, "token")
		return
	}
	err := s.auditedWrite(r, func(ctx context.Context, tx pgx.Tx) (audit.Event, error) {
		ownerID, err := store.RevokeTokenByID(ctx, tx, id, s.Now())
		if err != nil {
			return audit.Event{}, err
		}
		if !principal.Admin {
			if err := refuseAdminPowerInUserChange(ctx, tx, ownerID, true, nil, nil); err != nil {
				return audit.Event{}, err
			}
			// Revoking weakens the owner as much as disabling them: same power rule.
			memberOf, err := store.GroupsOfUser(ctx, tx, ownerID)
			if err != nil {
				return audit.Event{}, err
			}
			for _, g := range memberOf {
				if err := checkGroupWithinPower(ctx, tx, principal, g.ID); err != nil {
					return audit.Event{}, err
				}
			}
		}
		return audit.Event{Action: "token.revoke", TargetType: "token", TargetID: idString(id),
			Detail: map[string]any{"owner_id": ownerID, "by_admin": true}}, nil
	})
	if err != nil {
		s.writeAccessError(w, r, err, "token")
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

// ---- device sign-in for the CLI ----
//
// State lives in Valkey for ten minutes under keys that never contain the
// device code itself (only its SHA-256), since the device code is the secret
// the CLI trades for a token:
//
//	device:<sha256(device_code)>       JSON record, pending or confirmed
//	device-user:<USER CODE>            sealed sha256(device_code), consumed by the first confirmation
//	device-poll:<sha256(device_code)>  exists for one poll interval after a poll
//
// The value under device:<hash> is JSON (deviceRecord): the state, the user
// once confirmed, and who asked (address, user agent, start time).
//
// POST /cli/login and POST /cli/login/token are open routes. They read no
// cookie and so cannot be made to act with a victim's session from another
// site; confirm, the only route that acts for a signed-in person, needs a
// session cookie and so goes through the same-origin check of authenticate.

func deviceHash(deviceCode string) string {
	sum := sha256.Sum256([]byte(deviceCode))
	return hex.EncodeToString(sum[:])
}

func (s *server) deviceKey(hash string) string     { return s.KeyPrefix + "device:" + hash }
func (s *server) deviceUserKey(code string) string { return s.KeyPrefix + "device-user:" + code }
func (s *server) devicePendingKey() string         { return s.KeyPrefix + "device-pending" }
func (s *server) devicePollKey(hash string) string { return s.KeyPrefix + "device-poll:" + hash }

const (
	maxUserAgentLength = 200

	devicePending   = "pending"
	deviceConfirmed = "confirmed"
)

// deviceRecord is the value under device:<hash>: the state of the sign-in, the
// user once it is confirmed, and who started it. A value that is not this JSON
// (the shape from before requests were remembered) is unknown.
type deviceRecord struct {
	State         string `json:"state"`
	UserID        int64  `json:"user_id,omitempty"`
	RequestedFrom string `json:"requested_from"`
	UserAgent     string `json:"user_agent"`
	StartedAt     int64  `json:"started_at"`
	// UserCode ties the record to the code typed at the confirm page, so a
	// code repointed at another sign-in confirms nothing.
	UserCode string `json:"user_code"`
	// Access, ReadOnly and Grants are what the person chose at confirmation for
	// the token the CLI will receive; they are set only on a confirmed record.
	// A record without Access (confirmed by an earlier version) is limited
	// with no grants.
	Access   string      `json:"access,omitempty"`
	ReadOnly bool        `json:"read_only,omitempty"`
	Grants   []grantView `json:"grants,omitempty"`
}

// parseDeviceRecord reads the value stored under key; ok is false for anything
// that is not a pending or confirmed record this service wrote for that key:
// a missing or wrong MAC (a hand-written record, or one copied from another
// device's key) is the same as no record.
func (s *server) parseDeviceRecord(key, raw string) (rec deviceRecord, ok bool) {
	doc, ok := s.Sessions.OpenRecord(key, raw)
	if !ok {
		return deviceRecord{}, false
	}
	if err := json.Unmarshal(doc, &rec); err != nil {
		return deviceRecord{}, false
	}
	return rec, rec.State == devicePending || rec.State == deviceConfirmed
}

// encode returns the value to store under key: the record with its MAC.
func (s *server) encodeDeviceRecord(key string, rec deviceRecord) (string, error) {
	raw, err := json.Marshal(rec)
	if err != nil {
		return "", err
	}
	return s.Sessions.SealRecord(key, raw), nil
}

// cleanUserAgent drops control characters and keeps at most
// maxUserAgentLength bytes, cut on a character boundary.
func cleanUserAgent(raw string) string {
	var b strings.Builder
	for _, c := range raw {
		// Format characters (bidi marks and the like) can reorder what is shown.
		if unicode.IsControl(c) || unicode.Is(unicode.Cf, c) {
			continue
		}
		if b.Len()+utf8.RuneLen(c) > maxUserAgentLength {
			break
		}
		b.WriteRune(c)
	}
	return b.String()
}

func (s *server) newPendingDeviceRecord(r *http.Request, userCode string) deviceRecord {
	rec := deviceRecord{State: devicePending, UserAgent: cleanUserAgent(r.UserAgent()), StartedAt: s.Now().Unix(), UserCode: userCode}
	// An address that cannot be read is recorded as empty; the page says "unknown".
	if addr := clientIP(r, s.TrustedProxies); addr.IsValid() {
		rec.RequestedFrom = addr.String()
	}
	return rec
}

// sealDeviceUser is the value stored under device-user:<code>: the device hash
// with a MAC over the key, so a value written or copied by someone without the
// record key is not accepted.
func (s *server) sealDeviceUser(userCode, hash string) string {
	return s.Sessions.SealRecord(s.deviceUserKey(userCode), []byte(hash))
}

// readDeviceUser returns the device hash a user code points to; found is false
// for an unknown code or a value that is not sealed for this code. With consume
// the value is deleted in the same step.
func (s *server) readDeviceUser(ctx context.Context, userCode string, consume bool) (hash string, found bool, err error) {
	key := s.deviceUserKey(userCode)
	cmd := s.Valkey.B().Get().Key(key).Build()
	if consume {
		cmd = s.Valkey.B().Getdel().Key(key).Build()
	}
	raw, err := s.Valkey.Do(ctx, cmd).ToString()
	if isNil(err) {
		return "", false, nil
	}
	if err != nil {
		return "", false, err
	}
	doc, ok := s.Sessions.OpenRecord(key, raw)
	return string(doc), ok, nil
}

// readPendingDeviceFor is readPendingDevice for a presented user code: the
// record must name that same code.
func (s *server) readPendingDeviceFor(ctx context.Context, hash, userCode string) (rec deviceRecord, found bool, err error) {
	rec, found, err = s.readPendingDevice(ctx, hash)
	if err != nil || !found || rec.UserCode != userCode {
		return deviceRecord{}, false, err
	}
	return rec, true, nil
}

// readPendingDevice returns the record of a sign-in that is still pending;
// found is false when it is unknown, expired, not pending, or in the old shape.
func (s *server) readPendingDevice(ctx context.Context, hash string) (rec deviceRecord, found bool, err error) {
	key := s.deviceKey(hash)
	raw, err := s.Valkey.Do(ctx, s.Valkey.B().Get().Key(key).Build()).ToString()
	if isNil(err) {
		return rec, false, nil
	}
	if err != nil {
		return rec, false, err
	}
	rec, ok := s.parseDeviceRecord(key, raw)
	return rec, ok && rec.State == devicePending, nil
}

func validDeviceCode(code string) bool {
	if len(code) != deviceCodeLength {
		return false
	}
	raw, err := base64.RawURLEncoding.DecodeString(code)
	return err == nil && len(raw) == deviceCodeBytes
}

// newUserCode returns 8 random characters of userCodeAlphabet.
func newUserCode() (string, error) {
	out := make([]byte, userCodeLength)
	limit := big.NewInt(int64(len(userCodeAlphabet)))
	for i := range out {
		n, err := rand.Int(rand.Reader, limit)
		if err != nil {
			return "", err
		}
		out[i] = userCodeAlphabet[n.Int64()]
	}
	return string(out), nil
}

// normalizeUserCode accepts any letter case and ignores spaces and hyphens
// ("abcd-efgh"); ok is false for anything that cannot be a user code.
func normalizeUserCode(raw string) (string, bool) {
	code := strings.ToUpper(strings.NewReplacer("-", "", " ", "").Replace(raw))
	if len(code) != userCodeLength {
		return "", false
	}
	for _, c := range code {
		if !strings.ContainsRune(userCodeAlphabet, c) {
			return "", false
		}
	}
	return code, true
}

func (s *server) pollSeconds() int64 {
	return int64((s.DevicePollInterval + time.Second - 1) / time.Second)
}

// takePendingSlotScript records one pending device sign-in in a sorted set
// scored by its expiry time (Valkey's clock, in milliseconds). Entries past
// their expiry are dropped first, so the count follows the records' own ten
// minute expiry with no cleanup of its own, and a crash between this step and
// the record's write cannot leak a slot for longer than the window. It returns
// 1 when there was room (ARGV[2] is the cap) and 0 when not.
var takePendingSlotScript = valkey.NewLuaScript(`
local t = redis.call('TIME')
local now = t[1] * 1000 + math.floor(t[2] / 1000)
redis.call('ZREMRANGEBYSCORE', KEYS[1], '-inf', now)
if redis.call('ZCARD', KEYS[1]) >= tonumber(ARGV[2]) then return 0 end
redis.call('ZADD', KEYS[1], now + tonumber(ARGV[1]), ARGV[3])
redis.call('PEXPIRE', KEYS[1], ARGV[1])
return 1`)

// allowDeviceStart applies the two limits of an anonymous start: a count per
// source, then the cap on pending sign-ins of all sources. It answers (429 or
// 503, or 503 for a Valkey failure) and returns false when the start must not go on.
func (s *server) allowDeviceStart(w http.ResponseWriter, r *http.Request, hash string) bool {
	source := sourceKey(clientIP(r, s.TrustedProxies))
	sourceCounter := s.KeyPrefix + "device-start-ip:" + hashed(source)
	ctx, cancel := context.WithTimeout(r.Context(), valkeyTimeout)
	defer cancel()
	allowed, wait, err := s.reserveAttemptFor(ctx, sourceCounter, maxDeviceStartsPerSource, deviceTTL)
	if err != nil {
		s.valkeyFailed(w, "count device sign-in start", err)
		return false
	}
	if !allowed {
		seconds := int64((wait + time.Second - 1) / time.Second)
		w.Header().Set("Retry-After", strconv.FormatInt(seconds, 10))
		writeError(w, http.StatusTooManyRequests, codeTooMany, "too many device sign-ins started from this address; try again later")
		return false
	}
	room, err := takePendingSlotScript.Exec(ctx, s.Valkey, []string{s.devicePendingKey()},
		[]string{strconv.FormatInt(deviceTTL.Milliseconds(), 10), strconv.Itoa(s.MaxPendingDeviceLogins), hash}).AsInt64()
	if err != nil {
		s.valkeyFailed(w, "reserve device sign-in slot", err)
		return false
	}
	if room == 0 {
		// The source did nothing wrong; do not charge it for a refused start.
		s.refundAttempt(r, sourceCounter)
		w.Header().Set("Retry-After", "60")
		writeError(w, http.StatusServiceUnavailable, codeUnavailable, "too many device sign-ins are pending; try again later")
		return false
	}
	return true
}

func (s *server) startDeviceLogin(w http.ResponseWriter, r *http.Request) {
	raw := make([]byte, deviceCodeBytes)
	if _, err := rand.Read(raw); err != nil {
		s.internalError(w, r, err)
		return
	}
	deviceCode := base64.RawURLEncoding.EncodeToString(raw)
	hash := deviceHash(deviceCode)
	if !s.allowDeviceStart(w, r, hash) {
		return
	}

	ctx, cancel := context.WithTimeout(r.Context(), valkeyTimeout)
	defer cancel()
	b := s.Valkey.B()
	// A user code that is already in use is replaced by a fresh one.
	for range 8 {
		userCode, err := newUserCode()
		if err != nil {
			s.internalError(w, r, err)
			return
		}
		err = s.Valkey.Do(ctx, b.Set().Key(s.deviceUserKey(userCode)).Value(s.sealDeviceUser(userCode, hash)).Nx().Ex(deviceTTL).Build()).Error()
		if isNil(err) {
			continue
		}
		if err != nil {
			s.valkeyFailed(w, "store device user code", err)
			return
		}
		pending, err := s.encodeDeviceRecord(s.deviceKey(hash), s.newPendingDeviceRecord(r, userCode))
		if err != nil {
			s.internalError(w, r, err)
			return
		}
		if err := s.Valkey.Do(ctx, b.Set().Key(s.deviceKey(hash)).Value(pending).Ex(deviceTTL).Build()).Error(); err != nil {
			s.valkeyFailed(w, "store device sign-in", err)
			return
		}
		// The link carries no code: the person types the one their own terminal shows.
		verifyURL := strings.TrimRight(s.PublicURL, "/") + "/cli/confirm"
		writeJSON(w, http.StatusOK, map[string]any{
			"device_code": deviceCode, "user_code": userCode, "verify_url": verifyURL,
			"interval": s.pollSeconds(), "expires_in": int64(deviceTTL / time.Second),
		})
		return
	}
	s.internalError(w, r, errors.New("could not find a free user code"))
}

// confirmDeviceLogin binds a user code to the signed-in browser user. Only a
// session may do it: a token (or anyone holding one) cannot approve a CLI.
func (s *server) confirmDeviceLogin(w http.ResponseWriter, r *http.Request) {
	principal, _ := PrincipalFrom(r.Context())
	if principal.Via != viaSession {
		writeError(w, http.StatusForbidden, codeForbidden, "a device sign-in is confirmed from a browser session")
		return
	}
	if !s.allowConfirmAttempt(w, r) {
		return
	}
	var req struct {
		UserCode string `json:"user_code"`
		TokenPermissionFields
	}
	if !decodeBody(w, r, &req) {
		return
	}
	userCode, ok := normalizeUserCode(req.UserCode)
	if !ok {
		invalid(w, "user_code must be 8 letters and digits")
		return
	}
	perms, problem := tokenPermissionsFrom(req.TokenPermissionFields, false)
	if problem != "" {
		invalid(w, problem)
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), valkeyTimeout)
	defer cancel()
	b := s.Valkey.B()
	// GETDEL: the first confirmation consumes the user code, so it cannot be
	// confirmed again (by someone else) afterwards.
	hash, found, err := s.readDeviceUser(ctx, userCode, true)
	if err != nil {
		s.valkeyFailed(w, "read device user code", err)
		return
	}
	if !found {
		notFound(w, "device code")
		return
	}
	// Only a pending sign-in in the current shape can be confirmed; the user
	// code was consumed above, so nobody else races this write.
	meta, found, err := s.readPendingDeviceFor(ctx, hash, userCode)
	if err != nil {
		s.valkeyFailed(w, "read device sign-in", err)
		return
	}
	if !found {
		notFound(w, "device code")
		return
	}
	confirmed := meta
	confirmed.State, confirmed.UserID = deviceConfirmed, principal.UserID
	confirmed.Access, confirmed.ReadOnly, confirmed.Grants = accessName(perms.FullAccess), perms.ReadOnly, grantViews(perms.Grants)
	value, err := s.encodeDeviceRecord(s.deviceKey(hash), confirmed)
	if err != nil {
		s.internalError(w, r, err)
		return
	}
	// XX KEEPTTL: the record keeps its remaining time and is not recreated if it expired.
	err = s.Valkey.Do(ctx, b.Set().Key(s.deviceKey(hash)).Value(value).Xx().Keepttl().Build()).Error()
	if isNil(err) {
		notFound(w, "device code")
		return
	}
	if err != nil {
		s.valkeyFailed(w, "confirm device sign-in", err)
		return
	}
	if err := s.recordAudit(r.Context(), s.Pool, r, audit.Event{
		Action: "cli_login.confirm", TargetType: "user", TargetID: idString(principal.UserID),
		Detail: map[string]any{"requested_from": meta.RequestedFrom, "user_agent": meta.UserAgent, "permissions": permissionsDetail(perms)}}); err != nil {
		// Do not leave an approval nobody can see in the log.
		_ = s.Valkey.Do(ctx, b.Del().Key(s.deviceKey(hash)).Build()).Error()
		_ = s.Valkey.Do(ctx, b.Zrem().Key(s.devicePendingKey()).Member(hash).Build()).Error()
		s.internalError(w, r, err)
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

// lookupDeviceRequest tells the person at the confirm page who started the
// sign-in a code belongs to, so they can tell their own terminal from someone
// else's. It needs a browser session, counts against the confirm allowance
// and does not use the code up.
func (s *server) lookupDeviceRequest(w http.ResponseWriter, r *http.Request) {
	principal, _ := PrincipalFrom(r.Context())
	if principal.Via != viaSession {
		writeError(w, http.StatusForbidden, codeForbidden, "a device sign-in is confirmed from a browser session")
		return
	}
	if !s.allowConfirmAttempt(w, r) {
		return
	}
	userCode, ok := normalizeUserCode(r.URL.Query().Get("user_code"))
	if !ok {
		invalid(w, "user_code must be 8 letters and digits")
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), valkeyTimeout)
	defer cancel()
	hash, found, err := s.readDeviceUser(ctx, userCode, false)
	if err != nil {
		s.valkeyFailed(w, "read device user code", err)
		return
	}
	if !found {
		notFound(w, "device code")
		return
	}
	meta, found, err := s.readPendingDeviceFor(ctx, hash, userCode)
	if err != nil {
		s.valkeyFailed(w, "read device sign-in", err)
		return
	}
	if !found {
		notFound(w, "device code")
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"requested_from":      meta.RequestedFrom,
		"user_agent":          meta.UserAgent,
		"started_seconds_ago": max(s.Now().Unix()-meta.StartedAt, 0),
	})
}

const (
	maxConfirmAttempts = 10
	confirmWindow      = 10 * time.Minute
)

// confirmCountScript counts one attempt and starts the window with the first.
var confirmCountScript = valkey.NewLuaScript(`
local n = redis.call('INCR', KEYS[1])
if n == 1 then redis.call('PEXPIRE', KEYS[1], ARGV[1]) end
return {n, redis.call('PTTL', KEYS[1])}`)

// allowConfirmAttempt counts a confirm attempt of this session (every attempt,
// whatever the code) and answers 429 once there are more than
// maxConfirmAttempts in confirmWindow, so a user code cannot be guessed. The
// key holds a hash of the session id, never the id.
func (s *server) allowConfirmAttempt(w http.ResponseWriter, r *http.Request) bool {
	id, _ := session.IDFromRequest(r)
	sum := sha256.Sum256([]byte(id))
	key := s.KeyPrefix + "device-confirm:" + hex.EncodeToString(sum[:])
	ctx, cancel := context.WithTimeout(r.Context(), valkeyTimeout)
	defer cancel()
	reply, err := confirmCountScript.Exec(ctx, s.Valkey, []string{key}, []string{strconv.FormatInt(confirmWindow.Milliseconds(), 10)}).AsIntSlice()
	if err != nil || len(reply) != 2 {
		s.valkeyFailed(w, "count device confirm attempt", errors.Join(err, errors.New("confirm counter")))
		return false
	}
	if reply[0] > maxConfirmAttempts {
		wait := max(time.Duration(reply[1])*time.Millisecond, time.Second)
		w.Header().Set("Retry-After", strconv.FormatInt(int64((wait+time.Second-1)/time.Second), 10))
		writeError(w, http.StatusTooManyRequests, codeTooMany, "too many attempts; try again later")
		return false
	}
	return true
}

// pollScript returns the device state and, when it is confirmed, deletes it in
// the same step: of any number of simultaneous polls exactly one sees
// the confirmed record. (GET then DEL would let two of them both see it.) A
// value that is not a sealed JSON record is returned as it is and left to
// expire. The script only looks at the state to decide on deleting; the MAC is
// checked by the caller (session.Manager.OpenRecord), and a forged "confirmed"
// record being deleted here costs nothing.
var pollScript = valkey.NewLuaScript(`
local v = redis.call('GET', KEYS[1])
if not v then return false end
local body = string.match(v, '^[^.]*%.[^.]*%.(.*)$') or v
local ok, d = pcall(cjson.decode, body)
if ok and type(d) == 'table' and d.state == 'confirmed' then
  redis.call('DEL', KEYS[1])
  redis.call('ZREM', KEYS[2], ARGV[1])
end
return v`)

// readDeviceState returns the state under key, deleting it atomically when it
// is confirmed.
// The pending-slot entry for hash (pendingKey) goes with it, so a collected
// sign-in stops counting against the cap of pending ones.
func readDeviceState(ctx context.Context, client valkey.Client, key, pendingKey, hash string) (string, error) {
	return pollScript.Exec(ctx, client, []string{key, pendingKey}, []string{hash}).ToString()
}

// pollDeviceLogin answers {"status":"pending"} until the user confirmed, then
// once {"status":"complete","token":...}. An unknown, expired or already
// collected device code is 400 "expired_token" (the cases are not told apart).
// Polling again within the interval is 429.
func (s *server) pollDeviceLogin(w http.ResponseWriter, r *http.Request) {
	var req struct {
		DeviceCode string `json:"device_code"`
	}
	if !decodeBody(w, r, &req) {
		return
	}
	if !validDeviceCode(req.DeviceCode) {
		invalid(w, "device_code is malformed")
		return
	}
	hash := deviceHash(req.DeviceCode)
	ctx, cancel := context.WithTimeout(r.Context(), valkeyTimeout)
	defer cancel()
	b := s.Valkey.B()
	// A code with no device record gets no poll key: an open route must not be
	// a way to write keys for codes nobody started.
	exists, err := s.Valkey.Do(ctx, b.Exists().Key(s.deviceKey(hash)).Build()).AsInt64()
	if err != nil {
		s.valkeyFailed(w, "read device sign-in", err)
		return
	}
	if exists == 0 {
		writeError(w, http.StatusBadRequest, "expired_token", "the device code is unknown or has expired")
		return
	}
	err = s.Valkey.Do(ctx, b.Set().Key(s.devicePollKey(hash)).Value("1").Nx().Px(s.DevicePollInterval).Build()).Error()
	if isNil(err) {
		w.Header().Set("Retry-After", strconv.FormatInt(s.pollSeconds(), 10))
		writeError(w, http.StatusTooManyRequests, codeTooMany, "polling too fast; wait for the interval")
		return
	}
	if err != nil {
		s.valkeyFailed(w, "rate-limit device poll", err)
		return
	}
	state, err := readDeviceState(ctx, s.Valkey, s.deviceKey(hash), s.devicePendingKey(), hash)
	if isNil(err) {
		writeError(w, http.StatusBadRequest, "expired_token", "the device code is unknown or has expired")
		return
	}
	if err != nil {
		s.valkeyFailed(w, "read device sign-in", err)
		return
	}
	record, ok := s.parseDeviceRecord(s.deviceKey(hash), state)
	if !ok {
		// The old shape, or one with no valid MAC (not written by this
		// service for this key): unknown.
		writeError(w, http.StatusBadRequest, "expired_token", "the device code is unknown or has expired")
		return
	}
	if record.State != deviceConfirmed {
		writeJSON(w, http.StatusOK, map[string]any{"status": "pending", "interval": s.pollSeconds()})
		return
	}
	principal, err := auth.Resolve(r.Context(), s.Pool, record.UserID, viaToken)
	if errors.Is(err, auth.ErrDisabled) || errors.Is(err, store.ErrNotFound) {
		writeError(w, http.StatusBadRequest, "expired_token", "the device code is unknown or has expired")
		return
	}
	if err != nil {
		s.internalError(w, r, err)
		return
	}
	perms := store.TokenPermissions{FullAccess: record.Access == accessFull, ReadOnly: record.ReadOnly}
	if !perms.FullAccess {
		for _, g := range record.Grants {
			perms.Grants = append(perms.Grants, store.Grant{Action: g.Action, Label: g.Label, Environment: g.Environment, FolderID: g.FolderID})
		}
	}
	plaintext, created, err := s.issueToken(r, principal, "yumdrake CLI", 0, perms)
	if errors.Is(err, store.ErrInvalidReference) {
		// A folder chosen at confirmation is gone: nothing is issued, and the person starts again.
		writeError(w, http.StatusBadRequest, "expired_token", "the device code is unknown or has expired")
		return
	}
	if err != nil {
		s.internalError(w, r, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"status": "complete", "token": plaintext, "token_id": created.ID, "expires_at": created.ExpiresAt,
	})
}

func isNil(err error) bool { return valkey.IsValkeyNil(err) }
