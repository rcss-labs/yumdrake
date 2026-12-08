package rdsaction

import (
	"context"
	"errors"
	"fmt"
	"strconv"
	"strings"
	"time"

	"github.com/aws/aws-sdk-go-v2/aws"
	"github.com/aws/aws-sdk-go-v2/service/rds"
	rdstypes "github.com/aws/aws-sdk-go-v2/service/rds/types"

	"github.com/rcss-labs/yumdrake/internal/manifest"
	"github.com/rcss-labs/yumdrake/internal/queue"
	"github.com/rcss-labs/yumdrake/internal/steps/resolve"
)

// The snapshot path of the step (do: snapshot).
//
// Each database gets one snapshot, named by resolve.SnapshotName, so the name
// itself is how the leg finds out what happened to a create call: before every
// create, and again after an unanswered one, the name is looked up. A snapshot
// found with this run's tag and the pinned database as its source is this leg's
// own and is waited for, never made again; one found otherwise is somebody
// else's and fails the leg, and is never reused or overwritten. A create that
// answers "already exists" is settled by the same lookup.
//
// The calls go one database after another in identifier order, then one wait
// covers every snapshot. The wait polls the snapshots' own status rather than
// the databases' (so it is not converge: a failed or vanished snapshot is a
// snapshot problem, not a database one).

// snapshotRecord is what a lookup of a snapshot name found.
type snapshotRecord struct {
	status string
	source string
	tags   map[string]string
}

// snapshotName is the fixed name of the snapshot of db in this run.
func (l *leg) snapshotName(db manifest.PinnedDatabase) string {
	return resolve.SnapshotName(l.task.Run.ID, db.ID)
}

// isMine says whether a snapshot found by name is this leg's: made by this run
// from the pinned database.
func (l *leg) isMine(db manifest.PinnedDatabase, snap snapshotRecord) bool {
	return snap.source == db.ID && snap.tags[resolve.TagRun] == strconv.FormatInt(l.task.Run.ID, 10)
}

// lookupSnapshot describes the snapshot of db by its fixed name in the
// database's kind; found is false when there is none.
func (l *leg) lookupSnapshot(ctx context.Context, db manifest.PinnedDatabase) (snapshotRecord, bool, error) {
	name := aws.String(l.snapshotName(db))
	if db.Kind == manifest.DatabaseCluster {
		out, err := l.cl.RDS.DescribeDBClusterSnapshots(ctx, &rds.DescribeDBClusterSnapshotsInput{DBClusterSnapshotIdentifier: name})
		var missing *rdstypes.DBClusterSnapshotNotFoundFault
		switch {
		case errors.As(err, &missing), err == nil && len(out.DBClusterSnapshots) == 0:
			return snapshotRecord{}, false, nil
		case err != nil:
			return snapshotRecord{}, false, err
		}
		snap := out.DBClusterSnapshots[0]
		return snapshotRecord{aws.ToString(snap.Status), aws.ToString(snap.DBClusterIdentifier), tagMap(snap.TagList)}, true, nil
	}
	out, err := l.cl.RDS.DescribeDBSnapshots(ctx, &rds.DescribeDBSnapshotsInput{DBSnapshotIdentifier: name})
	var missing *rdstypes.DBSnapshotNotFoundFault
	switch {
	case errors.As(err, &missing), err == nil && len(out.DBSnapshots) == 0:
		return snapshotRecord{}, false, nil
	case err != nil:
		return snapshotRecord{}, false, err
	}
	snap := out.DBSnapshots[0]
	return snapshotRecord{aws.ToString(snap.Status), aws.ToString(snap.DBInstanceIdentifier), tagMap(snap.TagList)}, true, nil
}

func tagMap(list []rdstypes.Tag) map[string]string {
	tags := make(map[string]string, len(list))
	for _, tag := range list {
		tags[aws.ToString(tag.Key)] = aws.ToString(tag.Value)
	}
	return tags
}

