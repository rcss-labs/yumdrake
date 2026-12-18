package api

import (
	"context"
	"errors"
	"fmt"
	"net"
	"net/http"
	"net/url"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/rcss-labs/yumdrake/internal/audit"
	"github.com/rcss-labs/yumdrake/internal/auth"
	"github.com/rcss-labs/yumdrake/internal/spec"
	"github.com/rcss-labs/yumdrake/internal/store"
	"github.com/rcss-labs/yumdrake/internal/terraducktel"
)

// terraDuckTelKeyPurpose binds the ciphertext of a TerraDuckTel key to its use.
// TODO(terraducktel): use terraducktel.KeyPurpose
const terraDuckTelKeyPurpose = "terraducktel-connection"

const (
	terraDuckTelKeyPrefix        = "tdt_"
	maxTerraDuckTelKeyLength     = 512
	maxTerraDuckTelURLLength     = 2048
	maxTerraDuckTelLabels        = 50
	maxTerraDuckTelTimeout       = 7 * 24 * time.Hour
	defaultTerraDuckTelPlan      = 30 * time.Minute
	defaultTerraDuckTelApproval  = 24 * time.Hour
	defaultTerraDuckTelApply     = time.Hour
	terraDuckTelTestTimeout      = 20 * time.Second
	terraDuckTelConnectionNoun   = "TerraDuckTel connection"
	terraDuckTelConnectionTarget = "terraducktel_connection"
)

var terraDuckTelNamePattern = regexp.MustCompile(`^[a-z0-9][a-z0-9-]{0,62}$`)

func (s *server) terraDuckTelRoutes() []routeDef {
	return []routeDef{
		{"GET /api/v1/admin/terraducktel-connections", auth.ManageConnections, s.listTerraDuckTelConnections},
		{"POST /api/v1/admin/terraducktel-connections", auth.ManageConnections, s.createTerraDuckTelConnection},
		{"PUT /api/v1/admin/terraducktel-connections/{id}", auth.ManageConnections, s.updateTerraDuckTelConnection},
		{"DELETE /api/v1/admin/terraducktel-connections/{id}", auth.ManageConnections, s.deleteTerraDuckTelConnection},
		{"POST /api/v1/admin/terraducktel-connections/{id}/test", auth.ManageConnections, s.testTerraDuckTelConnection},
	}
}

// terraDuckTelURLProblem says why a server address is refused, or "" when it
// is fine: https for any host, http only for a loopback host; no user info,
// query or fragment.
// TODO(terraducktel): use terraducktel.ValidateURL
func terraDuckTelURLProblem(raw string) string {
	const rule = "url must be an https address (http only for localhost, 127.0.0.0/8 or ::1) without user info, query or fragment"
	if raw == "" || len(raw) > maxTerraDuckTelURLLength {
		return rule
	}
	u, err := url.Parse(raw)
	if err != nil || u.Host == "" || u.Hostname() == "" || u.User != nil || u.RawQuery != "" || u.ForceQuery || u.Fragment != "" || strings.Contains(raw, "#") {
		return rule
	}
	switch u.Scheme {
	case "https":
		return ""
	case "http":
		host := u.Hostname()
		if host == "localhost" {
			return ""
		}
		if ip := net.ParseIP(host); ip != nil && ip.IsLoopback() {
			return ""
		}
	}
	return rule
}

// terraDuckTelKeyProblem checks the shape of a key. The message never repeats it.
func terraDuckTelKeyProblem(key string) string {
	if !strings.HasPrefix(key, terraDuckTelKeyPrefix) || len(key) == len(terraDuckTelKeyPrefix) {
		return `key must start with "tdt_"`
	}
	if len(key) > maxTerraDuckTelKeyLength || strings.ContainsFunc(key, func(r rune) bool { return r <= ' ' || r == 0x7f }) {
		return "key is not a valid TerraDuckTel API key"
	}
	return ""
}

// terraDuckTelKeyHint is the last four characters of the key.
func terraDuckTelKeyHint(key string) string { return key[len(key)-4:] }

// cleanTerraDuckTelLabels checks every label against the environment label
// rule and returns them sorted and deduplicated (never nil).
func cleanTerraDuckTelLabels(labels []string) ([]string, string) {
	if len(labels) > maxTerraDuckTelLabels {
		return nil, fmt.Sprintf("allowed_labels takes at most %d labels", maxTerraDuckTelLabels)
	}
	out := []string{}
	for _, label := range labels {
		if !spec.ValidLabel(label) {
			return nil, fmt.Sprintf("label %q is not valid: %s", label, spec.LabelRule)
		}
		if !slices.Contains(out, label) {
			out = append(out, label)
		}
	}
	slices.Sort(out)
	return out, ""
}

