package store

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/jackc/pgx/v5"
)

// HelmRepositoryPurpose is the cipher purpose a private chart repository's
// password is stored under. Admin encrypts it; the runner decrypts it to give
// it to the Helm task.
const HelmRepositoryPurpose = "helm-repository"

// HelmCluster is one EKS cluster that helm-* steps running in RunLocation may name.
type HelmCluster struct {
	RunLocation string `json:"run_location"`
	Cluster     string `json:"cluster"`
}

// HelmSettings are Admin, Helm: the one row of helm_settings and the allowed
// clusters (helm_clusters). They hold no credentials: a task runs with the
// task role of its run location, and private repositories are HelmRepository.
type HelmSettings struct {
	// Image (Helm, the helm-diff plugin, the AWS CLI) is pinned by digest:
	// repository@sha256:<64 hex>. "" means Helm is not configured and every
	// helm step fails its plan.
	Image string `json:"image"`
	// HelmVersion and DiffVersion are the exact versions (for example 3.16.2
	// and 3.9.11, no leading v) the task checks the image has before it
	// does anything.
	HelmVersion string `json:"helm_version"`
	DiffVersion string `json:"diff_version"`
	// KubectlVersion is the exact kubectl version (for example 1.31.2) the
	// k8s-* steps check the same image has; "" means the k8s-* steps are not
	// configured and fail their plan. Helm does not use it.
	KubectlVersion string `json:"kubectl_version"`
	// Clusters are the clusters each run location may use; a run location
	// with none is not allowed at all.
	Clusters []HelmCluster `json:"clusters"`
	// Default timeouts, in seconds: the diff or inspect task, the approval
	// wait, and Helm's own --timeout for the change.
	DiffTimeoutSeconds     int `json:"diff_timeout_seconds"`
	ApprovalTimeoutSeconds int `json:"approval_timeout_seconds"`
	HelmTimeoutSeconds     int `json:"helm_timeout_seconds"`
	// UpdatedAt and UpdatedBy are set by SaveHelmSettings; zero when never saved.
	UpdatedAt time.Time `json:"updated_at,omitzero"`
	UpdatedBy string    `json:"updated_by,omitempty"`
}

// DefaultHelmSettings are in force until an administrator stores others.
func DefaultHelmSettings() HelmSettings {
	return HelmSettings{
		Clusters:           []HelmCluster{},
		DiffTimeoutSeconds: 15 * 60, ApprovalTimeoutSeconds: 24 * 60 * 60, HelmTimeoutSeconds: 10 * 60,
	}
}

// DiffTimeout, ApprovalTimeout and HelmTimeout are the timeouts as durations.
func (s HelmSettings) DiffTimeout() time.Duration {
	return time.Duration(s.DiffTimeoutSeconds) * time.Second
}

func (s HelmSettings) ApprovalTimeout() time.Duration {
	return time.Duration(s.ApprovalTimeoutSeconds) * time.Second
}

func (s HelmSettings) HelmTimeout() time.Duration {
	return time.Duration(s.HelmTimeoutSeconds) * time.Second
}

// AllowsCluster says whether a step running in runLocation may name cluster.
func (s HelmSettings) AllowsCluster(runLocation, cluster string) bool {
	for _, c := range s.Clusters {
		if c.RunLocation == runLocation && c.Cluster == cluster {
			return true
		}
	}
	return false
}

// AllowsRunLocation says whether any cluster is allowed for runLocation.
func (s HelmSettings) AllowsRunLocation(runLocation string) bool {
	for _, c := range s.Clusters {
		if c.RunLocation == runLocation {
			return true
		}
	}
	return false
}

