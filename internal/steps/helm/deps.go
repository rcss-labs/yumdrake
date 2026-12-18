package helm

import (
	"context"
	"time"

	"github.com/rcss-labs/yumdrake/internal/approval"
	"github.com/rcss-labs/yumdrake/internal/secrets"
	"github.com/rcss-labs/yumdrake/internal/steps/runcode"
	"github.com/rcss-labs/yumdrake/internal/steps/taskleg"
	"github.com/rcss-labs/yumdrake/internal/store"
)

// Deps are what the four executors need.
type Deps struct {
	// Tasks starts and follows the inspect and act tasks.
	Tasks runcode.Tasks
	// Approvals is the approval engine's Waiter; nil fails every leg that
	// carries approve: before its inspect task starts.
	Approvals approval.Waiter
	// Cipher decrypts a private repository's password (store.HelmRepositoryPurpose).
	Cipher secrets.Cipher
	// Repository reads a private repository and its encrypted password by
	// name (store.HelmRepositoryByName).
	Repository func(ctx context.Context, name string) (store.HelmRepository, []byte, error)
	// Store and Workspace reach the run's workspace, as run-code's.
	Store     runcode.Store
	Workspace runcode.WorkspaceDeps
	// Clock paces the waits; nil means real time.
	Clock taskleg.Clock
	// PollEvery is how often a leg waiting for its approval looks for a
	// cancel; default 5s.
	PollEvery time.Duration
}
