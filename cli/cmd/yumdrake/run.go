package main

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"os/signal"
	"sort"
	"strconv"
	"strings"
	"syscall"
	"time"

	"github.com/rcss-labs/yumdrake/cli/internal/apispec"
	"github.com/rcss-labs/yumdrake/cli/internal/cli"
)

const selectionHelp = `Choosing what to deploy:
  --env ENV              the environment (required)
  --set GROUP=VERSION    deploy the whole group at VERSION (repeatable)
  --set GROUP.SERVICE=VERSION
                         give one service of the group its own version
  --only NAME[,NAME]...  narrow the selection to these groups or services
  --latest               a group with no --set takes its newest common version
  --config-branch BRANCH read the env files from this branch of the config
                         repository, in every group that takes a version
  --config-branch GROUP=BRANCH
                         the same for one group (repeatable). Without it the
                         branch is named like the version. A branch that does
                         not exist fails the plan; it never falls back to dev.
Every name is checked against the job before anything is created.

Answering the job's inputs:
  --input NAME=VALUE     answer one of the job's inputs (repeatable); an input
                         left out takes its default, and the server refuses a
                         run that lacks a required one. Answers are not secret.
`

const planHelp = `usage: yumdrake plan JOB --env ENV [--set GROUP=VERSION]... [--set GROUP.SERVICE=VERSION]...
                     [--only NAME[,NAME]...] [--latest] [--config-branch [GROUP=]BRANCH]... [-o json]

Create a planned run and print its plan: the version changes, the config
changes (key names only, never values), the checks and any fallback
warnings, and the run number. The run is not started. Exit 0 when every check
passed, 1 when one failed.

` + selectionHelp + `
Example:
  yumdrake plan roll-backends --env dev-01 --set backends=1.4.2 --set workers=2.0.0
`

const runHelp = `usage: yumdrake run JOB --env ENV [--set GROUP=VERSION]... [--only NAME[,NAME]...]
                    [--latest] [--config-branch [GROUP=]BRANCH]... [--yes] [--watch] [--logs] [--wait-for-approval] [-o json]

Plan a run, print the plan, ask "Start this run? [y/N]" (unless --yes), start
it and, with --watch, follow it until it ends. Without a terminal and without
--yes the run is left planned and the exit code is 5.

` + selectionHelp + `
  --yes                  do not ask
  --watch                follow the run; the exit code is that of its final state
  --logs                 with --watch, print every log line
  --wait-for-approval    with --watch, wait for an approval instead of exiting 5

Exit codes: 0 succeeded, 1 failed, 3 partially succeeded, 4 cancelled, rejected,
expired or invalidated, 5 the run needs a person, 7 the server was not reachable.

Example:
  yumdrake run roll-backends --env dev-01 --set backends=1.4.2 --set workers=2.0.0 --yes --watch
`

const runsStartHelp = `usage: yumdrake runs start RUN [--watch] [--logs] [--wait-for-approval] [-o json]

Start a planned run. With --watch follow it as "yumdrake runs watch" does.

Example:
  yumdrake runs start 14 --watch
`

const runsWatchHelp = `usage: yumdrake runs watch RUN [--logs] [--wait-for-approval] [-o json]

Follow a run: one line for every change of the run and of each service, and
with --logs every log line. It ends when the run is final and exits with the
code for its state: 0 succeeded, 1 failed, 3 partially succeeded, 4 cancelled,
rejected, expired or invalidated. It exits 5 when the run needs a person
(approval, reconciliation, or it is only planned), unless --wait-for-approval
keeps it waiting for an approval. If the connection drops it reconnects and
carries on; after 2 minutes without a connection it exits 7. Ctrl-C stops
watching; the run continues and is never cancelled by this command.

Example:
  yumdrake runs watch 14 --logs
`

const runsCancelHelp = `usage: yumdrake runs cancel RUN [--yes] [-o json]

Ask the server to cancel a run. It asks first unless --yes; without a terminal
--yes is required.

Example:
  yumdrake runs cancel 14 --yes
`

const maxPlanWait = 5 * time.Minute

// selectionFlags are the flags that choose what a run deploys.
type selectionFlags struct {
	env    string
	sets   stringList
	only   stringList
	inputs stringList
	latest bool
	// configBranches are the --config-branch values: BRANCH or GROUP=BRANCH.
	configBranches stringList
}

func (sf *selectionFlags) register(c *commandFlags) {
	c.StringVar(&sf.env, "env", "", "the environment")
	c.Var(&sf.sets, "set", "GROUP=VERSION or GROUP.SERVICE=VERSION (repeatable)")
	c.Var(&sf.only, "only", "narrow to these groups or services (comma separated, repeatable)")
	c.Var(&sf.configBranches, "config-branch", "BRANCH or GROUP=BRANCH: read the env files from this branch of the config repository (repeatable)")
	c.Var(&sf.inputs, "input", "NAME=VALUE: an answer to one of the job's inputs (repeatable)")
	c.BoolVar(&sf.latest, "latest", false, "a group with no --set takes its newest common version")
}

// catchInterrupt makes Ctrl-C and SIGTERM end the session's context.
func (s *session) catchInterrupt() (stop func()) {
	ctx, stop := signal.NotifyContext(s.ctx, os.Interrupt, syscall.SIGTERM)
	s.ctx = ctx
	return stop
}

// runLink is the web address of a run.
func (s *session) runLink(id int64) string {
	return fmt.Sprintf("%s/runs/%d", strings.TrimRight(s.cfg.Server, "/"), id)
}

// exitForState is the exit code of a run in this state.
func exitForState(state string) int {
	switch state {
	case "succeeded":
		return cli.ExitOK
	case "failed":
		return cli.ExitFailed
	case "partially_succeeded":
		return cli.ExitPartial
	case "cancelled", "rejected", "expired", "invalidated":
		return cli.ExitStopped
	case "waiting_approval", "needs_reconciliation", "planned":
		return cli.ExitNeedsPerson
	}
	return cli.ExitOK // resolving, queued, running, cancelling: nothing is wrong yet
}

// planned is a run that was created, planned and fetched.
type planned struct {
	job     jobSummary
	run     runDetail
	plan    *manifest
	planRaw json.RawMessage
}

// planRun checks the selection against the job, creates a planned run, waits
// for its plan and fetches it.
func (s *session) planRun(jobID string, sf *selectionFlags) (*planned, error) {
	if sf.env == "" {
		return nil, usageError("--env ENV is required")
	}
	inputs, err := parseInputFlags(sf.inputs)
	if err != nil {
		return nil, err
	}
	job, err := s.findJob(jobID)
	if err != nil {
		return nil, err
	}
	var detail jobDetail
	if err := s.client.Do(s.ctx, http.MethodGet, "/api/v1/jobs/"+job.apiRef(), nil, &detail); err != nil {
		return nil, err
	}
	if detail.Definition == nil {
		return nil, usageError("job %q has no readable definition yet; run `yumdrake jobs show %s` to see its problems", jobID, jobID)
	}
	selection, err := buildSelection(*detail.Definition, sf.sets, sf.only, sf.latest, func(group string) (string, error) {
		return s.newestCommonVersion(job.apiRef(), sf.env, group)
	})
	if err != nil {
		return nil, err
	}
	if err := applyConfigBranches(*detail.Definition, selection, sf.configBranches); err != nil {
		return nil, err
	}
	body := map[string]any{"environment": sf.env, "selection": selection, "start": false}
	if len(inputs) > 0 {
		body["inputs"] = inputs
	}
	var created runDetail
	if err := s.client.Do(s.ctx, http.MethodPost, fmt.Sprintf("/api/v1/jobs/%s/runs", job.apiRef()), body, &created); err != nil {
		return nil, err
	}
	return s.planCreated(job, created.ID)
}

