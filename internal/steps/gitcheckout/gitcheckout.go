// Package gitcheckout is the "git-checkout" step: it downloads the archive of
// the commit the plan pinned for a branch or tag and keeps the repository's
// files in the run's workspace, as one folder entry, for a later step (usually
// run-code) to build.
//
// The step reads from GitHub through the connection of the repository's owner
// (Admin, GitHub), read-only, and writes only the workspace. It changes nothing
// outside the run, so it needs no Env.Do: running it again writes the same tree.
//
// The archive is read as untrusted input, with the same rules as every folder
// of the workspace (workspace.Unpack): no links, no device files, no unsafe
// names, and the entry count and unpacked size stay under the workspace limits.
// GitHub puts the whole tree under one top folder named after the repository
// and commit; that folder is removed, so the repository root is the root of the
// workspace folder.
package gitcheckout

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"strings"
	"time"

	"github.com/rcss-labs/yumdrake/internal/github"
	"github.com/rcss-labs/yumdrake/internal/manifest"
	"github.com/rcss-labs/yumdrake/internal/queue"
	"github.com/rcss-labs/yumdrake/internal/runner"
	"github.com/rcss-labs/yumdrake/internal/steps/pin"
	"github.com/rcss-labs/yumdrake/internal/steps/resolve"
	"github.com/rcss-labs/yumdrake/internal/workspace"
)

const defaultTimeout = 30 * time.Minute

// Source is what the step needs of GitHub; *github.Client satisfies it.
type Source interface {
	OpenArchive(ctx context.Context, repo, sha string) (io.ReadCloser, error)
}

// WorkspaceDeps is the run workspace as the runner uses it.
type WorkspaceDeps struct {
	// Client is the runner's own identity's S3 client.
	Client workspace.S3
	Bucket string
	Prefix string
	Limits workspace.Limits
	// PartSize is the multipart part size; 0 means the default. Tests lower it.
	PartSize int64
}

// Deps are what the executor needs from the outside.
type Deps struct {
	// GitHub returns the source for a repository owner, built from the stored
	// connection. Its errors are fixed messages that carry no credential.
	GitHub    func(ctx context.Context, owner string) (Source, error)
	Workspace WorkspaceDeps
	// DefaultTimeout bounds a leg whose step has no timeout; default 30m.
	DefaultTimeout time.Duration
}

// Result is the leg's result.
type Result struct {
	Files  int    `json:"files"`
	Bytes  int64  `json:"bytes"`
	Commit string `json:"commit"`
	// KeptOutputs is the workspace folder as it is stored: the step that reads
	// it later reads only that object (see package pin).
	KeptOutputs []pin.Output `json:"kept_outputs,omitempty"`
}

type executor struct{ d Deps }

// New returns the "git-checkout" executor.
func New(d Deps) runner.Executor {
	if d.DefaultTimeout <= 0 {
		d.DefaultTimeout = defaultTimeout
	}
	if d.Workspace.Limits.MaxUnpackedBytes <= 0 {
		d.Workspace.Limits.MaxUnpackedBytes = workspace.DefaultMaxUnpackedBytes
	}
	if d.Workspace.Limits.MaxEntries <= 0 {
		d.Workspace.Limits.MaxEntries = workspace.DefaultMaxEntries
	}
	return &executor{d: d}
}

func end(state, short, detail string) queue.Outcome {
	return queue.Outcome{State: state, FailureShort: short, FailureDetail: detail}
}

// Execute runs the step for one service.
func (x *executor) Execute(ctx context.Context, env runner.Env, task queue.Claimed) queue.Outcome {
	stepName := ""
	if task.Step != nil {
		stepName = task.Step.Name
	}
	var m manifest.Manifest
	if json.Unmarshal(task.Run.Manifest, &m) != nil {
		env.Log("error", "The run's manifest could not be read.")
		return end("failed", "the run's manifest could not be read", "")
	}
	var plan manifest.StepPlan
	found := false
	for _, service := range m.Services {
		if service.Name != task.Leg.Service {
			continue
		}
		for _, candidate := range service.Steps {
			if candidate.Name == stepName {
				plan, found = candidate, true
			}
		}
	}
	if !found {
		env.Log("error", "The run's plan has nothing for this step and service.")
		return end("failed", "the run's plan has no plan for this step and service", "")
	}
	if plan.Unreadable {
		env.Log("error", "The plan could not read what this step works on.")
		return end("failed", "the plan could not read what this step works on", "see the plan's failed checks")
	}
	if plan.Commit == "" || plan.Repo == "" || plan.To == "" {
		env.Log("error", "The plan did not pin a commit.")
		return end("failed", "the plan did not pin a commit", "run the plan again")
	}

	timeout := x.d.DefaultTimeout
	if task.Step != nil && task.Step.Timeout > 0 {
		timeout = task.Step.Timeout
	}
	ctx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()
	if env.CancelRequested(ctx) {
		env.Log("warn", "Cancelled before anything was changed.")
		return end("cancelled", "cancelled before anything was changed", "")
	}

	l := &leg{x: x, ctx: ctx, env: env, task: task, plan: plan}
	return l.checkout()
}

