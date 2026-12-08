// Package rdsaction is the "rds-action" step: stop, start or reboot the RDS
// databases (standalone DB instances and DB clusters) that the service's rds
// tags select, or take a snapshot of them (snapshot.go).
//
// The plan pinned the databases by kind and identifier. The executor acts only
// on that set: when a fresh listing by the same tags differs, the leg fails
// ("changed since planning") and calls nothing. A member instance of a cluster
// is never called; the cluster is. Every change goes through Env.Do, one
// recorded operation per database, under a name that is not "update-service" or
// "put-config", so a run of these steps is not offered a Restore.
//
// Never twice: after a crash the executor finds out what happened by asking
// AWS. A stop or start is made again only when the database's live state still
// lacks it, and a reboot, which leaves no state to look for, is never made
// twice (the leg waits instead). A change that may have been applied never ends
// a leg "failed" while its operation is intended (its locks would be released).
//
// Waiting never calls: a database in a state where RDS would refuse the call
// (backing-up, modifying, ...) gets no call until its state allows one, inside
// the leg's timeout, which counts from the leg's start across restarts and
// takeovers.
//
// Log lines and outcomes name AWS failures by error code and request id; AWS
// error messages are not copied.
//
// IAM actions called: rds:DescribeDBInstances, rds:DescribeDBClusters,
// rds:StopDBInstance, rds:StartDBInstance, rds:RebootDBInstance,
// rds:StopDBCluster and rds:StartDBCluster (and the snapshot actions).
package rdsaction

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"slices"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/aws/aws-sdk-go-v2/aws"
	"github.com/aws/aws-sdk-go-v2/aws/retry"
	awshttp "github.com/aws/aws-sdk-go-v2/aws/transport/http"
	"github.com/aws/aws-sdk-go-v2/service/rds"
	rdstypes "github.com/aws/aws-sdk-go-v2/service/rds/types"
	"github.com/aws/smithy-go"

	"github.com/rcss-labs/yumdrake/internal/awsx"
	"github.com/rcss-labs/yumdrake/internal/manifest"
	"github.com/rcss-labs/yumdrake/internal/queue"
	"github.com/rcss-labs/yumdrake/internal/runner"
	"github.com/rcss-labs/yumdrake/internal/spec"
	"github.com/rcss-labs/yumdrake/internal/steps/resolve"
	"github.com/rcss-labs/yumdrake/internal/store"
)

// Operation names. None of them is "update-service" or "put-config".
const (
	opStop     = "stop-db"
	opStart    = "start-db"
	opReboot   = "reboot-db"
	opSnapshot = "create-snapshot"
)

const (
	sessionPrefix = "yumdrake-runner-run-"
	// rebootMinimumWait is how long a reboot must have been under way before an
	// available instance counts as rebooted: the status lags behind the call.
	rebootMinimumWait = 30 * time.Second
	// readFailureLimit is how long reads may fail in a row before the outcome is unknown.
	readFailureLimit = 2 * time.Minute
)

// DefaultTimeout is how long a leg of do may take when the step sets no
// timeout: 30 minutes for stop, start and reboot, an hour for snapshot.
func DefaultTimeout(do string) time.Duration {
	if do == "snapshot" {
		return time.Hour
	}
	return 30 * time.Minute
}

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
	case <-ctx.Done():
		return ctx.Err()
	case <-timer.C:
		return nil
	}
}

// Deps are what the executor needs from the outside.
type Deps struct {
	// AWS returns an SDK configuration with the deployment credentials of an
	// account. session names the assumed role session.
	AWS func(ctx context.Context, accountID, region, session string) (aws.Config, error)
	// Clients builds the AWS clients; nil means NewClients(cfg, Options).
	Clients   func(cfg aws.Config) Clients
	Options   awsx.Options
	PollEvery time.Duration // default 5s
	Clock     Clock         // nil means real time
}

// Result is the leg's result.
type Result struct {
	Databases int `json:"databases"`
}

type executor struct{ d Deps }

// New returns the "rds-action" executor.
func New(d Deps) runner.Executor {
	if d.Clients == nil {
		options := d.Options
		d.Clients = func(cfg aws.Config) Clients { return NewClients(cfg, options) }
	}
	if d.PollEvery <= 0 {
		d.PollEvery = 5 * time.Second
	}
	if d.Clock == nil {
		d.Clock = realClock{}
	}
	return &executor{d: d}
}

// leg is one execution of the step for one service.
type leg struct {
	x       *executor
	ctx     context.Context
	env     runner.Env
	task    queue.Claimed
	plan    manifest.StepPlan
	do      string
	cl      Clients
	ops     []store.Op
	timeout time.Duration
	// dbs are the pinned databases in identifier order (then kind).
	dbs []manifest.PinnedDatabase
	// pending are the operation keys (see baseKey) an earlier attempt left
	// intended and this attempt has not yet reconciled against AWS.
	pending map[string]bool
	// settled are the keys whose change was made, or found in place, and is
	// never made again by this attempt.
	settled map[string]bool
	// made are the keys of the databases this step changed (this attempt or an
	// earlier one): what a failure's short reason counts.
	made map[string]bool
	// recorded is when a key's operation was first recorded.
	recorded     map[string]time.Time
	loggedWait   map[string]bool
	cancelLogged bool
	// started is when the leg began, from the queue's record when there is one;
	// timeout counts from it for the throttle backoff and the wait alike.
	started time.Time
	// changed is set once a change of this attempt went through.
	changed bool
}

