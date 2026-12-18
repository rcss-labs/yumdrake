package store

import (
	"context"
	"errors"
	"time"
)

// HelmRepositoryPurpose is the cipher purpose a private chart repository's
// password is stored under. Admin encrypts it; the runner decrypts it to give
// it to the Helm task.
const HelmRepositoryPurpose = "helm-repository"

// errHelmNotImplemented marks the contract stubs the store task replaces.
var errHelmNotImplemented = errors.New("helm store: not implemented")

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
	return HelmSettings{}, errHelmNotImplemented
}

// SaveHelmSettings stores or replaces the settings row and replaces the
// allowed clusters, recording by as the user who changed it. Pass a
// transaction: the row and the clusters change together, with the audit
// entry. It does not validate.
func SaveHelmSettings(ctx context.Context, db DBTX, s HelmSettings, by string) error {
	return errHelmNotImplemented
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
	return nil, errHelmNotImplemented
}

// CreateHelmRepository stores a repository with its already-encrypted
// password (HelmRepositoryPurpose). It returns ErrDuplicate when the name or
// the URL is taken.
func CreateHelmRepository(ctx context.Context, db DBTX, r HelmRepository, passwordCiphertext []byte) (HelmRepository, error) {
	return HelmRepository{}, errHelmNotImplemented
}

// UpdateHelmRepository changes the URL and username of repository r.ID, and
// the password too when passwordCiphertext is not nil, if its version is still
// r.Version. It returns ErrNotFound for an unknown id, ErrStale for a stale
// version and ErrDuplicate for a URL another repository has.
func UpdateHelmRepository(ctx context.Context, db DBTX, r HelmRepository, passwordCiphertext []byte) (HelmRepository, error) {
	return HelmRepository{}, errHelmNotImplemented
}

// DeleteHelmRepository removes a repository; ErrNotFound when there is none.
func DeleteHelmRepository(ctx context.Context, db DBTX, id int64) (HelmRepository, error) {
	return HelmRepository{}, errHelmNotImplemented
}

// HelmRepositoryByName returns a repository and its encrypted password, for
// the runner; ErrNotFound when there is none.
func HelmRepositoryByName(ctx context.Context, db DBTX, name string) (HelmRepository, []byte, error) {
	return HelmRepository{}, nil, errHelmNotImplemented
}