// planCreated waits for a created run to be planned and fetches its plan.
func (s *session) planCreated(job jobSummary, id int64) (*planned, error) {
	s.textf("Created run %d. Planning...\n", id)
	run, err := s.waitForPlan(id)
	if err != nil {
		if errors.Is(err, context.Canceled) {
			s.progressf("Run %d was created and is still being planned: yumdrake runs show %d\n", id, id)
		}
		return nil, err
	}
	p := &planned{job: job, run: run}
	err = s.client.Do(s.ctx, http.MethodGet, fmt.Sprintf("/api/v1/runs/%d/plan", run.ID), nil, &p.planRaw)
	var apiErr *cli.ExitError
	switch {
	case errors.As(err, &apiErr) && apiErr.Status == http.StatusNotFound:
		p.planRaw = nil // a run that failed before it had a plan
	case err != nil:
		return nil, err
	default:
		p.plan = &manifest{}
		if err := json.Unmarshal(p.planRaw, p.plan); err != nil {
			return nil, &cli.ExitError{Code: cli.ExitServer, Message: "the server's plan was not understood"}
		}
	}
	return p, nil
}

// newestCommonVersion is the first tag every service of the group has.
func (s *session) newestCommonVersion(jobRef, envName, group string) (string, error) {
	var versions jobVersions
	path := fmt.Sprintf("/api/v1/jobs/%s/versions?environment=%s", jobRef, url.QueryEscape(envName))
	if err := s.client.Do(s.ctx, http.MethodGet, path, nil, &versions); err != nil {
		return "", unsupportedOn404(err, "version lists")
	}
	g, ok := versions.Groups[group]
	if !ok || len(g.Common) == 0 {
		return "", errors.New("no tag exists that every service of the group has; choose one with --set")
	}
	return g.Common[0], nil
}

// waitForPlan polls until the run leaves "resolving".
func (s *session) waitForPlan(id int64) (runDetail, error) {
	deadline := s.e.Now().Add(maxPlanWait)
	for {
		_, run, err := s.getRun(id)
		if err != nil {
			return runDetail{}, err
		}
		if run.State != "resolving" {
			return run, nil
		}
		if !s.e.Now().Before(deadline) {
			return runDetail{}, &cli.ExitError{Code: cli.ExitServer,
				Message: fmt.Sprintf("run %d is still being planned after %s: yumdrake runs show %d", id, maxPlanWait, id)}
		}
		if err := s.e.Wait(s.ctx, time.Second); err != nil {
			return runDetail{}, err
		}
	}
}

// printPlan describes a plan for a person and returns the number of failed
// checks.
func (s *session) printPlan(p *planned) int {
	run := p.run
	s.textf("\nRun %d: %s in %s (%s), %s\n", run.ID, run.JobID, run.Environment, run.Label, run.State)
	if len(run.Inputs) > 0 {
		s.textf("Inputs:\n")
		for _, input := range run.Inputs {
			s.textf("  %s: %s\n", input.Title, input.Value)
		}
	}
	for _, change := range run.ForeignChanges {
		var where []string
		for _, env := range change.Environments {
			where = append(where, fmt.Sprintf("%s (%s)", env.Name, env.Label))
		}
		s.textf("Changes AWS account %s (step %s); it follows the environments %s\n", change.Account, strings.Join(change.Steps, ", "), strings.Join(where, ", "))
		if change.ApprovalReason != "" {
			s.textf("  %s\n", change.ApprovalReason)
		}
	}
	if p.plan == nil {
		s.textf("There is no plan: %s\n", orDash(run.EndReason))
		return 0
	}
	for _, svc := range p.plan.Services {
		s.textf("  %s (%s): %s\n", svc.Name, orDash(svc.Group), describeChange(svc))
		for _, step := range svc.Steps {
			s.textf("    step %s: %s\n", step.Name, describeStep(step))
			if step.Restore != nil {
				for _, left := range step.Restore.Left {
					s.textf("    WARNING: %s is not restored: %s\n", left.Key, left.Reason)
				}
				if more := step.Restore.LeftAlone - len(step.Restore.Left); more > 0 {
					s.textf("    WARNING: %d more files are not restored\n", more)
				}
			}
		}
		for _, c := range svc.Config {
			s.textf("    %s: %s%s%s\n", c.Name, orDash(c.Change), describeKeys(c.Keys), describeBranch(c))
			if c.Fallback {
				s.textf("    WARNING: %s uses the fallback branch %q because the version's branch does not exist\n", c.Name, c.Branch)
			}
			if c.NotRestored != "" {
				s.textf("    WARNING: %s is not restored: %s\n", c.Name, c.NotRestored)
			}
		}
	}
	var passed, failed, unverified, warnings int
	for _, c := range p.plan.Checks {
		switch c.Status {
		case "passed":
			passed++
		case "failed":
			failed++
		case "warning":
			warnings++
		default:
			unverified++
		}
	}
	s.textf("Checks: %d passed, %d failed, %d not verified", passed, failed, unverified)
	if warnings > 0 {
		s.textf(", %d warnings", warnings)
	}
	s.textf("\n")
	for _, c := range p.plan.Checks {
		if c.Status == "passed" {
			continue
		}
		label := "not verified"
		switch c.Status {
		case "failed":
			label = "FAILED"
		case "warning":
			label = "WARNING"
		}
		where := c.Name
		if c.Service != "" {
			where += " (" + c.Service + ")"
		}
		s.textf("  %s: %s", label, where)
		if c.Detail != "" {
			s.textf(": %s", c.Detail)
		}
		s.textf("\n")
	}
	return failed
}

// describeRetry is what follows a step's sentence when the step may be tried again.
func describeRetry(step apispec.StepPlan) string {
	if step.Retry == nil {
		return ""
	}
	wait := "without waiting"
	if step.Retry.Wait > 0 {
		wait = "waiting " + step.Retry.Wait.String() + " before each new try"
	}
	return fmt.Sprintf("; if it fails it is tried up to %d times in all, %s", step.Retry.Attempts, wait)
}

// describeStep says in a sentence what a generic-action step will do for a
// service, with the placeholders filled in, the accounts it uses and what the
// plan pinned or found, and when it may be tried again.
func describeStep(step apispec.StepPlan) string {
	return describeAction(step) + describeFillIn(step) + describeRetry(step) + describeAllowFailure(step)
}

// describeAllowFailure says a step's failure does not fail the run.
func describeAllowFailure(step apispec.StepPlan) string {
	if !step.AllowFailure {
		return ""
	}
	return "; if it fails the run goes on, and the steps that need it run anyway"
}

// describeFillIn says which fields of a step read an output of an earlier step:
// their values are not known until the run gets there.
func describeFillIn(step apispec.StepPlan) string {
	if len(step.FillIn) == 0 {
		return ""
	}
	return "; " + strings.Join(step.FillIn, ", ") + " is filled in during the run"
}

// shownOutputs reads a text the plan kept for the run to fill in: a doubled
// brace stands for one, and {steps.x.y} stays as written.
func shownOutputs(text string) string {
	return strings.NewReplacer("{{", "{", "}}", "}").Replace(text)
}

