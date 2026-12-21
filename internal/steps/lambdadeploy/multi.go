package lambdadeploy

// The several-function lambda-deploy leg: a service whose lambda block names
// its functions gets the same package on each of them. Every function is
// handled by a leg of its own (a copy of the leg with that function's plan
// entry, operation keys, checkpoint record and log prefix), so what a single
// function's leg guarantees after a crash holds for each of them unchanged.
// The legs go in two phases: the code of every function is updated and a
// version published first, then the aliases are moved one after the other. A
// move that fails puts the aliases already moved back before the leg ends.

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/rcss-labs/yumdrake/internal/queue"
	"github.com/rcss-labs/yumdrake/internal/runner"
	"github.com/rcss-labs/yumdrake/internal/steps/resolve"
	"github.com/rcss-labs/yumdrake/internal/store"
)

// Per-function states of a several-function leg's Result.
const (
	stateSucceeded = "succeeded"
	stateMovedBack = "moved back"
	stateNotMoved  = "not moved"
	stateFailed    = "failed"
	stateUnknown   = "unknown"
)

// functionCheckpoint is what the checkpoint keeps of one function.
type functionCheckpoint struct {
	Version    string `json:"version,omitempty"`
	CodeSHA256 string `json:"code_sha256,omitempty"`
	Settled    bool   `json:"settled,omitempty"`
}

// manyCheckpoint is the checkpoint of a several-function leg: the package's
// identity once, and what each function's leg recorded under its name.
type manyCheckpoint struct {
	Started   time.Time                     `json:"started"`
	Package   string                        `json:"package"`
	Functions map[string]functionCheckpoint `json:"functions,omitempty"`
}

// subEnv is the Env of one function's leg: its log lines say which function
// they are about, and its checkpoint saves the whole leg's.
type subEnv struct {
	runner.Env
	prefix string
	save   func(ctx context.Context) error
	// ignoreCancel makes the leg carry on after a cancel: moving aliases back
	// must not stop because the leg was cancelled.
	ignoreCancel bool
}

func (e *subEnv) Log(level, text string) { e.Env.Log(level, e.prefix+text) }

func (e *subEnv) Checkpoint(ctx context.Context, _ any) error { return e.save(ctx) }

func (e *subEnv) CancelRequested(ctx context.Context) bool {
	return !e.ignoreCancel && e.Env.CancelRequested(ctx)
}

// many is one execution of the step for a service with several functions.
type many struct {
	*leg
	subs []*leg
	envs []*subEnv
	// results are what each function's code phase learnt.
	results []Result
	// moved are the indexes of the functions whose alias this leg moved (in
	// this or an earlier attempt), in the order they were moved.
	moved []int
	// states and details are what became of each function.
	states, details []string
}

