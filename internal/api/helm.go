package api

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"unicode"

	"github.com/jackc/pgx/v5"

	"github.com/rcss-labs/yumdrake/internal/audit"
	"github.com/rcss-labs/yumdrake/internal/auth"
	"github.com/rcss-labs/yumdrake/internal/spec"
	"github.com/rcss-labs/yumdrake/internal/store"
)

const (
	maxHelmClusters           = 100
	maxHelmRepositoryURL      = 512
	maxHelmRepositoryPassword = 4096
	maxHelmRepositoryUsername = 256
	helmRepositoryNoun        = "Helm repository"
	helmRepositoryTarget      = "helm_repository"
	messageHelmRepositoryURL  = "url must be https://host[/path] or oci://host[/path], without user info, query, fragment, tag or digest"
)

var (
	helmToolVersionPattern    = regexp.MustCompile(`^[0-9]+\.[0-9]+\.[0-9]+$`)
	helmClusterPattern        = regexp.MustCompile(`^[0-9A-Za-z][A-Za-z0-9_-]{0,99}$`)
	helmRepositoryNamePattern = regexp.MustCompile(`^[a-z0-9][a-z0-9-]{0,62}$`)
	helmOCIHostPattern        = regexp.MustCompile(`^[A-Za-z0-9]([A-Za-z0-9.-]*[A-Za-z0-9])?(:[0-9]{1,5})?$`)
	helmOCIPathSegmentPattern = regexp.MustCompile(`^[A-Za-z0-9._-]+$`)
)

func (s *server) helmRoutes() []routeDef {
	return []routeDef{
		{"GET /api/v1/settings/helm", auth.ManageConnections, s.getHelm},
		{"PUT /api/v1/settings/helm", auth.ManageConnections, s.putHelm},
		{"GET /api/v1/admin/helm-repositories", auth.ManageConnections, s.listHelmRepositories},
		{"POST /api/v1/admin/helm-repositories", auth.ManageConnections, s.createHelmRepository},
		{"PUT /api/v1/admin/helm-repositories/{id}", auth.ManageConnections, s.updateHelmRepository},
		{"DELETE /api/v1/admin/helm-repositories/{id}", auth.ManageConnections, s.deleteHelmRepository},
	}
}

// checkHelmSettings returns what is wrong with trimmed settings, or "" when
// they may be stored.
func checkHelmSettings(s store.HelmSettings) string {
	if s.Image != "" {
		if !validDigestImage(s.Image) {
			return messageImageDigest
		}
		switch {
		case s.HelmVersion == "":
			return "helm_version is required when image is set: an exact version such as 3.16.2"
		case s.DiffVersion == "":
			return "diff_version is required when image is set: an exact version such as 3.9.11"
		}
	}
	if s.HelmVersion != "" && !helmToolVersionPattern.MatchString(s.HelmVersion) {
		return "helm_version must be an exact version such as 3.16.2"
	}
	if s.DiffVersion != "" && !helmToolVersionPattern.MatchString(s.DiffVersion) {
		return "diff_version must be an exact version such as 3.9.11"
	}
	if s.KubectlVersion != "" && !helmToolVersionPattern.MatchString(s.KubectlVersion) {
		return "kubectl_version must be an exact version such as 1.31.2"
	}
	if len(s.Clusters) > maxHelmClusters {
		return fmt.Sprintf("clusters may list at most %d entries", maxHelmClusters)
	}
	seen := map[store.HelmCluster]bool{}
	for _, c := range s.Clusters {
		switch {
		case !runLocationPattern.MatchString(c.RunLocation):
			return fmt.Sprintf("clusters: %q is not a run location name", c.RunLocation)
		case !helmClusterPattern.MatchString(c.Cluster):
			return fmt.Sprintf("clusters: %q is not an EKS cluster name", c.Cluster)
		case seen[c]:
			return fmt.Sprintf("clusters lists %q for run location %q twice", c.Cluster, c.RunLocation)
		}
		seen[c] = true
	}
	switch {
	case s.DiffTimeoutSeconds < 60 || s.DiffTimeoutSeconds > 21600:
		return "diff_timeout_seconds must be between 60 and 21600"
	case s.ApprovalTimeoutSeconds < 300 || s.ApprovalTimeoutSeconds > 604800:
		return "approval_timeout_seconds must be between 300 and 604800"
	case s.HelmTimeoutSeconds < 30 || s.HelmTimeoutSeconds > 21600:
		return "helm_timeout_seconds must be between 30 and 21600"
	}
	return ""
}