// snapshotTags are written in the create call: they mark the snapshot as this
// run's and let a later version clean up.
func (l *leg) snapshotTags() []rdstypes.Tag {
	step := ""
	if l.task.Step != nil {
		step = l.task.Step.Name
	}
	return []rdstypes.Tag{
		{Key: aws.String(resolve.TagRun), Value: aws.String(strconv.FormatInt(l.task.Run.ID, 10))},
		{Key: aws.String(resolve.TagJob), Value: aws.String(l.task.Run.JobID)},
		{Key: aws.String(resolve.TagStep), Value: aws.String(step)},
		{Key: aws.String(resolve.TagService), Value: aws.String(l.task.Leg.Service)},
	}
}

// takenFailure is the outcome of a name held by a snapshot this run did not make.
func (l *leg) takenFailure(name string) *queue.Outcome {
	short := fmt.Sprintf("snapshot name %s is taken by a snapshot this run did not make", name)
	l.env.Log("error", short+"; it is not reused or overwritten.")
	return l.stopped("failed", short, "")
}

// snapshot takes the snapshots of the pinned databases and waits for them. The
// pinned set was checked against the live one by the caller, so l.dbs is it.
func (l *leg) snapshot(_ []manifest.PinnedDatabase) queue.Outcome {
	if !l.changed && len(l.ops) == 0 && l.env.CancelRequested(l.ctx) {
		l.env.Log("warn", "Cancelled before anything was changed.")
		return l.end("cancelled", "cancelled before the databases were changed", "")
	}
	for _, db := range l.dbs {
		if out := l.makeSnapshot(db); out != nil {
			return *out
		}
	}
	return l.waitForSnapshots()
}

// makeSnapshot sees to the one snapshot of db: found by its name when this
// leg made it already, otherwise created once.
func (l *leg) makeSnapshot(db manifest.PinnedDatabase) *queue.Outcome {
	t := l.targetOf(db)
	name := l.snapshotName(db)
	var (
		last    = verdictCall
		taken   bool
		readErr error
		// busy is the database's state when it is not one RDS takes a snapshot in
		// (or the leg's time is up); "" when the create may be called.
		busy string
	)
	// verdict looks the name up: absent means the create may be called, this
	// run's means it is made, anything else is a name taken (never reused).
	verdict := func() (verdict, error) {
		var snap snapshotRecord
		var found bool
		err := resolve.Retry(l.ctx, 4, time.Second, func(ctx context.Context) error {
			var err error
			snap, found, err = l.lookupSnapshot(ctx, db)
			return err
		})
		readErr, busy = err, ""
		switch {
		case err != nil:
			last = verdictUnclear
		case !found:
			last = verdictCall
			state, stateErr := l.stateNow(db)
			switch {
			case stateErr != nil:
				readErr, last = stateErr, verdictUnclear
				err = stateErr
			case state != "available" || l.timedOut():
				// Waiting never calls: the create comes when the database is available.
				busy, last = state, verdictUnclear
			}
		case l.isMine(db, snap):
			last = verdictInPlace
		default:
			taken, last = true, verdictUnclear
		}
		return last, err
	}
	call := func(ctx context.Context) (any, error) {
		err := l.createSnapshot(ctx, db, name)
		var existsDB *rdstypes.DBSnapshotAlreadyExistsFault
		var existsCluster *rdstypes.DBClusterSnapshotAlreadyExistsFault
		if errors.As(err, &existsDB) || errors.As(err, &existsCluster) {
			// The name was made between the lookup and the create: whose is it?
			snap, found, lookupErr := l.lookupSnapshot(ctx, db)
			switch {
			case lookupErr != nil:
				return nil, lookupErr
			case found && l.isMine(db, snap):
				return map[string]string{"snapshot": name}, nil
			}
			taken = true
		}
		return map[string]string{"snapshot": name}, err
	}
	intent := map[string]string{"database": db.ID, "kind": db.Kind, "snapshot": name}

	for {
		out := l.ensure(t, intent, true, verdict, call)
		if busy == "" || out != nil || taken || l.settled[t.key] {
			return l.snapshotOutcome(t, db, out, taken, readErr, last)
		}
		if out := l.waitForDatabase(t, db, busy); out != nil {
			return out
		}
	}
}