// executeMany runs the step for a service whose lambda block names several functions.
func (x *executor) executeMany(l *leg) queue.Outcome {
	env, ctx := l.env, l.ctx
	targets := l.plan.Lambdas
	seen := map[string]bool{}
	for _, target := range targets {
		if target.Function == "" || target.Region == "" || target.Region != targets[0].Region || seen[target.Function] {
			env.Log("error", "The run's plan has no usable entry for this step.")
			return l.end("failed", "the run's plan has no usable entry for this step", "")
		}
		seen[target.Function] = true
	}
	ops, err := env.Ops(ctx)
	if err != nil {
		env.Log("error", "The leg's earlier operations could not be read.")
		return l.end("unknown", "could not read the leg's earlier operations", resolve.ErrorDetail("reading operations", err))
	}
	l.ops = ops
	var saved manyCheckpoint
	resumed, err := env.Resume(&saved)
	if err != nil {
		env.Log("error", "The checkpoint of an earlier attempt cannot be read.")
		return l.end("failed", "the checkpoint of an earlier attempt cannot be read", resolve.ErrorDetail("reading the checkpoint", err))
	}
	l.started = saved.Started
	if !resumed || l.started.IsZero() {
		l.started = x.d.Clock.Now()
		if len(ops) > 0 {
			l.started = ops[0].At // a change was made before any checkpoint: count from it
		}
	}
	if len(ops) == 0 && env.CancelRequested(ctx) {
		env.Log("warn", "Cancelled before anything was changed.")
		return l.end("cancelled", "cancelled before the functions were changed", "")
	}
	cfg, err := x.d.AWS(ctx, l.task.Run.AWSAccount, targets[0].Region, sessionPrefix+fmt.Sprint(l.task.Run.ID))
	if err != nil {
		env.Log("error", fmt.Sprintf("Could not get credentials for account %s.", l.task.Run.AWSAccount))
		return l.end("failed", "could not get credentials for account "+l.task.Run.AWSAccount, resolve.ErrorDetail("sign-in", err))
	}
	l.cl = x.d.Clients(cfg)
	l.plan.Lambda = &targets[0] // the package is the same for every function
	if out := l.findSource(cfg); out != nil {
		return *out
	}
	if saved.Package != "" && saved.Package != l.src.identity {
		short := "the package is not the one an earlier attempt of this leg began with: nothing more was uploaded"
		env.Log("error", short+".")
		return l.end("failed", short, "")
	}

	m := &many{leg: l}
	for i := range targets {
		m.addFunction(i, saved.Functions[targets[i].Function])
	}
	m.results = make([]Result, len(m.subs))
	m.states, m.details = make([]string, len(m.subs)), make([]string, len(m.subs))
	for i, sub := range m.subs {
		if sub.movedBefore() {
			m.moved = append(m.moved, i)
		}
	}
	if saved.Package == "" {
		if err := m.save(ctx); err != nil {
			env.Log("error", "The checkpoint could not be saved; nothing was changed.")
			return l.end("failed", "could not save the checkpoint", resolve.ErrorDetail("saving the checkpoint", err))
		}
	}
	return m.deploy(len(ops) == 0)
}

// addFunction makes the leg of the i-th function.
func (m *many) addFunction(i int, record functionCheckpoint) {
	target := &m.plan.Lambdas[i]
	sub := *m.leg
	sub.plan.Lambda = target
	sub.keySuffix = ":" + target.Function
	sub.ops = opsOfFunction(m.ops, m.task.Leg.ID, target.Function)
	sub.pending = map[string]bool{}
	for _, op := range sub.ops {
		if op.State == "intended" {
			sub.pending[op.Name] = true
		}
	}
	sub.cp = checkpoint{Started: m.started, Package: m.src.identity, Version: record.Version, CodeSHA256: record.CodeSHA256, Settled: record.Settled}
	sub.version = record.Version
	sub.put = sub.recordedPut()
	sub.aliasChecked = true // the aliases are held to the plan before anything is changed
	env := &subEnv{Env: m.env, prefix: target.Function + ": ", save: m.save}
	sub.env = env
	m.subs = append(m.subs, &sub)
	m.envs = append(m.envs, env)
}

// opsOfFunction are the operations whose key is the one function's: the key
// of a change is "<name>:<leg>:<function>", and ":t<n>" after it for a repeat.
func opsOfFunction(ops []store.Op, legID int64, function string) []store.Op {
	var own []store.Op
	for _, op := range ops {
		base := fmt.Sprintf("%s:%d:%s", op.Name, legID, function)
		if op.Key == base || strings.HasPrefix(op.Key, base+":t") {
			own = append(own, op)
		}
	}
	return own
}

// movedBefore says an earlier attempt moved this function's alias, or began to.
func (l *leg) movedBefore() bool {
	for _, op := range l.ops {
		if op.Name == OpUpdateAlias && (op.State == "done" || op.State == "intended") {
			return true
		}
	}
	return false
}

// save writes the checkpoint of the whole leg: what each function's leg holds.
func (m *many) save(ctx context.Context) error {
	cp := manyCheckpoint{Started: m.started, Package: m.src.identity, Functions: map[string]functionCheckpoint{}}
	for _, sub := range m.subs {
		cp.Functions[sub.plan.Lambda.Function] = functionCheckpoint{Version: sub.cp.Version, CodeSHA256: sub.cp.CodeSHA256, Settled: sub.cp.Settled}
	}
	return m.env.Checkpoint(ctx, cp)
}