// throttleMarker starts the text of an operation recorded as failed because
// AWS throttled the call, so a later attempt can tell it from a refusal.
const throttleMarker = "yumdrake-throttled: "

// throttledBefore says whether an operation was recorded failed by a throttle.
func throttledBefore(op store.Op) bool {
	var recorded struct {
		Error string `json:"error"`
	}
	return json.Unmarshal(op.Result, &recorded) == nil && strings.HasPrefix(recorded.Error, throttleMarker)
}

// opName is the recorded operation of a do.
func opName(do string) string {
	switch do {
	case "stop":
		return opStop
	case "start":
		return opStart
	case "reboot":
		return opReboot
	}
	return opSnapshot
}

// opKey is the key of the operation for one database: the name, the leg, the
// kind and the identifier, so pending is tracked per database.
func (l *leg) opKey(db manifest.PinnedDatabase) string {
	return fmt.Sprintf("%s:%d:%s:%s", opName(l.do), l.task.Leg.ID, db.Kind, db.ID)
}

// baseKey strips the suffix a retry or a throttle backoff adds to a key.
func baseKey(key string) string {
	cut := len(key)
	for _, marker := range []string{":retry-", ":throttle-"} {
		if i := strings.Index(key, marker); i >= 0 && i < cut {
			cut = i
		}
	}
	return key[:cut]
}

func dbKey(db manifest.PinnedDatabase) string { return db.Kind + "/" + db.ID }

// Execute runs the step for one service.
func (x *executor) Execute(ctx context.Context, env runner.Env, task queue.Claimed) queue.Outcome {
	l := &leg{
		x: x, ctx: ctx, env: env, task: task, started: x.d.Clock.Now(),
		pending: map[string]bool{}, settled: map[string]bool{}, made: map[string]bool{},
		recorded: map[string]time.Time{}, loggedWait: map[string]bool{},
	}
	if !l.readPlan() || l.plan.Unreadable || l.plan.Region == "" || len(l.plan.Databases) == 0 {
		env.Log("error", "The run's plan has no usable entry for this step.")
		return l.end("failed", "the run's plan has no usable entry for this step", "")
	}
	l.do = l.plan.Do
	if !slices.Contains([]string{"stop", "start", "reboot", "snapshot"}, l.do) {
		env.Log("error", "The step's plan names no action this runner knows.")
		return l.end("failed", "the step's plan names no action this runner knows", "")
	}
	l.dbs = slices.Clone(l.plan.Databases)
	sortDatabases(l.dbs)
	l.timeout = DefaultTimeout(l.do)
	if task.Step != nil && task.Step.Timeout > 0 {
		l.timeout = task.Step.Timeout
	}

	ops, err := env.Ops(ctx)
	if err != nil {
		env.Log("error", "The leg's earlier operations could not be read.")
		return l.end("unknown", "could not read the leg's earlier operations", resolve.ErrorDetail("reading operations", err))
	}
	l.ops = ops
	l.learnFromOps()
	if len(ops) == 0 && env.CancelRequested(ctx) {
		env.Log("warn", "Cancelled before anything was changed.")
		return l.end("cancelled", "cancelled before the databases were changed", "")
	}

	cfg, err := x.d.AWS(ctx, task.Run.AWSAccount, l.plan.Region, sessionPrefix+strconv.FormatInt(task.Run.ID, 10))
	if err != nil {
		env.Log("error", fmt.Sprintf("Could not get credentials for account %s.", task.Run.AWSAccount))
		return l.end("failed", "could not get credentials for account "+task.Run.AWSAccount, resolve.ErrorDetail("sign-in", err))
	}
	l.cl = x.d.Clients(cfg)

	// The databases the tags select now must be the databases the plan pinned.
	live, err := l.find()
	if err != nil {
		return *l.readFailed("listing of the databases", "rds:DescribeDBInstances", err)
	}
	if got, want := keysOf(live), keysOf(l.dbs); !slices.Equal(got, want) {
		short := fmt.Sprintf("the databases changed since planning: %d found, %d planned", len(got), len(want))
		env.Log("error", short+"; nothing was changed.")
		return l.end("failed", short, "nothing was changed")
	}
	// States no call can fix are refused before any call, as the plan did.
	for _, db := range live {
		if why := resolve.DatabaseUnusable(l.do, db); why != "" {
			env.Log("error", why)
			return l.end("failed", why, "")
		}
		if l.do == "reboot" && db.Kind == manifest.DatabaseCluster {
			short := db.ID + " is a cluster: reboot works on instances only in this version"
			env.Log("error", short)
			return l.end("failed", short, "")
		}
	}
	if l.do == "snapshot" {
		return l.snapshot(live)
	}
	initial := make(map[string]string, len(live))
	for _, db := range live {
		initial[dbKey(db)] = db.State
	}
	return l.converge(l.behaviour(), initial)
}