// timedOut says whether the leg's time is up, counted from its start.
func (l *leg) timedOut() bool { return l.x.d.Clock.Now().Sub(l.started) > l.timeout }

// waitForDatabase is one pause of the wait for a busy database: it fails the
// leg when the state can never become right or the time is up, and sleeps
// otherwise. A nil outcome means look again.
func (l *leg) waitForDatabase(t target, db manifest.PinnedDatabase, state string) *queue.Outcome {
	if state == "" {
		short := db.ID + " no longer exists"
		l.env.Log("error", short)
		return l.stopped("failed", short, "")
	}
	if state == "deleting" {
		short := db.ID + " is deleting"
		l.env.Log("error", short)
		return l.stopped("failed", short, "")
	}
	if short := resolve.DatabaseUnusable("snapshot", manifest.PinnedDatabase{ID: db.ID, Kind: db.Kind, State: state}); short != "" {
		l.env.Log("error", short)
		return l.stopped("failed", short, "")
	}
	if l.timedOut() {
		short := fmt.Sprintf("%s is still %s after %s", db.ID, state, l.timeout)
		if _, called := l.recorded[t.key]; !called {
			short += "; nothing was called for it"
		}
		l.env.Log("error", short)
		return l.stopped("failed", short, "")
	}
	if note := db.ID + " is " + state; !l.loggedWait[note] {
		l.loggedWait[note] = true
		l.env.Log("info", note+"; waiting for it, nothing is called meanwhile.")
	}
	l.noteCancel()
	if err := l.x.d.Clock.Sleep(l.ctx, l.x.d.PollEvery); err != nil {
		return l.stopped("unknown", "stopped while waiting for "+db.ID, "")
	}
	return nil
}

// snapshotOutcome settles what one pass of ensure left: a taken name or a failed
// read ends the leg, a snapshot found by its name is this leg's own.
func (l *leg) snapshotOutcome(t target, db manifest.PinnedDatabase, out *queue.Outcome, taken bool, readErr error, last verdict) *queue.Outcome {
	name := l.snapshotName(db)
	switch {
	case taken:
		return l.takenFailure(name)
	case out != nil && readErr != nil:
		// ensure words a failed read as one of the database's state; this one was of the snapshot.
		out.FailureShort = "could not read the snapshot " + name + ": " + codeOf(readErr)
		out.FailureDetail = resolve.ErrorDetail("rds:DescribeDBSnapshots", readErr)
		return out
	case out != nil:
		return out
	case !l.settled[t.key] && last == verdictInPlace:
		// Found by its name before any call of this attempt: this leg's own.
		l.settled[t.key], l.made[t.key] = true, true
		l.env.Log("info", "The snapshot "+name+" of "+db.ID+" was made already; it is not made again.")
	}
	return nil
}

// createSnapshot makes the create call of the database's kind, with the run's tags.
func (l *leg) createSnapshot(ctx context.Context, db manifest.PinnedDatabase, name string) error {
	var err error
	if db.Kind == manifest.DatabaseCluster {
		_, err = l.cl.RDS.CreateDBClusterSnapshot(ctx, &rds.CreateDBClusterSnapshotInput{
			DBClusterIdentifier: aws.String(db.ID), DBClusterSnapshotIdentifier: aws.String(name), Tags: l.snapshotTags(),
		})
		return err
	}
	_, err = l.cl.RDS.CreateDBSnapshot(ctx, &rds.CreateDBSnapshotInput{
		DBInstanceIdentifier: aws.String(db.ID), DBSnapshotIdentifier: aws.String(name), Tags: l.snapshotTags(),
	})
	return err
}