func (m *many) hasAlias() bool {
	for _, sub := range m.subs {
		if sub.plan.Lambda.Alias != "" {
			return true
		}
	}
	return false
}

// deploy goes through the two phases. fresh says nothing was done before.
func (m *many) deploy(fresh bool) queue.Outcome {
	if fresh {
		// Another deployment may have moved an alias since planning: say so
		// before anything is changed on any function.
		for i, sub := range m.subs {
			if sub.plan.Lambda.Alias == "" {
				continue
			}
			if out := sub.checkAliasAsPlanned(); out != nil {
				return m.abort(i, m.outcome(*out))
			}
		}
	}
	for i, sub := range m.subs {
		if out := sub.deployCode(&m.results[i]); out != nil {
			return m.abort(i, m.outcome(*out))
		}
	}
	if !m.hasAlias() {
		m.env.Log("ok", m.noAliasSummary())
		return m.finish()
	}
	if m.revertBegun() {
		// An earlier attempt gave up moving forward: finish moving back, never forward again.
		state := "failed"
		if m.env.CancelRequested(m.ctx) {
			state = "cancelled"
		}
		return m.abort(m.failedMove(), queue.Outcome{State: state, FailureShort: "an earlier attempt moved the aliases back"})
	}
	for i, sub := range m.subs {
		alias := sub.plan.Lambda.Alias
		if alias == "" {
			continue
		}
		if out := sub.moveAlias(); out != nil {
			return m.abort(i, m.outcome(*out))
		}
		m.markMoved(i)
		sub.env.Log("ok", fmt.Sprintf("Alias %s now points at version %s.", alias, sub.version))
	}
	return m.finish()
}

// noAliasSummary says which functions had their code updated and which already
// held the package, for a step without aliases.
func (m *many) noAliasSummary() string {
	var updated, current []int
	for i := range m.subs {
		if m.results[i].Unchanged {
			current = append(current, i)
		} else {
			updated = append(updated, i)
		}
	}
	var parts []string
	if len(updated) > 0 {
		names, each := strings.Join(m.names(updated), ", "), "a version of each is published"
		if len(updated) == 1 {
			each = "a version of it is published"
		}
		parts = append(parts, fmt.Sprintf("The code of %s is updated and %s.", names, each))
	}
	if len(current) > 0 {
		verb := "was"
		if len(current) > 1 {
			verb = "were"
		}
		parts = append(parts, fmt.Sprintf("The code of %s %s already up to date (%s).", strings.Join(m.names(current), ", "), verb, m.subs[current[0]].sameAs()))
	}
	return strings.Join(parts, " ") + " The step has no alias, so no alias was moved and nothing can be restored."
}

// revertBegun says an earlier attempt began to move aliases back.
func (m *many) revertBegun() bool {
	for _, sub := range m.subs {
		if sub.hasOp(OpRevertAlias) {
			return true
		}
	}
	return false
}

// failedMove is the function whose move an earlier attempt recorded as failed, or -1.
func (m *many) failedMove() int {
	for i, sub := range m.subs {
		for _, op := range sub.ops {
			if op.Name == OpUpdateAlias && op.State == "failed" {
				return i
			}
		}
	}
	return -1
}

func (m *many) markMoved(i int) {
	for _, j := range m.moved {
		if j == i {
			return
		}
	}
	m.moved = append(m.moved, i)
}

// names are the function names of the given indexes (all when nil).
func (m *many) names(indexes []int) []string {
	var names []string
	if indexes == nil {
		for _, sub := range m.subs {
			names = append(names, sub.plan.Lambda.Function)
		}
		return names
	}
	for _, i := range indexes {
		names = append(names, m.subs[i].plan.Lambda.Function)
	}
	return names
}

// aliasesText says "the alias of a was <verb>" or "the aliases of a, b were <verb>".
func aliasesText(names []string, verb string) string {
	if len(names) == 1 {
		return "the alias of " + names[0] + " was " + verb
	}
	return "the aliases of " + strings.Join(names, ", ") + " were " + verb
}