// readPlan loads this step's entry of the run's manifest.
func (l *leg) readPlan() bool {
	if l.task.Step == nil {
		return false
	}
	plan, ok := manifest.StepPlanOf(l.task.Run.Manifest, l.task.Leg.Service, l.task.Step.Name)
	l.plan = plan
	return ok
}

func sortDatabases(dbs []manifest.PinnedDatabase) {
	sort.Slice(dbs, func(i, j int) bool {
		if dbs[i].ID != dbs[j].ID {
			return dbs[i].ID < dbs[j].ID
		}
		return dbs[i].Kind < dbs[j].Kind
	})
}

// keysOf is the identity of a set of databases: sorted "kind/identifier".
func keysOf(dbs []manifest.PinnedDatabase) []string {
	keys := make([]string, len(dbs))
	for i, db := range dbs {
		keys[i] = dbKey(db)
	}
	sort.Strings(keys)
	return keys
}

// learnFromOps reads what earlier attempts recorded: which operations are
// still intended, which databases they changed, when each began, and from that
// the leg's start. The leg's own start (the queue's record, kept across
// takeovers) and its first recorded operation both bound the start from above,
// so a restarted attempt does not get a fresh timeout.
func (l *leg) learnFromOps() {
	if at := l.task.Leg.StartedAt; at != nil && at.Before(l.started) {
		l.started = *at
	}
	for _, op := range l.ops {
		if !op.At.IsZero() && op.At.Before(l.started) {
			l.started = op.At
		}
		key := baseKey(op.Key)
		if at, seen := l.recorded[key]; !seen || (!op.At.IsZero() && (at.IsZero() || op.At.Before(at))) {
			l.recorded[key] = op.At
		}
		switch op.State {
		case "intended":
			l.pending[key] = true
		case "done":
			l.made[key] = true
			l.settled[key] = true
		}
	}
}

// callContext bounds one AWS call, so a stalled connection cannot hold the leg.
func (l *leg) callContext() (context.Context, context.CancelFunc) {
	return context.WithTimeout(l.ctx, resolve.CallTimeout)
}

// find lists the databases the plan's tags select now.
func (l *leg) find() (found []manifest.PinnedDatabase, err error) {
	// A throttled read is asked again; it says nothing about the databases.
	err = resolve.Retry(l.ctx, 4, time.Second, func(ctx context.Context) error {
		var result resolve.FoundDatabases
		result, err = resolve.FindDatabases(ctx, l.cl.RDS, spec.TagSelector{Region: l.plan.Region, Tags: l.plan.Tags})
		found = result.Databases
		return err
	})
	return found, err
}

// stateOf reads one database's status; "" when it no longer exists.
func (l *leg) stateOf(db manifest.PinnedDatabase) (string, error) {
	callCtx, cancel := l.callContext()
	defer cancel()
	if db.Kind == manifest.DatabaseCluster {
		out, err := l.cl.RDS.DescribeDBClusters(callCtx, &rds.DescribeDBClustersInput{DBClusterIdentifier: aws.String(db.ID)})
		var missing *rdstypes.DBClusterNotFoundFault
		switch {
		case errors.As(err, &missing):
			return "", nil
		case err != nil:
			return "", err
		case len(out.DBClusters) == 0:
			return "", nil
		}
		return aws.ToString(out.DBClusters[0].Status), nil
	}
	out, err := l.cl.RDS.DescribeDBInstances(callCtx, &rds.DescribeDBInstancesInput{DBInstanceIdentifier: aws.String(db.ID)})
	var missing *rdstypes.DBInstanceNotFoundFault
	switch {
	case errors.As(err, &missing):
		return "", nil
	case err != nil:
		return "", err
	case len(out.DBInstances) == 0:
		return "", nil
	}
	return aws.ToString(out.DBInstances[0].DBInstanceStatus), nil
}

// stateNow is stateOf for the reads that decide whether a change is still to be
// made; a throttled one is asked again.
func (l *leg) stateNow(db manifest.PinnedDatabase) (state string, err error) {
	err = resolve.Retry(l.ctx, 4, time.Second, func(context.Context) error {
		state, err = l.stateOf(db)
		return err
	})
	return state, err
}

// states reads the pinned databases one by one, keyed by dbKey; a database that
// is gone has "".
func (l *leg) states() (map[string]string, error) {
	states := make(map[string]string, len(l.dbs))
	for _, db := range l.dbs {
		state, err := l.stateOf(db)
		if err != nil {
			return nil, err
		}
		states[dbKey(db)] = state
	}
	return states, nil
}

// --- what each do means ---------------------------------------------------------------