// LoadHelmSettings returns the stored settings with their clusters (sorted by
// run location, then cluster), or the defaults when none are stored. Nil
// lists read as empty ones.
func LoadHelmSettings(ctx context.Context, db DBTX) (HelmSettings, error) {
	s := DefaultHelmSettings()
	err := db.QueryRow(ctx, `SELECT image, helm_version, diff_version, kubectl_version, diff_timeout_seconds,
approval_timeout_seconds, helm_timeout_seconds, updated_at, updated_by
FROM helm_settings WHERE id = 1`).Scan(&s.Image, &s.HelmVersion, &s.DiffVersion, &s.KubectlVersion,
		&s.DiffTimeoutSeconds, &s.ApprovalTimeoutSeconds, &s.HelmTimeoutSeconds, &s.UpdatedAt, &s.UpdatedBy)
	if err != nil && !errors.Is(err, pgx.ErrNoRows) {
		return HelmSettings{}, fmt.Errorf("load helm settings: %w", err)
	}
	rows, err := db.Query(ctx, `SELECT run_location, cluster FROM helm_clusters ORDER BY run_location, cluster`)
	if err != nil {
		return HelmSettings{}, fmt.Errorf("load helm clusters: %w", err)
	}
	defer rows.Close()
	s.Clusters = []HelmCluster{}
	for rows.Next() {
		var c HelmCluster
		if err := rows.Scan(&c.RunLocation, &c.Cluster); err != nil {
			return HelmSettings{}, fmt.Errorf("scan helm cluster: %w", err)
		}
		s.Clusters = append(s.Clusters, c)
	}
	if err := rows.Err(); err != nil {
		return HelmSettings{}, fmt.Errorf("load helm clusters: %w", err)
	}
	return s, nil
}

// SaveHelmSettings stores or replaces the settings row and replaces the
// allowed clusters, recording by as the user who changed it. Pass a
// transaction: the row and the clusters change together, with the audit
// entry. It does not validate.
func SaveHelmSettings(ctx context.Context, db DBTX, s HelmSettings, by string) error {
	if _, err := db.Exec(ctx, `INSERT INTO helm_settings (id, image, helm_version, diff_version, kubectl_version,
diff_timeout_seconds, approval_timeout_seconds, helm_timeout_seconds, updated_at, updated_by)
VALUES (1, $1, $2, $3, $4, $5, $6, $7, now(), $8)
ON CONFLICT (id) DO UPDATE SET image = EXCLUDED.image, helm_version = EXCLUDED.helm_version,
diff_version = EXCLUDED.diff_version, kubectl_version = EXCLUDED.kubectl_version,
diff_timeout_seconds = EXCLUDED.diff_timeout_seconds,
approval_timeout_seconds = EXCLUDED.approval_timeout_seconds, helm_timeout_seconds = EXCLUDED.helm_timeout_seconds,
updated_at = now(), updated_by = EXCLUDED.updated_by`,
		s.Image, s.HelmVersion, s.DiffVersion, s.KubectlVersion,
		s.DiffTimeoutSeconds, s.ApprovalTimeoutSeconds, s.HelmTimeoutSeconds, by); err != nil {
		return fmt.Errorf("save helm settings: %w", err)
	}
	if _, err := db.Exec(ctx, "DELETE FROM helm_clusters"); err != nil {
		return fmt.Errorf("replace helm clusters: %w", err)
	}
	seen := map[HelmCluster]bool{}
	for _, c := range s.Clusters {
		if seen[c] {
			continue
		}
		seen[c] = true
		if _, err := db.Exec(ctx, "INSERT INTO helm_clusters (run_location, cluster) VALUES ($1, $2)", c.RunLocation, c.Cluster); err != nil {
			return fmt.Errorf("save helm cluster: %w", err)
		}
	}
	return nil
}

// HelmRepository is one private chart repository of Admin, Helm, without its
// password. URL is https://... (a classic repository) or oci://host[/path]
// (a registry); a step's repo: or oci:// chart that matches it logs in with
// Username and the stored password.
type HelmRepository struct {
	ID       int64  `json:"id"`
	Name     string `json:"name"`
	URL      string `json:"url"`
	Username string `json:"username"`
	// PasswordHint is the last four characters of the password, for a masked display.
	PasswordHint string    `json:"password_hint"`
	Version      int64     `json:"version"`
	CreatedAt    time.Time `json:"created_at"`
	UpdatedAt    time.Time `json:"updated_at"`
}

// ListHelmRepositories returns every repository, sorted by name.
func ListHelmRepositories(ctx context.Context, db DBTX) ([]HelmRepository, error) {
	rows, err := db.Query(ctx, "SELECT "+helmRepositoryColumns+" FROM helm_repositories ORDER BY name")
	if err != nil {
		return nil, fmt.Errorf("list helm repositories: %w", err)
	}
	defer rows.Close()
	out := []HelmRepository{}
	for rows.Next() {
		r, err := scanHelmRepository(rows)
		if err != nil {
			return nil, fmt.Errorf("scan helm repository: %w", err)
		}
		out = append(out, r)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("list helm repositories: %w", err)
	}
	return out, nil
}

