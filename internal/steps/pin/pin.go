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

// ErrCannotVerify says the producing step left no identity for a path (an
// older run, or a producer that cannot be named).
type ErrCannotVerify struct{ Path string }

func (e *ErrCannotVerify) Error() string { return "cannot verify " + e.Path + ": run the job again" }

// Verify holds the workspace entry path, read by the step reader of service,
// to what its producing step recorded: it finds the producer in the run's
// pinned job, reads that leg's result, compares the entry now in the
// workspace with it and returns the identity to read it at. Errors:
// *ErrCannotVerify, *workspace.ErrChanged, or a failure to read (nothing in
// it is a change: the caller has not changed anything yet).
func Verify(ctx context.Context, results ResultReader, ws *workspace.Workspace, run store.Run, reader, service, path string) (workspace.Entry, workspace.At, error) {
	var job spec.Job
	if json.Unmarshal(run.JobSnapshot, &job) != nil {
		return workspace.Entry{}, workspace.At{}, &ErrCannotVerify{Path: path}
	}
	producer, ok := job.WorkspaceProducer(reader, path)
	if !ok {
		return workspace.Entry{}, workspace.At{}, &ErrCannotVerify{Path: path}
	}
	raw, found, err := results.LegResult(ctx, producer.Name, service)
	if err != nil {
		return workspace.Entry{}, workspace.At{}, fmt.Errorf("reading the result of step %s: %w", producer.Name, err)
	}
	var recorded Recorded
	if !found || json.Unmarshal(raw, &recorded) != nil {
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