// terraDuckTelTimeout turns seconds into a duration: 0 means the default.
func terraDuckTelTimeout(field string, seconds int64, fallback time.Duration) (time.Duration, string) {
	if seconds < 0 || time.Duration(seconds) > maxTerraDuckTelTimeout/time.Second {
		return 0, fmt.Sprintf("%s must be between 1 second and 7 days (0 for the default)", field)
	}
	if seconds == 0 {
		return fallback, ""
	}
	return time.Duration(seconds) * time.Second, ""
}

type terraDuckTelConnectionResponse struct {
	ID                     int64     `json:"id"`
	Name                   string    `json:"name"`
	URL                    string    `json:"url"`
	KeyHint                string    `json:"key_hint"`
	AllowedLabels          []string  `json:"allowed_labels"`
	PlanTimeoutSeconds     int64     `json:"plan_timeout_seconds"`
	ApprovalTimeoutSeconds int64     `json:"approval_timeout_seconds"`
	ApplyTimeoutSeconds    int64     `json:"apply_timeout_seconds"`
	Version                int64     `json:"version"`
	CreatedAt              time.Time `json:"created_at"`
	UpdatedAt              time.Time `json:"updated_at"`
}

func terraDuckTelConnectionView(c store.TerraDuckTelConnection) terraDuckTelConnectionResponse {
	labels := c.AllowedLabels
	if labels == nil {
		labels = []string{}
	}
	return terraDuckTelConnectionResponse{ID: c.ID, Name: c.Name, URL: c.URL, KeyHint: c.KeyHint, AllowedLabels: labels,
		PlanTimeoutSeconds:     int64(c.PlanTimeout / time.Second),
		ApprovalTimeoutSeconds: int64(c.ApprovalTimeout / time.Second),
		ApplyTimeoutSeconds:    int64(c.ApplyTimeout / time.Second),
		Version:                c.Version, CreatedAt: c.CreatedAt, UpdatedAt: c.UpdatedAt}
}

func (s *server) listTerraDuckTelConnections(w http.ResponseWriter, r *http.Request) {
	connections, err := store.ListTerraDuckTelConnections(r.Context(), s.Pool)
	if err != nil {
		s.internalError(w, r, err)
		return
	}
	out := make([]terraDuckTelConnectionResponse, 0, len(connections))
	for _, c := range connections {
		out = append(out, terraDuckTelConnectionView(c))
	}
	writeJSON(w, http.StatusOK, map[string]any{"connections": out})
}

// terraDuckTelConnectionRequest is the body of a create (Version ignored) and
// of an edit (Name may be sent back but cannot change; Key may be left out to
// keep the stored one). The key is write-only.
type terraDuckTelConnectionRequest struct {
	Version                int64    `json:"version"`
	Name                   string   `json:"name"`
	URL                    string   `json:"url"`
	Key                    string   `json:"key"`
	AllowedLabels          []string `json:"allowed_labels"`
	PlanTimeoutSeconds     int64    `json:"plan_timeout_seconds"`
	ApprovalTimeoutSeconds int64    `json:"approval_timeout_seconds"`
	ApplyTimeoutSeconds    int64    `json:"apply_timeout_seconds"`
}

// fields validates everything but the name and the key.
func (q terraDuckTelConnectionRequest) fields() (store.TerraDuckTelConnection, string) {
	c := store.TerraDuckTelConnection{URL: strings.TrimSpace(q.URL)}
	if problem := terraDuckTelURLProblem(c.URL); problem != "" {
		return c, problem
	}
	var problem string
	if c.AllowedLabels, problem = cleanTerraDuckTelLabels(q.AllowedLabels); problem != "" {
		return c, problem
	}
	if c.PlanTimeout, problem = terraDuckTelTimeout("plan_timeout_seconds", q.PlanTimeoutSeconds, defaultTerraDuckTelPlan); problem != "" {
		return c, problem
	}
	if c.ApprovalTimeout, problem = terraDuckTelTimeout("approval_timeout_seconds", q.ApprovalTimeoutSeconds, defaultTerraDuckTelApproval); problem != "" {
		return c, problem
	}
	c.ApplyTimeout, problem = terraDuckTelTimeout("apply_timeout_seconds", q.ApplyTimeoutSeconds, defaultTerraDuckTelApply)
	return c, problem
}