func describeAction(step apispec.StepPlan) string {
	if step.Unreadable {
		return "the plan could not read what this step works on; see the failed checks"
	}
	switch step.Use {
	case "s3-action":
		switch step.Do {
		case "get":
			return fmt.Sprintf("copy %s (read with account %s) into the workspace as %q; %s", step.From, orDash(step.FromAccount), step.To, describePinned(step))
		case "put":
			return fmt.Sprintf("copy workspace %q to %s (written with account %s)", step.From, step.To, orDash(step.ToAccount))
		case "delete":
			count := "the objects are not counted"
			if step.Matched != nil {
				count = fmt.Sprintf("%s (at most %d allowed)", describeCount(step.Matched.Count, step.Matched.TotalSize), step.MaxObjects)
			}
			return fmt.Sprintf("delete %s with account %s: %s", step.Target, orDash(step.Account), count)
		}
	case "ecr-promote":
		digest := strings.TrimPrefix(step.Digest, "sha256:")
		digest = "sha256:" + digest[:min(len(digest), 12)]
		text := fmt.Sprintf("copy %s (read with account %s, region %s) into %s: image %s, %s", step.From, orDash(step.FromAccount), orDash(step.FromRegion), step.To, digest, humanBytes(step.Bytes))
		if step.Outcome == "already there" {
			text += "; already there"
		}
		if step.Tag != "" {
			text += "; then tag " + step.Tag
		}
		return text
	case "git-checkout":
		commit := step.Commit
		if len(commit) > 12 {
			commit = commit[:12]
		}
		return fmt.Sprintf("check out %s@%s (commit %s) into the workspace as %q", step.Repo, step.Ref, commit, step.To)
	case "run-code":
		path := "the workspace root"
		if step.Path != "" {
			path = strconv.Quote(step.Path)
		}
		text := fmt.Sprintf("run %s in %s", step.Image, path)
		if len(step.Keep) > 0 {
			text += ", keep " + strings.Join(step.Keep, ", ")
		}
		names := make([]string, 0, len(step.Env))
		for name := range step.Env {
			names = append(names, name)
		}
		sort.Strings(names)
		for _, name := range names {
			text += fmt.Sprintf("; %s=%s", name, step.Env[name])
		}
		if step.CPU > 0 || step.Memory > 0 {
			text += fmt.Sprintf("; %d cpu units, %d MiB", step.CPU, step.Memory)
		}
		if step.Cache {
			text += "; cache on: an identical earlier build is reused"
		}
		if len(step.CodeSHA256) >= 12 {
			text += "; code sha256 " + step.CodeSHA256[:12] + " (the code is in the job definition)"
		}
		return text
	case "terragrunt-plan":
		return describeTerragrunt(step, false)
	case "terragrunt-apply":
		return describeTerragrunt(step, true)
	case "s3-publish":
		text := fmt.Sprintf("publish workspace %q to %s (written with account %s)", step.From, step.To, orDash(step.ToAccount))
		if step.Delete != nil && !*step.Delete {
			text += "; files not in the new tree are kept"
		} else {
			text += "; files not in the new tree are removed"
		}
		return text + "; the files to change are known after the build, when the step runs; the files it replaces or removes are saved first"
	case "restore-publish":
		if step.Restore == nil {
			return fmt.Sprintf("put the previous site at %s back", step.To)
		}
		text := fmt.Sprintf("put the site at %s back as run #%d found it (written with account %s)", step.To, step.Restore.SourceRun, orDash(step.ToAccount))
		return text + fmt.Sprintf(": %d files put back, %d removed, %d left alone because they changed since; the files it replaces or removes are saved first", step.Restore.PutBack, step.Restore.Remove, step.Restore.LeftAlone)
	case "cf-invalidation":
		target := step.Distribution
		if len(step.Distributions) > 0 {
			target = strings.Join(step.Distributions, ", ")
		}
		return fmt.Sprintf("invalidate %s on %s", strings.Join(step.Paths, ", "), target)
	case "cf-origin":
		return describeOrigin(step)
	case "route53-record":
		return describeRecord(step)
	case "restore-route53-record":
		return describeRestoreRecord(step)
	case "restore-cf-origin":
		if step.RestoreCFOrigin == nil {
			return "point the behaviour of the distribution back at its previous origin"
		}
		pin := step.RestoreCFOrigin
		return fmt.Sprintf("point behaviour %s of %s back at origin %s (run #%d switched it to origin %s); if somebody switched it since, it is left as it is",
			pin.Behaviour, step.Distribution, pin.BackTo, pin.SourceRun, pin.SetOrigin)
	case "ec2-action":
		return describeInstances(step)
	case "rds-action":
		return describeDatabases(step)
	case "ssm-command":
		return describeSSMCommand(step)
	case "asg-action":
		return describeGroups(step)
	case "eks-nodegroup":
		return describeEKSNodegroup(step) + "\n      " + notRestored
	case "eks-addon":
		return describeEKSAddon(step) + "\n      " + notRestored
	case "lambda-deploy":
		return describeLambdaDeploy(step)
	case "lambda-alias":
		return describeEachLambda(step, "move the alias of the function", describeLambdaAlias)
	case "lambda-shift":
		return describeEachLambda(step, "shift the alias of the function", describeLambdaShift)
	case "lambda-check":
		return describeEachLambda(step, "check the function", describeLambdaCheck)
	case "lambda-invoke":
		return describeLambdaInvoke(step)
	case "http-request":
		return describeHTTPRequest(step)
	case "restore-lambda":
		pins := step.RestoreLambdaTargets()
		if len(pins) == 0 {
			return "point the alias of the function back"
		}
		lines := make([]string, 0, len(pins))
		for _, pin := range pins {
			back := fmt.Sprintf("point alias %s of function %s in %s back at version %s", pin.Alias, pin.Function, pin.Region, pin.BackTo)
			if len(pin.BackToWeights) > 0 {
				back += " with the split " + splitWeightsText(pin.BackToWeights)
			}
			lines = append(lines, fmt.Sprintf("%s (run #%d moved it to version %s); if somebody moved the alias since, it is left as it is",
				back, pin.SourceRun, pin.SetVersion))
		}
		return strings.Join(lines, lambdaLineIndent)
	case "events-rule":
		return describeRules(step)
	case "ecs-scale":
		given := ""
		if step.Set != nil {
			given = sizeList(step.Set.Min, step.Set.Max, step.Set.Desired)
		}
		return "set the service to " + given + "\n      " + notRestored
	case "ecs-run-task":
		return describeRunTask(step)
	case "log-check":
		return describeLogCheck(step)
	case "github-workflow":
		return describeWorkflow(step)
	case "slack-message":
		text := step.Text
		if step.TextShown != "" {
			text = step.TextShown // the readable text; Text is the escaped one that is sent
		}
		if len(step.FillIn) > 0 {
			text = shownOutputs(text)
		}
		return fmt.Sprintf("post to %s: %q", step.Channel, text)
	case "verify":
		text := fmt.Sprintf("check that %s answers %d", step.URL, step.ExpectStatus)
		if step.Health {
			text = fmt.Sprintf("check the health address %s answers %d", step.URL, step.ExpectStatus)
		}
		if step.ExpectText != "" {
			text += fmt.Sprintf(" and contains %q", step.ExpectText)
		}
		return text
	}
	return step.Use
}

// describeLambdaDeploy says where the package comes from, which function it
// goes to and what Restore can do about it.
func describeLambdaDeploy(step apispec.StepPlan) string {
	targets := step.LambdaTargets()
	if len(targets) == 0 {
		return "deploy a Lambda function"
	}
	lines := make([]string, 0, len(targets))
	for _, fn := range targets {
		lines = append(lines, describeLambdaDeployOf(step, fn))
	}
	return strings.Join(lines, lambdaLineIndent)
}

// lambdaLineIndent starts each further line of a step that acts on several functions.
const lambdaLineIndent = "\n      "

// describeLambdaDeployOf is describeLambdaDeploy for one function of the step.
func describeLambdaDeployOf(step apispec.StepPlan, fn apispec.PlannedLambda) string {
	var source string
	switch {
	case step.From == "":
		source = "container image " + fn.Image
	case step.Source != nil && len(step.Source.Objects) == 1:
		object := step.Source.Objects[0]
		pin := "ETag " + object.ETag
		if object.VersionID != "" {
			pin = "version " + object.VersionID
		}
		source = fmt.Sprintf("%s (%s)", step.From, pin)
	case strings.HasPrefix(step.From, "s3://"):
		source = step.From
	default:
		source = fmt.Sprintf("workspace %q (zipped when the step runs, at most 50 MB)", step.From)
	}
	text := fmt.Sprintf("Deploy %s to function %s in %s (%s, code hash %s now)", source, fn.Function, fn.Region, strings.ToLower(fn.PackageType), orDash(fn.CodeSHA256))
	if fn.Alias == "" {
		return text + ". The new code replaces the function's current code and a version is published, but no alias is moved. Not covered by Restore."
	}
	return text + fmt.Sprintf(". A version is published and alias %s is moved from version %s to it; Restore points the alias back.", fn.Alias, orDash(fn.AliasVersion))
}