// snapshotStatuses reads the status of every snapshot, keyed by dbKey; a
// snapshot that does not exist has "".
func (l *leg) snapshotStatuses() (map[string]string, error) {
	statuses := make(map[string]string, len(l.dbs))
	for _, db := range l.dbs {
		callCtx, cancel := l.callContext()
		snap, _, err := l.lookupSnapshot(callCtx, db)
		cancel()
		if err != nil {
			return nil, err
		}
		statuses[dbKey(db)] = snap.status
	}
	return statuses, nil
}

// waitForSnapshots waits until every snapshot is available. A snapshot that
// failed or is gone fails the leg; so does the timeout, counted from the leg's
// start, though the snapshot itself goes on in AWS. Only a leg that succeeds
// gives the snapshot names as its output.
func (l *leg) waitForSnapshots() queue.Outcome {
	clock := l.x.d.Clock
	failing := false
	var failingSince time.Time
	for {
		if l.ctx.Err() != nil {
			return l.interrupted()
		}
		l.noteCancel()
		statuses, err := l.snapshotStatuses()
		switch {
		case err != nil && l.ctx.Err() != nil:
			return l.interrupted()
		case err != nil:
			if !failing {
				failing, failingSince = true, clock.Now()
				l.env.Log("warn", fmt.Sprintf("The snapshots could not be read (%s); trying again.", codeOf(err)))
			}
			if clock.Now().Sub(failingSince) >= readFailureLimit {
				l.env.Log("error", "The snapshots could not be read for "+readFailureLimit.String()+"; the outcome is not known.")
				return l.end("unknown", "could not read the snapshots for "+readFailureLimit.String(), resolve.ErrorDetail("rds:DescribeDBSnapshots", err))
			}
		default:
			failing = false
			out, done := l.judgeSnapshots(statuses)
			if out != nil {
				return *out
			}
			if done {
				return l.snapshotsDone()
			}
		}
		if err := clock.Sleep(l.ctx, l.x.d.PollEvery); err != nil {
			return l.interrupted()
		}
	}
}

// judgeSnapshots looks at the statuses once: an outcome when the leg ends
// (a bad snapshot, the timeout), done when every snapshot is available, both
// zero to go on waiting.
func (l *leg) judgeSnapshots(statuses map[string]string) (out *queue.Outcome, done bool) {
	var creating []string
	for _, db := range l.dbs {
		name := l.snapshotName(db)
		switch status := statuses[dbKey(db)]; status {
		case "available":
		case "":
			l.env.Log("error", "snapshot "+name+" is gone.")
			return l.stopped("failed", "snapshot "+name+" disappeared", ""), false
		case "failed", "deleting", "deleted":
			l.env.Log("error", "snapshot "+name+" is "+status+".")
			return l.stopped("failed", "snapshot "+name+" is "+status, ""), false
		default:
			creating = append(creating, name)
			if note := name + " is " + status; !l.loggedWait[note] {
				l.loggedWait[note] = true
				l.env.Log("info", "snapshot "+note+"; waiting for it.")
			}
		}
	}
	if len(creating) == 0 {
		return nil, true
	}
	if l.x.d.Clock.Now().Sub(l.started) > l.timeout {
		short := fmt.Sprintf("snapshot %s is still creating after %s", creating[0], l.timeout)
		var detail string
		if len(creating) > 1 {
			detail = "still creating: " + strings.Join(creating, ", ")
		}
		l.env.Log("error", short+".")
		l.env.Log("warn", "The snapshot goes on in AWS; Yumdrake does not delete it.")
		return l.stopped("failed", short, detail), false
	}
	return nil, false
}

// snapshotsDone ends a leg whose snapshots are all available.
func (l *leg) snapshotsDone() queue.Outcome {
	names := make([]string, len(l.dbs))
	for i, db := range l.dbs {
		names[i] = l.snapshotName(db)
	}
	l.env.Log("ok", fmt.Sprintf("%d snapshots: all available.", len(l.dbs)))
	out := l.finish("succeeded", "", "", Result{Databases: len(l.dbs)})
	out.Outputs = map[string]string{"snapshot": strings.Join(names, ",")}
	return out
}
