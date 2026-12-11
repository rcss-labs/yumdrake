// Package agent holds the turn interfaces; the loop itself lives in internal/turn.
package agent

import (
	"context"

	"github.com/rcss-labs/yumdrake/assistant/internal/wire"
)

// Emit sends one event to the stream.
type Emit func(wire.Event)

// Runner runs one turn; internal/turn implements it.
type Runner interface {
	Run(ctx context.Context, e wire.Envelope, emit Emit) error
}

// TaskPlan is what the router decides for a task: its model slot ("fast" or "deep") and the tools it may use.
type TaskPlan struct {
	Task, Slot string
	Tools      []string
}