// finish ends the leg succeeded, with the versions and the hash as outputs.
func (m *many) finish() queue.Outcome {
	for i := range m.subs {
		m.states[i] = stateSucceeded
	}
	out := m.end("succeeded", "", "")
	out.Result = m.resultJSON()
	versions := make([]string, 0, len(m.subs))
	var hashes []string
	for _, sub := range m.subs {
		name, _ := json.Marshal(sub.plan.Lambda.Function)
		version, _ := json.Marshal(sub.version)
		versions = append(versions, string(name)+":"+string(version))
		if !hasString(hashes, sub.put) {
			hashes = append(hashes, sub.put)
		}
	}
	// The functions hold the same package: one hash, unless they differ (then all, in order).
	out.Outputs = map[string]string{"versions": "{" + strings.Join(versions, ",") + "}", "code_sha256": strings.Join(hashes, ",")}
	return out
}

func hasString(list []string, s string) bool {
	for _, item := range list {
		if item == s {
			return true
		}
	}
	return false
}

func (m *many) resultJSON() []byte {
	res := Result{Region: m.plan.Lambdas[0].Region, Package: m.src.identity}
	for i, sub := range m.subs {
		target := sub.plan.Lambda
		res.Functions = append(res.Functions, FunctionResult{
			Function: target.Function, Alias: target.Alias, Version: sub.version, PreviousVersion: target.AliasVersion,
			CodeSHA256: sub.put, Unchanged: m.results[i].Unchanged, State: m.states[i], Detail: m.details[i],
		})
	}
	raw, _ := json.Marshal(res)
	return raw
}

// outcome is a function leg's outcome as the whole leg's: unresolved changes
// of the other functions make a failure unknown too.
func (m *many) outcome(out queue.Outcome) queue.Outcome {
	return m.end(out.State, out.FailureShort, out.FailureDetail)
}

// end builds the outcome. A failure that leaves an earlier attempt's change
// of any function unresolved is reported unknown.
func (m *many) end(state, short, detail string) queue.Outcome {
	if state == "failed" {
		for _, sub := range m.subs {
			if len(sub.pending) > 0 {
				state = "unknown"
			}
		}
	}
	return queue.Outcome{State: state, FailureShort: short, FailureDetail: detail}
}

// abort ends a leg that stopped at the function with index failed (-1: none in
// particular) with out. A failure or a cancel puts the aliases this leg moved
// back first; an unknown outcome leaves them, as nobody can tell what is in place.
func (m *many) abort(failed int, out queue.Outcome) queue.Outcome {
	short := out.FailureShort
	switch {
	case out.State == "cancelled":
		short = "cancelled"
	case failed >= 0:
		if name := m.subs[failed].plan.Lambda.Function; !strings.Contains(short, name) {
			short = fmt.Sprintf("function %s: %s", name, short)
		}
	}
	for i, sub := range m.subs {
		m.states[i], m.details[i] = stateNotMoved, ""
		if sub.version != "" {
			m.details[i] = "version " + sub.version + " is published; the alias was not moved"
		}
	}
	if failed >= 0 && out.State != "cancelled" {
		m.states[failed], m.details[failed] = stateFailed, out.FailureShort
		if out.State == "unknown" {
			m.states[failed] = stateUnknown
		}
	}

	var clauses []string
	state := out.State
	switch {
	case len(m.moved) > 0 && state != "unknown":
		back, stuck := m.moveBack()
		if len(back) > 0 {
			clauses = append(clauses, aliasesText(back, "moved back"))
		}
		if len(stuck) > 0 {
			state = "unknown"
			clauses = append(clauses, stuck...)
		}
	case len(m.moved) > 0:
		for _, i := range m.moved {
			m.states[i], m.details[i] = stateUnknown, "the alias was moved to version "+m.subs[i].version+" and was not moved back"
		}
		clauses = append(clauses, aliasesText(m.names(m.moved), "moved and was not moved back"))
	case !strings.Contains(short, "nothing was changed"):
		clauses = append(clauses, m.progress())
	}
	if len(clauses) > 0 {
		short += "; " + strings.Join(clauses, "; ")
	}
	level := "error"
	if state == "cancelled" {
		level = "warn"
	}
	m.env.Log(level, short+".")
	final := m.end(state, short, out.FailureDetail)
	final.Result = m.resultJSON()
	return final
}

