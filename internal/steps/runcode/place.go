package runcode

import (
	"context"
	"fmt"
	"strconv"

	"github.com/aws/aws-sdk-go-v2/aws"

	"github.com/rcss-labs/yumdrake/internal/queue"
	"github.com/rcss-labs/yumdrake/internal/steps/resolve"
)

// sessionPrefix is the start of the session name of every role the runner
// assumes for a run (the same form ecs-run-task uses).
const sessionPrefix = "yumdrake-runner-run-"

// spotProvider is the capacity provider whose tasks Spot capacity may reclaim.
const spotProvider = "FARGATE_SPOT"

// defaultArchitecture is the CPU architecture of a task in a run location,
// which has no setting of its own: the runner's own setting when it has one.
const defaultArchitecture = "X86_64"

// place is where a leg's task runs and the clients that reach it: Yumdrake's
// own account (the runner's own identity and settings) for a step without
// run_in, a run location of the environment's account (its deployment role)
// for one with it. It is built once per leg; no call reads Deps.Config or
// Deps.ECS and Deps.Logs apart from it.
type place struct {
	cluster                 string
	subnets, securityGroups []string
	assignPublicIP          bool
	executionRole, taskRole string
	logGroup, region        string
	capacityProvider, arch  string
	ecs                     ECSAPI
	logs                    LogsAPI
	// location is the run location's name; empty for Yumdrake's own account.
	location string
}

// spot says whether Spot capacity may reclaim a task started here.
func (p place) spot() bool { return p.capacityProvider == spotProvider }

// where is how a message names the place when it is not Yumdrake's own account.
func (p place) where() string {
	if p.location == "" {
		return ""
	}
	return fmt.Sprintf(" in run location %q", p.location)
}

// ownPlace is Yumdrake's own account, from the runner's settings.
func (x *executor) ownPlace() place {
	cfg := x.d.Config
	return place{
		cluster: cfg.Cluster, subnets: cfg.Subnets, securityGroups: cfg.SecurityGroups, assignPublicIP: cfg.AssignPublicIP,
		executionRole: cfg.ExecutionRoleARN, taskRole: cfg.TaskRoleARN, logGroup: cfg.LogGroup, region: x.d.Region,
		capacityProvider: cfg.CapacityProvider, arch: cfg.CPUArchitecture,
		ecs: x.d.ECS, logs: x.d.Logs,
	}
}

// resolvePlace sets the leg's place: the own account's, or the run location
// the step names in the environment's account, as the run's inventory snapshot
// has it, reached with the deployment role of that account.
func (l *leg) resolvePlace() *queue.Outcome {
	if l.step.RunIn == "" {
		l.pl = l.x.ownPlace()
		return nil
	}
	name, account := l.step.RunIn, l.task.Run.AWSAccount
	// A task may already run in the location when another runner takes over a
	// leg that recorded its start (len(l.ops) > 0): then no failure ends the leg
	// as failed, since the task is neither followed nor stopped. A cancel can
	// also interrupt a transient failure, so those two end unknown as well.
	fail := func(transient bool, logText, short, detail string) *queue.Outcome {
		l.env.Log("error", logText)
		state := "failed"
		if len(l.ops) > 0 || (transient && l.ctx.Err() != nil) {
			state = "unknown"
		}
		out := end(state, short, detail)
		return &out
	}
	if l.x.d.Inventory == nil || l.x.d.AWS == nil {
		return fail(false, "This runner cannot reach run locations.", fmt.Sprintf("run location %q cannot be used on this runner", name), "the runner has no inventory or deployment credentials wired for run_in")
	}
	inventory, err := l.x.d.Inventory(l.ctx, l.task.Run.InventorySnapshotID)
	if err != nil {
		return fail(true, "The run's inventory snapshot could not be read.", "could not read the run's inventory snapshot", resolve.ErrorDetail("reading the inventory snapshot", err))
	}
	location, found := inventory.RunLocation(account, name)
	if !found {
		return fail(false, fmt.Sprintf("Account %s has no run location %q in the run's inventory snapshot.", account, name),
			fmt.Sprintf("account %s has no run location %q", account, name), "the inventory snapshot of the run has no such location")
	}
	cfg, err := l.x.d.AWS(l.ctx, account, location.Region, sessionPrefix+strconv.FormatInt(l.task.Run.ID, 10))
	if err != nil {
		return fail(true, fmt.Sprintf("Could not get credentials for account %s.", account), "could not get credentials for account "+account, resolve.ErrorDetail("sign-in", err))
	}
	ecsClient, logsClient := l.x.locationClients(cfg)
	arch := l.x.d.Config.CPUArchitecture
	if arch == "" {
		arch = defaultArchitecture
	}
	capacityProvider := location.CapacityProvider
	if capacityProvider == "" {
		capacityProvider = "FARGATE"
	}
	l.pl = place{
		cluster: location.Cluster, subnets: location.Subnets, securityGroups: location.SecurityGroups, assignPublicIP: location.AssignPublicIP,
		executionRole: location.ExecutionRole, taskRole: location.TaskRole, logGroup: location.LogGroup, region: location.Region,
		capacityProvider: capacityProvider, arch: arch, ecs: ecsClient, logs: logsClient, location: name,
	}
	l.env.Log("info", fmt.Sprintf("Running in run location %q of account %s (%s).", name, account, location.Region))
	return nil
}

// locationClients builds the ECS and Logs clients over the deployment
// credentials of a location; real ones unless Deps says otherwise.
func (x *executor) locationClients(cfg aws.Config) (ECSAPI, LogsAPI) {
	if x.d.LocationClients != nil {
		ecsClient, logsClient, _ := x.d.LocationClients(cfg)
		return ecsClient, logsClient
	}
	return NewECS(cfg), NewLogs(cfg)
}

// sessionKey carries the session name for the roles assumed to read secrets.
type sessionKey struct{}

// withSession returns a context in which a read of a secret of another account
// assumes its role under the session name of the run.
func withSession(ctx context.Context, runID int64) context.Context {
	return context.WithValue(ctx, sessionKey{}, sessionPrefix+strconv.FormatInt(runID, 10))
}