func trimHelmSettings(s *store.HelmSettings) {
	s.Image = strings.TrimSpace(s.Image)
	s.HelmVersion = strings.TrimSpace(s.HelmVersion)
	s.DiffVersion = strings.TrimSpace(s.DiffVersion)
	s.KubectlVersion = strings.TrimSpace(s.KubectlVersion)
	if s.Clusters == nil {
		s.Clusters = []store.HelmCluster{}
	}
	for i, c := range s.Clusters {
		s.Clusters[i] = store.HelmCluster{RunLocation: strings.TrimSpace(c.RunLocation), Cluster: strings.TrimSpace(c.Cluster)}
	}
}

func (s *server) getHelm(w http.ResponseWriter, r *http.Request) {
	settings, err := store.LoadHelmSettings(r.Context(), s.Pool)
	if err != nil {
		s.internalError(w, r, err)
		return
	}
	writeJSON(w, http.StatusOK, settings)
}

func (s *server) putHelm(w http.ResponseWriter, r *http.Request) {
	var req store.HelmSettings
	if !decodeBody(w, r, &req) {
		return
	}
	trimHelmSettings(&req)
	if problem := checkHelmSettings(req); problem != "" {
		invalid(w, problem)
		return
	}
	principal, _ := PrincipalFrom(r.Context())
	err := s.auditedWrite(r, func(ctx context.Context, tx pgx.Tx) (audit.Event, error) {
		if err := store.SaveHelmSettings(ctx, tx, req, principal.Name); err != nil {
			return audit.Event{}, err
		}
		return audit.Event{
			Action: "settings.helm.update", TargetType: "settings", TargetID: "helm",
			Detail: map[string]any{
				"image": req.Image, "helm_version": req.HelmVersion, "diff_version": req.DiffVersion,
				"kubectl_version": req.KubectlVersion, "clusters": req.Clusters,
				"diff_timeout_seconds": req.DiffTimeoutSeconds, "approval_timeout_seconds": req.ApprovalTimeoutSeconds,
				"helm_timeout_seconds": req.HelmTimeoutSeconds,
			},
		}, nil
	})
	if err != nil {
		s.internalError(w, r, err)
		return
	}
	s.getHelm(w, r)
}

// helmRepositoryURLProblem says why a repository address is refused, or ""
// when it is fine: https://host[/path], or oci://host[/path] with no tag or
// digest. The message never repeats the address, which could carry user info.
func helmRepositoryURLProblem(raw string) string {
	if raw == "" || len(raw) > maxHelmRepositoryURL || strings.ContainsFunc(raw, func(r rune) bool { return unicode.IsSpace(r) || unicode.IsControl(r) }) {
		return messageHelmRepositoryURL
	}
	switch {
	case strings.HasPrefix(raw, "https://"):
		if spec.HelmRepoURLProblem(raw) != "" {
			return messageHelmRepositoryURL
		}
	case strings.HasPrefix(raw, "oci://"):
		host, path, _ := strings.Cut(strings.TrimPrefix(raw, "oci://"), "/")
		if !helmOCIHostPattern.MatchString(host) {
			return messageHelmRepositoryURL
		}
		if path == "" && strings.HasSuffix(raw, "/") {
			return messageHelmRepositoryURL
		}
		if path != "" {
			for _, segment := range strings.Split(path, "/") {
				if !helmOCIPathSegmentPattern.MatchString(segment) {
					return messageHelmRepositoryURL
				}
			}
		}
	default:
		return messageHelmRepositoryURL
	}
	return ""
}

func helmRepositoryNameProblem(name string) string {
	if !helmRepositoryNamePattern.MatchString(name) {
		return "name must be lowercase letters, digits and hyphens, starting with a letter or digit, at most 63 characters"
	}
	return ""
}