// describeEachLambda gives one line per function the step acts on, or the
// fallback when the plan pinned none.
func describeEachLambda(step apispec.StepPlan, fallback string, describe func(apispec.PlannedLambda) string) string {
	targets := step.LambdaTargets()
	if len(targets) == 0 {
		return fallback
	}
	lines := make([]string, 0, len(targets))
	for _, fn := range targets {
		lines = append(lines, describe(fn))
	}
	return strings.Join(lines, lambdaLineIndent)
}

// describeLambdaAlias says which version the alias moves from and to, and the split a move resets.
func describeLambdaAlias(fn apispec.PlannedLambda) string {
	if fn.InPlace {
		return describeLambdaInPlace(fn)
	}
	text := fmt.Sprintf("alias %s of %s: %s -> %s", fn.Alias, fn.Function, orDash(fn.AliasVersion), targetVersionText(fn))
	if len(fn.AliasWeights) > 0 {
		text += fmt.Sprintf(" and resets the split (%s)", splitWeightsText(fn.AliasWeights))
	}
	return text + "; Restore points it back"
}

// describeLambdaShift says the alias is moved in steps, the version it moves to, and how Restore undoes it.
func describeLambdaShift(fn apispec.PlannedLambda) string {
	if fn.InPlace {
		return describeLambdaInPlace(fn)
	}
	text := fmt.Sprintf("alias %s of %s: %s -> %s in steps", fn.Alias, fn.Function, orDash(fn.AliasVersion), targetVersionText(fn))
	return text + "; the new version is checked at each step, and Restore points it back"
}

// describeLambdaInPlace says the alias already points at the target alone, so the step changes nothing.
func describeLambdaInPlace(fn apispec.PlannedLambda) string {
	return fmt.Sprintf("alias %s of %s already on %s; nothing to change and no approval is asked", fn.Alias, fn.Function, targetVersionText(fn))
}

// splitWeightsText lists the traffic weights of a split by version, as "8: 10%, 9: 5%".
func splitWeightsText(weights map[string]float64) string {
	versions := make([]string, 0, len(weights))
	for version := range weights {
		versions = append(versions, version)
	}
	sort.Strings(versions)
	parts := make([]string, 0, len(versions))
	for _, version := range versions {
		parts = append(parts, fmt.Sprintf("%s: %.0f%%", version, weights[version]*100))
	}
	return strings.Join(parts, ", ")
}

// describeLambdaCheck says which alias or version the check reads.
func describeLambdaCheck(fn apispec.PlannedLambda) string {
	target := fn.Function + " (the whole function)"
	if fn.Qualifier != "" {
		target = fn.Function + ":" + fn.Qualifier
	}
	return fmt.Sprintf("checks %s in %s; reads CloudWatch only, changes nothing", target, fn.Region)
}

// targetVersionText is the version an alias move ends on: pinned, or the version of the step it follows.
func targetVersionText(fn apispec.PlannedLambda) string {
	if fn.TargetVersion != "" {
		return fn.TargetVersion
	}
	if fn.TargetStep != "" {
		return "the version of step " + fn.TargetStep
	}
	return "-"
}

// describeLambdaInvoke says which function is called, with what, and what counts as an answer.
func describeLambdaInvoke(step apispec.StepPlan) string {
	if step.Lambda == nil {
		return "call a Lambda function"
	}
	target := step.Lambda.Function
	if step.Qualifier != "" {
		target += ":" + step.Qualifier
	}
	payload := step.Payload
	if payload == "" {
		payload = "{}" // what the step sends when it has no payload
	}
	text := fmt.Sprintf("Call function %s in %s with %s", target, step.Lambda.Region, payload)
	if step.ExpectText != "" {
		text += fmt.Sprintf("; the answer must contain %q", step.ExpectText)
	}
	return text + "; a function error fails the step, and a call is never repeated. Not covered by Restore."
}

// describeHTTPRequest says exactly what is sent (never a secret value), what
// must come back and that the request is sent once, in the words of the web
// plan panel.
func describeHTTPRequest(step apispec.StepPlan) string {
	const indent = "\n      "
	lines := []string{step.Method + " " + step.URL}
	names := make([]string, 0, len(step.Headers))
	for name := range step.Headers {
		names = append(names, name)
	}
	sort.Strings(names)
	for _, name := range names {
		lines = append(lines, name+": "+step.Headers[name])
	}
	secrets := append([]apispec.PlannedSecret(nil), step.Secrets...)
	sort.Slice(secrets, func(i, j int) bool { return secrets[i].Env < secrets[j].Env })
	for _, secret := range secrets {
		lines = append(lines, secret.Env+" ← secret "+secret.Name)
	}
	if step.Body == "" {
		lines = append(lines, "No body is sent.")
	} else {
		lines = append(lines, "Body: "+step.Body)
	}
	expected := fmt.Sprintf("Expected: status %d", step.ExpectStatus)
	if step.ExpectText != "" {
		expected += fmt.Sprintf(" and the answer contains %q", step.ExpectText)
	}
	lines = append(lines, expected+".",
		"Sent once; an unanswered request is never repeated.",
		"It cannot be restored: to undo it, write the opposite request in on_failure.")
	return strings.Join(lines, indent)
}

// describeWorkflow says which workflow is started where, with which inputs.
func describeWorkflow(step apispec.StepPlan) string {
	names := make([]string, 0, len(step.Inputs))
	for name := range step.Inputs {
		names = append(names, name)
	}
	sort.Strings(names)
	inputs := "with no inputs"
	if len(names) > 0 {
		pairs := make([]string, len(names))
		for i, name := range names {
			pairs[i] = name + "=" + step.Inputs[name]
		}
		inputs = "with inputs " + strings.Join(pairs, ", ")
	}
	return fmt.Sprintf("Start workflow %s of %s at %s %s, and wait for its run; only a run that ends in success passes. A start that got no answer is never started twice. %s", step.Workflow, step.Repo, step.Ref, inputs, notRestored)
}

// notRestored ends the line of every EC2, RDS reboot and snapshot, Auto Scaling, EKS node group and add-on, ecs-scale and ecs-run-task step: a run of these is never offered a Restore.
// An RDS stop or start ends with its own line that says the same.
const notRestored = "Not covered by Restore."

func plural(n int, one, many string) string {
	if n == 1 {
		return fmt.Sprintf("%d %s", n, one)
	}
	return fmt.Sprintf("%d %s", n, many)
}

func describeInstances(step apispec.StepPlan) string {
	verb := map[string]string{"stop": "Stop", "start": "Start", "reboot": "Reboot"}[step.Do]
	if verb == "" {
		return step.Use
	}
	text := verb + " " + plural(len(step.Instances), "EC2 instance", "EC2 instances")
	for _, instance := range step.Instances {
		name := instance.ID
		if instance.Name != "" {
			name += " " + instance.Name
		}
		text += fmt.Sprintf("\n      %s, %s", name, instance.State)
	}
	return text + "\n      " + notRestored
}

func describeDatabases(step apispec.StepPlan) string {
	verb := map[string]string{"stop": "Stop", "start": "Start", "reboot": "Reboot", "snapshot": "Take a snapshot of"}[step.Do]
	if verb == "" {
		return step.Use
	}
	text := verb + " " + plural(len(step.Databases), "RDS database", "RDS databases")
	for _, database := range step.Databases {
		text += "\n      " + describeDatabase(step.Do, database)
		if step.Do == "snapshot" && database.Snapshots > 0 {
			text += "\n      " + plural(database.Snapshots, "snapshot taken by Yumdrake exists for "+database.ID, "snapshots taken by Yumdrake exist for "+database.ID)
		}
	}
	for _, member := range step.LeftOut {
		text += fmt.Sprintf("\n      %s is part of cluster %s; handled through the cluster", member.ID, member.Cluster)
	}
	switch step.Do {
	case "stop":
		return text + "\n      RDS starts a stopped database again by itself after 7 days; run this job at least weekly to keep it stopped." +
			"\n      Not covered by Restore; a job with do: start starts the databases again."
	case "start":
		return text + "\n      Not covered by Restore; a job with do: start starts the databases again."
	}
	return text + "\n      " + notRestored
}