// behaviour is what separates one do from another in the wait loop (converge).
// Every function gets the state RDS reports for the database. States are not
// all handled by the table in the spec; this is the rule, in one place:
//   - call: the one state in which RDS accepts the call (available for stop
//     and reboot, stopped for start).
//   - done: the wanted end state.
//   - every other state is waited for without any call: the ones that pass by
//     themselves (backing-up, modifying, maintenance, rebooting, starting,
//     stopping, ...) and the opposite end state while another party is
//     changing the database (stopping for start, starting for stop).
type behaviour struct {
	// call says whether the state allows the call this do makes.
	call func(state string) bool
	// done says whether db is at the wanted end.
	done func(l *leg, db manifest.PinnedDatabase, state string) bool
	// inEffect says whether the state shows that an operation an earlier attempt
	// left intended took effect. Nil for a do that cannot tell (reboot).
	inEffect func(state string) bool
	// leftAlone says whether a database in this state needs nothing from the
	// step; when every one does and nothing was recorded, the leg says so.
	leftAlone func(state string) bool
	// nothingToDo is that line.
	nothingToDo string
	// repeatable says whether the call is safe to ask for again after a
	// throttle or an interrupted attempt that left the state unchanged.
	repeatable bool
	// make performs the one recorded change of db; a non-nil outcome ends the leg.
	make func(l *leg, db manifest.PinnedDatabase) *queue.Outcome
	// read returns the state of every pinned database, keyed by dbKey; nil means
	// l.states.
	read func(l *leg) (map[string]string, error)
}

func (l *leg) behaviour() behaviour {
	switch l.do {
	case "stop":
		return behaviour{
			call:        func(state string) bool { return state == "available" },
			done:        func(_ *leg, _ manifest.PinnedDatabase, state string) bool { return state == "stopped" },
			inEffect:    func(state string) bool { return state == "stopping" || state == "stopped" },
			leftAlone:   func(state string) bool { return state == "stopped" || state == "stopping" },
			nothingToDo: "Every database is already stopped or stopping; nothing was changed.",
			repeatable:  true,
			make:        (*leg).makeChange,
		}
	case "start":
		return behaviour{
			call:        func(state string) bool { return state == "stopped" },
			done:        func(_ *leg, _ manifest.PinnedDatabase, state string) bool { return state == "available" },
			inEffect:    func(state string) bool { return state == "starting" || state == "available" },
			leftAlone:   func(state string) bool { return state == "available" || state == "starting" },
			nothingToDo: "Every database is already running; nothing was changed.",
			repeatable:  true,
			make:        (*leg).makeChange,
		}
	}
	// reboot: a reboot leaves no state to look for, so it is done when the
	// instance has been available for the minimum wait after its reboot.
	return behaviour{
		call: func(state string) bool { return state == "available" },
		done: func(l *leg, db manifest.PinnedDatabase, state string) bool {
			key := l.opKey(db)
			return l.settled[key] && state == "available" && l.x.d.Clock.Now().Sub(l.rebootedAt(key)) >= rebootMinimumWait
		},
		make: (*leg).makeChange,
	}
}

// rebootedAt is when a reboot was first recorded for the key: this attempt's
// or an earlier one's. A record without a time counts from the leg's start.
func (l *leg) rebootedAt(key string) time.Time {
	if at := l.recorded[key]; !at.IsZero() {
		return at
	}
	return l.started
}

// pastVerb is the do as the short reason of a part-way failure says it.
func pastVerb(do string) string {
	return map[string]string{"stop": "stopped", "start": "started", "reboot": "rebooted", "snapshot": "snapshotted"}[do]
}

// gerund is the do as a label says it.
func gerund(do string) string {
	return map[string]string{"stop": "stopping", "start": "starting", "reboot": "rebooting", "snapshot": "snapshot"}[do]
}

// target is one database's recorded operation.
type target struct {
	db    manifest.PinnedDatabase
	name  string // the operation name
	key   string
	api   string // "rds:StopDBInstance", for the log and the short reason
	label string // "stopping of orders-1"
}

func (l *leg) targetOf(db manifest.PinnedDatabase) target {
	verb := map[string]string{"stop": "Stop", "start": "Start", "reboot": "Reboot", "snapshot": "CreateSnapshot"}[l.do]
	kind := "DBInstance"
	if db.Kind == manifest.DatabaseCluster {
		kind = "DBCluster"
	}
	api := "rds:" + verb + kind
	if l.do == "snapshot" {
		api = "rds:CreateDB" + map[string]string{manifest.DatabaseInstance: "Snapshot", manifest.DatabaseCluster: "ClusterSnapshot"}[db.Kind]
	}
	return target{db: db, name: opName(l.do), key: l.opKey(db), api: api, label: gerund(l.do) + " of " + db.ID}
}

