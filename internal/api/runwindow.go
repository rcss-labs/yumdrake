package api

import (
	"context"
	"time"

	"github.com/rcss-labs/yumdrake/internal/store"
)

// runChangeWindow is the change window status of the run at now, including a
// confirmed emergency start; nil for a restore. T5.
func (s *server) runChangeWindow(ctx context.Context, run store.Run, now time.Time) (*changeWindowStatusView, error) {
	return nil, nil
}

// runEmergencyStart is the run's emergency start for the detail; nil when none. T5.
func (s *server) runEmergencyStart(ctx context.Context, runID int64) (*emergencyStartView, error) {
	return nil, nil
}