// progress says what was done before a leg stopped without moving an alias.
func (m *many) progress() string {
	var published, updated []int
	for i, sub := range m.subs {
		switch {
		case sub.version != "":
			published = append(published, i)
		case sub.codeUpdated || sub.updateDone():
			updated = append(updated, i)
		}
	}
	var parts []string
	if len(published) > 0 {
		parts = append(parts, "the code of "+strings.Join(m.names(published), ", ")+" was updated and a version published")
	}
	if len(updated) > 0 {
		parts = append(parts, "the code of "+strings.Join(m.names(updated), ", ")+" was updated and no version was published")
	}
	if len(parts) == 0 {
		return "nothing was changed"
	}
	return strings.Join(parts, "; ") + "; no alias was moved"
}

// moveBack puts the aliases this leg moved back on the version they had, last
// moved first. It returns the functions put back and, for every alias that
// could not be put back, a sentence saying where it is.
func (m *many) moveBack() (back, stuck []string) {
	for _, env := range m.envs {
		env.ignoreCancel = true
	}
	for k := len(m.moved) - 1; k >= 0; k-- {
		i := m.moved[k]
		sub := m.subs[i]
		if where := m.revert(sub); where != "" {
			m.states[i], m.details[i] = stateUnknown, where
			stuck = append(stuck, fmt.Sprintf("the alias of %s could not be moved back: %s", sub.plan.Lambda.Function, where))
			continue
		}
		m.states[i], m.details[i] = stateMovedBack, "the alias was moved back to version "+sub.plan.Lambda.AliasVersion
		back = append([]string{sub.plan.Lambda.Function}, back...)
	}
	for _, env := range m.envs {
		env.ignoreCancel = false
	}
	return back, stuck
}

// errNotMovedBack is what a revert's needed returns for an alias that is
// neither on the version this leg set nor on the one it had.
var errNotMovedBack = errors.New("the alias points at another version")

// revert moves one function's alias from the version this leg set back to the
// version the plan saw. It returns "" when the alias is back (or already was),
// else where the alias is.
func (m *many) revert(sub *leg) string {
	target := sub.plan.Lambda
	function, alias := target.Function, target.Alias
	live, err := sub.readAlias(function, alias)
	switch {
	case err != nil:
		return "its position could not be read (" + codeOf(err) + ")"
	case live.version == target.AliasVersion:
		sub.env.Log("info", "The alias is on version "+target.AliasVersion+" already.")
		delete(sub.pending, OpUpdateAlias)
		delete(sub.pending, OpRevertAlias)
		return ""
	case live.version != sub.version || live.split:
		return "it points at version " + live.version + ", moved by someone else, and was left as it is"
	}
	needed := func() (bool, error) {
		now, err := sub.readAlias(function, alias)
		switch {
		case err != nil:
			return false, err
		case now.version == target.AliasVersion:
			return false, nil
		case now.version == sub.version && !now.split:
			return true, nil
		}
		return false, errNotMovedBack
	}
	call := func(ctx context.Context) (any, error) {
		_, err := sub.cl.Lambda.UpdateAlias(ctx, sub.aliasInput(function, alias, target.AliasVersion), singleAttempt)
		return map[string]string{"version": target.AliasVersion}, err
	}
	intent := map[string]string{"function": function, "region": target.Region, "alias": alias, "from": sub.version, "to": target.AliasVersion}
	if _, out := sub.change(1, OpRevertAlias, "move of the alias back", "lambda:UpdateAlias", intent, needed, call); out != nil {
		where := "it points at version " + sub.version + " as far as is known"
		if now, err := sub.readAlias(function, alias); err == nil {
			where = "it points at version " + now.version
		}
		sub.env.Log("error", "The alias could not be moved back: "+out.FailureShort+".")
		return where
	}
	delete(sub.pending, OpRevertAlias)
	delete(sub.pending, OpUpdateAlias)
	sub.env.Log("ok", fmt.Sprintf("Alias %s is back on version %s.", alias, target.AliasVersion))
	return ""
}
