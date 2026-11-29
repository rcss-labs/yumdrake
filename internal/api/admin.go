package api

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/rcss-labs/yumdrake/internal/audit"
	"github.com/rcss-labs/yumdrake/internal/github"
	"github.com/rcss-labs/yumdrake/internal/store"
)

// connectionPurpose binds the ciphertext of a connection secret to its use.
const connectionPurpose = "github-connection"

// ownerPattern is GitHub's rule for user and organisation names.
var ownerPattern = regexp.MustCompile(`^[A-Za-z0-9](?:[A-Za-z0-9-]{0,38})$`)

type connectionResponse struct {
	ID             int64     `json:"id"`
	Owner          string    `json:"owner"`
	Method         string    `json:"method"`
	AppID          int64     `json:"app_id"`
	InstallationID int64     `json:"installation_id"`
	CreatedAt      time.Time `json:"created_at"`
	// Version is what an edit must send back; see updateConnection.
	Version int64 `json:"version"`
}

func connectionView(c store.Connection) connectionResponse {
	return connectionResponse{ID: c.ID, Owner: c.Owner, Method: c.Method, AppID: c.AppID,
		InstallationID: c.InstallationID, CreatedAt: c.CreatedAt, Version: c.Version}
}

func (s *server) listConnections(w http.ResponseWriter, r *http.Request) {
	connections, err := store.ListConnections(r.Context(), s.Pool)
	if err != nil {
		s.internalError(w, r, err)
		return
	}
	out := make([]connectionResponse, 0, len(connections))
	for _, c := range connections {
		out = append(out, connectionView(c))
	}
	writeJSON(w, http.StatusOK, map[string]any{"connections": out})
}

type connectionRequest struct {
	Owner          string `json:"owner"`
	Method         string `json:"method"`
	Token          string `json:"token"`
	AppID          int64  `json:"app_id"`
	InstallationID int64  `json:"installation_id"`
	PrivateKey     string `json:"private_key" text:"multiline"`
}

// secret validates the request and returns the bytes to encrypt. Messages
// never repeat a submitted secret.
func (q connectionRequest) secret() ([]byte, string) {
	switch q.Method {
	case "token":
		if q.Token == "" {
			return nil, `method "token" requires token`
		}
		if q.AppID != 0 || q.InstallationID != 0 || q.PrivateKey != "" {
			return nil, `method "token" takes only token`
		}
		return []byte(q.Token), ""
	case "app":
		if q.AppID <= 0 || q.InstallationID <= 0 || q.PrivateKey == "" {
			return nil, `method "app" requires app_id, installation_id and private_key`
		}
		if q.Token != "" {
			return nil, `method "app" takes no token`
		}
		// Parse the key now so a typo is reported at once; the base URL is
		// irrelevant here because nothing is sent.
		creds := github.Credentials{Method: "app", AppID: q.AppID, InstallationID: q.InstallationID, PrivateKeyPEM: []byte(q.PrivateKey)}
		if _, err := github.New("https://api.github.com", nil, creds); err != nil {
			return nil, "private_key is not a valid RSA private key in PEM form"
		}
		return []byte(q.PrivateKey), ""
	default:
		return nil, `method must be "token" or "app"`
	}
}

func (s *server) createConnection(w http.ResponseWriter, r *http.Request) {
	var req connectionRequest
	if !decodeBody(w, r, &req) {
		return
	}
	// GitHub owners are case-insensitive but the database is not, so owners are
	// stored (and looked up) in lower case.
	owner := strings.ToLower(strings.TrimSpace(req.Owner))
	if !ownerPattern.MatchString(owner) {
		invalid(w, fmt.Sprintf("owner %q is not a valid GitHub user or organisation name", req.Owner))
		return
	}
	plaintext, problem := req.secret()
	if problem != "" {
		invalid(w, problem)
		return
	}
	ciphertext, err := s.Cipher.Encrypt(r.Context(), connectionPurpose, plaintext)
	if err != nil {
		s.internalError(w, r, fmt.Errorf("encrypt connection secret: %w", err))
		return
	}
	var created store.Connection
	err = s.auditedWrite(r, func(ctx context.Context, tx pgx.Tx) (audit.Event, error) {
		var err error
		created, err = store.CreateConnection(ctx, tx, store.Connection{
			Owner: owner, Method: req.Method, AppID: req.AppID, InstallationID: req.InstallationID}, ciphertext)
		// Never the token or the key, only what identifies the connection.
		return audit.Event{Action: "connection.create", TargetType: "github_connection", TargetID: strconv.FormatInt(created.ID, 10),
			Detail: map[string]any{"owner": owner, "method": req.Method, "app_id": req.AppID, "installation_id": req.InstallationID}}, err
	})
	switch {
	case errors.Is(err, store.ErrDuplicate):
		writeError(w, http.StatusConflict, codeConflict, fmt.Sprintf("owner %q already has a connection", owner))
		return
	case err != nil:
		s.internalError(w, r, err)
		return
	}
	if s.OnConnectionChanged != nil {
		s.OnConnectionChanged(owner)
	}
	writeJSON(w, http.StatusCreated, connectionView(created))
}

