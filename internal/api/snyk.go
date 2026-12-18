package api

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/rcss-labs/yumdrake/internal/audit"
	"github.com/rcss-labs/yumdrake/internal/auth"
	"github.com/rcss-labs/yumdrake/internal/snyk"
	"github.com/rcss-labs/yumdrake/internal/store"
)

const (
	snykTestTimeout  = 20 * time.Second
	snykConnectionID = "1" // there is one connection, so one audit target
	snykTarget       = "snyk_connection"
	snykNoun         = "Snyk connection"
)

func (s *server) snykRoutes() []routeDef {
	return []routeDef{
		{"GET /api/v1/admin/snyk-connection", auth.ManageConnections, s.getSnykConnection},
		{"PUT /api/v1/admin/snyk-connection", auth.ManageConnections, s.saveSnykConnection},
		{"DELETE /api/v1/admin/snyk-connection", auth.ManageConnections, s.deleteSnykConnection},
		{"POST /api/v1/admin/snyk-connection/test", auth.ManageConnections, s.testSnykConnection},
	}
}

// snykRegion normalizes a region the way the table stores it (lower case).
func snykRegion(raw string) (string, bool) {
	region := strings.ToLower(strings.TrimSpace(raw))
	return region, slices.Contains(snyk.Regions, region)
}

// snykConnectionResponse is the answer to a read and to a save. The token is
// write-only: only the last characters come back.
type snykConnectionResponse struct {
	Configured bool       `json:"configured"`
	Region     string     `json:"region,omitempty"`
	OrgID      string     `json:"org_id,omitempty"`
	TokenHint  string     `json:"token_hint,omitempty"`
	Version    int64      `json:"version,omitempty"`
	CreatedAt  *time.Time `json:"created_at,omitempty"`
	UpdatedAt  *time.Time `json:"updated_at,omitempty"`
}

func snykConnectionView(c store.SnykConnection) snykConnectionResponse {
	return snykConnectionResponse{Configured: true, Region: c.Region, OrgID: c.OrgID, TokenHint: c.TokenHint,
		Version: c.Version, CreatedAt: &c.CreatedAt, UpdatedAt: &c.UpdatedAt}
}

func (s *server) getSnykConnection(w http.ResponseWriter, r *http.Request) {
	c, err := store.GetSnykConnection(r.Context(), s.Pool)
	if errors.Is(err, store.ErrNotFound) {
		writeJSON(w, http.StatusOK, snykConnectionResponse{})
		return
	}
	if err != nil {
		s.internalError(w, r, err)
		return
	}
	writeJSON(w, http.StatusOK, snykConnectionView(c))
}

// snykConnectionRequest is the body of a save. Version 0 creates, which needs
// the token; a later version edits, and a token left out keeps the stored one.
type snykConnectionRequest struct {
	Version int64  `json:"version"`
	Region  string `json:"region"`
	OrgID   string `json:"org_id"`
	Token   string `json:"token"`
}

func (s *server) saveSnykConnection(w http.ResponseWriter, r *http.Request) {
	var req snykConnectionRequest
	if !decodeBody(w, r, &req) {
		return
	}
	if req.Version < 0 {
		invalid(w, "version cannot be negative")
		return
	}
	region, ok := snykRegion(req.Region)
	if !ok {
		invalid(w, "region must be one of: "+strings.Join(snyk.Regions, ", "))
		return
	}
	orgID := strings.TrimSpace(req.OrgID)
	if orgID == "" {
		invalid(w, "org_id is required")
		return
	}
	if problem := snyk.OrgIDProblem(orgID); problem != "" {
		invalid(w, problem)
		return
	}
	if req.Token != "" {
		if problem := snyk.TokenProblem(req.Token); problem != "" {
			invalid(w, problem)
			return
		}
	} else if req.Version == 0 {
		invalid(w, "token is required")
		return
	}

	c := store.SnykConnection{Region: region, OrgID: orgID}
	var stored store.SnykConnection
	if req.Version > 0 {
		var err error
		stored, err = store.GetSnykConnection(r.Context(), s.Pool)
		if errors.Is(err, store.ErrNotFound) {
			writeError(w, http.StatusConflict, codeConflict, staleConnectionMessage)
			return
		}
		if err != nil {
			s.internalError(w, r, err)
			return
		}
		if stored.Version != req.Version {
			writeError(w, http.StatusConflict, codeConflict, staleConnectionMessage)
			return
		}
		// The token is stored for one region; the same token is not the
		// administrator's to assume valid on another.
		if req.Token == "" && region != stored.Region {
			invalid(w, "changing the region needs the token again")
			return
		}
	}
	change := store.SecretChange{}
	if req.Token != "" {
		ciphertext, err := s.Cipher.Encrypt(r.Context(), snyk.TokenPurpose, []byte(req.Token))
		if err != nil {
			s.internalError(w, r, fmt.Errorf("encrypt snyk token: %w", err))
			return
		}
		change = store.SecretChange{Set: true, Ciphertext: ciphertext}
		c.TokenHint = snyk.TokenHint(req.Token)
	}

	action, detail := "snyk_connection.create", map[string]any{"region": region, "org_id": orgID}
	if req.Version > 0 {
		action, detail = "snyk_connection.update", map[string]any{"changed": changedSnykFields(c, stored, req.Token != "")}
	}
	var saved store.SnykConnection
	err := s.auditedWrite(r, func(ctx context.Context, tx pgx.Tx) (audit.Event, error) {
		var err error
		saved, err = store.SaveSnykConnection(ctx, tx, c, req.Version, change)
		// Field names and the public settings only: never the token.
		return audit.Event{Action: action, TargetType: snykTarget, TargetID: snykConnectionID, Detail: detail}, err
	})
	switch {
	case errors.Is(err, store.ErrDuplicate), errors.Is(err, store.ErrStale), errors.Is(err, store.ErrNotFound):
		writeError(w, http.StatusConflict, codeConflict, staleConnectionMessage)
		return
	case errors.Is(err, store.ErrInvalid):
		invalid(w, "the connection was refused: check the region, the organization ID and the token")
		return
	case err != nil:
		s.internalError(w, r, err)
		return
	}
	writeJSON(w, http.StatusOK, snykConnectionView(saved))
}

