// Package taskleg is the machinery the legs that run code in a one-off task
// share (terragrunt, helm): the leg's checkpointed state, the Env a task phase
// gets, the outcomes every leg ends with, and the wait for an approval.
package taskleg

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"sync"
	"time"

	"github.com/rcss-labs/yumdrake/internal/queue"
	"github.com/rcss-labs/yumdrake/internal/runner"
)

// Clock lets tests run the waits without real time.
type Clock interface {
	Now() time.Time
	// Sleep waits d or until ctx ends, and returns ctx's error in that case.
	Sleep(ctx context.Context, d time.Duration) error
}

type realClock struct{}

func (realClock) Now() time.Time { return time.Now() }
func (realClock) Sleep(ctx context.Context, d time.Duration) error {
	timer := time.NewTimer(d)
	defer timer.Stop()
	select {
	case <-timer.C:
		return nil
	case <-ctx.Done():
		return ctx.Err()
	}
}

// RealClock is the Clock of real time.
func RealClock() Clock { return realClock{} }

// State is a leg's state, shared with its phase wrappers.
type State[T any] struct {
	mu sync.Mutex
	s  T
}

// Update changes the state and returns a copy to checkpoint; a nil change
// only reads.
func (s *State[T]) Update(change func(*T)) T {
	s.mu.Lock()
	defer s.mu.Unlock()
	if change != nil {
		change(&s.s)
	}
	return s.s
}

// Get returns a copy of the state.
func (s *State[T]) Get() T { return s.Update(nil) }

// PhaseEnv is the Env a task phase gets: RunTask calls Resume and Checkpoint
// with its own progress, which is kept inside the leg's own checkpoint in the
// slot Slot picks, so the phases and the leg never overwrite each other.
// Everything else (log, operations, cancel flag) is the leg's.
type PhaseEnv[T any] struct {
	runner.Env
	State *State[T]
	// Slot returns the field of the state this phase keeps its progress in.
	Slot func(*T) *json.RawMessage
}

func (e PhaseEnv[T]) Resume(v any) (bool, error) {
	state := e.State.Get()
	raw := *e.Slot(&state)
	if len(raw) == 0 {
		return false, nil
	}
	if err := json.Unmarshal(raw, v); err != nil {
		return true, fmt.Errorf("decode checkpoint: %w", err)
	}
	return true, nil
}

func (e PhaseEnv[T]) Checkpoint(ctx context.Context, v any) error {
	raw, err := json.Marshal(v)
	if err != nil {
		return fmt.Errorf("encode checkpoint: %w", err)
	}
	state := e.State.Update(func(s *T) { *e.Slot(s) = raw })
	return e.Env.Checkpoint(ctx, state)
}

// End is the outcome of a leg that ended in state.
func End(state, short, detail string) queue.Outcome {
	return queue.Outcome{State: state, FailureShort: short, FailureDetail: detail}
}

// SaveFailed is the outcome of a checkpoint that could not be written: the
// leg fails, unless its context ended or its lease was lost, when the next
// attempt takes over.
func SaveFailed(ctx context.Context, err error) queue.Outcome {
	if ctx.Err() != nil || errors.Is(err, queue.ErrLeaseLost) {
		return End("unknown", "the leg ended while saving its progress", "the next attempt takes over")
	}
	return End("failed", "the leg could not save its progress", "")
}