// makeChange stops, starts or reboots one database.
func (l *leg) makeChange(db manifest.PinnedDatabase) *queue.Outcome {
	t := l.targetOf(db)
	b := l.behaviour()
	verdict := func() (verdict, error) {
		if l.do == "reboot" && l.pending[t.key] {
			return verdictInPlace, nil // never repeated: only waited for
		}
		state, err := l.stateNow(db)
		switch {
		case err != nil:
			return verdictUnclear, err
		case b.call(state):
			return verdictCall, nil
		case b.inEffect != nil && b.inEffect(state):
			return verdictInPlace, nil
		}
		return verdictUnclear, nil
	}
	call := func(ctx context.Context) (any, error) {
		id := aws.String(db.ID)
		var err error
		switch {
		case l.do == "stop" && db.Kind == manifest.DatabaseCluster:
			_, err = l.cl.RDS.StopDBCluster(ctx, &rds.StopDBClusterInput{DBClusterIdentifier: id})
		case l.do == "stop":
			_, err = l.cl.RDS.StopDBInstance(ctx, &rds.StopDBInstanceInput{DBInstanceIdentifier: id})
		case l.do == "start" && db.Kind == manifest.DatabaseCluster:
			_, err = l.cl.RDS.StartDBCluster(ctx, &rds.StartDBClusterInput{DBClusterIdentifier: id})
		case l.do == "start":
			_, err = l.cl.RDS.StartDBInstance(ctx, &rds.StartDBInstanceInput{DBInstanceIdentifier: id})
		default:
			// No forced failover: a reboot is a restart, not a failover drill.
			_, err = l.cl.RDS.RebootDBInstance(ctx, &rds.RebootDBInstanceInput{DBInstanceIdentifier: id})
		}
		return map[string]string{"database": db.ID, "kind": db.Kind}, err
	}
	return l.ensure(t, map[string]string{"database": db.ID, "kind": db.Kind}, b.repeatable, verdict, call)
}

// --- the wait loop ----------------------------------------------------------------

// converge brings every pinned database to the wanted end and waits for it.
// Each round reads the states, then calls (one database after another, in
// identifier order) every database whose state allows the call, then, when no
// call was made, checks whether all are done. A database in any other state is
// waited for with no call, until the leg's timeout.
//
// initial is the states the leg already read (nil: read them). b.read lets a
// do read something other than the databases' own status.
func (l *leg) converge(b behaviour, initial map[string]string) queue.Outcome {
	clock := l.x.d.Clock
	states := initial
	first := true
	failing := false
	var failingSince time.Time
	for {
		if l.ctx.Err() != nil {
			return l.interrupted()
		}
		l.noteCancel()
		if states == nil {
			var err error
			if b.read != nil {
				states, err = b.read(l)
			} else {
				states, err = l.states()
			}
			switch {
			case err != nil && l.ctx.Err() != nil:
				return l.interrupted()
			case err != nil:
				if !failing {
					failing, failingSince = true, clock.Now()
					l.env.Log("warn", fmt.Sprintf("The databases could not be read (%s); trying again.", codeOf(err)))
				}
				if clock.Now().Sub(failingSince) >= readFailureLimit {
					l.env.Log("error", "The databases could not be read for "+readFailureLimit.String()+"; the outcome is not known.")
					return l.end("unknown", "could not read the databases for "+readFailureLimit.String(), resolve.ErrorDetail("rds:DescribeDBInstances", err))
				}
				if err := clock.Sleep(l.ctx, l.x.d.PollEvery); err != nil {
					return l.interrupted()
				}
				continue
			}
			failing = false
		}
		out, finished := l.round(b, states, first)
		first, states = false, nil
		if out != nil {
			return *out
		}
		if finished {
			return l.finish("succeeded", "", "", Result{Databases: len(l.dbs)})
		}
		if err := clock.Sleep(l.ctx, l.x.d.PollEvery); err != nil {
			return l.interrupted()
		}
	}
}