const helmRepositoryColumns = `id, name, url, username, password_hint, version, created_at, updated_at`

func scanHelmRepository(row interface{ Scan(...any) error }, extra ...any) (HelmRepository, error) {
	var r HelmRepository
	dest := append([]any{&r.ID, &r.Name, &r.URL, &r.Username, &r.PasswordHint, &r.Version, &r.CreatedAt, &r.UpdatedAt}, extra...)
	if err := row.Scan(dest...); err != nil {
		return HelmRepository{}, err
	}
	return r, nil
}

// CreateHelmRepository stores a repository with its already-encrypted
// password (HelmRepositoryPurpose). It returns ErrDuplicate when the name or
// the URL is taken.
func CreateHelmRepository(ctx context.Context, db DBTX, r HelmRepository, passwordCiphertext []byte) (HelmRepository, error) {
	created, err := scanHelmRepository(db.QueryRow(ctx,
		`INSERT INTO helm_repositories (name, url, username, password_ciphertext, password_hint)
		 VALUES ($1, $2, $3, $4, $5) RETURNING `+helmRepositoryColumns,
		r.Name, r.URL, r.Username, passwordCiphertext, r.PasswordHint))
	if err != nil {
		return HelmRepository{}, fmt.Errorf("create helm repository: %w", mapError(err))
	}
	return created, nil
}

// UpdateHelmRepository changes the URL and username of repository r.ID, and
// the password too when passwordCiphertext is not nil, if its version is still
// r.Version. It returns ErrNotFound for an unknown id, ErrStale for a stale
// version and ErrDuplicate for a URL another repository has.
func UpdateHelmRepository(ctx context.Context, db DBTX, r HelmRepository, passwordCiphertext []byte) (HelmRepository, error) {
	query := `UPDATE helm_repositories SET url = $3, username = $4, version = version + 1, updated_at = now()
		WHERE id = $1 AND version = $2 RETURNING ` + helmRepositoryColumns
	args := []any{r.ID, r.Version, r.URL, r.Username}
	if passwordCiphertext != nil {
		query = `UPDATE helm_repositories SET url = $3, username = $4, password_ciphertext = $5, password_hint = $6,
			version = version + 1, updated_at = now() WHERE id = $1 AND version = $2 RETURNING ` + helmRepositoryColumns
		args = append(args, passwordCiphertext, r.PasswordHint)
	}
	updated, err := scanHelmRepository(db.QueryRow(ctx, query, args...))
	if err == nil {
		return updated, nil
	}
	err = mapError(err)
	if !errors.Is(err, ErrNotFound) {
		return HelmRepository{}, fmt.Errorf("update helm repository: %w", err)
	}
	var current int64
	if err := db.QueryRow(ctx, "SELECT version FROM helm_repositories WHERE id = $1", r.ID).Scan(&current); err != nil {
		return HelmRepository{}, fmt.Errorf("update helm repository: %w", mapError(err))
	}
	return HelmRepository{}, fmt.Errorf("update helm repository: %w", ErrStale)
}

// DeleteHelmRepository removes a repository; ErrNotFound when there is none.
func DeleteHelmRepository(ctx context.Context, db DBTX, id int64) (HelmRepository, error) {
	deleted, err := scanHelmRepository(db.QueryRow(ctx,
		"DELETE FROM helm_repositories WHERE id = $1 RETURNING "+helmRepositoryColumns, id))
	if err != nil {
		return HelmRepository{}, fmt.Errorf("delete helm repository: %w", mapError(err))
	}
	return deleted, nil
}

// HelmRepositoryByName returns a repository and its encrypted password, for
// the runner; ErrNotFound when there is none.
func HelmRepositoryByName(ctx context.Context, db DBTX, name string) (HelmRepository, []byte, error) {
	var ciphertext []byte
	r, err := scanHelmRepository(db.QueryRow(ctx,
		"SELECT "+helmRepositoryColumns+", password_ciphertext FROM helm_repositories WHERE name = $1", name), &ciphertext)
	if err != nil {
		return HelmRepository{}, nil, fmt.Errorf("get helm repository: %w", mapError(err))
	}
	return r, ciphertext, nil
}
