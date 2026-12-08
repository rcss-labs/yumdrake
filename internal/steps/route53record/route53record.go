// Package route53record is the "route53-record" step: it changes the weights
// of a weighted Route 53 record set (blue to green, say) or points a simple
// alias record at another target, and waits until Route 53 has applied the
// change. Its generated restore action, "restore-route53-record", is the same
// executor reading the same plan entry: it puts the records back.
//
// Route 53 has no version to send, and an UPSERT overwrites whatever is
// there, so the step never sends one. A change is one ChangeResourceRecordSets
// batch that DELETEs each changed record exactly as the plan pinned it and
// CREATEs it again with the new weight (or alias target). The batch is all or
// nothing and Route 53 refuses a DELETE that does not match, so a record
// changed between the step's read and its batch is never overwritten.
//
// The guard covers only the records in the batch. The step reads the whole set
// before sending and fails when any record, changed or not, differs from the
// plan; a weight of a record the batch does not name that changes between that
// read and the batch is not caught.
//
// A batch whose answer is lost is looked at, not assumed: when the records hold
// the new values the change went through; when they still hold the pinned
// ones the same batch is sent once more; anything else ends the leg unknown.
//
// IAM actions called: route53:ListResourceRecordSets, route53:ChangeResourceRecordSets
// and route53:GetChange. Failure text carries the AWS error code and request id only.
package route53record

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
	awshttp "github.com/aws/aws-sdk-go-v2/aws/transport/http"
	"github.com/aws/aws-sdk-go-v2/service/route53"
	"github.com/aws/aws-sdk-go-v2/service/route53/types"

	"github.com/rcss-labs/yumdrake/internal/awsx"
	"github.com/rcss-labs/yumdrake/internal/engine"
	"github.com/rcss-labs/yumdrake/internal/manifest"
	"github.com/rcss-labs/yumdrake/internal/queue"
	"github.com/rcss-labs/yumdrake/internal/runner"
	"github.com/rcss-labs/yumdrake/internal/spec"
	"github.com/rcss-labs/yumdrake/internal/steps/resolve"
	"github.com/rcss-labs/yumdrake/internal/store"
)

const (
	sessionPrefix = "yumdrake-runner-run-"
	region        = "us-east-1" // Route 53's API is global and signed in us-east-1

	changedShort  = "the record changed since the run was planned"
	refusedShort  = "Route 53 refused the change"
	unknownShort  = "could not confirm the change of the record"
	timedOutShort = "timed out waiting for Route 53 to apply the change"
	tookTheChange = "Route 53 took the change; whether every DNS server has it yet could not be watched."
)

// opChange is the name of the operation that changes the records; the engine
// reads it to offer a restore.
var opChange = engine.RecordOperations[0]

// API is the part of the Route 53 client the step uses. *route53.Client satisfies it.
type API interface {
	ListResourceRecordSets(ctx context.Context, in *route53.ListResourceRecordSetsInput, opts ...func(*route53.Options)) (*route53.ListResourceRecordSetsOutput, error)
	ChangeResourceRecordSets(ctx context.Context, in *route53.ChangeResourceRecordSetsInput, opts ...func(*route53.Options)) (*route53.ChangeResourceRecordSetsOutput, error)
	GetChange(ctx context.Context, in *route53.GetChangeInput, opts ...func(*route53.Options)) (*route53.GetChangeOutput, error)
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
	// AWS returns an SDK configuration with the deployment credentials of an account.
	AWS func(ctx context.Context, accountID, region, session string) (aws.Config, error)
	// API builds the Route 53 client; nil means the SDK client, pointed at
	// Options' endpoint when it names one.
	API     func(cfg aws.Config) API
	Options awsx.Options
	Clock   Clock // nil means real time
	// PollEvery is how often the change's status is read (and how long a
	// refused-for-now batch waits before it is sent again); default 5s.
	PollEvery time.Duration
	// DefaultTimeout bounds a leg whose step has no timeout; default 5m.
	DefaultTimeout time.Duration
}

// Result is the leg's result.
type Result struct {
	Record   string `json:"record"`
	Changed  bool   `json:"changed"`
	ChangeID string `json:"change_id,omitempty"`
	Previous string `json:"previous"`
	Current  string `json:"current"`
}

type executor struct {
	d       Deps
	restore bool
}