// changedSnykFields names, sorted, the fields an edit changes. Names only.
func changedSnykFields(edit, stored store.SnykConnection, tokenChanged bool) []string {
	changed := []string{}
	if edit.Region != stored.Region {
		changed = append(changed, "region")
	}
	if edit.OrgID != stored.OrgID {
		changed = append(changed, "org_id")
	}
	if tokenChanged {
		changed = append(changed, "token")
	}
	slices.Sort(changed)
	return changed
}

func (s *server) deleteSnykConnection(w http.ResponseWriter, r *http.Request) {
	version, err := strconv.ParseInt(r.URL.Query().Get("version"), 10, 64)
	if err != nil || version < 1 {
		invalid(w, "version is required")
		return
	}
	err = s.auditedWrite(r, func(ctx context.Context, tx pgx.Tx) (audit.Event, error) {
		err := store.DeleteSnykConnection(ctx, tx, version)
		return audit.Event{Action: "snyk_connection.delete", TargetType: snykTarget, TargetID: snykConnectionID,
			Detail: map[string]any{}}, err
	})
	switch {
	case errors.Is(err, store.ErrNotFound):
		notFound(w, snykNoun)
		return
	case errors.Is(err, store.ErrStale):
		writeError(w, http.StatusConflict, codeConflict, staleConnectionMessage)
		return
	case err != nil:
		s.internalError(w, r, err)
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

// snykTestResponse is the answer of the test button. A failed probe is a 200
// with ok false: the request was fine and the person needs the code to fix the
// setup. Message is fixed text per code, never Snyk's own words.
type snykTestResponse struct {
	OK        bool   `json:"ok"`
	ErrorCode string `json:"error_code"`
	Message   string `json:"message"`
	OrgName   string `json:"org_name"`
}

func snykProbeFailure(err error) snykTestResponse {
	switch status := snyk.StatusOf(err); {
	case status == http.StatusUnauthorized:
		return snykTestResponse{ErrorCode: "unauthorized", Message: "Snyk refused the token: check that it is a valid service account token for this region."}
	case status == http.StatusForbidden:
		return snykTestResponse{ErrorCode: "forbidden", Message: "The token has no access to this organization: give its service account a role in the organization."}
	case status == http.StatusNotFound:
		return snykTestResponse{ErrorCode: "not_found", Message: "Snyk does not know this organization ID in this region."}
	case status != 0:
		return snykTestResponse{ErrorCode: "error", Message: "Snyk answered with an error."}
	default:
		return snykTestResponse{ErrorCode: "unreachable", Message: "Snyk could not be reached."}
	}
}

func (s *server) testSnykConnection(w http.ResponseWriter, r *http.Request) {
	stored, ciphertext, err := store.GetSnykConnectionWithToken(r.Context(), s.Pool)
	if errors.Is(err, store.ErrNotFound) {
		notFound(w, snykNoun)
		return
	}
	if err != nil {
		s.internalError(w, r, err)
		return
	}
	result := snykTestResponse{ErrorCode: "error", Message: "Snyk connections cannot be tested on this server."}
	if s.SnykProbe != nil {
		token, err := s.Cipher.Decrypt(r.Context(), snyk.TokenPurpose, ciphertext)
		if err != nil {
			s.internalError(w, r, fmt.Errorf("decrypt snyk token: %w", err))
			return
		}
		ctx, cancel := context.WithTimeout(r.Context(), snykTestTimeout)
		defer cancel()
		orgName, probeErr := s.SnykProbe(ctx, stored.Region, stored.OrgID, string(token))
		if probeErr != nil {
			result = snykProbeFailure(probeErr)
		} else {
			result = snykTestResponse{OK: true, OrgName: orgName}
		}
	}
	detail := map[string]any{"ok": result.OK}
	if !result.OK {
		detail["error_code"] = result.ErrorCode
	}
	if err := s.recordAudit(r.Context(), s.Pool, r, audit.Event{Action: "snyk_connection.test",
		TargetType: snykTarget, TargetID: snykConnectionID, Detail: detail}); err != nil {
		s.internalError(w, r, err)
		return
	}
	writeJSON(w, http.StatusOK, result)
}
