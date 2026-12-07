package rdsaction

import (
	"github.com/rcss-labs/yumdrake/internal/manifest"
	"github.com/rcss-labs/yumdrake/internal/queue"
)

// snapshot is a stub: a follow-up task builds the do: snapshot path here, over
// the helpers of rdsaction.go (once, ensure, persist, refused, converge,
// finish, opKey, targetOf, PollEvery and Clock through l.x.d). A leg that
// succeeds with outputs sets them on the outcome finish returns
// (out.Outputs = ...), as lambda-deploy does.
func (l *leg) snapshot(live []manifest.PinnedDatabase) queue.Outcome {
	l.env.Log("error", "Snapshots are not built yet.")
	return l.end("failed", "snapshot is not built yet", "")
}