// round makes one pass over the states. It returns an outcome when the leg
// ends, finished when every database is done, neither to go on waiting.
func (l *leg) round(b behaviour, states map[string]string, first bool) (out *queue.Outcome, finished bool) {
	clock := l.x.d.Clock
	// A database that is gone or in a state no call can fix ends the leg.
	for _, db := range l.dbs {
		state := states[dbKey(db)]
		var short string
		switch state {
		case "":
			short = db.ID + " no longer exists"
		case "deleting":
			short = db.ID + " is deleting"
		default:
			// "stop" asks only for the states that never become right, whatever the do.
			short = resolve.DatabaseUnusable("stop", manifest.PinnedDatabase{ID: db.ID, Kind: db.Kind, State: state})
		}
		if short != "" {
			l.env.Log("error", short)
			return l.stopped("failed", short, ""), false
		}
		key := l.opKey(db)
		if l.pending[key] && b.inEffect != nil && b.inEffect(state) {
			l.resolved(key) // the state shows the earlier attempt's change took effect
			l.settled[key], l.made[key] = true, true
		}
	}

	var toCall []manifest.PinnedDatabase
	for _, db := range l.dbs {
		if b.call(states[dbKey(db)]) && !l.settled[l.opKey(db)] {
			toCall = append(toCall, db)
		}
	}
	// Past the deadline no new call is made, whether this attempt began late
	// (a takeover, Check again) or the wait ran long: the leg's budget counts
	// from its start, and a change begun now would be left running with the
	// locks released.
	if clock.Now().Sub(l.started) > l.timeout {
		toCall = nil
	}
	if first && len(toCall) == 0 && b.nothingToDo != "" && len(l.pending) == 0 && len(l.recorded) == 0 {
		all := true
		for _, db := range l.dbs {
			all = all && b.leftAlone(states[dbKey(db)])
		}
		if all {
			l.env.Log("ok", b.nothingToDo)
		}
	}
	if !l.changed && len(l.ops) == 0 && l.env.CancelRequested(l.ctx) {
		l.env.Log("warn", "Cancelled before anything was changed.")
		return l.stopped("cancelled", "cancelled before the databases were changed", ""), false
	}
	for _, db := range toCall {
		if out := b.make(l, db); out != nil {
			return out, false
		}
	}
	if len(toCall) > 0 {
		return nil, false // the calls changed the states: read them again
	}

	var waiting []waitingDB
	for _, db := range l.dbs {
		state := states[dbKey(db)]
		if b.done(l, db, state) {
			if l.do == "reboot" {
				delete(l.pending, l.opKey(db)) // the reboot is known to have ended
			}
			continue
		}
		waiting = append(waiting, waitingDB{db, state})
		if note := db.ID + " is " + state; !l.loggedWait[note] && !b.call(state) {
			l.loggedWait[note] = true
			l.env.Log("info", note+"; waiting for it, nothing is called meanwhile.")
		}
	}
	if len(waiting) == 0 {
		l.env.Log("ok", fmt.Sprintf("%d databases: %s.", len(l.dbs), map[string]string{"stop": "all stopped", "start": "all running", "reboot": "all rebooted and available"}[l.do]))
		return nil, true
	}
	if clock.Now().Sub(l.started) > l.timeout {
		short, detail := l.stillWaiting(waiting)
		l.env.Log("error", short)
		return l.stopped("failed", short, detail), false
	}
	return nil, false
}

type waitingDB struct {
	db    manifest.PinnedDatabase
	state string
}

// stillWaiting words the timeout: the first database waited for, and in the
// detail all of them. A database nothing was recorded for says that nothing was
// called for it.
func (l *leg) stillWaiting(waiting []waitingDB) (short, detail string) {
	var lines []string
	for _, w := range waiting {
		line := fmt.Sprintf("%s is still %s after %s", w.db.ID, w.state, l.timeout)
		if _, called := l.recorded[l.opKey(w.db)]; !called {
			line += "; nothing was called for it"
		}
		lines = append(lines, line)
	}
	if len(lines) > 1 {
		detail = strings.Join(lines, "; ")
	}
	return lines[0], detail
}

func (l *leg) finish(state, short, detail string, res Result) queue.Outcome {
	out := l.end(state, short, detail)
	out.Result, _ = json.Marshal(res)
	return out
}

// --- changes through Env.Do ---------------------------------------------------------

// attempt is one call of Env.Do.
type attempt struct {
	err    error // from Do
	fnRan  bool
	fnErr  error // what fn returned, nil on success
	refuse bool  // fnErr is a definite refusal
	// throttled: AWS turned the call away before acting on it, and the change
	// is safe to ask for again.
	throttled bool
	op        store.Op
}

// once makes one change through Env.Do. call is the AWS call; it runs under the
// per-call timeout.
func (l *leg) once(name, key string, intent any, repeatable bool, call func(ctx context.Context) (any, error)) attempt {
	var a attempt
	op, err := l.env.Do(l.ctx, name, key, intent, func() (any, error) {
		a.fnRan = true
		callCtx, cancel := l.callContext()
		defer cancel()
		result, err := call(callCtx)
		if err != nil {
			return nil, l.classify(&a, err, repeatable)
		}
		return result, nil
	})
	a.err, a.op = err, op
	if a.refuse && l.ctx.Err() != nil {
		a.refuse = false
	}
	return a
}

// classify marks a call's error as a refusal (AWS looked at the request and
// said no) or wraps it as maybe applied.
func (l *leg) classify(a *attempt, err error, repeatable bool) error {
	if repeatable && isThrottle(err) {
		// A throttled call was rejected before anything happened. The operation
		// is recorded failed under this key, and the next try uses a new one.
		a.throttled = true
		a.fnErr = fmt.Errorf("%s%w", throttleMarker, err)
		return a.fnErr
	}
	if isRefusal(err) {
		a.fnErr, a.refuse = err, true
		return err
	}
	a.fnErr = fmt.Errorf("%w: no answer: %w", runner.ErrMaybeApplied, err)
	return a.fnErr
}

// isRefusal reports whether err is AWS saying no to the request: an HTTP 4xx
// answer, or a modelled error of the client's fault (what the SDK returns, and
// what a fake returns without the HTTP layer). A request to slow down is not.
func isRefusal(err error) bool {
	if isThrottle(err) {
		return false
	}
	var response *awshttp.ResponseError
	if errors.As(err, &response) {
		status := response.HTTPStatusCode()
		return status >= 400 && status < 500 && status != http.StatusRequestTimeout
	}
	var api smithy.APIError
	return errors.As(err, &api) && api.ErrorFault() == smithy.FaultClient
}