func hasControlCharacter(value string) bool {
	return strings.ContainsFunc(value, unicode.IsControl)
}

// helmRepositoryPasswordProblem never repeats the password.
func helmRepositoryPasswordProblem(password string) string {
	if password == "" || len(password) > maxHelmRepositoryPassword || hasControlCharacter(password) {
		return fmt.Sprintf("password is required: at most %d characters, no control characters or line breaks", maxHelmRepositoryPassword)
	}
	return ""
}

func helmRepositoryUsernameProblem(username string) string {
	if len(username) > maxHelmRepositoryUsername || hasControlCharacter(username) {
		return fmt.Sprintf("username may have at most %d characters and no control characters", maxHelmRepositoryUsername)
	}
	return ""
}

// helmPasswordHint is the last four characters of a password, to show which
// one is set, or "" when the password is too short for that to be safe.
func helmPasswordHint(password string) string {
	runes := []rune(password)
	if len(runes) < 8 {
		return ""
	}
	return string(runes[len(runes)-4:])
}

// helmRepositoryRequest is the body of a create (Version ignored) and of an
// edit (Name may be sent back but cannot change; Password may be left out to
// keep the stored one). The password is write-only.
type helmRepositoryRequest struct {
	Version  int64  `json:"version"`
	Name     string `json:"name"`
	URL      string `json:"url"`
	Username string `json:"username"`
	Password string `json:"password"`
}

func (s *server) listHelmRepositories(w http.ResponseWriter, r *http.Request) {
	repositories, err := store.ListHelmRepositories(r.Context(), s.Pool)
	if err != nil {
		s.internalError(w, r, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"repositories": repositories})
}

func (s *server) createHelmRepository(w http.ResponseWriter, r *http.Request) {
	var req helmRepositoryRequest
	if !decodeBody(w, r, &req) {
		return
	}
	repository := store.HelmRepository{
		Name: strings.TrimSpace(req.Name), URL: strings.TrimSpace(req.URL), Username: strings.TrimSpace(req.Username),
		PasswordHint: helmPasswordHint(req.Password),
	}
	for _, problem := range []string{helmRepositoryNameProblem(repository.Name), helmRepositoryURLProblem(repository.URL),
		helmRepositoryUsernameProblem(repository.Username), helmRepositoryPasswordProblem(req.Password)} {
		if problem != "" {
			invalid(w, problem)
			return
		}
	}
	ciphertext, err := s.Cipher.Encrypt(r.Context(), store.HelmRepositoryPurpose, []byte(req.Password))
	if err != nil {
		s.internalError(w, r, fmt.Errorf("encrypt helm repository password: %w", err))
		return
	}
	var created store.HelmRepository
	err = s.auditedWrite(r, func(ctx context.Context, tx pgx.Tx) (audit.Event, error) {
		var err error
		created, err = store.CreateHelmRepository(ctx, tx, repository, ciphertext)
		// Never the password: what identifies the repository only.
		return audit.Event{Action: "helm_repository.create", TargetType: helmRepositoryTarget,
			TargetID: strconv.FormatInt(created.ID, 10),
			Detail:   map[string]any{"name": repository.Name, "url": repository.URL, "username": repository.Username}}, err
	})
	switch {
	case errors.Is(err, store.ErrDuplicate):
		writeError(w, http.StatusConflict, codeConflict, "a Helm repository with this name or url already exists")
		return
	case err != nil:
		s.internalError(w, r, err)
		return
	}
	writeJSON(w, http.StatusCreated, created)
}