func (s *server) createTerraDuckTelConnection(w http.ResponseWriter, r *http.Request) {
	var req terraDuckTelConnectionRequest
	if !decodeBody(w, r, &req) {
		return
	}
	name := strings.TrimSpace(req.Name)
	if !terraDuckTelNamePattern.MatchString(name) {
		invalid(w, "name must be lowercase letters, digits and hyphens, starting with a letter or digit, at most 63 characters")
		return
	}
	if problem := terraDuckTelKeyProblem(req.Key); problem != "" {
		invalid(w, problem)
		return
	}
	c, problem := req.fields()
	if problem != "" {
		invalid(w, problem)
		return
	}
	c.Name, c.KeyHint = name, terraDuckTelKeyHint(req.Key)
	ciphertext, err := s.Cipher.Encrypt(r.Context(), terraDuckTelKeyPurpose, []byte(req.Key))
	if err != nil {
		s.internalError(w, r, fmt.Errorf("encrypt terraducktel key: %w", err))
		return
	}
	var created store.TerraDuckTelConnection
	err = s.auditedWrite(r, func(ctx context.Context, tx pgx.Tx) (audit.Event, error) {
		var err error
		created, err = store.CreateTerraDuckTelConnection(ctx, tx, c, ciphertext)
		// Never the key: what identifies the connection only.
		return audit.Event{Action: "terraducktel_connection.create", TargetType: terraDuckTelConnectionTarget,
			TargetID: strconv.FormatInt(created.ID, 10),
			Detail:   map[string]any{"name": name, "url": c.URL, "allowed_labels": c.AllowedLabels}}, err
	})
	switch {
	case errors.Is(err, store.ErrDuplicate):
		writeError(w, http.StatusConflict, codeConflict, fmt.Sprintf("a TerraDuckTel connection named %q already exists", name))
		return
	case err != nil:
		s.internalError(w, r, err)
		return
	}
	writeJSON(w, http.StatusCreated, terraDuckTelConnectionView(created))
}