// leg is one execution of the step for one service.
type leg struct {
	x    *executor
	ctx  context.Context
	env  runner.Env
	task queue.Claimed
	plan manifest.StepPlan
}

func (l *leg) workspace() *workspace.Workspace {
	w := l.x.d.Workspace
	var options []workspace.Option
	if w.PartSize > 0 {
		options = append(options, workspace.WithPartSize(w.PartSize))
	}
	return workspace.New(w.Client, w.Bucket, w.Prefix, l.task.Run.ID, l.task.Leg.Service, w.Limits, options...)
}

func (l *leg) checkout() queue.Outcome {
	plan := l.plan
	owner, _, _ := strings.Cut(plan.Repo, "/")
	source, err := l.x.d.GitHub(l.ctx, owner)
	if err != nil {
		l.env.Log("error", "GitHub access for "+owner+" failed.")
		return end("failed", err.Error(), "add or fix the connection in Admin, GitHub")
	}
	body, err := source.OpenArchive(l.ctx, plan.Repo, plan.Commit)
	if err != nil {
		return l.downloadFailed(err)
	}
	defer func() { _ = body.Close() }()

	ws := l.workspace()
	var files int
	var total int64
	root := ""
	err = ws.WriteFolder(l.ctx, plan.To, func(folder *workspace.FolderWriter) error {
		return workspace.Unpack(body, l.x.d.Workspace.Limits, func(name string, size int64, r io.Reader) error {
			top, rest, nested := strings.Cut(name, "/")
			if !nested {
				return fmt.Errorf("%w: %q is not inside the archive's top folder", errLayout, name)
			}
			if root == "" {
				root = top
			} else if top != root {
				return fmt.Errorf("%w: %q is outside the archive's top folder %q", errLayout, name, root)
			}
			if err := folder.Add(rest, size, r); err != nil {
				return err
			}
			files++
			total += size
			return nil
		})
	})
	if err != nil {
		return l.keepFailed(err)
	}
	entry, err := ws.StatKind(l.ctx, plan.To, workspace.Folder)
	if err != nil {
		return l.keepFailed(err)
	}
	l.env.Log("ok", fmt.Sprintf("Checked out %s at %s (%s) into %s: %d files, %d bytes.", plan.Repo, plan.Ref, plan.Commit, plan.To, files, total))
	raw, _ := json.Marshal(Result{
		Files: files, Bytes: total, Commit: plan.Commit,
		KeptOutputs: []pin.Output{{Path: plan.To, Kind: string(workspace.Folder), ETag: entry.ETag, VersionID: entry.VersionID, Size: entry.Size}},
	})
	return queue.Outcome{State: "succeeded", Result: raw, Outputs: map[string]string{"commit": plan.Commit}}
}

// errLayout says the archive is not shaped like GitHub's: one top folder.
var errLayout = errors.New("unexpected archive layout")

func (l *leg) downloadFailed(err error) queue.Outcome {
	var limited *github.RateLimitError
	repo := l.plan.Repo
	switch {
	case errors.Is(err, github.ErrNotFound):
		return end("failed", fmt.Sprintf("commit %s of %s cannot be read: it is gone, or the GitHub connection lost access", l.plan.Commit, repo), "plan the run again")
	case errors.As(err, &limited):
		return end("failed", "GitHub rate limit reached; run the step again later", "")
	}
	l.env.Log("error", "The archive of "+repo+" could not be downloaded.")
	// The client's errors carry the method, path and status only.
	return end("failed", "could not download the archive of "+repo, err.Error())
}

// keepFailed explains why the files could not be kept in the workspace.
func (l *leg) keepFailed(err error) queue.Outcome {
	switch {
	case errors.Is(err, workspace.ErrUnsafeEntry), errors.Is(err, workspace.ErrTooLarge),
		errors.Is(err, workspace.ErrTooManyEntries), errors.Is(err, workspace.ErrCorruptArchive), errors.Is(err, errLayout):
		return end("failed", "checking out "+l.plan.Repo+" failed: "+err.Error(), "")
	}
	l.env.Log("error", "The workspace could not be used ("+resolve.ErrorCode(err)+").")
	return end("failed", "keeping "+l.plan.Repo+" in the workspace as "+l.plan.To+" failed", resolve.ErrorDetail("the workspace", err))
}