func (s *server) updateHelmRepository(w http.ResponseWriter, r *http.Request) {
	id, ok := pathID(r)
	if !ok {
		notFound(w, helmRepositoryNoun)
		return
	}
	var req helmRepositoryRequest
	if !decodeBody(w, r, &req) {
		return
	}
	if req.Version < 1 {
		invalid(w, "version is required")
		return
	}
	all, err := store.ListHelmRepositories(r.Context(), s.Pool)
	if err != nil {
		s.internalError(w, r, err)
		return
	}
	index := slices.IndexFunc(all, func(c store.HelmRepository) bool { return c.ID == id })
	if index < 0 {
		notFound(w, helmRepositoryNoun)
		return
	}
	stored := all[index]
	if stored.Version != req.Version {
		writeError(w, http.StatusConflict, codeConflict, staleConnectionMessage)
		return
	}
	if name := strings.TrimSpace(req.Name); name != "" && name != stored.Name {
		invalid(w, "name cannot change; create a new repository instead")
		return
	}
	edit := store.HelmRepository{ID: id, Version: req.Version, URL: strings.TrimSpace(req.URL), Username: strings.TrimSpace(req.Username)}
	problem := helmRepositoryURLProblem(edit.URL)
	if problem == "" {
		problem = helmRepositoryUsernameProblem(edit.Username)
	}
	if problem == "" && req.Password != "" {
		problem = helmRepositoryPasswordProblem(req.Password)
	}
	// The stored password goes to whatever host the url names: a new url needs
	// the password again, or an editor could point it at their own server.
	if problem == "" && req.Password == "" && edit.URL != stored.URL {
		problem = "a new url needs the password sent again"
	}
	if problem != "" {
		invalid(w, problem)
		return
	}
	var ciphertext []byte
	if req.Password != "" {
		ciphertext, err = s.Cipher.Encrypt(r.Context(), store.HelmRepositoryPurpose, []byte(req.Password))
		if err != nil {
			s.internalError(w, r, fmt.Errorf("encrypt helm repository password: %w", err))
			return
		}
		edit.PasswordHint = helmPasswordHint(req.Password)
	}
	changed := []string{}
	if edit.URL != stored.URL {
		changed = append(changed, "url")
	}
	if edit.Username != stored.Username {
		changed = append(changed, "username")
	}
	if ciphertext != nil {
		changed = append(changed, "password")
	}
	slices.Sort(changed)
	var updated store.HelmRepository
	err = s.auditedWrite(r, func(ctx context.Context, tx pgx.Tx) (audit.Event, error) {
		var err error
		updated, err = store.UpdateHelmRepository(ctx, tx, edit, ciphertext)
		// Field names only: never the password.
		return audit.Event{Action: "helm_repository.update", TargetType: helmRepositoryTarget,
			TargetID: strconv.FormatInt(id, 10), Detail: map[string]any{"name": stored.Name, "changed": changed}}, err
	})
	switch {
	case errors.Is(err, store.ErrNotFound):
		notFound(w, helmRepositoryNoun)
		return
	case errors.Is(err, store.ErrStale):
		writeError(w, http.StatusConflict, codeConflict, staleConnectionMessage)
		return
	case errors.Is(err, store.ErrDuplicate):
		writeError(w, http.StatusConflict, codeConflict, "another Helm repository already has this url")
		return
	case err != nil:
		s.internalError(w, r, err)
		return
	}
	writeJSON(w, http.StatusOK, updated)
}

func (s *server) deleteHelmRepository(w http.ResponseWriter, r *http.Request) {
	id, ok := pathID(r)
	if !ok {
		notFound(w, helmRepositoryNoun)
		return
	}
	err := s.auditedWrite(r, func(ctx context.Context, tx pgx.Tx) (audit.Event, error) {
		deleted, err := store.DeleteHelmRepository(ctx, tx, id)
		return audit.Event{Action: "helm_repository.delete", TargetType: helmRepositoryTarget,
			TargetID: strconv.FormatInt(id, 10), Detail: map[string]any{"name": deleted.Name, "url": deleted.URL}}, err
	})
	switch {
	case errors.Is(err, store.ErrNotFound):
		notFound(w, helmRepositoryNoun)
		return
	case err != nil:
		s.internalError(w, r, err)
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

// helmOf returns the "helm" view of a helm-* leg: the one in its final result
// when it has one, otherwise the one in its live checkpoint (resume) while the
// leg runs. It is nil when neither document holds a usable block.
func helmOf(result, resume []byte) json.RawMessage {
	return recordedBlock("helm", result, resume)
}
