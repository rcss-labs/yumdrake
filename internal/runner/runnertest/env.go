// Package runnertest has a fake runner.Env for executor tests: it keeps the
// leg's log lines and operations in memory and follows the contract of
// runner.Env.Do without a database.
package runnertest

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"sync"

	"github.com/rcss-labs/yumdrake/internal/runner"
	"github.com/rcss-labs/yumdrake/internal/store"
)

// Line is one logged line.
type Line struct{ Level, Text string }

// Env is a runner.Env held in memory. Set the exported fields before the
// executor runs; read the results through Lines, OpsSnapshot and DoKeys.
type Env struct {
	// Cancel is what CancelRequested reports.
	Cancel bool
	// PresetOps are the operations already recorded by earlier attempts. Do
	// appends to them.
	PresetOps []store.Op
	// Attempt is the attempt number of the leg being run; tests copy it into
	// the store.Leg they pass to Execute.
	Attempt int
	// Resumed is the checkpoint an earlier attempt left; Checkpoint replaces it.
	Resumed []byte
	// AfterDo, when set, runs after each call to Do has finished (whatever it
	// returned). A test uses it to request a cancel in the middle of a leg.
	AfterDo func(e *Env)
	// LegResults are the results of other legs LegResult returns, keyed
	// "<step>/<service>".
	LegResults map[string][]byte
	// Outputs are the outputs of other legs LegOutputs returns, keyed
	// "<step>/<service>".
	Outputs map[string]map[string]string
	// OpsErr, when set, is what Ops returns instead of the operations.
	OpsErr error
	// Backlog, when set, is what LogBacklog reports: how many lines wait to be
	// stored. Left nil, the Env cannot say.
	Backlog func() int

	mu     sync.Mutex
	lines  []Line
	doKeys []string
	nextID int64
}

var _ runner.Env = (*Env)(nil)

// Log records a line.
func (e *Env) Log(level, text string) {
	e.mu.Lock()
	defer e.mu.Unlock()
	e.lines = append(e.lines, Line{level, text})
}

// Lines returns a copy of the logged lines.
func (e *Env) Lines() []Line {
	e.mu.Lock()
	defer e.mu.Unlock()
	return append([]Line(nil), e.lines...)
}

// OpsSnapshot returns a copy of the operations.
func (e *Env) OpsSnapshot() []store.Op {
	e.mu.Lock()
	defer e.mu.Unlock()
	return append([]store.Op(nil), e.PresetOps...)
}

// DoKeys returns the keys Do was called with, in order, including calls that
// did not run their function.
func (e *Env) DoKeys() []string {
	e.mu.Lock()
	defer e.mu.Unlock()
	return append([]string(nil), e.doKeys...)
}

// Resume decodes the last checkpoint (Resumed, or what Checkpoint stored).
func (e *Env) Resume(v any) (bool, error) {
	e.mu.Lock()
	data := e.Resumed
	e.mu.Unlock()
	if len(data) == 0 {
		return false, nil
	}
	if err := json.Unmarshal(data, v); err != nil {
		return true, fmt.Errorf("decode checkpoint: %w", err)
	}
	return true, nil
}

// Checkpoint keeps v for Resume, as the real one does.
func (e *Env) Checkpoint(_ context.Context, v any) error {
	data, err := json.Marshal(v)
	if err != nil {
		return fmt.Errorf("encode checkpoint: %w", err)
	}
	e.mu.Lock()
	e.Resumed = data
	e.mu.Unlock()
	return nil
}

// Ops lists the operations.
func (e *Env) Ops(context.Context) ([]store.Op, error) {
	if e.OpsErr != nil {
		return nil, e.OpsErr
	}
	return e.OpsSnapshot(), nil
}

// LegResult returns the entry of LegResults for the step and service.
func (e *Env) LegResult(_ context.Context, stepName, service string) ([]byte, bool, error) {
	e.mu.Lock()
	defer e.mu.Unlock()
	result, ok := e.LegResults[stepName+"/"+service]
	return result, ok, nil
}

// LegOutputs returns the entry of Outputs for the step and service.
func (e *Env) LegOutputs(_ context.Context, stepName, service string) (map[string]string, bool, error) {
	e.mu.Lock()
	defer e.mu.Unlock()
	out, ok := e.Outputs[stepName+"/"+service]
	return out, ok, nil
}

// CancelRequested reports Cancel.
func (e *Env) CancelRequested(context.Context) bool {
	e.mu.Lock()
	defer e.mu.Unlock()
	return e.Cancel
}

// SetCancel sets Cancel.
func (e *Env) SetCancel(v bool) {
	e.mu.Lock()
	e.Cancel = v
	e.mu.Unlock()
}

// Do follows the contract in runner.Env: done returns the op, intended gives
// ErrAmbiguous, failed gives ErrPreviouslyFailed, otherwise the intent is
// recorded and fn runs. An fn error wrapping runner.ErrMaybeApplied (or a
// context error) leaves the op intended; any other fn error marks it failed.
func (e *Env) Do(ctx context.Context, name, key string, intent any, fn func() (any, error)) (store.Op, error) {
	op, err := e.do(ctx, name, key, intent, fn)
	if e.AfterDo != nil {
		e.AfterDo(e)
	}
	return op, err
}

func (e *Env) do(ctx context.Context, name, key string, intent any, fn func() (any, error)) (store.Op, error) {
	e.mu.Lock()
	e.doKeys = append(e.doKeys, key)
	for _, op := range e.PresetOps {
		if op.Key != key {
			continue
		}
		e.mu.Unlock()
		switch op.State {
		case "done":
			return op, nil
		case "failed":
			return op, fmt.Errorf("do %q: %w", key, runner.ErrPreviouslyFailed)
		default:
			return op, fmt.Errorf("do %q: %w", key, runner.ErrAmbiguous)
		}
	}
	intentJSON, err := json.Marshal(intent)
	if err != nil {
		e.mu.Unlock()
		return store.Op{}, fmt.Errorf("do %q: encode intent: %w", key, err)
	}
	e.nextID++
	op := store.Op{ID: e.nextID, Seq: len(e.PresetOps) + 1, Name: name, Key: key, Intent: intentJSON, State: "intended"}
	e.PresetOps = append(e.PresetOps, op)
	index := len(e.PresetOps) - 1
	e.mu.Unlock()

	result, fnErr := fn()
	if fnErr != nil && (errors.Is(fnErr, runner.ErrMaybeApplied) || ctx.Err() != nil ||
		errors.Is(fnErr, context.Canceled) || errors.Is(fnErr, context.DeadlineExceeded)) {
		return op, fmt.Errorf("do %q: %w", key, fnErr)
	}
	e.mu.Lock()
	defer e.mu.Unlock()
	if fnErr != nil {
		failure, _ := json.Marshal(map[string]string{"error": fnErr.Error()})
		e.PresetOps[index].State, e.PresetOps[index].Result = "failed", failure
		op = e.PresetOps[index]
		return op, fnErr
	}
	resultJSON, err := json.Marshal(result)
	if err != nil {
		return op, fmt.Errorf("do %q: encode result: %w: %w", key, runner.ErrMaybeApplied, err)
	}
	e.PresetOps[index].State, e.PresetOps[index].Result = "done", resultJSON
	return e.PresetOps[index], nil
}

// LogBacklog reports Backlog; known is false when it is not set.
func (e *Env) LogBacklog() (lines int, known bool) {
	if e.Backlog == nil {
		return 0, false
	}
	return e.Backlog(), true
}