// isThrottle reports whether err is AWS asking the caller to slow down; on a
// call it is retried, never taken as a refusal. The codes are the AWS SDK's own
// list of throttle codes.
func isThrottle(err error) bool {
	_, throttled := retry.DefaultThrottleErrorCodes[resolve.ErrorCode(err)]
	return throttled
}

// refused turns a failed attempt into an outcome; nil means it went through.
func (l *leg) refused(a attempt, t target) *queue.Outcome {
	switch {
	case a.err == nil:
		return nil
	case errors.Is(a.err, runner.ErrPreviouslyFailed):
		l.env.Log("error", fmt.Sprintf("An earlier attempt's %s was refused and is not repeated.", t.label))
		return l.stopped("failed", fmt.Sprintf("an earlier attempt's %s was refused", t.label), "")
	case a.refuse:
		code := codeOf(a.fnErr)
		l.env.Log("error", resolve.ErrorDetail(t.api, a.fnErr)+".")
		short := fmt.Sprintf("%s on %s for %s; %d of %d databases were already %s by this step", code, t.api, t.db.ID, len(l.made), len(l.dbs), pastVerb(l.do))
		return l.stopped("failed", short, resolve.ErrorDetail(t.api, a.fnErr))
	case !a.fnRan:
		l.env.Log("error", fmt.Sprintf("The %s could not be recorded.", t.label))
		return l.stopped("unknown", "could not record the "+t.label, resolve.ErrorDetail("recording the "+t.label, a.err))
	default:
		l.env.Log("error", fmt.Sprintf("It is not known whether the %s went through.", t.label))
		return l.stopped("unknown", "could not confirm the "+t.label, resolve.ErrorDetail(t.api, a.err))
	}
}

// verdict is what the live state says about a change that may be wanted.
type verdict int

const (
	// verdictCall: the state allows the call and still lacks the change.
	verdictCall verdict = iota
	// verdictInPlace: the change is in place (or, for a reboot, must not be repeated).
	verdictInPlace
	// verdictUnclear: the state allows no call and does not show the change
	// either (a busy database): nothing is called, the leg waits.
	verdictUnclear
)

// resolved clears the pending mark of a key once its change is known. A reboot
// has no state to show it, so its mark stays until the wait ends.
func (l *leg) resolved(key string) {
	if l.do != "reboot" {
		delete(l.pending, key)
	}
}

// ensure makes one database's change, once. verdict reads the live state: it is
// asked before the first attempt (the state may have moved since it was read)
// and again when an earlier attempt left the change intended and unrecorded, in
// which case the change is repeated under a retry key only if the live state
// still lacks it. A nil outcome with the key not settled means "not now": the
// wait loop looks again.
func (l *leg) ensure(t target, intent any, repeatable bool, verdict func() (verdict, error), call func(ctx context.Context) (any, error)) *queue.Outcome {
	v, err := verdict()
	if err != nil {
		return l.readFailed(t.label, "rds:DescribeDBInstances", err)
	}
	if v != verdictCall {
		if v == verdictInPlace && l.pending[t.key] {
			l.resolved(t.key)
			l.settled[t.key], l.made[t.key] = true, true
			l.env.Log("info", "The "+t.label+" is already in place.")
		}
		return nil
	}
	a, res, out := l.persist(t, t.key, intent, repeatable, verdict, call)
	if out != nil {
		return out
	}
	if res == resInPlace {
		l.settleChange(t) // one of the throttled tries made the change
		return nil
	}
	if res == resSkipped {
		return nil
	}
	if errors.Is(a.err, runner.ErrAmbiguous) {
		v, err = verdict()
		if err != nil {
			return l.readFailed("interrupted "+t.label, "rds:DescribeDBInstances", err)
		}
		switch v {
		case verdictInPlace:
			l.resolved(t.key)
			l.settled[t.key], l.made[t.key] = true, true
			l.env.Log("ok", "An earlier attempt's "+t.label+" is in place.")
			return nil
		case verdictUnclear:
			return nil // busy: nothing is called; the pending mark stays and the leg waits
		}
		l.resolved(t.key)
		a, res, out = l.persist(t, fmt.Sprintf("%s:retry-%d", t.key, l.task.Leg.Attempt), intent, repeatable, verdict, call)
		if out != nil {
			return out
		}
		if res == resInPlace {
			l.settleChange(t)
			return nil
		}
		if res == resSkipped {
			return nil
		}
	}
	if out := l.refused(a, t); out != nil {
		return out
	}
	l.resolved(t.key)
	l.settleChange(t)
	if a.fnRan {
		l.env.Log("info", "Done: "+t.label+".")
	} else {
		l.env.Log("info", "An earlier attempt did the "+t.label+".")
	}
	return nil
}