func withDefaults(d Deps) Deps {
	if d.API == nil {
		options := d.Options
		d.API = func(cfg aws.Config) API {
			return route53.NewFromConfig(cfg, func(o *route53.Options) {
				if options.EndpointURL != "" {
					o.BaseEndpoint = aws.String(options.EndpointURL)
				}
			})
		}
	}
	if d.Clock == nil {
		d.Clock = realClock{}
	}
	if d.PollEvery <= 0 {
		d.PollEvery = 5 * time.Second
	}
	if d.DefaultTimeout <= 0 {
		d.DefaultTimeout = spec.DefaultRecordTimeout
	}
	return d
}

// New returns the "route53-record" executor.
func New(d Deps) runner.Executor { return &executor{d: withDefaults(d)} }

// NewRestore returns the "restore-route53-record" executor. It takes the same Deps as New.
func NewRestore(d Deps) runner.Executor { return &executor{d: withDefaults(d), restore: true} }

func end(state, short, detail string) queue.Outcome {
	return queue.Outcome{State: state, FailureShort: short, FailureDetail: detail}
}

// state is what the leg checkpoints: when the step first started.
type state struct {
	Started time.Time `json:"started"`
}

// Execute runs the step for one service.
func (x *executor) Execute(ctx context.Context, env runner.Env, task queue.Claimed) queue.Outcome {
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
		for _, p := range service.Steps {
			if task.Step != nil && p.Name == task.Step.Name {
				plan, found = p, true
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
	pin := plan.Route53
	if pin == nil || pin.Zone == "" || pin.Account == "" || pin.Name == "" || pin.Type == "" || (len(pin.Changes) == 0 && !pin.Unchanged) {
		env.Log("error", "The run's plan has no usable entry for this step.")
		return end("failed", "the run's plan has no usable entry for this step", "")
	}

	timeout := x.d.DefaultTimeout
	if task.Step.Timeout > 0 {
		timeout = task.Step.Timeout
	}
	clock := x.d.Clock
	ops, err := env.Ops(ctx)
	if err != nil {
		env.Log("error", "The leg's earlier operations could not be read.")
		return end("unknown", "could not read the leg's earlier operations", resolve.ErrorDetail("reading operations", err))
	}
	if len(ops) == 0 && env.CancelRequested(ctx) {
		env.Log("warn", "Cancelled before anything was changed.")
		return end("cancelled", "cancelled before anything was changed", "")
	}
	// The timeout counts from the first start of the step: a takeover keeps the
	// deadline of the attempt before it.
	var st state
	if found, err := env.Resume(&st); err != nil {
		env.Log("error", "The leg's saved progress could not be read.")
		return end("unknown", "could not read the leg's saved progress", resolve.ErrorDetail("reading progress", err))
	} else if !found {
		st = state{}
	}
	if st.Started.IsZero() {
		st.Started = clock.Now()
		if err := env.Checkpoint(ctx, st); err != nil {
			env.Log("error", "Progress could not be saved.")
			outcome := "failed"
			if len(ops) > 0 {
				outcome = "unknown"
			}
			return end(outcome, "could not save progress", resolve.ErrorDetail("saving progress", err))
		}
	}
	cfg, err := x.d.AWS(ctx, pin.Account, region, sessionPrefix+strconv.FormatInt(task.Run.ID, 10))
	if err != nil {
		env.Log("error", "Could not get credentials for account "+pin.Account+".")
		return end("failed", "could not get credentials for account "+pin.Account, resolve.ErrorDetail("sign-in", err))
	}
	l := &leg{x: x, ctx: ctx, env: env, task: task, api: x.d.API(cfg), plan: plan, pin: *pin,
		runNumber: m.RunID, deadline: st.Started.Add(timeout), timeout: timeout}
	if plan.RestoreRoute53 != nil {
		l.sourceRun = plan.RestoreRoute53.SourceRun
	}
	changeID, changed, live, out := l.change()
	if out != nil {
		return *out
	}
	if !changed {
		return l.finish(false, "", live)
	}
	if changeID == "" {
		return l.finish(true, "", live)
	}
	return l.wait(changeID, live)
}

type leg struct {
	x         *executor
	ctx       context.Context
	env       runner.Env
	task      queue.Claimed
	api       API
	plan      manifest.StepPlan
	pin       manifest.PlannedRecord
	runNumber int64
	sourceRun int64
	deadline  time.Time
	timeout   time.Duration
}

// liveSet is the records of the set as Route 53 holds them now.
type liveSet struct {
	// name is the name as Route 53 returned it, used when the records are sent back.
	name    string
	records []liveRecord
}

type liveRecord struct {
	rec         manifest.Route53Record
	unsupported string
}

func (l *leg) callContext() (context.Context, context.CancelFunc) {
	return context.WithTimeout(l.ctx, resolve.CallTimeout)
}

// read lists the records with the step's name and type. A failed read is an
// outcome: failed when nothing was changed by this leg, unknown when a batch may have been.
func (l *leg) read(changedMaybe bool) (*liveSet, *queue.Outcome) {
	set := &liveSet{name: l.pin.Name}
	want := spec.NormalizeRecordName(l.pin.Name)
	in := &route53.ListResourceRecordSetsInput{
		HostedZoneId: aws.String(l.pin.Zone), StartRecordName: aws.String(l.pin.Name), StartRecordType: types.RRType(l.pin.Type),
	}
	first := true
	for {
		ctx, cancel := l.callContext()
		out, err := l.api.ListResourceRecordSets(ctx, in)
		cancel()
		if err != nil {
			l.env.Log("error", "The records of "+l.pin.Name+" could not be read ("+resolve.ErrorCode(err)+").")
			state, short := "failed", "could not read the records of the record set"
			if changedMaybe {
				state, short = "unknown", unknownShort
			}
			o := end(state, short, resolve.ErrorDetail("route53:ListResourceRecordSets", err))
			return nil, &o
		}
		for _, rrs := range out.ResourceRecordSets {
			if spec.NormalizeRecordName(aws.ToString(rrs.Name)) != want || string(rrs.Type) != l.pin.Type {
				return set, nil // records of one name and type are listed together
			}
			if first {
				set.name, first = aws.ToString(rrs.Name), false
			}
			rec, unsupported := fromSDK(rrs)
			set.records = append(set.records, liveRecord{rec: rec, unsupported: unsupported})
		}
		if !out.IsTruncated {
			return set, nil
		}
		in.StartRecordName, in.StartRecordType, in.StartRecordIdentifier = out.NextRecordName, out.NextRecordType, out.NextRecordIdentifier
	}
}

func (s *liveSet) bySetIdentifier() map[string]liveRecord {
	out := make(map[string]liveRecord, len(s.records))
	for _, r := range s.records {
		out[r.rec.SetIdentifier] = r
	}
	return out
}

// plannedIdentifiers are the set identifiers the plan saw: the weighted set's, or "" for a simple record.
func (l *leg) plannedIdentifiers() []string {
	if l.pin.Mode == spec.RecordModeAlias {
		return []string{""}
	}
	return slices.Sorted(slices.Values(l.pin.SetIdentifiers))
}

// differs is "" when the records are as the plan saw them, otherwise what
// differs: the set identifiers, every changed record whole, and the weight of
// every record the step leaves alone.
func (l *leg) differs(set *liveSet) string {
	name := l.pin.Name
	by := set.bySetIdentifier()
	if want := l.plannedIdentifiers(); len(l.pin.SetIdentifiers) > 0 || l.pin.Mode == spec.RecordModeAlias {
		var got []string
		for id := range by {
			got = append(got, id)
		}
		sort.Strings(got)
		if !slices.Equal(got, want) {
			return fmt.Sprintf("record %q has set identifiers %s now, the plan saw %s", name, quoted(got), quoted(want))
		}
	}
	for _, r := range set.records {
		if r.unsupported != "" {
			return fmt.Sprintf("record %q (%s) has %s now, which this step cannot change", name, r.rec.SetIdentifier, r.unsupported)
		}
	}
	for _, c := range l.pin.Changes {
		now, ok := by[c.Before.SetIdentifier]
		if !ok {
			return fmt.Sprintf("record %q (%s) is not there now, the plan saw %s", name, c.Before.SetIdentifier, describe(c.Before))
		}
		if !sameRecord(now.rec, c.Before) {
			return fmt.Sprintf("record %q (%s) holds %s now, the plan saw %s", name, c.Before.SetIdentifier, describe(now.rec), describe(c.Before))
		}
	}
	for _, o := range l.pin.Others {
		now, ok := by[o.SetIdentifier]
		if !ok || now.rec.Weight == nil || *now.rec.Weight != o.Weight {
			current := "nothing"
			if ok {
				current = describe(now.rec)
			}
			return fmt.Sprintf("record %q (%s) holds %s now, the plan saw weight %d", name, o.SetIdentifier, current, o.Weight)
		}
	}
	return ""
}

func quoted(ids []string) string {
	parts := make([]string, len(ids))
	for i, id := range ids {
		parts[i] = strconv.Quote(id)
	}
	return strings.Join(parts, ", ")
}

// holds says whether every changed record is as the batch makes (after) or as
// it was pinned (not after).
func (l *leg) holds(set *liveSet, after bool) bool {
	by := set.bySetIdentifier()
	for _, c := range l.pin.Changes {
		want := c.Before
		if after {
			want = c.After
		}
		now, ok := by[want.SetIdentifier]
		if !ok || !sameRecord(now.rec, want) {
			return false
		}
	}
	return len(l.pin.Changes) > 0
}

func (l *leg) changed(detail string) *queue.Outcome {
	l.env.Log("error", "The record is not as it was when the run was planned; nothing was changed.")
	if l.x.restore {
		detail += fmt.Sprintf("; run #%d set it differently: it was changed since, so it was left as it is", l.sourceRun)
	}
	o := end("failed", changedShort, detail)
	return &o
}

// batchOps are the leg's operations that change the records, in order.
func (l *leg) batchOps() ([]store.Op, *queue.Outcome) {
	ops, err := l.env.Ops(l.ctx)
	if err != nil {
		l.env.Log("error", "The leg's earlier operations could not be read.")
		o := end("unknown", "could not read the leg's earlier operations", resolve.ErrorDetail("reading operations", err))
		return nil, &o
	}
	var out []store.Op
	for _, op := range ops {
		if op.Name == opChange {
			out = append(out, op)
		}
	}
	return out, nil
}

// change makes the change, or finds it made. changed is false when there was
// nothing to do; changeID is "" when the change was made but its id is not known.
// live is what the leg last read of the records, nil when it read none.
func (l *leg) change() (changeID string, changed bool, live *liveSet, out *queue.Outcome) {
	for {
		batches, out := l.batchOps()
		if out != nil {
			return "", false, nil, out
		}
		var done, intended, failed []store.Op
		for _, b := range batches {
			switch b.State {
			case "done":
				done = append(done, b)
			case "failed":
				failed = append(failed, b)
			default:
				intended = append(intended, b)
			}
		}
		switch {
		case len(done) > 0:
			// The batch was sent and recorded; the leg only has to wait.
			l.env.Log("info", "The change was made by an earlier attempt; waiting for Route 53.")
			var got sent
			_ = json.Unmarshal(done[0].Result, &got)
			return got.ChangeID, true, nil, nil
		case len(failed) > 0:
			l.env.Log("error", "An earlier attempt's change was refused and is not repeated.")
			o := end("failed", "an earlier attempt's change was refused", "")
			return "", false, nil, &o
		case len(intended) > 0:
			id, changed, set, resent, out := l.reconcile(batches)
			if out != nil || !resent {
				return id, changed, set, out
			}
			continue // the batch was sent again: look at what became of it
		}
		id, changed, set, again, out := l.fresh()
		if again {
			continue // the answer was lost: look at what became of the batch
		}
		return id, changed, set, out
	}
}

// reconcile looks at the records after a batch whose answer never came.
// resent is true when it sent the batch once more, and the caller has to look again.
func (l *leg) reconcile(batches []store.Op) (changeID string, changed bool, set *liveSet, resent bool, out *queue.Outcome) {
	l.env.Log("warn", "An earlier batch may have been sent; reading the records before doing anything.")
	set, out = l.read(true)
	if out != nil {
		return "", false, nil, false, out
	}
	switch {
	case l.holds(set, true):
		l.env.Log("ok", tookTheChange)
		return "", true, set, false, nil
	case l.holds(set, false) && l.differs(set) == "" && len(batches) < 2:
		if l.env.CancelRequested(l.ctx) {
			l.env.Log("warn", "Cancelled; the earlier batch did not go through.")
			o := end("cancelled", "cancelled before anything was changed", "the earlier batch was not applied")
			return "", false, nil, false, &o
		}
		l.env.Log("warn", "The earlier batch did not go through and the records are as they were; sending it once more.")
		if _, _, out := l.send(set, batches); out != nil {
			return "", false, nil, false, out
		}
		return "", false, nil, true, nil
	}
	l.env.Log("error", "It is not known whether the records were changed.")
	o := end("unknown", unknownShort, "the records of "+l.pin.Name+" hold neither the values the batch sets nor the ones the plan saw")
	return "", false, nil, false, &o
}

// fresh is the first look at the records: nothing was sent before. again is
// true when the batch was sent and its answer never came.
func (l *leg) fresh() (changeID string, changed bool, set *liveSet, again bool, out *queue.Outcome) {
	set, out = l.read(false)
	if out != nil {
		return "", false, nil, false, out
	}
	if l.x.restore && l.holds(set, true) && !l.holds(set, false) {
		l.env.Log("ok", "The records of "+l.pin.Name+" already are as the restore would leave them; nothing was changed.")
		return "", false, set, false, nil
	}
	if detail := l.differs(set); detail != "" {
		return "", false, nil, false, l.changed(detail)
	}
	if l.pin.Unchanged {
		l.env.Log("ok", "The records of "+l.pin.Name+" already are as wanted; nothing was changed.")
		return "", false, set, false, nil
	}
	if l.env.CancelRequested(l.ctx) {
		l.env.Log("warn", "Cancelled before anything was changed.")
		o := end("cancelled", "cancelled before anything was changed", "")
		return "", false, nil, false, &o
	}
	id, applied, out := l.send(set, nil)
	if out != nil {
		return "", false, nil, false, out
	}
	return id, applied, set, !applied, nil
}

// sent is what the change operation records.
type sent struct {
	ChangeID string `json:"change_id"`
}

// errAcceptTimeout says Route 53 kept answering that it could not take the batch
// until the timeout: nothing was changed.
var errAcceptTimeout = errors.New("route 53 did not take the batch before the timeout")

// batch is the change batch: for each changed record a DELETE of the pinned
// record exactly as read and a CREATE of the new one.
func (l *leg) batch(name string) *types.ChangeBatch {
	var changes []types.Change
	for _, c := range l.pin.Changes {
		before, after := toSDK(name, l.pin.Type, c.Before), toSDK(name, l.pin.Type, c.After)
		changes = append(changes,
			types.Change{Action: types.ChangeActionDelete, ResourceRecordSet: &before},
			types.Change{Action: types.ChangeActionCreate, ResourceRecordSet: &after})
	}
	return &types.ChangeBatch{Comment: aws.String(fmt.Sprintf("yumdrake run #%d, step %s", l.runNumber, l.plan.Name)), Changes: changes}
}

// send sends the batch for the records in set. applied is false when no answer
// came (the caller reconciles); out is set when the batch was refused or could
// not be recorded.
func (l *leg) send(set *liveSet, earlier []store.Op) (changeID string, applied bool, out *queue.Outcome) {
	key := opChange + ":" + strconv.FormatInt(l.task.Leg.ID, 10)
	if len(earlier) > 0 {
		key += ":resend"
	}
	intent := manifest.RecordChangeIntent{
		Zone: l.pin.Zone, Account: l.pin.Account, Name: l.pin.Name, Type: l.pin.Type, Mode: l.pin.Mode, Changes: l.pin.Changes,
	}
	var fnErr, notNowErr error
	fnRan, refused := false, false
	op, err := l.env.Do(l.ctx, opChange, key, intent, func() (any, error) {
		fnRan = true
		for {
			ctx, cancel := l.callContext()
			res, err := l.api.ChangeResourceRecordSets(ctx, &route53.ChangeResourceRecordSetsInput{
				HostedZoneId: aws.String(l.pin.Zone), ChangeBatch: l.batch(set.name),
			})
			cancel()
			switch {
			case err == nil:
				id := ""
				if res.ChangeInfo != nil {
					id = aws.ToString(res.ChangeInfo.Id)
				}
				return sent{ChangeID: id}, nil
			case l.ctx.Err() != nil || errors.Is(err, runner.ErrMaybeApplied):
				fnErr = err
				return nil, fmt.Errorf("%w: %w", runner.ErrMaybeApplied, err)
			case notNow(err):
				// Nothing was changed: wait and send the same batch again.
				l.env.Log("warn", "Route 53 cannot take the change just now ("+resolve.ErrorCode(err)+"); trying again.")
				if !l.x.d.Clock.Now().Add(l.x.d.PollEvery).Before(l.deadline) {
					fnErr, notNowErr = errAcceptTimeout, err
					return nil, errAcceptTimeout
				}
				if sleepErr := l.x.d.Clock.Sleep(l.ctx, l.x.d.PollEvery); sleepErr != nil {
					fnErr = sleepErr
					return nil, sleepErr
				}
				continue
			case isRefusal(err):
				fnErr, refused = err, true
				return nil, err
			}
			fnErr = err
			return nil, fmt.Errorf("%w: no answer: %w", runner.ErrMaybeApplied, err)
		}
	})
	switch {
	case err == nil:
		var got sent
		_ = json.Unmarshal(op.Result, &got)
		l.env.Log("info", "Route 53 accepted the change of "+l.pin.Name+".")
		return got.ChangeID, true, nil
	case errors.Is(err, runner.ErrPreviouslyFailed):
		l.env.Log("error", "An earlier attempt's change was refused and is not repeated.")
		o := end("failed", "an earlier attempt's change was refused", "")
		return "", false, &o
	case errors.Is(fnErr, errAcceptTimeout):
		l.env.Log("error", "Route 53 did not take the change before the timeout; nothing was changed.")
		o := end("failed", "timed out waiting for Route 53 to accept the change", "nothing was changed: "+resolve.ErrorDetail("route53:ChangeResourceRecordSets", notNowErr))
		return "", false, &o
	case refused && isInvalidBatch(fnErr):
		return "", false, l.invalidBatch(fnErr)
	case refused:
		l.env.Log("error", "Route 53 refused the change ("+resolve.ErrorCode(fnErr)+"); nothing was changed.")
		o := end("failed", refusedShort, resolve.ErrorDetail("route53:ChangeResourceRecordSets", fnErr))
		return "", false, &o
	case !fnRan:
		l.env.Log("error", "The change could not be recorded.")
		o := end("unknown", "could not record the change", resolve.ErrorDetail("recording the change", err))
		return "", false, &o
	}
	l.env.Log("warn", "Route 53 did not answer the change.")
	return "", false, nil
}

// invalidBatch reads the records again after Route 53 called the batch invalid:
// when they differ from the plan the DELETE did not match, which is a change
// since the plan; when they do not, Route 53 refused for another reason.
func (l *leg) invalidBatch(cause error) *queue.Outcome {
	set, out := l.read(false)
	if out != nil {
		return out
	}
	if detail := l.differs(set); detail != "" {
		return l.changed(detail)
	}
	l.env.Log("error", "Route 53 refused the change ("+resolve.ErrorCode(cause)+"); nothing was changed.")
	o := end("failed", refusedShort, resolve.ErrorDetail("route53:ChangeResourceRecordSets", cause))
	return &o
}

// wait polls the change until Route 53 has it on all its servers.
func (l *leg) wait(changeID string, live *liveSet) queue.Outcome {
	clock := l.x.d.Clock
	last := ""
	for {
		ctx, cancel := l.callContext()
		out, err := l.api.GetChange(ctx, &route53.GetChangeInput{Id: aws.String(changeID)})
		cancel()
		switch {
		case err != nil && isRefusal(err):
			l.env.Log("error", "The records were changed, but Route 53 refused to say how the change is doing ("+resolve.ErrorCode(err)+").")
			return end("failed", "the record was changed but the status of the change cannot be read", resolve.ErrorDetail("route53:GetChange", err))
		case err != nil:
			l.env.Log("warn", "Could not read the status of the change ("+resolve.ErrorCode(err)+"); trying again.")
		case out.ChangeInfo != nil && out.ChangeInfo.Status == types.ChangeStatusInsync:
			l.env.Log("ok", "Route 53 has applied the change of "+l.pin.Name+" (INSYNC).")
			return l.finish(true, changeID, live)
		case out.ChangeInfo != nil:
			if status := string(out.ChangeInfo.Status); status != last {
				last = status
				l.env.Log("info", "The change is "+status+"; waiting for Route 53 to apply it.")
			}
		}
		if l.env.CancelRequested(l.ctx) {
			l.env.Log("warn", "Cancelled while waiting; the change was already made and stays.")
			return end("cancelled", "cancelled while waiting for Route 53 to apply the change",
				"the change of "+l.pin.Name+" was already made and is not undone")
		}
		if !clock.Now().Add(l.x.d.PollEvery).Before(l.deadline) || l.ctx.Err() != nil {
			l.env.Log("error", "Route 53 did not finish applying the change in time.")
			return end("failed", timedOutShort,
				"the change of "+l.pin.Name+" was made and is not undone; Route 53 has not finished applying it and it may still complete")
		}
		if err := clock.Sleep(l.ctx, l.x.d.PollEvery); err != nil {
			return end("failed", "stopped before Route 53 applied the change", "the change of "+l.pin.Name+" was made and may still complete")
		}
	}
}

// finish is the leg's success, with the outputs.
func (l *leg) finish(changed bool, changeID string, live *liveSet) queue.Outcome {
	previous, current := l.summaries(changed, live)
	res := Result{Record: l.pin.Name, Changed: changed, ChangeID: changeID, Previous: previous, Current: current}
	raw, _ := json.Marshal(res) // plain strings cannot fail to encode
	return queue.Outcome{State: "succeeded", Result: raw,
		Outputs: map[string]string{"record": l.pin.Name, "previous": previous, "current": current}}
}

// summaries are the previous and current values for the outputs: weights as
// blue=100,green=0 (every record of the set, sorted by set identifier), an
// alias as its target name. Records the step does not change keep the weight
// the plan saw (or, for a plan with nothing to change, the live one).
func (l *leg) summaries(changed bool, live *liveSet) (previous, current string) {
	if l.pin.Mode == spec.RecordModeAlias {
		target := func(rec *manifest.Route53Record) string {
			if rec != nil && rec.AliasTarget != nil {
				return rec.AliasTarget.DNSName
			}
			return ""
		}
		if len(l.pin.Changes) > 0 {
			return target(&l.pin.Changes[0].Before), target(&l.pin.Changes[0].After)
		}
		if live != nil && len(live.records) > 0 {
			return target(&live.records[0].rec), target(&live.records[0].rec)
		}
		return "", ""
	}
	before, after := map[string]int64{}, map[string]int64{}
	if live != nil {
		for _, r := range live.records {
			if r.rec.Weight != nil {
				before[r.rec.SetIdentifier], after[r.rec.SetIdentifier] = *r.rec.Weight, *r.rec.Weight
			}
		}
	}
	for _, o := range l.pin.Others {
		before[o.SetIdentifier], after[o.SetIdentifier] = o.Weight, o.Weight
	}
	for _, c := range l.pin.Changes {
		if c.Before.Weight != nil {
			before[c.Before.SetIdentifier] = *c.Before.Weight
		}
		if c.After.Weight != nil {
			after[c.After.SetIdentifier] = *c.After.Weight
		}
	}
	return weightsText(before), weightsText(after)
}

func weightsText(weights map[string]int64) string {
	ids := make([]string, 0, len(weights))
	for id := range weights {
		ids = append(ids, id)
	}
	sort.Strings(ids)
	parts := make([]string, len(ids))
	for i, id := range ids {
		parts[i] = id + "=" + strconv.FormatInt(weights[id], 10)
	}
	return strings.Join(parts, ",")
}

// notNow reports whether Route 53 says it cannot take the batch just now:
// another change is still being applied, or the call was throttled. Nothing was changed.
func notNow(err error) bool {
	var prior *types.PriorRequestNotComplete
	if errors.As(err, &prior) {
		return true
	}
	switch resolve.ErrorCode(err) {
	case "PriorRequestNotComplete", "Throttling", "ThrottlingException", "RequestLimitExceeded", "TooManyRequestsException":
		return true
	}
	return statusOf(err) == http.StatusTooManyRequests
}

func isInvalidBatch(err error) bool {
	var invalid *types.InvalidChangeBatch
	return errors.As(err, &invalid) || resolve.ErrorCode(err) == "InvalidChangeBatch"
}

func statusOf(err error) int {
	var response *awshttp.ResponseError
	if errors.As(err, &response) {
		return response.HTTPStatusCode()
	}
	var coded interface{ HTTPStatusCode() int }
	if errors.As(err, &coded) {
		return coded.HTTPStatusCode()
	}
	return 0
}

// isRefusal reports whether err is an HTTP 4xx answer.
func isRefusal(err error) bool {
	status := statusOf(err)
	return status >= 400 && status < 500 && status != http.StatusRequestTimeout
}