func (s *server) updateTerraDuckTelConnection(w http.ResponseWriter, r *http.Request) {
	id, ok := pathID(r)
	if !ok {
		notFound(w, terraDuckTelConnectionNoun)
		return
	}
	var req terraDuckTelConnectionRequest
	if !decodeBody(w, r, &req) {
		return
	}
	if req.Version < 1 {
		invalid(w, "version is required")
		return
	}
	stored, err := store.TerraDuckTelConnectionByID(r.Context(), s.Pool, id)
	if errors.Is(err, store.ErrNotFound) {
		notFound(w, terraDuckTelConnectionNoun)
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
	if name := strings.TrimSpace(req.Name); name != "" && name != stored.Name {
		invalid(w, "name cannot change; create a new connection instead")
		return
	}
	c, problem := req.fields()
	if problem == "" && req.Key != "" {
		problem = terraDuckTelKeyProblem(req.Key)
	}
	if problem != "" {
		invalid(w, problem)
		return
	}
	c.ID = id
	change := store.SecretChange{}
	if req.Key != "" {
		ciphertext, err := s.Cipher.Encrypt(r.Context(), terraDuckTelKeyPurpose, []byte(req.Key))
		if err != nil {
			s.internalError(w, r, fmt.Errorf("encrypt terraducktel key: %w", err))
			return
		}
		change = store.SecretChange{Set: true, Ciphertext: ciphertext}
		c.KeyHint = terraDuckTelKeyHint(req.Key)
	}
	changed := changedTerraDuckTelFields(c, stored, req.Key != "")
	var updated store.TerraDuckTelConnection
	err = s.auditedWrite(r, func(ctx context.Context, tx pgx.Tx) (audit.Event, error) {
		var err error
		updated, err = store.UpdateTerraDuckTelConnection(ctx, tx, c, req.Version, change)
		// Field names only: never the key.
		return audit.Event{Action: "terraducktel_connection.update", TargetType: terraDuckTelConnectionTarget,
			TargetID: strconv.FormatInt(id, 10), Detail: map[string]any{"name": stored.Name, "changed": changed}}, err
	})
	switch {
	case errors.Is(err, store.ErrNotFound):
		notFound(w, terraDuckTelConnectionNoun)
		return
	case errors.Is(err, store.ErrStale):
		writeError(w, http.StatusConflict, codeConflict, staleConnectionMessage)
		return
	case err != nil:
		s.internalError(w, r, err)
		return
	}
	writeJSON(w, http.StatusOK, terraDuckTelConnectionView(updated))
}

// changedTerraDuckTelFields names, sorted, the fields an edit changes. Names only.
func changedTerraDuckTelFields(edit, stored store.TerraDuckTelConnection, keyChanged bool) []string {
	changed := []string{}
	if edit.URL != stored.URL {
		changed = append(changed, "url")
	}
	if keyChanged {
		changed = append(changed, "key")
	}
	if !slices.Equal(edit.AllowedLabels, stored.AllowedLabels) {
		changed = append(changed, "allowed_labels")
	}
	if edit.PlanTimeout != stored.PlanTimeout {
		changed = append(changed, "plan_timeout_seconds")
	}
	if edit.ApprovalTimeout != stored.ApprovalTimeout {
		changed = append(changed, "approval_timeout_seconds")
	}
	if edit.ApplyTimeout != stored.ApplyTimeout {
		changed = append(changed, "apply_timeout_seconds")
	}
	slices.Sort(changed)
	return changed
}

func (s *server) deleteTerraDuckTelConnection(w http.ResponseWriter, r *http.Request) {
	id, ok := pathID(r)
	if !ok {
		notFound(w, terraDuckTelConnectionNoun)
		return
	}
	version, err := strconv.ParseInt(r.URL.Query().Get("version"), 10, 64)
	if err != nil || version < 1 {
		invalid(w, "version is required")
		return
	}
	stored, err := store.TerraDuckTelConnectionByID(r.Context(), s.Pool, id)
	if errors.Is(err, store.ErrNotFound) {
		notFound(w, terraDuckTelConnectionNoun)
		return
	}
	if err != nil {
		s.internalError(w, r, err)
		return
	}
	err = s.auditedWrite(r, func(ctx context.Context, tx pgx.Tx) (audit.Event, error) {
		err := store.DeleteTerraDuckTelConnection(ctx, tx, id, version)
		return audit.Event{Action: "terraducktel_connection.delete", TargetType: terraDuckTelConnectionTarget,
			TargetID: strconv.FormatInt(id, 10), Detail: map[string]any{"name": stored.Name}}, err
	})
	switch {
	case errors.Is(err, store.ErrNotFound):
		notFound(w, terraDuckTelConnectionNoun)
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

// terraDuckTelTestResponse is the answer of the test button. A failed probe is
// a 200 with ok false: the request was fine and the person needs the code to
// fix the setup. Message is fixed text per code, never the server's own words.
type terraDuckTelTestResponse struct {
	OK         bool   `json:"ok"`
	ErrorCode  string `json:"error_code"`
	Message    string `json:"message"`
	Version    string `json:"version"`
	Workspaces int    `json:"workspaces"`
}

func terraDuckTelProbeFailure(err error) terraDuckTelTestResponse {
	switch status := terraducktel.StatusOf(err); {
	case status == http.StatusUnauthorized || status == http.StatusForbidden:
		return terraDuckTelTestResponse{ErrorCode: "Unauthorized", Message: "TerraDuckTel refused the key."}
	case status != 0:
		return terraDuckTelTestResponse{ErrorCode: "HTTP" + strconv.Itoa(status), Message: "TerraDuckTel answered with an error."}
	default:
		return terraDuckTelTestResponse{ErrorCode: "Unreachable", Message: "TerraDuckTel could not be reached."}
	}
}

func (s *server) testTerraDuckTelConnection(w http.ResponseWriter, r *http.Request) {
	id, ok := pathID(r)
	if !ok {
		notFound(w, terraDuckTelConnectionNoun)
		return
	}
	stored, err := store.TerraDuckTelConnectionByID(r.Context(), s.Pool, id)
	if errors.Is(err, store.ErrNotFound) {
		notFound(w, terraDuckTelConnectionNoun)
		return
	}
	if err != nil {
		s.internalError(w, r, err)
		return
	}
	result := terraDuckTelTestResponse{ErrorCode: "NotConfigured", Message: "TerraDuckTel connections cannot be tested on this server."}
	if s.TerraDuckTelProbe != nil {
		ciphertext, err := store.TerraDuckTelConnectionKeyByID(r.Context(), s.Pool, id)
		if err != nil {
			s.internalError(w, r, err)
			return
		}
		key, err := s.Cipher.Decrypt(r.Context(), terraDuckTelKeyPurpose, ciphertext)
		if err != nil {
			s.internalError(w, r, fmt.Errorf("decrypt terraducktel key: %w", err))
			return
		}
		ctx, cancel := context.WithTimeout(r.Context(), terraDuckTelTestTimeout)
		defer cancel()
		version, workspaces, probeErr := s.TerraDuckTelProbe(ctx, stored.URL, string(key))
		if probeErr != nil {
			result = terraDuckTelProbeFailure(probeErr)
		} else {
			result = terraDuckTelTestResponse{OK: true, Message: "Connected.", Version: version, Workspaces: workspaces}
		}
	}
	detail := map[string]any{"name": stored.Name, "ok": result.OK}
	if !result.OK {
		detail["error_code"] = result.ErrorCode
	}
	if err := s.recordAudit(r.Context(), s.Pool, r, audit.Event{Action: "terraducktel_connection.test",
		TargetType: terraDuckTelConnectionTarget, TargetID: strconv.FormatInt(id, 10), Detail: detail}); err != nil {
		s.internalError(w, r, err)
		return
	}
	writeJSON(w, http.StatusOK, result)
}