// describeDatabase names one database with its kind, engine and state, and says what the step will do with it.
func describeDatabase(do string, database apispec.PinnedDatabase) string {
	name := database.ID + " (" + database.Kind
	if database.Engine != "" {
		name += ", " + database.Engine
	}
	name += ")"
	return fmt.Sprintf("%s, %s: %s", name, database.State, databaseAction(do, database))
}

func databaseAction(do string, database apispec.PinnedDatabase) string {
	switch do {
	case "stop":
		switch database.State {
		case "available":
			return "will be stopped"
		case "stopped":
			return "already stopped; left alone"
		case "stopping":
			return "already stopping; left alone"
		}
		return "will be stopped once it is available"
	case "start":
		switch database.State {
		case "stopped":
			return "will be started"
		case "stopping":
			return "will be started once it is stopped"
		}
		return "already running; left alone"
	case "reboot":
		return "will be rebooted"
	case "snapshot":
		return "snapshot " + database.Snapshot
	}
	return ""
}

// describeSSMCommand words an ssm-command step: how many instances run the
// command at once and for how long, each instance with its platform and ping
// status, the command lines as written and the env entries as written.
func describeSSMCommand(step apispec.StepPlan) string {
	text := fmt.Sprintf("Run a command on %s (%d at a time, timeout %s)", plural(len(step.Instances), "EC2 instance", "EC2 instances"), step.MaxConcurrency, step.CommandTimeout)
	for _, instance := range step.Instances {
		name := instance.ID
		if instance.Name != "" {
			name += " " + instance.Name
		}
		text += fmt.Sprintf("\n      %s, %s, %s, ping %s", name, instance.State, orDash(instance.Platform), orDash(instance.PingStatus))
	}
	for _, line := range strings.Split(strings.TrimRight(step.Shell, "\n"), "\n") {
		text += "\n      " + line
	}
	names := make([]string, 0, len(step.Env))
	for name := range step.Env {
		names = append(names, name)
	}
	sort.Strings(names)
	for _, name := range names {
		text += fmt.Sprintf("\n      %s=%s", name, step.Env[name])
	}
	return text + "\n      Runs as root on each instance. Not restorable."
}

// ruleKind is how a rule says when it fires.
func ruleKind(rule apispec.PinnedRule) string {
	if rule.Schedule != "" {
		return rule.Schedule
	}
	return "event pattern"
}

// describeRules lists the rules of an events-rule step with what happens to
// each. The words follow the executor: disable acts on enabled rules, enable
// only on rules that carry the yumdrake:resume tag.
func describeRules(step apispec.StepPlan) string {
	verb := map[string]string{"disable": "Disable", "enable": "Enable"}[step.Do]
	if verb == "" {
		return step.Use
	}
	text := verb + " " + plural(len(step.Rules), "EventBridge rule", "EventBridge rules") + " on bus " + step.Bus
	for _, rule := range step.Rules {
		state := strings.ToLower(rule.State)
		what := "left as it is"
		switch {
		case step.Do == "disable" && rule.State != "DISABLED":
			what = "will be disabled and tagged yumdrake:resume"
		case step.Do == "disable" && rule.Resume:
			what += " (Yumdrake disabled it earlier)"
		case step.Do == "enable" && rule.Resume:
			what = "will be enabled and its tag removed"
		case step.Do == "enable" && rule.State == "DISABLED":
			what += " (not disabled by Yumdrake)"
		}
		text += fmt.Sprintf("\n      %s, %s, %s: %s", rule.Name, state, ruleKind(rule), what)
	}
	if len(step.ManagedRules) > 0 {
		text += "\n      left alone because an AWS service manages them: " + strings.Join(step.ManagedRules, ", ")
	}
	for _, rule := range step.UnsupportedRules {
		text += fmt.Sprintf("\n      %s is in state %s: left alone, its state cannot be put back by enabling it", rule.Name, rule.State)
	}
	return text + "\n      Not covered by Restore; a job with do: enable switches the rules back on."
}

func sizeList(min, max, desired *int32) string {
	var parts []string
	for _, p := range []struct {
		name  string
		value *int32
	}{{"min", min}, {"max", max}, {"desired", desired}} {
		if p.value != nil {
			parts = append(parts, fmt.Sprintf("%s %d", p.name, *p.value))
		}
	}
	return strings.Join(parts, ", ")
}

// describeRunTask words an ecs-run-task step: the command as a list (JSON, so
// the item boundaries are plain), the container and the revision it runs. A
// step with an entrypoint runs a one-off revision registered for it.
func describeRunTask(step apispec.StepPlan) string {
	command, _ := json.Marshal(step.Command)
	name := step.TaskDefinition
	if i := strings.LastIndex(name, "task-definition/"); i >= 0 {
		name = name[i+len("task-definition/"):]
	}
	revision := fmt.Sprintf("task definition %s as it is now", name)
	if step.NewRevision {
		revision = fmt.Sprintf("a new revision of %s with image %s", name, step.Image)
	}
	if len(step.Entrypoint) > 0 {
		entrypoint, _ := json.Marshal(step.Entrypoint)
		if !step.NewRevision {
			revision = fmt.Sprintf("a copy of %s", name)
		}
		return fmt.Sprintf("run %s in container %q\n      Entrypoint: %s\n      Runs %s\n      a one-off task definition revision is registered for this task\n      %s",
			command, step.Container, entrypoint, revision, notRestored)
	}
	return fmt.Sprintf("run %s in container %q\n      Runs %s\n      %s", command, step.Container, revision, notRestored)
}

// describeLogCheck words a log-check step: the limit, the watch, where the log
// groups come from and what reaches the run log.
func describeLogCheck(step apispec.StepPlan) string {
	limit := "any line matches"
	if step.MaxMatches > 0 {
		limit = "more than " + plural(step.MaxMatches, "line", "lines") + " match"
	}
	var groups []string
	for _, g := range step.LogGroups {
		groups = append(groups, fmt.Sprintf("%s (%s)", g.Group, g.Region))
	}
	where := "Log group: " + strings.Join(groups, ", ")
	if len(groups) > 1 {
		where = "Log groups: " + strings.Join(groups, ", ")
	}
	if step.LogsFromTaskDefinition {
		where = "Log groups: read from the service's task definition when the step starts; "
		if len(groups) > 0 {
			where += "found there now: " + strings.Join(groups, ", ")
		} else {
			where += "none found there now; the step fails if there is still none when it starts"
		}
	}
	return fmt.Sprintf("watch the log for %s and fail if %s %q\n      %s\n      The first 5 matching lines are copied into the run log, which everyone who can see the run can read.", step.Watch, limit, step.Pattern, where)
}

func describeGroups(step apispec.StepPlan) string {
	var lines []string
	for _, group := range step.Groups {
		now := sizeList(&group.Min, &group.Max, &group.Desired)
		switch step.Do {
		case "stop":
			lines = append(lines, fmt.Sprintf("Stop Auto Scaling group %s (now %s)", group.Name, now))
		case "start":
			switch {
			case group.Recorded != nil:
				lines = append(lines, fmt.Sprintf("Start %s at the recorded sizes (%s)", group.Name, sizeList(group.Recorded.Min, group.Recorded.Max, group.Recorded.Desired)))
			case group.Desired > 0:
				lines = append(lines, fmt.Sprintf("Leave %s alone: nothing was recorded and it already wants %s", group.Name, plural(int(group.Desired), "instance", "instances")))
			case step.Count > 0:
				lines = append(lines, fmt.Sprintf("Start %s with %s (nothing was recorded; now %s)", group.Name, plural(step.Count, "instance", "instances"), now))
			default:
				lines = append(lines, fmt.Sprintf("Start %s (nothing was recorded; now %s)", group.Name, now))
			}
		case "set":
			given := ""
			if step.Set != nil {
				given = sizeList(step.Set.Min, step.Set.Max, step.Set.Desired)
			}
			lines = append(lines, fmt.Sprintf("Set %s to %s (now %s)", group.Name, given, now))
		case "refresh":
			lines = append(lines, "Refresh the instances of "+group.Name)
		default:
			return step.Use
		}
	}
	if len(lines) == 0 {
		return step.Use
	}
	return strings.Join(lines, "\n      ") + "\n      " + notRestored
}