// settleChange notes that this database's change is made and is not made again.
func (l *leg) settleChange(t target) {
	l.settled[t.key], l.made[t.key], l.changed = true, true, true
	if _, seen := l.recorded[t.key]; !seen {
		l.recorded[t.key] = l.x.d.Clock.Now()
	}
}

// persistResult is how persist ended when it returned no outcome.
type persistResult int

const (
	resCalled persistResult = iota
	// resInPlace: after a throttled try the live state has the change.
	resInPlace
	// resSkipped: after a throttled try the state allows no call (busy): the
	// call was turned away, nothing happened, and the wait loop decides.
	resSkipped
)

// maxEarlierTries bounds how many earlier failed keys a repeatable change walks past.
const maxEarlierTries = 50

// persist makes the call under key. A throttled call of a repeatable change is
// asked for again under a new key after a pause, once verdict() has confirmed
// the change is still to be made. The leg's timeout counts from its start. When
// it has passed, verdict() is read once more, because the SDK's own retries may
// have applied an earlier try.
func (l *leg) persist(t target, key string, intent any, repeatable bool, verdict func() (verdict, error), call func(ctx context.Context) (any, error)) (a attempt, res persistResult, out *queue.Outcome) {
	clock := l.x.d.Clock
	for try := 1; ; try++ {
		tryKey := key
		if try > 1 {
			tryKey = fmt.Sprintf("%s:throttle-%d", key, try)
		}
		a = l.once(t.name, tryKey, intent, repeatable, call)
		if repeatable && errors.Is(a.err, runner.ErrPreviouslyFailed) && throttledBefore(a.op) && try < maxEarlierTries {
			continue // an earlier attempt's try was throttled: ask under the next key
		}
		if !a.throttled {
			return a, resCalled, nil
		}
		expired := clock.Now().Sub(l.started) > l.timeout
		if !expired {
			l.env.Log("warn", fmt.Sprintf("%s was throttled; trying again.", t.api))
			if err := clock.Sleep(l.ctx, l.x.d.PollEvery); err != nil {
				return a, resCalled, l.stopped("unknown", "stopped while waiting to repeat the "+t.label, "")
			}
			if !l.changed && len(l.ops) == 0 && l.env.CancelRequested(l.ctx) {
				l.env.Log("warn", "Cancelled before anything was changed.")
				return a, resCalled, l.stopped("cancelled", "cancelled before the databases were changed", "")
			}
		}
		v, err := verdict()
		switch {
		case err != nil && expired:
			l.env.Log("error", fmt.Sprintf("%s was throttled for %s and the state could not be read.", t.api, l.timeout))
			return a, resCalled, l.stopped("unknown", "could not confirm the "+t.label, resolve.ErrorDetail("rds:DescribeDBInstances", err))
		case err != nil:
			return a, resCalled, l.readFailed(t.label, "rds:DescribeDBInstances", err)
		case v == verdictInPlace:
			l.env.Log("ok", "The "+t.label+" is in place.")
			return a, resInPlace, nil
		case v == verdictUnclear && !expired:
			return a, resSkipped, nil
		case v == verdictUnclear || expired:
			l.env.Log("error", fmt.Sprintf("%s was throttled for %s.", t.api, l.timeout))
			return a, resCalled, l.stopped("failed", fmt.Sprintf("%s was throttled for %s, so the %s was not made", codeOf(a.fnErr), l.timeout, t.label), resolve.ErrorDetail(t.api, a.fnErr))
		}
	}
}

func (l *leg) readFailed(what, api string, err error) *queue.Outcome {
	code := codeOf(err)
	l.env.Log("error", fmt.Sprintf("The state needed for the %s could not be read (%s).", what, code))
	state := "failed"
	if l.ctx.Err() != nil {
		state = "unknown"
	}
	return l.stopped(state, "could not read the databases' state: "+code, resolve.ErrorDetail(api, err))
}

// --- helpers ----------------------------------------------------------------------

// noteCancel logs once that a cancel was asked for; it changes nothing.
func (l *leg) noteCancel() {
	if l.cancelLogged || !l.env.CancelRequested(l.ctx) {
		return
	}
	l.cancelLogged = true
	l.env.Log("warn", "a cancel was requested; finishing so the outcome is known")
}

func codeOf(err error) string {
	if code := resolve.ErrorCode(err); code != "" {
		return code
	}
	return "RequestFailed"
}

func (l *leg) stopped(state, short, detail string) *queue.Outcome {
	out := l.end(state, short, detail)
	return &out
}

// end builds the outcome. A failure that leaves an operation intended and
// unreconciled is reported unknown: failing would release the run's locks over
// a change that may be in place.
func (l *leg) end(state, short, detail string) queue.Outcome {
	if state == "failed" && len(l.pending) > 0 {
		state = "unknown"
	}
	return queue.Outcome{State: state, FailureShort: short, FailureDetail: detail}
}

func (l *leg) interrupted() queue.Outcome {
	l.env.Log("warn", "Stopped while waiting; the outcome is not known.")
	return l.end("unknown", "stopped while waiting for the databases", "")
}