// connectionEditRequest is the body of an edit. Version is the one the
// administrator read; owner may be sent back but cannot change. The secret
// (token or private_key) is write-only and may be left out to keep the stored
// one where that is still the same credential.
type connectionEditRequest struct {
	Version        int64  `json:"version"`
	Owner          string `json:"owner"`
	Method         string `json:"method"`
	Token          string `json:"token"`
	AppID          int64  `json:"app_id"`
	InstallationID int64  `json:"installation_id"`
	PrivateKey     string `json:"private_key" text:"multiline"`
}

// secretChange validates the edit against the stored connection and returns
// the secret to encrypt, or nil to keep the stored one.
func (q connectionEditRequest) secretChange(stored store.Connection) ([]byte, string) {
	create := connectionRequest{Method: q.Method, Token: q.Token, AppID: q.AppID, InstallationID: q.InstallationID, PrivateKey: q.PrivateKey}
	switch {
	case q.Method == "token" && q.Token == "":
		if stored.Method != "token" {
			return nil, `method "token" requires token`
		}
		if q.AppID != 0 || q.InstallationID != 0 || q.PrivateKey != "" {
			return nil, `method "token" takes only token`
		}
		return nil, ""
	case q.Method == "app" && q.PrivateKey == "":
		if q.AppID <= 0 || q.InstallationID <= 0 {
			return nil, `method "app" requires app_id and installation_id`
		}
		if q.Token != "" {
			return nil, `method "app" takes no token`
		}
		// The stored key belongs to one app: another app needs its own key.
		if stored.Method != "app" || q.AppID != stored.AppID {
			return nil, `method "app" requires private_key with a new app_id`
		}
		return nil, ""
	}
	return create.secret()
}

func (s *server) updateConnection(w http.ResponseWriter, r *http.Request) {
	id, ok := pathID(r)
	if !ok {
		notFound(w, "connection")
		return
	}
	var req connectionEditRequest
	if !decodeBody(w, r, &req) {
		return
	}
	if req.Version < 1 {
		invalid(w, "version is required")
		return
	}
	stored, err := store.ConnectionByID(r.Context(), s.Pool, id)
	if errors.Is(err, store.ErrNotFound) {
		notFound(w, "connection")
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
	if owner := strings.ToLower(strings.TrimSpace(req.Owner)); owner != "" && owner != stored.Owner {
		unprocessable(w, "owner cannot change; create a new connection instead")
		return
	}
	plaintext, problem := req.secretChange(stored)
	if problem != "" {
		unprocessable(w, problem)
		return
	}
	change := store.SecretChange{}
	if plaintext != nil {
		ciphertext, err := s.Cipher.Encrypt(r.Context(), connectionPurpose, plaintext)
		if err != nil {
			s.internalError(w, r, fmt.Errorf("encrypt connection secret: %w", err))
			return
		}
		change = store.SecretChange{Set: true, Ciphertext: ciphertext}
	}
	changed := changedConnectionFields(req, stored)
	var updated store.Connection
	err = s.auditedWrite(r, func(ctx context.Context, tx pgx.Tx) (audit.Event, error) {
		var err error
		updated, err = store.UpdateConnection(ctx, tx, store.Connection{
			ID: id, Method: req.Method, AppID: req.AppID, InstallationID: req.InstallationID}, req.Version, change)
		// Field names only: never the token or the key.
		return audit.Event{Action: "connection.update", TargetType: "github_connection", TargetID: strconv.FormatInt(id, 10),
			Detail: map[string]any{"owner": stored.Owner, "changed": changed}}, err
	})
	switch {
	case errors.Is(err, store.ErrNotFound):
		notFound(w, "connection")
		return
	case errors.Is(err, store.ErrStale):
		writeError(w, http.StatusConflict, codeConflict, staleConnectionMessage)
		return
	case err != nil:
		s.internalError(w, r, err)
		return
	}
	if s.OnConnectionChanged != nil {
		s.OnConnectionChanged(stored.Owner)
	}
	writeJSON(w, http.StatusOK, connectionView(updated))
}

// changedConnectionFields names, sorted, the fields an edit changes. Names only.
func changedConnectionFields(req connectionEditRequest, stored store.Connection) []string {
	changed := []string{}
	if req.Method != stored.Method {
		changed = append(changed, "method")
	}
	if req.Token != "" {
		changed = append(changed, "token")
	}
	if req.AppID != stored.AppID {
		changed = append(changed, "app_id")
	}
	if req.InstallationID != stored.InstallationID {
		changed = append(changed, "installation_id")
	}
	if req.PrivateKey != "" {
		changed = append(changed, "private_key")
	}
	sort.Strings(changed)
	return changed
}