// describeEKSNodegroup says which node group changes to what, and what it is
// now when the plan read it.
func describeEKSNodegroup(step apispec.StepPlan) string {
	pin := step.EKS
	if pin == nil {
		return "update the node group"
	}
	switch pin.Do {
	case "update-version":
		return describeNodegroupVersion(pin) + inPlaceSuffix(pin)
	case "scale":
		return describeNodegroupSizes(pin) + inPlaceSuffix(pin)
	}
	return step.Use
}

func describeNodegroupVersion(pin *apispec.PlannedEKS) string {
	target := "release " + pin.ReleaseVersion
	switch {
	case pin.KubernetesVersion != "" && pin.ReleaseVersion != "":
		target = "Kubernetes " + pin.KubernetesVersion + ", release " + pin.ReleaseVersion
	case pin.KubernetesVersion != "":
		target = "Kubernetes " + pin.KubernetesVersion
	}
	text := fmt.Sprintf("update node group %s of cluster %s to %s", pin.Nodegroup, pin.Cluster, target)
	if current := pin.Current; current != nil {
		now := "now release " + current.ReleaseVersion
		if pin.KubernetesVersion != "" {
			now = "now " + current.Version + ", release " + current.ReleaseVersion
		}
		text += " (" + now + ")"
	}
	return text
}

func describeNodegroupSizes(pin *apispec.PlannedEKS) string {
	text := fmt.Sprintf("scale node group %s of cluster %s to %s", pin.Nodegroup, pin.Cluster, sizeList(pin.Min, pin.Max, pin.Desired))
	if current := pin.Current; current != nil {
		minSize, maxSize, desiredSize := current.Min, current.Max, current.Desired
		text += " (now " + sizeList(&minSize, &maxSize, &desiredSize) + ")"
	}
	return text
}

// describeEKSAddon says which add-on changes to which version, what it is now
// and how conflicts with changes made in the cluster are resolved.
func describeEKSAddon(step apispec.StepPlan) string {
	pin := step.EKS
	if pin == nil {
		return "update the add-on"
	}
	text := fmt.Sprintf("update add-on %s of cluster %s to %s", pin.Addon, pin.Cluster, pin.Version)
	var details []string
	if pin.CurrentVersion != "" {
		details = append(details, "now "+pin.CurrentVersion)
	}
	if pin.ResolveConflicts != "" {
		details = append(details, "conflicts: "+pin.ResolveConflicts)
	}
	if len(details) > 0 {
		text += " (" + strings.Join(details, "; ") + ")"
	}
	return text + inPlaceSuffix(pin)
}

func inPlaceSuffix(pin *apispec.PlannedEKS) string {
	if pin.InPlace {
		return "; already in place, nothing will change"
	}
	return ""
}

func describePinned(step apispec.StepPlan) string {
	if step.Source == nil {
		return "nothing pinned"
	}
	if step.Source.Prefix {
		return describeCount(step.Source.Count, step.Source.TotalSize) + " under " + step.From
	}
	return describeCount(step.Source.Count, step.Source.TotalSize)
}

func describeCount(count int, size int64) string {
	noun := "objects"
	if count == 1 {
		noun = "object"
	}
	return fmt.Sprintf("%d %s, %s", count, noun, humanBytes(size))
}

// humanBytes writes a size the way the web app does: bytes, then KiB, MiB, GiB.
func humanBytes(n int64) string {
	const unit = 1024
	if n < unit {
		return fmt.Sprintf("%d B", n)
	}
	value, suffix := float64(n), []string{"KiB", "MiB", "GiB", "TiB"}
	for i := range suffix {
		value /= unit
		if value < unit || i == len(suffix)-1 {
			return fmt.Sprintf("%.1f %s", value, suffix[i])
		}
	}
	return fmt.Sprintf("%d B", n)
}

func describeChange(svc manifestService) string {
	if svc.Version == "" && svc.TargetTaskDefinition != "" {
		return fmt.Sprintf("task definition %s -> %s", orDash(svc.PreviousTaskDefinition), svc.TargetTaskDefinition)
	}
	if svc.Version == "" { // a service of a group that deploys no version
		return "no version change"
	}
	if svc.PreviousVersion == "" && svc.PreviousTaskDefinition == "" { // not an ECS service: nothing runs to compare with
		return "version " + svc.Version
	}
	previous := svc.PreviousVersion
	if previous == "" {
		previous = "unknown"
	}
	return previous + " -> " + svc.Version
}

func describeKeys(k *keyDiff) string {
	if k == nil {
		return ""
	}
	var parts []string
	for _, group := range []struct {
		word  string
		names []string
	}{{"added", k.Added}, {"removed", k.Removed}, {"changed", k.Changed}} {
		if len(group.names) > 0 {
			parts = append(parts, group.word+" "+strings.Join(group.names, ", "))
		}
	}
	if len(parts) == 0 {
		return ""
	}
	return " (" + strings.Join(parts, "; ") + ")"
}

// planResult is the JSON of plan and run: the run and its plan.
func planResult(run any, planRaw json.RawMessage) map[string]any {
	out := map[string]any{"run": run, "plan": nil}
	if planRaw != nil {
		out["plan"] = planRaw
	}
	return out
}

// notStarted is the JSON of a run that was planned and then left alone (no
// terminal, or the question was declined): the plan document and
// "started": false, so a script can tell it from a started run.
func notStarted(p *planned) map[string]any {
	out := planResult(p.run, p.planRaw)
	out["started"] = false
	return out
}

// planExitCode is the exit code for a plan: 1 for a failed check.
func planExitCode(p *planned, failedChecks int) int {
	switch {
	case failedChecks > 0:
		return cli.ExitFailed
	case p.run.State != "planned":
		return exitForState(p.run.State)
	}
	return cli.ExitOK
}

func planCmd(args []string, stdout, stderr io.Writer, e env) int {
	flags := newAPIFlags("plan", planHelp)
	var sf selectionFlags
	sf.register(flags.commandFlags)
	positional, code, done := flags.parseArgs(args, stdout, stderr)
	if done {
		return code
	}
	if code, ok := needArgs(flags.commandFlags, positional, stderr, 1, "plan needs one JOB"); !ok {
		return code
	}
	s, err := e.openSession(flags, stdout, stderr)
	if err != nil {
		return fail(stderr, err)
	}
	stop := s.catchInterrupt()
	defer stop()
	p, err := s.planRun(positional[0], &sf)
	if err != nil {
		return fail(stderr, err)
	}
	failed := s.printPlan(p)
	if p.run.State == "planned" {
		s.textf("\nRun %d is planned, not started. Start it within an hour: yumdrake runs start %d\n%s\n", p.run.ID, p.run.ID, s.runLink(p.run.ID))
	}
	if s.json() {
		_ = cli.WriteJSON(stdout, planResult(p.run, p.planRaw))
	}
	return planExitCode(p, failed)
}

// confirm asks a yes or no question on standard error and reads the answer
// from standard input. The default is no.
func (s *session) confirm(question string) (bool, error) {
	_, _ = fmt.Fprintf(s.stderr, "%s [y/N] ", question)
	// The read cannot be interrupted, so it runs on its own goroutine and the
	// wait ends with the context. An abandoned read ends with the process.
	answer := make(chan string, 1)
	go func() {
		line, _ := bufio.NewReader(io.LimitReader(s.e.Stdin, 1024)).ReadString('\n')
		answer <- line
	}()
	select {
	case <-s.ctx.Done():
		return false, s.ctx.Err()
	case line := <-answer:
		switch strings.ToLower(strings.TrimSpace(line)) {
		case "y", "yes":
			return true, nil
		}
		return false, nil
	}
}

