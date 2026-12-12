package digest

import (
	"context"
	"log/slog"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/rcss-labs/yumdrake/internal/assistantproxy"
)

// Service builds and queues the digests that are due. Several orchestrators
// may run it at once: store.ClaimDigestSend lets one of them build each digest.
type Service struct {
	Pool *pgxpool.Pool
	// Assistant is nil when the assistant is not configured; every digest then
	// uses the template.
	Assistant assistantproxy.Summariser
	PublicURL string
	Now       func() time.Time
	Log       *slog.Logger
}

// Run calls Tick every interval until ctx ends.
func (s *Service) Run(ctx context.Context, every time.Duration) {}

// Tick builds and queues every digest that is due now. One team's failure is
// logged and does not stop the others.
func (s *Service) Tick(ctx context.Context) error { return nil }
