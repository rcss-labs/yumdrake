package spec

import (
	"fmt"
	"slices"
	"sort"
	"strings"
)

// Reading from another connected account is open to every job. Changing one
// is not: a step that puts, deletes, publishes or invalidates in an account
// other than the run environment's own makes that account a foreign change
// account A, and the job must be allowed to run in it. E(A) is the set of
// environments of A whose label the job allows. The engine ties permission,
// approval and freezes to E(A); validation refuses a job whose E(A) is empty.

// ForeignEnvironment is an environment of a foreign change account that the
// job's labels allow.
type ForeignEnvironment struct {
	Name  string `json:"name"`
	Label string `json:"label"`
}

// ForeignChange is an AWS account other than the run environment's own that
// selected steps change, with the environments of that account the job may
// run in (E(A), sorted by name).
type ForeignChange struct {
	Account      string               `json:"account"`
	Steps        []string             `json:"steps"` // sorted, unique
	Environments []ForeignEnvironment `json:"environments"`
}

// ChosenService is one selected service of a run with the version it gets.
type ChosenService struct{ Group, Service, Version string }

// ChangeClass says what a step action can change, for the cross-account rule.
type ChangeClass string

const (
	// ChangesOwnAccountOnly: only the environment's own account (config copy, ECS).
	ChangesOwnAccountOnly ChangeClass = "own-account"
	// ChangesNoAccount: changes no AWS account through Yumdrake's deployment
	// roles (verify, run-code, terragrunt-plan and terragrunt-apply and the helm-*
	// steps, which run in a task of a run location under its own roles).
	ChangesNoAccount ChangeClass = "no-account"
	// ReadsOnly: reads, never writes (s3-action get).
	ReadsOnly ChangeClass = "reads-only"
	// MayChangeNamedAccount: may change an account the step names.
	MayChangeNamedAccount ChangeClass = "named-account"
)

// ChangeClass classifies the step's action. An action nobody classified is an
// error, so the rule fails closed when an action is added.
func (s Step) ChangeClass() (ChangeClass, error) {
	switch s.Use {
	case "copy-config", "ecr-promote", "ecs-deploy", "ecs-restart", "ecs-shutdown", "ecs-resume", "ec2-action", "ssm-command", "asg-action", "rds-action", "lambda-deploy", "lambda-invoke", ActionLambdaAlias, ActionLambdaShift, "restore-lambda", "events-rule", "ecs-scale", "ecs-run-task", "github-workflow", "http-request", "terraducktel-apply", "terraducktel-plan", "terraducktel-drift", ActionEKSNodegroup, ActionEKSAddon:
		return ChangesOwnAccountOnly, nil
	case "verify", "run-code", "git-checkout", "slack-message", "log-check", "approval", "run-job", ActionTerragruntPlan, ActionTerragruntApply, ActionHelmDiff, ActionHelmUpgrade, ActionHelmRollback, ActionHelmUninstall,
		ActionK8sJob, ActionK8sRestart, ActionK8sScale, ActionK8sShutdown, ActionK8sResume, ActionK8sWait, ActionK8sApply, ActionK8sCronJob:
		return ChangesNoAccount, nil
	case "s3-publish", "restore-publish", "cf-invalidation", "cf-origin", "restore-cf-origin", "route53-record", "restore-route53-record":
		return MayChangeNamedAccount, nil
	case UseSnykCheck:
		return ReadsOnly, nil // reads Snyk and the image's manifest; changes nothing
	case ActionLambdaCheck:
		return ReadsOnly, nil // reads CloudWatch metrics and alarms of the environment's own account
	case "s3-action":
		switch s.Do {
		case "get":
			return ReadsOnly, nil
		case "put", "delete":
			return MayChangeNamedAccount, nil
		}
	}
	return "", fmt.Errorf("action %q is not classified for the cross-account rule", s.Use)
}

// ChangedAccounts lists the account ids a filled-in step changes, as opposed
// to reads: an s3-action put (to_account) or delete (account), an s3-publish
// (to_account) and the account inside each distribution ARN of a cf-invalidation.
// An account left out names the environment's own account and is not listed.
func (s Step) ChangedAccounts() []string {
	if class, err := s.ChangeClass(); err != nil || class != MayChangeNamedAccount {
		return nil
	}
	var account string
	switch s.Use {
	case "cf-invalidation":
		var accounts []string
		for _, arn := range s.InvalidationDistributions() {
			if a, ok := DistributionAccount(arn); ok && !contains(accounts, a) {
				accounts = append(accounts, a)
			}
		}
		return accounts
	case "s3-action":
		switch s.Do {
		case "put":
			account = s.ToAccount
		case "delete":
			account = s.Account
		}
	case "s3-publish", "restore-publish":
		account = s.ToAccount
	case "cf-origin", "restore-cf-origin":
		account, _ = DistributionAccount(s.Distribution)
	case "route53-record", "restore-route53-record":
		account = s.ZoneAccount
	}
	if account == "" {
		return nil
	}
	return []string{account}
}