// interrupted ends a command whose prompt was cut short by Ctrl-C: the cursor
// moves to a fresh line and the exit code is the usual 130.
func (s *session) interrupted() int {
	_, _ = fmt.Fprintln(s.stderr)
	return exitInterrupted
}

func runCmd(args []string, stdout, stderr io.Writer, e env) int {
	flags := newAPIFlags("run", runHelp)
	var sf selectionFlags
	sf.register(flags.commandFlags)
	var yes bool
	var watch watchFlags
	flags.BoolVar(&yes, "yes", false, "do not ask before starting")
	watch.register(flags.commandFlags)
	positional, code, done := flags.parseArgs(args, stdout, stderr)
	if done {
		return code
	}
	if code, ok := needArgs(flags.commandFlags, positional, stderr, 1, "run needs one JOB"); !ok {
		return code
	}
	s, err := e.openSession(flags, stdout, stderr)
	if err != nil {
		return fail(stderr, err)
	}
	stop := s.catchInterrupt()
	defer stop()
	p, err := s.planRun(positional[0], &sf)
	if err != nil {
		return fail(stderr, err)
	}
	return s.confirmAndStart(p, yes, watch)
}

// confirmAndStart prints a plan, asks whether to start it (unless yes) and
// starts and follows the run as asked. A run that failed its checks is not
// started. Without a terminal and without yes the run is left planned.
func (s *session) confirmAndStart(p *planned, yes bool, watch watchFlags) int {
	failed := s.printPlan(p)
	if code := planExitCode(p, failed); code != cli.ExitOK {
		if s.json() {
			_ = cli.WriteJSON(s.stdout, planResult(p.run, p.planRaw))
		}
		return code
	}
	id := p.run.ID
	if !yes {
		if !s.e.StdinIsTerminal {
			s.progressf("Run %d is planned and was not started, because there is no terminal to ask and --yes was not given.\nStart it with: yumdrake runs start %d\n%s\n", id, id, s.runLink(id))
			if s.json() {
				_ = cli.WriteJSON(s.stdout, notStarted(p))
			}
			return cli.ExitNeedsPerson
		}
		ok, err := s.confirm("Start this run?")
		if err != nil {
			return s.interrupted()
		}
		if !ok {
			s.progressf("Not started. Run %d stays planned for an hour: yumdrake runs start %d\n", id, id)
			if s.json() {
				_ = cli.WriteJSON(s.stdout, notStarted(p))
			}
			return cli.ExitNeedsPerson
		}
	}
	return s.startAndFollow(id, watch)
}

// startAndFollow starts a planned run and, with --watch, follows it.
func (s *session) startAndFollow(id int64, watch watchFlags) int {
	var started json.RawMessage
	if err := s.client.Do(s.ctx, http.MethodPost, fmt.Sprintf("/api/v1/runs/%d/start", id), struct{}{}, &started); err != nil {
		return fail(s.stderr, err)
	}
	var run runDetail
	if err := json.Unmarshal(started, &run); err != nil {
		return fail(s.stderr, &cli.ExitError{Code: cli.ExitServer, Message: "the server's answer was not understood"})
	}
	s.textf("Run %d started: %s\n", id, run.State)
	if watch.watch {
		return s.watchRun(id, watch.options())
	}
	if run.State == "waiting_approval" {
		s.printApprovalNeeded(run.ID, run.Label)
	} else {
		s.textf("Watch it: yumdrake runs watch %d\n%s\n", id, s.runLink(id))
	}
	if s.json() {
		_ = cli.WriteJSON(s.stdout, started)
	}
	return exitForState(run.State)
}

// printApprovalNeeded explains who must act. The server does not say who may
// approve, so the explanation names the rule.
func (s *session) printApprovalNeeded(id int64, label string) {
	s.progressf("Run %d is waiting for approval. Someone other than the person who started it, with the approve permission for %s environments, must approve it:\n  %s\nThey can run: yumdrake approvals approve %d\nThen follow the run with: yumdrake runs watch %d\n",
		id, orDash(label), s.runLink(id), id, id)
}

// watchFlags are the flags of every command that can follow a run.
type watchFlags struct {
	watch, logs, waitForApproval bool
}

func (w *watchFlags) register(c *commandFlags) {
	c.BoolVar(&w.watch, "watch", false, "follow the run until it ends")
	c.BoolVar(&w.logs, "logs", false, "with --watch, print every log line")
	c.BoolVar(&w.waitForApproval, "wait-for-approval", false, "with --watch, wait for an approval instead of exiting 5")
}

func (w watchFlags) options() watchOptions {
	return watchOptions{logs: w.logs, waitForApproval: w.waitForApproval}
}

func runsStart(args []string, stdout, stderr io.Writer, e env) int {
	flags := newAPIFlags("runs start", runsStartHelp)
	var watch watchFlags
	watch.register(flags.commandFlags)
	positional, code, done := flags.parseArgs(args, stdout, stderr)
	if done {
		return code
	}
	if code, ok := needArgs(flags.commandFlags, positional, stderr, 1, "runs start needs one RUN"); !ok {
		return code
	}
	id, err := parseRunID(positional[0])
	if err != nil {
		return fail(stderr, err)
	}
	s, err := e.openSession(flags, stdout, stderr)
	if err != nil {
		return fail(stderr, err)
	}
	stop := s.catchInterrupt()
	defer stop()
	return s.startAndFollow(id, watch)
}

func runsWatch(args []string, stdout, stderr io.Writer, e env) int {
	flags := newAPIFlags("runs watch", runsWatchHelp)
	var watch watchFlags
	flags.BoolVar(&watch.logs, "logs", false, "print every log line")
	flags.BoolVar(&watch.waitForApproval, "wait-for-approval", false, "wait for an approval instead of exiting 5")
	positional, code, done := flags.parseArgs(args, stdout, stderr)
	if done {
		return code
	}
	if code, ok := needArgs(flags.commandFlags, positional, stderr, 1, "runs watch needs one RUN"); !ok {
		return code
	}
	id, err := parseRunID(positional[0])
	if err != nil {
		return fail(stderr, err)
	}
	s, err := e.openSession(flags, stdout, stderr)
	if err != nil {
		return fail(stderr, err)
	}
	stop := s.catchInterrupt()
	defer stop()
	return s.watchRun(id, watch.options())
}

func runsCancel(args []string, stdout, stderr io.Writer, e env) int {
	flags := newAPIFlags("runs cancel", runsCancelHelp)
	var yes bool
	flags.BoolVar(&yes, "yes", false, "do not ask")
	positional, code, done := flags.parseArgs(args, stdout, stderr)
	if done {
		return code
	}
	if code, ok := needArgs(flags.commandFlags, positional, stderr, 1, "runs cancel needs one RUN"); !ok {
		return code
	}
	id, err := parseRunID(positional[0])
	if err != nil {
		return fail(stderr, err)
	}
	s, err := e.openSession(flags, stdout, stderr)
	if err != nil {
		return fail(stderr, err)
	}
	if !yes {
		if !e.StdinIsTerminal {
			return fail(stderr, usageError("there is no terminal to ask on: pass --yes to cancel run %d", id))
		}
		ok, err := s.confirm(fmt.Sprintf("Cancel run %d?", id))
		if err != nil {
			return s.interrupted()
		}
		if !ok {
			s.progressf("Not cancelled.\n")
			return cli.ExitFailed
		}
	}
	var raw json.RawMessage
	if err := s.client.Do(s.ctx, http.MethodPost, fmt.Sprintf("/api/v1/runs/%d/cancel", id), struct{}{}, &raw); err != nil {
		return fail(stderr, err)
	}
	var run runDetail
	_ = json.Unmarshal(raw, &run)
	if s.json() {
		_ = cli.WriteJSON(stdout, raw)
		return exitOK
	}
	s.printf("Run %d: cancel requested (%s). Follow it: yumdrake runs watch %d\n", id, run.State, id)
	return exitOK
}

