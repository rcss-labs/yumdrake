package runcode

import (
	"errors"
	"strconv"

	"github.com/rcss-labs/yumdrake/internal/queue"
	"github.com/rcss-labs/yumdrake/internal/steps/resolve"
	"github.com/rcss-labs/yumdrake/internal/workspace"
)

// keptKinds are the two entries a kept path may be stored as. The task puts
// one of them and never removes the other, so an entry an earlier step left
// can be what a later reader finds first.
var keptKinds = [...]workspace.Kind{workspace.File, workspace.Folder}

// keepMark says which objects of one kept path existed, by identity, before a
// task started: the entry's ETag, time of writing and version. "" means the
// entry was not there.
type keepMark struct {
	File   string `json:"file,omitempty"`
	Folder string `json:"folder,omitempty"`
}

func (m keepMark) of(kind workspace.Kind) string {
	if kind == workspace.Folder {
		return m.Folder
	}
	return m.File
}

// identity is what tells one write of an entry from another. The time is part
// of it because a build that writes the same bytes again leaves the same ETag.
func identity(e workspace.Entry) string {
	return e.ETag + "|" + strconv.FormatInt(e.LastModified.UnixNano(), 10) + "|" + e.VersionID
}

// markOf reads the identity of one kind of entry, "" when it is not there.
func (l *leg) markOf(keep string, kind workspace.Kind) (string, error) {
	entry, err := l.ws.StatKind(l.ctx, keep, kind)
	var missing *workspace.ErrNotWritten
	if errors.As(err, &missing) {
		return "", nil
	}
	if err != nil {
		return "", err
	}
	return identity(entry), nil
}

// markKeeps records, before a task starts, what each kept path holds now. It
// goes into the checkpoint, so a takeover still knows what the task changed.
func (l *leg) markKeeps() *queue.Outcome {
	marks := make(map[string]keepMark, len(l.plan.Keep))
	for _, keep := range l.plan.Keep {
		var mark keepMark
		for _, kind := range keptKinds {
			id, err := l.markOf(keep, kind)
			if err != nil {
				l.env.Log("error", "The workspace could not be read ("+codeOf(err)+").")
				out := end("unknown", "could not read "+keep+" in the workspace", resolve.ErrorDetail("the workspace", err))
				return &out
			}
			if kind == workspace.Folder {
				mark.Folder = id
			} else {
				mark.File = id
			}
		}
		marks[keep] = mark
	}
	l.st.Marks = marks
	return nil
}

// settleKept decides, for every kept path, which kind the task wrote (the one
// whose identity is not what it was before the task started) and deletes the
// other kind, so that the path holds one entry and readers see the new one.
// An entry the task did not write is a missing output, however old it is.
func (l *leg) settleKept() *queue.Outcome {
	for _, keep := range l.plan.Keep {
		before := l.st.Marks[keep] // none recorded: anything present counts as written
		var written []workspace.Kind
		var present []workspace.Kind
		for _, kind := range keptKinds {
			now, err := l.markOf(keep, kind)
			if err != nil {
				l.env.Log("error", "The workspace could not be read ("+codeOf(err)+").")
				out := end("unknown", "could not check that "+keep+" is in the workspace", resolve.ErrorDetail("the workspace", err))
				return &out
			}
			if now != "" {
				present = append(present, kind)
				if now != before.of(kind) {
					written = append(written, kind)
				}
			}
		}
		switch len(written) {
		case 0:
			l.env.Log("error", "The code finished, but it did not write "+keep+".")
			out := end("failed", "the code finished but did not produce "+keep, "")
			return &out
		case 2:
			l.env.Log("error", "The code finished, but "+keep+" was written as both a file and a folder.")
			out := end("failed", "the code finished but "+keep+" was written as both a file and a folder", "")
			return &out
		}
		if len(present) == 2 {
			if err := l.dropOtherKind(keep, written[0]); err != nil {
				return err
			}
		}
	}
	return nil
}

// dropOtherKind deletes the entry of the kind that is not kept.
func (l *leg) dropOtherKind(keep string, kept workspace.Kind) *queue.Outcome {
	other := workspace.File
	if kept == workspace.File {
		other = workspace.Folder
	}
	if err := l.ws.RemoveKind(l.ctx, keep, other); err != nil {
		l.env.Log("error", "The workspace could not be changed ("+codeOf(err)+").")
		out := end("unknown", "could not remove the stale "+string(other)+" entry of "+keep, resolve.ErrorDetail("the workspace", err))
		return &out
	}
	return nil
}
