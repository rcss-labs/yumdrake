// Package pin lets a step that reads a workspace path hold it to the object the
// producing step confirmed. Whatever a build container can write through its
// presigned links (the kept paths) can be replaced after the producing step
// looked at it; the producing step records each entry's identity in its leg
// result (kept_outputs), and a reader finds that record through the pinned job
// snapshot and reads only the object that matches.
package pin

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"

	"github.com/rcss-labs/yumdrake/internal/spec"
	"github.com/rcss-labs/yumdrake/internal/store"
	"github.com/rcss-labs/yumdrake/internal/workspace"
)

// Output is one workspace entry as a producing step confirmed it. ETag is as
// S3 gives it (with its quotes); VersionID is set on a versioned bucket. The
// JSON names are those of run-code's kept_outputs.
type Output struct {
	Path      string `json:"path"`
	Kind      string `json:"kind"` // "file" or "folder"
	ETag      string `json:"etag"`
	VersionID string `json:"version_id,omitempty"`
	Size      int64  `json:"size"`
}

// Recorded is the part of a producing step's result that holds the identities.
type Recorded struct {
	KeptOutputs []Output `json:"kept_outputs,omitempty"`
}

// ResultReader reads the stored result of another leg of the run; runner.Env does.
type ResultReader interface {
	LegResult(ctx context.Context, stepName, service string) (result []byte, found bool, err error)
}

// ErrCannotVerify says a path cannot be held to what its producing step
// confirmed. Reason says why; empty means the step left no identity for it (an
// older run), which a new run settles.
type ErrCannotVerify struct{ Path, Reason string }

func (e *ErrCannotVerify) Error() string {
	reason := e.Reason
	if reason == "" {
		reason = "run the job again"
	}
	return "cannot verify " + e.Path + ": " + reason
}

// Verify holds the workspace entry path, read by the step reader of service,
// to what its producing step recorded: it finds the producer in the run's
// pinned job, among the steps that succeeded for the service (of steps a when
// keeps apart only one did), compares the entry now in the workspace with that
// leg's result and returns the identity to read it at. Errors:
// *ErrCannotVerify, *workspace.ErrChanged, or a failure to read (nothing in
// it is a change: the caller has not changed anything yet).
func Verify(ctx context.Context, results ResultReader, ws *workspace.Workspace, run store.Run, reader, service, path string) (workspace.Entry, workspace.At, error) {
	var job spec.Job
	if json.Unmarshal(run.JobSnapshot, &job) != nil {
		return workspace.Entry{}, workspace.At{}, &ErrCannotVerify{Path: path}
	}
	resultOf := map[string][]byte{}
	for _, writer := range job.WorkspaceWriters(reader, path) {
		raw, found, err := results.LegResult(ctx, writer.Name, service)
		if err != nil {
			return workspace.Entry{}, workspace.At{}, fmt.Errorf("reading the result of step %s: %w", writer.Name, err)
		}
		if found {
			resultOf[writer.Name] = raw
		}
	}
	last := job.LastWorkspaceWriters(reader, path, func(step string) bool {
		_, succeeded := resultOf[step]
		return succeeded
	})
	switch {
	case len(last) == 0:
		return workspace.Entry{}, workspace.At{}, &ErrCannotVerify{Path: path, Reason: "no step that writes it succeeded in this run"}
	case len(last) > 1:
		return workspace.Entry{}, workspace.At{}, &ErrCannotVerify{Path: path,
			Reason: "steps " + spec.QuotedStepNames(last) + " both wrote it and neither waits for the other; make one need the other"}
	}
	var recorded Recorded
	if json.Unmarshal(resultOf[last[0].Name], &recorded) != nil {
		return workspace.Entry{}, workspace.At{}, &ErrCannotVerify{Path: path}
	}
	var want *Output
	for i := range recorded.KeptOutputs {
		if recorded.KeptOutputs[i].Path == path {
			want = &recorded.KeptOutputs[i]
		}
	}
	kind := workspace.Kind("")
	if want != nil {
		kind = workspace.Kind(want.Kind)
	}
	if want == nil || want.ETag == "" || (kind != workspace.File && kind != workspace.Folder) {
		return workspace.Entry{}, workspace.At{}, &ErrCannotVerify{Path: path}
	}
	entry, err := ws.StatKind(ctx, path, kind)
	var missing *workspace.ErrNotWritten
	if errors.As(err, &missing) {
		return workspace.Entry{}, workspace.At{}, &workspace.ErrChanged{Path: path}
	}
	if err != nil {
		return workspace.Entry{}, workspace.At{}, err
	}
	if entry.ETag != want.ETag || entry.Size != want.Size || (want.VersionID != "" && entry.VersionID != want.VersionID) {
		return workspace.Entry{}, workspace.At{}, &workspace.ErrChanged{Path: path}
	}
	return entry, workspace.At{ETag: want.ETag, VersionID: want.VersionID}, nil
}