// describeTerragrunt says what a terragrunt-plan or terragrunt-apply step runs
// and the settings the plan pinned, separated by semicolons like run-code.
func describeTerragrunt(step apispec.StepPlan, applies bool) string {
	pinned := step.Terragrunt
	if pinned == nil {
		return "the plan pinned no settings for this step"
	}
	verb, scope := "plan", fmt.Sprintf("unit %q", pinned.Path)
	if applies {
		verb = "apply"
	}
	if pinned.All {
		scope = fmt.Sprintf("every unit under %q", pinned.Path)
	}
	parts := []string{fmt.Sprintf("%s %s in folder %q", verb, scope, pinned.From)}
	if pinned.Repo != "" {
		repository := "repository " + pinned.Repo
		if len(pinned.Commit) >= 12 {
			repository += " at " + pinned.Commit[:12]
		}
		parts = append(parts, repository)
	}
	run := "run in " + pinned.RunIn
	if pinned.Region != "" {
		run += ", region " + pinned.Region
	}
	parts = append(parts, run, "image "+pinned.Image)
	if pinned.CPU > 0 || pinned.Memory > 0 {
		parts = append(parts, fmt.Sprintf("%d cpu units, %d MiB", pinned.CPU, pinned.Memory))
	}
	if pinned.All {
		parts = append(parts, fmt.Sprintf("parallelism %d at a time", pinned.Parallelism))
	}
	timeouts := "plan timeout " + pinned.PlanTimeout.String()
	if applies {
		timeouts += ", apply timeout " + pinned.ApplyTimeout.String()
		if pinned.AllowDestroy {
			parts = append(parts, "destroy allowed")
		} else {
			parts = append(parts, "destroy refused")
		}
	}
	parts = append(parts, timeouts)
	if pinned.Expect == "no-changes" {
		parts = append(parts, "expect no changes")
	}
	if len(pinned.Outputs) > 0 {
		parts = append(parts, "outputs "+strings.Join(pinned.Outputs, ", "))
	}
	if pinned.Retention == "run" {
		parts = append(parts, "plan files deleted at the end of the run")
	} else {
		parts = append(parts, "plan files deleted at the end of the step")
	}
	return strings.Join(parts, "; ")
}

// describeRecord is the plan line of a route53-record step: the zone, then the
// weights or the alias target now and after, or that the record already is as wanted.
func describeRecord(step apispec.StepPlan) string {
	pin := step.Route53
	if pin == nil {
		return "change the weights or alias target of a record in a hosted zone"
	}
	zoneKind := "public"
	if pin.Private {
		zoneKind = "private"
	}
	lines := []string{fmt.Sprintf("zone %s (%s, %s, account %s)", pin.ZoneName, pin.Zone, zoneKind, orDash(pin.Account))}
	if pin.Unchanged {
		if pin.Mode == "alias" {
			lines = append(lines, fmt.Sprintf("the record already points at %q", aliasTargetAfter(pin.Changes)))
		} else {
			lines = append(lines, "the record already has these weights")
		}
		return strings.Join(lines, "\n      ")
	}
	return strings.Join(append(lines, recordChangeLines(*pin)...), "\n      ")
}

// describeRestoreRecord is the plan line of a restore-route53-record step: the
// record it puts back and the run and step it undoes, then the same change lines.
func describeRestoreRecord(step apispec.StepPlan) string {
	pin := step.Route53
	if pin == nil {
		return "point the record back at its previous weights or alias target"
	}
	src := step.RestoreRoute53
	if src == nil {
		return fmt.Sprintf("put record %s back as it was before the run", pin.Name)
	}
	header := fmt.Sprintf("puts record %s back as before run #%d step %s", pin.Name, src.SourceRun, src.SourceStep)
	return strings.Join(append([]string{header}, recordChangeLines(*pin)...), "\n      ")
}

// recordChangeLines says what a route53-record pin changes: the alias target
// before and after, or each set of a weighted record in set identifier order,
// changed sets as "before -> after" and the others as unchanged.
func recordChangeLines(pin apispec.PlannedRecord) []string {
	if pin.Mode == "alias" {
		if len(pin.Changes) == 0 {
			return nil
		}
		return []string{fmt.Sprintf("alias %s -> %s", aliasNameOf(pin.Changes[0].Before), aliasNameOf(pin.Changes[0].After))}
	}
	changed := make(map[string]apispec.RecordChange, len(pin.Changes))
	for _, change := range pin.Changes {
		changed[change.Before.SetIdentifier] = change
	}
	others := make(map[string]int64, len(pin.Others))
	for _, other := range pin.Others {
		others[other.SetIdentifier] = other.Weight
	}
	var lines []string
	for _, id := range pin.SetIdentifiers {
		if change, ok := changed[id]; ok {
			lines = append(lines, fmt.Sprintf("%s %s -> %s", id, weightOf(change.Before.Weight), weightOf(change.After.Weight)))
		} else if weight, ok := others[id]; ok {
			lines = append(lines, fmt.Sprintf("%s %d unchanged", id, weight))
		}
	}
	return lines
}

func weightOf(weight *int64) string {
	if weight == nil {
		return "-"
	}
	return itoa(*weight)
}

func aliasNameOf(record apispec.Route53Record) string {
	if record.AliasTarget == nil {
		return "-"
	}
	return record.AliasTarget.DNSName
}

func aliasTargetAfter(changes []apispec.RecordChange) string {
	if len(changes) == 0 {
		return ""
	}
	return aliasNameOf(changes[0].After)
}

// describeOrigin is the plan line of a cf-origin step: the behaviour, the
// origin it uses now and the one it is switched to.
func describeOrigin(step apispec.StepPlan) string {
	pin := step.CFOrigin
	if pin == nil {
		return fmt.Sprintf("switch a behaviour of %s to another origin", step.Distribution)
	}
	if pin.Unchanged {
		return fmt.Sprintf("the behaviour already uses origin %q (behaviour %s of %s); the step changes nothing\n      %s", pin.Target, pin.Behaviour, step.Distribution, notRestored)
	}
	group := func(is bool) string {
		if is {
			return " (origin group)"
		}
		return ""
	}
	return fmt.Sprintf("switch behaviour %s of %s from origin %s%s to origin %s%s, then wait until the distribution is deployed; the rest of the configuration is sent back as it is\n      Restore points it back, unless somebody switched it since.",
		pin.Behaviour, step.Distribution, pin.Now, group(pin.NowGroup), pin.Target, group(pin.TargetGroup))
}

// parseInputFlags reads the --input NAME=VALUE flags. The first = splits the
// name from the value, so a value may hold one. A flag without a name, without
// an equals sign or repeated for one name is refused before anything is created.
func parseInputFlags(flags []string) (map[string]string, error) {
	inputs := make(map[string]string, len(flags))
	for _, flag := range flags {
		name, value, ok := strings.Cut(flag, "=")
		if !ok || name == "" {
			return nil, usageError("--input %q must look like NAME=VALUE", flag)
		}
		if _, repeated := inputs[name]; repeated {
			return nil, usageError("--input %s is given twice", name)
		}
		inputs[name] = value
	}
	return inputs, nil
}

// describeBranch says which branch an env file was read from, and the start
// of its commit: " (branch hotfix (chosen) at 0123456)". Empty for a file with
// no branch (a toml file).
func describeBranch(c manifestConfig) string {
	if c.Branch == "" {
		return ""
	}
	text := " (branch " + c.Branch
	if c.BranchChosen {
		text += " (chosen)"
	}
	if c.Commit != "" {
		text += " at " + c.Commit[:min(len(c.Commit), 7)]
	}
	return text + ")"
}