// EnvironmentsOfAccount is E(A): the environments of the account whose label
// the job allows, sorted by name.
func EnvironmentsOfAccount(job Job, inv Inventory, account string) []ForeignEnvironment {
	environments := []ForeignEnvironment{}
	for _, environment := range inv.Environments {
		if environment.AWSAccount == account && slices.Contains(job.Labels, environment.Label) {
			environments = append(environments, ForeignEnvironment{Name: environment.Name, Label: environment.Label})
		}
	}
	sort.Slice(environments, func(i, j int) bool { return environments[i].Name < environments[j].Name })
	return environments
}

// ForeignChanges works out the foreign change accounts of a run in the given
// environment: for every chosen service, the steps of the service's group,
// filled in for that service. Only chosen services count. It is a pure
// function of the job, the inventory and the selection, so the engine can
// recompute it from a run's pinned snapshots at any time. A step that does
// not fill in is an error: the caller must refuse rather than guess.
// The result is sorted by account; an account with no environment the job may
// run in is still listed, with no environments.
func ForeignChanges(job Job, inv Inventory, environment Environment, chosen []ChosenService) ([]ForeignChange, error) {
	return ForeignChangesWithInputs(job, inv, environment, chosen, nil)
}

// ForeignChangesWithInputs is ForeignChanges for a run whose job has inputs:
// steps are filled in with the run's input values.
func ForeignChangesWithInputs(job Job, inv Inventory, environment Environment, chosen []ChosenService, inputs map[string]string) ([]ForeignChange, error) {
	found := map[string]map[string]bool{}
	for _, c := range chosen {
		block := inv.Services[c.Service].Environments[environment.Name]
		values := PlaceholderValuesWithInputs(environment, c.Service, block.Vars, c.Version, "", inputs)
		for _, step := range job.AllSteps() {
			if step.Group != c.Group {
				continue
			}
			if _, err := step.ChangeClass(); err != nil {
				return nil, fmt.Errorf("step %q: %w", step.Name, err)
			}
			runs, err := step.RunsFor(block, values)
			if err != nil {
				return nil, fmt.Errorf("step %q for service %q: %w", step.Name, c.Service, err)
			}
			if !runs {
				continue // skipped for this service: it changes nothing there
			}
			expanded, err := step.Expand(values)
			if err != nil {
				return nil, fmt.Errorf("step %q for service %q: %w", step.Name, c.Service, err)
			}
			for _, account := range expanded.ChangedAccounts() {
				if account == environment.AWSAccount {
					continue
				}
				if found[account] == nil {
					found[account] = map[string]bool{}
				}
				found[account][step.Name] = true
			}
		}
	}
	accounts := make([]string, 0, len(found))
	for account := range found {
		accounts = append(accounts, account)
	}
	sort.Strings(accounts)
	changes := make([]ForeignChange, 0, len(accounts))
	for _, account := range accounts {
		steps := make([]string, 0, len(found[account]))
		for name := range found[account] {
			steps = append(steps, name)
		}
		sort.Strings(steps)
		changes = append(changes, ForeignChange{Account: account, Steps: steps, Environments: EnvironmentsOfAccount(job, inv, account)})
	}
	return changes, nil
}

// foreignChangeProblem collects, per step and account, the environments in
// which a step changes an account the job may not run in.
type foreignChangeProblem struct {
	line          int
	step, account string
	environments  []string
}

// foreignCheck holds what validateForeignChange needs about the job and the
// inventory, worked out once per validation instead of once per leg.
type foreignCheck struct {
	job      Job
	inv      Inventory
	accounts map[string]bool // the accounts of accounts.yaml
	mayRun   map[string]bool // per account, memoised: has an environment the job's labels allow
}

func newForeignCheck(job Job, inv Inventory, accounts map[string]bool) *foreignCheck {
	return &foreignCheck{job: job, inv: inv, accounts: accounts, mayRun: map[string]bool{}}
}

func (c *foreignCheck) jobMayRunIn(account string) bool {
	allowed, known := c.mayRun[account]
	if !known {
		allowed = len(EnvironmentsOfAccount(c.job, c.inv, account)) > 0
		c.mayRun[account] = allowed
	}
	return allowed
}

// validateForeignChange records that the step, run in the environment, changes
// the account, when it is a foreign account the job may not run in.
func validateForeignChange(found map[string]*foreignChangeProblem, check *foreignCheck, step Step, expanded Step, environment Environment) {
	for _, account := range expanded.ChangedAccounts() {
		if account == environment.AWSAccount || !check.accounts[account] {
			continue // own account; an unknown account is reported on its own
		}
		if check.jobMayRunIn(account) {
			continue
		}
		key := step.Name + "\x00" + account
		if found[key] == nil {
			found[key] = &foreignChangeProblem{line: step.Line, step: step.Name, account: account}
		}
		if !slices.Contains(found[key].environments, environment.Name) {
			found[key].environments = append(found[key].environments, environment.Name)
		}
	}
}

func reportForeignChanges(found map[string]*foreignChangeProblem, job Job, add addProblem) {
	keys := make([]string, 0, len(found))
	for key := range found {
		keys = append(keys, key)
	}
	sort.Strings(keys)
	for _, key := range keys {
		p := found[key]
		sort.Strings(p.environments)
		add(p.line, "step %q changes AWS account %s, but the job may not run in any environment of that account (its labels are %s); seen when it runs in %s",
			p.step, p.account, strings.Join(job.Labels, ", "), strings.Join(p.environments, ", "))
	}
}
