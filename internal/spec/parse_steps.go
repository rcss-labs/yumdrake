package spec

import (
	"fmt"
	"sort"
	"strconv"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"

	"go.yaml.in/yaml/v3"
)

// maxRunCodeTimeout is the longest timeout of a run-code step.
const maxRunCodeTimeout = 6 * time.Hour

// maxRDSActionTimeout is the longest timeout of an rds-action step: a snapshot
// of a large database can take hours, and nothing longer is waited for.
const maxRDSActionTimeout = 6 * time.Hour

func (p *parser) step(n *yaml.Node) Step {
	step := Step{Line: n.Line}
	fields := p.fields(n, "step", stepFields...)
	use := ""
	if node := fields["use"]; node != nil && node.Kind == yaml.ScalarNode {
		use = node.Value
	}
	p.refuseOutputsOutsideReadableFields(fields, use)
	step.Name = p.name(p.require(fields, n, "name"), "step name")
	step.Use = p.oneOf(p.require(fields, n, "use"), "step use", Actions)
	if hasNoService(step.Use) {
		// One leg for the whole run: no service, so no group and no fan-out.
		for _, refused := range []string{"group", "max_parallel", "batch"} {
			if node := fields[refused]; node != nil {
				p.add(node.Line, "%s is not allowed on %s steps: the step makes a single leg for the run", refused, step.Use)
				delete(fields, refused)
			}
		}
	} else {
		step.Group = p.name(p.require(fields, n, "group"), "step group")
	}
	step.MaxParallel = p.integer(fields["max_parallel"], "max_parallel", 1, int(^uint(0)>>1))
	if node := fields["timeout"]; node != nil {
		step.Timeout = p.duration(node, "timeout")
		if step.Use == "copy-config" {
			p.add(node.Line, "timeout is not allowed on copy-config steps, but step %q uses %q", step.Name, step.Use)
		}
		if step.Use == "log-check" {
			p.add(node.Line, "timeout is not allowed on log-check steps, because watch is its length")
		}
		if step.Use == "approval" {
			p.add(node.Line, "timeout is not allowed on approval steps, because expires is its length")
		}
	}
	if node := fields["timeout"]; node != nil && step.Use == "lambda-invoke" && step.Timeout > MaxInvokeTimeout {
		p.add(node.Line, "timeout %s is more than 15m on a lambda-invoke step: that is Lambda's own limit for one call", step.Timeout)
	}
	if node := fields["timeout"]; node != nil && step.Use == ActionHTTPRequest && step.Timeout > MaxHTTPRequestTimeout {
		p.add(node.Line, "timeout %s is more than %s on an http-request step", shortDuration(step.Timeout), shortDuration(MaxHTTPRequestTimeout))
	}
	if node := fields["timeout"]; node != nil && step.Use == "cf-origin" && step.Timeout > MaxOriginTimeout {
		p.add(node.Line, "timeout %s is more than 1h on a cf-origin step", step.Timeout)
	}
	if node := fields["timeout"]; node != nil && step.Use == "route53-record" && step.Timeout > MaxRecordTimeout {
		p.add(node.Line, "timeout %s is more than 30m on a route53-record step", node.Value)
	}
	if node := fields["timeout"]; node != nil && step.Use == "github-workflow" && step.Timeout > MaxWorkflowTimeout {
		p.add(node.Line, "timeout %s is more than 6h on a github-workflow step", step.Timeout)
	}
	p.refuseTerraDuckTelTimeout(fields["timeout"], step.Use)
	if node := fields["timeout"]; node != nil && step.Use == "run-job" && step.Timeout > MaxRunJobTimeout {
		p.add(node.Line, "timeout %s is more than 12h on a run-job step", step.Timeout)
	}
	if node := fields["timeout"]; node != nil && step.Use == "rds-action" && step.Timeout > maxRDSActionTimeout {
		p.add(node.Line, "timeout %s is more than 6h on an rds-action step", node.Value)
	}
	if node := fields["timeout"]; node != nil && step.Use == "run-code" && step.Timeout > maxRunCodeTimeout {
		p.add(node.Line, "timeout %s is more than 6h on a run-code step: the task's presigned links are signed with the runner's role session, which lasts a few hours at most, and a link cannot live longer than 7 days", step.Timeout)
	}
	if node := fields["timeout"]; node != nil && IsTerragrunt(step.Use) && step.Timeout > maxRunCodeTimeout {
		p.add(node.Line, "timeout %s is more than 6h on a %s step: the task's presigned links are signed with the runner's role session, which lasts a few hours at most", node.Value, step.Use)
	}
	if node := fields["timeout"]; node != nil && (IsHelm(step.Use) || IsK8s(step.Use)) && step.Timeout > maxRunCodeTimeout {
		p.add(node.Line, "timeout %s is more than 6h on a %s step", node.Value, step.Use)
	}
	if node := fields["timeout"]; node != nil && IsEKS(step.Use) && step.Timeout > maxEKSTimeout {
		p.add(node.Line, "timeout %s is more than 6h on an %s step", node.Value, step.Use)
	}
	needItems := p.optionalSequence(fields["needs"], "needs")
	p.limitEntries(fields["needs"], len(needItems), "needs", maxNeedsPerStep)
	for _, item := range needItems {
		step.Needs = append(step.Needs, p.need(item))
	}

	if node := fields["when"]; node != nil {
		step.When = p.when(node, fmt.Sprintf("step %q", step.Name))
	}

	p.refuseSnykRepoMode(fields, &step)

	// Fields of one action only: refuse them on any other.
	for _, key := range stepFields {
		node := fields[key]
		uses, restricted := stepFieldUses[key]
		if node != nil && restricted && step.Use != "" && !contains(uses, step.Use) {
			p.add(node.Line, "%s is only allowed on %s steps, but step %q uses %q", key, strings.Join(uses, " and "), step.Name, step.Use)
			delete(fields, key)
		}
	}
	if fields == nil {
		return step
	}

	if node := fields["stable_for"]; node != nil {
		step.StableFor = p.duration(node, "stable_for")
		if step.StableFor != 0 && (step.StableFor < time.Second || step.StableFor > time.Hour) {
			p.add(node.Line, "stable_for %q must be between 1s and 1h", node.Value)
		}
	}
	if node := fields["count"]; node != nil && step.Use != "asg-action" {
		step.Count = p.integer(node, "count", 1, 10000)
	}
	switch step.Use {
	case "ec2-action", "rds-action", "events-rule":
		step.Do = p.oneOf(p.require(fields, n, "do"), "do", actionDo[step.Use])
	case "lambda-deploy":
		p.lambdaDeployStep(fields, &step)
	case "lambda-invoke":
		p.lambdaInvokeStep(n, fields, &step)
	case ActionLambdaAlias, ActionLambdaShift, ActionLambdaCheck:
		p.lambdaStep(n, fields, &step)
	case "asg-action":
		p.asgActionStep(n, fields, &step)
	case "ecs-scale":
		p.ecsScaleStep(n, fields, &step)
	case "ecs-deploy":
		p.ecsDeployStep(n, fields, &step)
	case "ecs-run-task":
		p.ecsRunTaskStep(n, fields, &step)
	case "log-check":
		p.logCheckStep(n, fields, &step)
	case "s3-action":
		p.s3ActionStep(n, fields, &step)
	case "git-checkout":
		p.gitCheckoutStep(n, fields, &step)
	case "github-workflow":
		p.githubWorkflowStep(n, fields, &step)
	case "ecr-promote":
		p.ecrPromoteStep(n, fields, &step)
	case "run-code":
		p.runCodeStep(n, fields, &step)
	case "s3-publish":
		p.s3PublishStep(n, fields, &step)
	case "cf-invalidation":
		p.cfInvalidationStep(n, fields, &step)
	case "cf-origin":
		p.cfOriginStep(n, fields, &step)
	case "route53-record":
		p.route53RecordStep(n, fields, &step)
	case "verify":
		p.verifyStep(fields, &step)
	case "slack-message":
		p.slackMessageStep(n, fields, &step)
	case "run-job":
		p.runJobStep(n, fields, &step)
	case "approval":
		p.approvalStep(n, fields, &step)
	case ActionHTTPRequest:
		p.httpRequestStep(n, fields, &step)
	case ActionTerragruntPlan, ActionTerragruntApply:
		p.terragruntStep(n, fields, &step)
	case ActionHelmDiff, ActionHelmUpgrade, ActionHelmRollback, ActionHelmUninstall:
		p.helmStep(n, fields, &step)
	case ActionK8sJob, ActionK8sRestart, ActionK8sScale, ActionK8sShutdown, ActionK8sResume, ActionK8sWait, ActionK8sApply, ActionK8sCronJob:
		p.k8sStep(n, fields, &step)
	case ActionEKSNodegroup, ActionEKSAddon:
		p.eksStep(n, fields, &step)
	case "ssm-command":
		p.ssmCommandStep(n, fields, &step)
	case UseSnykCheck:
		p.snykCheckStep(n, fields, &step)
	case UseTerraDuckTelApply, UseTerraDuckTelPlan, UseTerraDuckTelDrift:
		p.terraDuckTelStep(n, fields, &step)
	}
	if NeedsApprove(step.Use) {
		// Refused without it: the step pauses between its plan and its change,
		// and someone must be named to decide.
		if node := fields["approve"]; node == nil {
			p.add(n.Line, "step %q uses %s, which needs approve: name the groups or users who approve its change", step.Name, step.Use)
		} else {
			step.Approvers = p.approvers(node, "approve")
		}
	} else if contains(OptionalApproveSteps, step.Use) {
		if node := fields["approve"]; node != nil {
			step.Approvers = p.approvers(node, "approve")
		}
	}
	if node := fields["retry"]; node != nil {
		step.Retry = p.retry(node, &step)
	}
	if node := fields["batch"]; node != nil {
		if fields["max_parallel"] != nil {
			p.add(node.Line, "step %q sets both batch and max_parallel: batch runs a few services at a time and stops at a failure, max_parallel only limits how many run at once. Use one", step.Name)
		}
		step.Batch = p.batch(node)
	}
	if node := fields["allow_failure"]; node != nil {
		step.AllowFailure = p.allowFailure(node, step.Use)
	}
	return step
}

// hasNoService says whether the action belongs to no service: it makes one leg
// for the run, so it takes no group.
func hasNoService(use string) bool { return use == "run-job" || use == "approval" }

// approvalStep reads from (who may decide, as approval.from's mapping form),
// required (how many distinct approvers, 1 when left out) and expires (how long
// the request waits, DefaultApprovalExpires when left out).
func (p *parser) approvalStep(n *yaml.Node, fields map[string]*yaml.Node, step *Step) {
	if node := p.require(fields, n, "from"); node != nil {
		step.Approvers = p.approvers(node, "from")
	}
	step.Required = p.integer(fields["required"], "required", 1, MaxApprovalRequired)
	if node := fields["expires"]; node != nil {
		step.Expires = p.duration(node, "expires")
		if step.Expires != 0 && (step.Expires < time.Minute || step.Expires > MaxApprovalExpires) {
			p.add(node.Line, "expires %s must be between 1m and %s", node.Value, shortDuration(MaxApprovalExpires))
		}
	}
}

// allowFailureRefused lists the actions that change what runs in production: a
// failed one must fail the run, so it cannot be allowed to. An approval is
// refused too: it is a gate, and a failure in front of it must fail the run.
var allowFailureRefused = []string{"copy-config", "ecs-deploy", "lambda-deploy", ActionLambdaAlias, ActionLambdaShift, "s3-publish", "ecr-promote", "cf-origin", "route53-record", "run-job", "approval", ActionTerragruntApply, UseTerraDuckTelApply, ActionHelmUpgrade, ActionHelmRollback, ActionHelmUninstall, ActionK8sApply}

// allowFailure reads allow_failure: a literal true or false (a quoted or
// templated value is not a boolean, so a param can never give it), refused
// as true on the actions that deploy a version.
func (p *parser) allowFailure(n *yaml.Node, use string) bool {
	value := p.boolean(n, "allow_failure")
	if value == nil || !*value {
		return false
	}
	if contains(allowFailureRefused, use) {
		p.add(n.Line, "allow_failure is not allowed on %s steps: a failed deploy must fail the run", use)
		return false
	}
	return true
}

func (p *parser) noteTemplate(n *yaml.Node) {
	if p.templates != nil {
		p.templates[n] = true
	}
}

// retryAllowed is "" when the step's action is safe to repeat, else the reason
// retry is refused. A new action opts in by being added here.
func retryAllowed(step Step) string {
	switch step.Use {
	case "verify", "git-checkout", "run-code", "cf-invalidation", "ecs-scale", ActionK8sWait:
		return ""
	case "events-rule":
		// A new try starts with no recorded operations, and the tag, the
		// switch and the untag each leave the same result when repeated: a
		// tag taken back after a refused switch-off is written again.
		return ""
	case "ecr-promote":
		// A new try starts with no recorded operations and reads the
		// destination first: layers it holds are skipped, an image already
		// there is accepted, a version tag on another image is refused and
		// never moved, and the extra tag is put again to the same digest.
		return ""
	case "s3-action":
		if step.Do == "get" {
			return ""
		}
		return "retry is only allowed on s3-action steps with do: get"
	case "":
		return ""
	}
	return fmt.Sprintf("retry is not allowed on %s steps: repeating them is not known to be safe", step.Use)
}

// retry reads retry: attempts (2 to 5, required) and wait (0s to 10m, 10s when left out).
func (p *parser) retry(n *yaml.Node, step *Step) *Retry {
	if reason := retryAllowed(*step); reason != "" {
		p.add(n.Line, "%s", reason)
	}
	fields := p.fields(n, "retry", retryFields...)
	if fields == nil {
		return nil
	}
	retry := &Retry{Wait: DefaultRetryWait}
	retry.Attempts = p.integer(p.require(fields, n, "attempts"), "retry attempts", MinRetryAttempts, MaxRetryAttempts)
	if node := fields["wait"]; node != nil {
		text := p.text(node, "retry wait")
		wait, err := time.ParseDuration(text)
		switch {
		case text == "":
		case err != nil:
			p.add(node.Line, "retry wait %q is not a duration such as 30s or 2m", text)
		case wait < 0 || wait > MaxRetryWait:
			p.add(node.Line, "retry wait %q must be between 0s and 10m", text)
		default:
			retry.Wait = wait
		}
	}
	return retry
}

// batch reads batch: size (1 to 100, required) and wait (0s to 1h, 0s when left out).
func (p *parser) batch(n *yaml.Node) *Batch {
	fields := p.fields(n, "batch", batchFields...)
	if fields == nil {
		return nil
	}
	batch := &Batch{}
	batch.Size = p.integer(p.require(fields, n, "size"), "batch size", MinBatchSize, MaxBatchSize)
	if node := fields["wait"]; node != nil {
		text := p.text(node, "batch wait")
		wait, err := time.ParseDuration(text)
		switch {
		case text == "":
		case err != nil:
			p.add(node.Line, "batch wait %q is not a duration such as 30s or 2m", text)
		case wait < 0 || wait > MaxBatchWait:
			p.add(node.Line, "batch wait %q must be between 0s and 1h", text)
		default:
			batch.Wait = wait
		}
	}
	return batch
}

// slackMessageStep reads channel (a Slack channel starting with #) and text
// (one to 2000 characters; placeholders are filled in for each service).
func (p *parser) slackMessageStep(n *yaml.Node, fields map[string]*yaml.Node, step *Step) {
	if node := p.require(fields, n, "channel"); node != nil {
		step.Channel = p.singleLine(node, "channel")
		if step.Channel != "" && !strings.HasPrefix(step.Channel, "#") {
			p.add(node.Line, "channel %q must start with #", step.Channel)
		}
	}
	if node := p.require(fields, n, "text"); node != nil {
		step.Text = p.template(node, "text")
		if count := utf8.RuneCountInString(step.Text); count > MaxSlackMessageText {
			p.add(node.Line, "text is %d characters, at most %d are allowed", count, MaxSlackMessageText)
		}
	}
}

// runJobPlaceholder says whether a run-job step may write the placeholder: the
// step belongs to no service, so only what the environment and the person's
// answers decide is known.
func runJobPlaceholder(name string) bool {
	if _, isInput := InputNameOf(name); isInput {
		return true
	}
	return name == "env" || name == "label" || name == "account"
}

// runJobStep reads job (the id of another job, written out), versions ("same",
// or a mapping from the child's groups to version text) and inputs.
func (p *parser) runJobStep(n *yaml.Node, fields map[string]*yaml.Node, step *Step) {
	if node := p.require(fields, n, "job"); node != nil {
		step.Job = p.text(node, "job")
		if strings.ContainsAny(step.Job, "{}") {
			p.add(node.Line, "job %q must be written out: a placeholder is not allowed", step.Job)
		} else if step.Job != "" && !namePattern.MatchString(step.Job) {
			p.add(node.Line, "job %q is not a job id: use lower-case letters, digits and hyphens", step.Job)
		}
	}
	if node := fields["versions"]; node != nil {
		switch node.Kind {
		case yaml.ScalarNode:
			if node.Value == "same" {
				step.Versions = "same"
			} else {
				p.add(node.Line, "versions %q is not valid: write same, or map each group of the job to a version", node.Value)
			}
		case yaml.MappingNode:
			step.GroupVersions = map[string]string{}
			values := p.fields(node, "versions")
			for _, key := range p.orderedKeys(node) {
				value := values[key.Value]
				if value == nil {
					continue
				}
				step.GroupVersions[p.name(key, "versions group")] = p.template(value, "versions "+key.Value)
			}
		default:
			p.add(node.Line, "versions must be same or a mapping from the groups of the job to versions")
		}
	}
	if node := fields["inputs"]; node != nil {
		step.Inputs = p.workflowInputs(node)
	}
	for _, field := range step.templateFields() {
		names, err := field.names()
		if err != nil {
			continue
		}
		for _, name := range names {
			if !runJobPlaceholder(name) {
				p.add(n.Line, "%s of step %q writes {%s}: a run-job step belongs to no service, so it can use only {env}, {label}, {account} and {input.…}", field.name, step.Name, name)
			}
		}
	}
	if step.When != "" {
		if condition, err := ParseCondition(step.When); err == nil {
			for _, name := range condition.Names() {
				if !runJobPlaceholder(name) {
					p.add(n.Line, "when of step %q writes {%s}: a run-job step belongs to no service, so its when can use only {env}, {label}, {account} and {input.…}", step.Name, name)
				}
			}
		}
	}
}

// whenExample is the form the quoting problems point to.
const whenExample = `when: '{label} == "prod"'`

// when reads the condition of a step or an include; subject says which, such as
// `step "deploy"`. It refuses {version} and {run}: whether a step runs must be
// known from the environment and the service alone.
func (p *parser) when(n *yaml.Node, subject string) string {
	if n.Kind != yaml.ScalarNode || n.ShortTag() != "!!str" {
		p.add(n.Line, "%s: when must be a quoted text, for example %s", subject, whenExample)
		return ""
	}
	condition, err := ParseCondition(n.Value)
	if err != nil {
		p.add(n.Line, "%s: when: %v", subject, err)
		return n.Value
	}
	reasons := map[string]string{"version": "a version is chosen", "run": "a run exists"}
	for _, reserved := range []string{"version", "run"} {
		if contains(condition.Names(), reserved) {
			p.add(n.Line, "%s: when cannot use {%s}: it is decided for an environment and a service, before %s", subject, reserved, reasons[reserved])
		}
	}
	return n.Value
}

// template reads a field that takes placeholders and checks their syntax.
func (p *parser) template(n *yaml.Node, context string) string {
	p.noteTemplate(n)
	value := p.text(n, context)
	if value == "" {
		return ""
	}
	if _, err := ParseTemplate(value); err != nil {
		p.add(n.Line, "%s %q is invalid: %v", context, value, err)
	}
	return value
}

// reservedWorkspaceFolder is the folder of the run's workspace Yumdrake keeps
// for itself (the saved plans of Terragrunt steps, for one). A job may not
// name it; Yumdrake's own code reaches it through ValidWorkspacePath, which
// does not refuse it.
const reservedWorkspaceFolder = ".yumdrake"

// workspacePath reads a path of the run's workspace.
func (p *parser) workspacePath(n *yaml.Node, context string) string {
	value := p.text(n, context)
	if value == "" {
		return ""
	}
	if err := ValidWorkspacePath(value); err != nil {
		p.add(n.Line, "%s: workspace path %q is invalid: it %v", context, value, err)
	} else if value == reservedWorkspaceFolder || strings.HasPrefix(value, reservedWorkspaceFolder+"/") {
		p.add(n.Line, "%s: workspace path %q is reserved: paths under %s/ are Yumdrake's own", context, value, reservedWorkspaceFolder)
	}
	return value
}

// accountField reads an account id: 12 quoted digits, or text with placeholders
// that must resolve to them (checked once the placeholders are filled in).
func (p *parser) accountField(n *yaml.Node, context string) string {
	if n.Kind == yaml.ScalarNode && n.ShortTag() != "!!str" {
		p.add(n.Line, "%s %s must be written as a quoted string such as \"111111111111\"", context, excerpt(n.Value))
		return ""
	}
	value := p.template(n, context)
	p.refuseRunInAccount(n, context, value)
	if value != "" && !strings.ContainsAny(value, "{}") && !awsAccountPattern.MatchString(value) {
		p.add(n.Line, "%s %q is invalid: expected exactly 12 digits", context, value)
	}
	return value
}

// refuseRunInAccount refuses {run} in an account: the cross-account rule works
// the account out before any run exists, so it cannot depend on the run id.
func (p *parser) refuseRunInAccount(n *yaml.Node, context, value string) {
	names, err := TemplateNames(value)
	if err != nil {
		return
	}
	if contains(names, "run") {
		p.add(n.Line, "%s %q: an account cannot depend on {run}", context, value)
	}
	if usesInputName(names) {
		p.add(n.Line, "%s %q: an account cannot depend on an input", context, value)
	}
}

// s3Template reads an S3 location with placeholders. needKey asks for a key;
// onlyPlaceholders refuses a key that has no written-out character, because a
// placeholder could resolve to nothing.
func (p *parser) s3Template(n *yaml.Node, context string, needKey, refuseBareKey bool) string {
	value := p.template(n, context)
	if value == "" {
		return ""
	}
	key, ok := s3TemplateKey(value)
	switch {
	case !ok:
		p.add(n.Line, "%s %q is invalid: expected s3://<bucket>/<key>", context, value)
	case needKey && key == "":
		p.add(n.Line, "%s %q has no key: name at least a key prefix, not the whole bucket", context, value)
	case refuseBareKey && !hasWrittenOutKey(key):
		p.add(n.Line, "%s %q is refused: its key is only placeholders, which could resolve to nothing and reach the whole bucket; write part of the key out", context, value)
	}
	return value
}

// hasWrittenOutKey says whether a key template has a character outside
// placeholders and slashes.
func hasWrittenOutKey(key string) bool {
	parts, err := ParseTemplate(key)
	if err != nil {
		return true // the syntax error is reported on its own
	}
	for _, part := range parts {
		if strings.Trim(part.Literal, "/") != "" {
			return true
		}
	}
	return false
}

// refuseFieldsOfOtherDo reports each field of the action that the step's do
// value does not take, and drops it from fields.
func (p *parser) refuseFieldsOfOtherDo(fields map[string]*yaml.Node, step *Step) {
	for key, allowedDo := range actionFieldDo[step.Use] {
		if node := fields[key]; node != nil && step.Do != "" && !contains(allowedDo, step.Do) {
			p.add(node.Line, "%s is only allowed with do: %s, but step %q has do: %s", key, strings.Join(allowedDo, " or "), step.Name, step.Do)
			delete(fields, key)
		}
	}
}

// lambdaDeployStep reads from (an s3:// object with placeholders, a workspace
// path, or nothing for the container image of the group's version) and alias.
func (p *parser) lambdaDeployStep(fields map[string]*yaml.Node, step *Step) {
	if node := fields["from"]; node != nil {
		if strings.HasPrefix(node.Value, "s3://") {
			step.From = p.s3Template(node, "from", true, false)
			if key, ok := s3TemplateKey(step.From); ok && strings.HasSuffix(key, "/") {
				p.add(node.Line, "from %q names a folder: it must name one object, such as s3://<bucket>/<key>.zip", step.From)
			}
		} else {
			step.From = p.workspacePath(node, "from")
		}
	}
	if node := fields["alias"]; node != nil {
		step.Alias = p.text(node, "alias")
		if problem := AliasProblem(step.Alias); step.Alias != "" && problem != "" {
			p.add(node.Line, "%s", problem)
		}
	}
}

// lambdaInvokeStep reads function, payload, qualifier and expect_text.
func (p *parser) lambdaInvokeStep(n *yaml.Node, fields map[string]*yaml.Node, step *Step) {
	p.lambdaSelector(n, fields, step)
	if node := fields["payload"]; node != nil {
		step.Payload = p.text(node, "payload")
		if len(JSONTemplateNames(step.Payload)) == 0 {
			// Nothing to fill in: it is what is sent, so it must be JSON now.
			for _, problem := range step.checkPayload(false) {
				p.add(node.Line, "%s", problem)
			}
		} else if length := utf8.RuneCountInString(step.Payload); length > MaxPayloadChars {
			p.add(node.Line, "payload is %d characters, at most %d are allowed", length, MaxPayloadChars)
		}
	}
	if node := fields["qualifier"]; node != nil {
		step.Qualifier = p.text(node, "qualifier")
		if problem := QualifierProblem(step.Qualifier); step.Qualifier != "" && problem != "" {
			p.add(node.Line, "%s", problem)
		}
	}
	if node := fields["expect_text"]; node != nil {
		step.ExpectText = p.text(node, "expect_text")
		if len(step.ExpectText) > maxExpectTextBytes {
			p.add(node.Line, "expect_text is %d bytes, at most %d are allowed", len(step.ExpectText), maxExpectTextBytes)
		}
	}
}

func (p *parser) asgActionStep(n *yaml.Node, fields map[string]*yaml.Node, step *Step) {
	step.Do = p.oneOf(p.require(fields, n, "do"), "do", actionDo[step.Use])
	p.refuseFieldsOfOtherDo(fields, step)
	if node := fields["count"]; node != nil {
		step.Count = p.integer(node, "count", 1, 10000)
	}
	if step.Do != "set" {
		return
	}
	step.Min = p.groupSize(fields["min"], "min")
	step.Max = p.groupSize(fields["max"], "max")
	step.Desired = p.groupSize(fields["desired"], "desired")
	if fields["min"] == nil && fields["max"] == nil && fields["desired"] == nil {
		p.add(n.Line, "step %q has do: set but none of min, max, desired", step.Name)
	}
}

// ecsScaleStep reads min, max and desired of an ecs-scale step, at least one.
func (p *parser) ecsScaleStep(n *yaml.Node, fields map[string]*yaml.Node, step *Step) {
	step.Min = p.groupSize(fields["min"], "min")
	step.Max = p.groupSize(fields["max"], "max")
	step.Desired = p.groupSize(fields["desired"], "desired")
	if fields["min"] == nil && fields["max"] == nil && fields["desired"] == nil {
		p.add(n.Line, "step %q has none of min, max, desired", step.Name)
	}
}

// ecsDeployStep reads the optional strategy of an ecs-deploy step: rolling or
// blue-green, written out (no placeholders).
func (p *parser) ecsDeployStep(n *yaml.Node, fields map[string]*yaml.Node, step *Step) {
	node := fields["strategy"]
	if node == nil {
		return
	}
	problemsBefore := len(p.problems)
	value := p.text(node, "strategy")
	switch {
	case len(p.problems) > problemsBefore:
		// p.text has already reported why the value is unusable.
	case strings.ContainsAny(value, "{}"):
		p.add(node.Line, "step %q: strategy is written out: it takes no placeholders", step.Name)
	case value != StrategyRolling && value != StrategyBlueGreen:
		p.add(node.Line, "step %q: strategy must be rolling or blue-green, found %q", step.Name, value)
	default:
		step.Strategy = value
	}
}

// ecsRunTaskStep reads command (1 to 50 texts of at most 1024 characters,
// placeholders allowed in each) and the optional container name.
func (p *parser) ecsRunTaskStep(n *yaml.Node, fields map[string]*yaml.Node, step *Step) {
	if node := p.require(fields, n, "command"); node != nil {
		items := p.sequence(node, "command")
		p.limitEntries(node, len(items), "command", MaxCommandItems)
		for _, item := range items {
			value := p.template(item, "command item")
			if length := utf8.RuneCountInString(value); length > MaxCommandItemLength {
				p.add(item.Line, "command item is %d characters, at most %d are allowed", length, MaxCommandItemLength)
			}
			step.Command = append(step.Command, value)
		}
	}
	if node := fields["container"]; node != nil {
		step.Container = p.text(node, "container")
	}
	if node := fields["entrypoint"]; node != nil {
		p.entrypoint(node, step)
	}
}

// entrypoint reads the optional entrypoint of an ecs-run-task step: 1 to 10
// texts of at most 1024 characters, written out (no braces, so no placeholders).
func (p *parser) entrypoint(n *yaml.Node, step *Step) {
	if n.Kind != yaml.SequenceNode {
		p.add(n.Line, "step %q: entrypoint must be a list, found %s", step.Name, describe(n))
		return
	}
	if len(n.Content) == 0 {
		p.add(n.Line, "step %q: entrypoint must not be empty", step.Name)
	}
	if len(n.Content) > MaxEntrypointItems {
		p.add(n.Line, "step %q: entrypoint has %d entries, at most %d are allowed", step.Name, len(n.Content), MaxEntrypointItems)
	}
	for _, item := range n.Content {
		value := p.text(item, "entrypoint item")
		if length := utf8.RuneCountInString(value); length > MaxEntrypointItemLength {
			p.add(item.Line, "step %q: entrypoint item is %d characters, at most %d are allowed", step.Name, length, MaxEntrypointItemLength)
		}
		if strings.ContainsAny(value, "{}") {
			p.add(item.Line, "step %q: entrypoint is written out: it takes no placeholders", step.Name)
		}
		step.Entrypoint = append(step.Entrypoint, value)
	}
}

// logCheckStep reads pattern (a CloudWatch Logs filter pattern of 1 to 500
// characters, placeholders allowed), max (a whole number from 0 to 10000, 0
// when left out) and watch (1m to 1h, required).
func (p *parser) logCheckStep(n *yaml.Node, fields map[string]*yaml.Node, step *Step) {
	if node := p.require(fields, n, "pattern"); node != nil {
		step.Pattern = p.template(node, "pattern")
		if names, err := TemplateNames(step.Pattern); err == nil && usesInputName(names) {
			p.add(node.Line, "pattern cannot use an input: whoever starts the run could switch the check off")
		}
		if strings.IndexFunc(step.Pattern, unicode.IsControl) >= 0 {
			p.add(node.Line, "pattern must not contain control characters")
		}
		if length := utf8.RuneCountInString(step.Pattern); length > MaxLogPatternLength {
			p.add(node.Line, "pattern is %d characters, at most %d are allowed", length, MaxLogPatternLength)
		}
	}
	if node := fields["max"]; node != nil {
		step.Max = strconv.Itoa(p.integer(node, "max", 0, MaxLogMatches))
	}
	if node := p.require(fields, n, "watch"); node != nil {
		step.Watch = p.duration(node, "watch")
		if step.Watch != 0 && (step.Watch < MinLogWatch || step.Watch > MaxLogWatch) {
			p.add(node.Line, "watch %s must be between 1m and 1h", step.Watch)
		}
	}
}

// groupSize reads min, max or desired of an asg-action set: a whole number
// from 0 to 10000, or text with placeholders that must fill in to one
// (checked once they are filled in). The result is the value as text.
func (p *parser) groupSize(n *yaml.Node, context string) string {
	if n == nil {
		return ""
	}
	if n.Kind == yaml.ScalarNode && n.ShortTag() == "!!int" {
		return strconv.Itoa(p.integer(n, context, 0, MaxGroupSize))
	}
	if n.Kind != yaml.ScalarNode || n.ShortTag() != "!!str" || !strings.Contains(n.Value, "{") {
		p.add(n.Line, "%s must be a whole number or a placeholder such as \"{workers_min}\", found %s", context, describe(n))
		return ""
	}
	return p.template(n, context)
}

func (p *parser) s3ActionStep(n *yaml.Node, fields map[string]*yaml.Node, step *Step) {
	doNode := p.require(fields, n, "do")
	step.Do = p.oneOf(doNode, "do", actionDo[step.Use])
	p.refuseFieldsOfOtherDo(fields, step)
	switch step.Do {
	case "get":
		step.From = p.s3Template(p.require(fields, n, "from"), "from", false, false)
		step.To = p.workspacePath(p.require(fields, n, "to"), "to")
		if node := fields["from_account"]; node != nil {
			step.FromAccount = p.accountField(node, "from_account")
		}
	case "put":
		step.From = p.workspacePath(p.require(fields, n, "from"), "from")
		step.To = p.s3Template(p.require(fields, n, "to"), "to", false, false)
		if node := fields["to_account"]; node != nil {
			step.ToAccount = p.accountField(node, "to_account")
		}
	case "delete":
		step.Target = p.s3Template(p.require(fields, n, "target"), "target", true, true)
		if node := fields["account"]; node != nil {
			step.Account = p.accountField(node, "account")
		}
		if node := fields["max_objects"]; node != nil {
			step.MaxObjects = p.integer(node, "max_objects", 1, int(^uint(0)>>1))
			if step.MaxObjects > MaxMaxObjects {
				p.add(node.Line, "max_objects is %d, but a plan lists at most %d objects under a target, so a limit above that can never be checked", step.MaxObjects, MaxMaxObjects)
			}
		}
	}
}

// gitCheckoutStep reads repo (owner/name, written out), ref (a branch or tag
// name that may use placeholders) and to (a workspace path).
func (p *parser) gitCheckoutStep(n *yaml.Node, fields map[string]*yaml.Node, step *Step) {
	step.Repo = p.repoField(p.require(fields, n, "repo"))
	if node := p.require(fields, n, "ref"); node != nil {
		step.Ref = p.template(node, "ref")
	}
	// Written out: the fallback is what the job's author trusts, not something a run can choose.
	if node := fields["fallback_ref"]; node != nil {
		step.FallbackRef = p.text(node, "fallback_ref")
		if problem := RefProblem(step.FallbackRef); node.Kind == yaml.ScalarNode && problem != "" {
			p.add(node.Line, "fallback_ref %q %s; write a branch or tag name out, without placeholders", step.FallbackRef, problem)
		}
	}
	step.To = p.workspacePath(p.require(fields, n, "to"), "to")
}

// repoField reads a GitHub repository written out as owner/name.
func (p *parser) repoField(node *yaml.Node) string {
	if node == nil {
		return ""
	}
	repo := p.text(node, "repo")
	switch {
	case repo == "":
	case strings.ContainsAny(repo, "{}"):
		p.add(node.Line, "repo %q: placeholders are not allowed in a repository; write owner/name out", repo)
	default:
		if err := ValidRepo(repo); err != nil {
			p.add(node.Line, "repo %q is invalid: %v", repo, err)
		}
	}
	return repo
}

// githubWorkflowStep reads repo (owner/name, written out), workflow (a file
// name), the optional ref (placeholders allowed) and the optional inputs.
func (p *parser) githubWorkflowStep(n *yaml.Node, fields map[string]*yaml.Node, step *Step) {
	step.Repo = p.repoField(p.require(fields, n, "repo"))
	if node := p.require(fields, n, "workflow"); node != nil {
		step.Workflow = p.text(node, "workflow")
		if problem := WorkflowFileProblem(step.Workflow); step.Workflow != "" && problem != "" {
			p.add(node.Line, "workflow %q %s", step.Workflow, problem)
		}
	}
	if node := fields["ref"]; node != nil {
		step.Ref = p.template(node, "ref")
		if problem := commitIDProblem(step.Ref); problem != "" {
			p.add(node.Line, "ref %q %s", step.Ref, problem)
		}
	}
	if node := fields["inputs"]; node != nil {
		step.Inputs = p.workflowInputs(node)
	}
}

// workflowInputs reads inputs: at most MaxWorkflowInputs names, each value
// text of at most MaxWorkflowInputChars characters (checked again once the
// placeholders are filled in) with placeholders allowed.
func (p *parser) workflowInputs(n *yaml.Node) map[string]string {
	fields := p.fields(n, "inputs")
	if fields == nil {
		return nil
	}
	p.limitEntries(n, len(fields), "inputs", MaxWorkflowInputs)
	inputs := make(map[string]string, len(fields))
	for _, key := range p.orderedKeys(n) {
		name := key.Value
		if !workflowInputNamePattern.MatchString(name) {
			p.add(key.Line, "input name %q is invalid: use letters, digits, '_' and '-', starting with a letter or '_' (at most 100 characters)", cutRunes(name, maxExcerptRunes))
		}
		node := fields[name]
		if node == nil {
			continue
		}
		p.noteTemplate(node)
		value := p.plainString(node, "input "+name)
		names, err := TemplateNames(value)
		if err != nil {
			p.add(node.Line, "input %s %q is invalid: %v", name, value, err)
		} else if length := utf8.RuneCountInString(value); len(names) == 0 && length > MaxWorkflowInputChars {
			p.add(node.Line, "input %s is %d characters, at most %d are allowed", name, length, MaxWorkflowInputChars)
		}
		inputs[name] = value
	}
	return inputs
}

// ecrPromoteStep reads from (the source repository name), from_account,
// from_region and tag. Each may use placeholders; a field written out is
// checked now, the rest once the placeholders are filled in. to_regions (1 to
// 10 literal regions, sorted) and scan (the scan gate) never use placeholders.
func (p *parser) ecrPromoteStep(n *yaml.Node, fields map[string]*yaml.Node, step *Step) {
	if node := p.require(fields, n, "from"); node != nil {
		step.From = p.template(node, "from")
		if step.From != "" && !strings.ContainsAny(step.From, "{}") && (!repositoryNamePattern.MatchString(step.From) || len(step.From) < 2 || len(step.From) > 256) {
			p.add(node.Line, "from %q is invalid: expected an ECR repository name such as apps/api, not a URI", step.From)
		}
	}
	if node := fields["from_account"]; node != nil {
		step.FromAccount = p.accountField(node, "from_account")
	}
	if node := fields["from_region"]; node != nil {
		step.FromRegion = p.template(node, "from_region")
		if step.FromRegion != "" && !strings.ContainsAny(step.FromRegion, "{}") && !awsRegionPattern.MatchString(step.FromRegion) {
			p.add(node.Line, "from_region %q is invalid: expected a region such as eu-central-1", step.FromRegion)
		}
	}
	if node := fields["tag"]; node != nil {
		step.Tag = p.template(node, "tag")
		if strings.Contains(step.Tag, "{version}") {
			p.add(node.Line, "tag cannot use {version}: the extra tag is for a name that moves, such as stable, and must never be a version")
		}
		if step.Tag != "" && !strings.ContainsAny(step.Tag, "{}") && !imageTagPattern.MatchString(step.Tag) {
			p.add(node.Line, "tag %q is invalid: use letters, digits, '_', '.' and '-' (at most 128 characters, not starting with '.' or '-')", step.Tag)
		}
	}
	if node := fields["to_regions"]; node != nil {
		items := p.sequenceOrEmpty(node, "to_regions")
		if node.Kind == yaml.SequenceNode && len(items) == 0 {
			p.add(node.Line, "to_regions needs at least one region")
		}
		if len(items) > maxToRegions {
			p.add(node.Line, "to_regions lists %d regions, at most %d are allowed", len(items), maxToRegions)
		}
		seen := map[string]bool{}
		for _, item := range items {
			region := p.text(item, "to_regions")
			switch {
			case region == "":
			case strings.Contains(region, "{"):
				p.add(item.Line, "to_regions cannot use placeholders: the regions decide the plan's locks")
			case !awsRegionPattern.MatchString(region):
				p.add(item.Line, "to_regions %q is invalid: expected a region such as eu-central-1", region)
			case seen[region]:
				p.add(item.Line, "to_regions lists %s twice", region)
			default:
				seen[region] = true
				step.ToRegions = append(step.ToRegions, region)
			}
		}
		sort.Strings(step.ToRegions)
	}
	if node := fields["scan"]; node != nil {
		step.Scan = p.scanGate(node)
	}
	if node := fields["signed_by"]; node != nil {
		step.SignedBy = p.signedBy(node)
	}
}

func (p *parser) runCodeStep(n *yaml.Node, fields map[string]*yaml.Node, step *Step) {
	if node := p.require(fields, n, "image"); node != nil {
		step.Image = p.singleLine(node, "image")
		if step.Image != "" {
			if problem := ImageProblem(step.Image); problem != "" {
				p.add(node.Line, "%s", problem)
			}
		}
	}
	if node := p.require(fields, n, "code"); node != nil {
		step.Code = p.text(node, "code")
		if len(step.Code) > MaxCodeBytes {
			p.add(node.Line, "code is %d bytes, at most %d are allowed", len(step.Code), MaxCodeBytes)
		}
	}
	if node := fields["path"]; node != nil {
		step.Path = p.workspacePath(node, "path")
	}
	if node := fields["keep"]; node != nil {
		keepItems := p.sequence(node, "keep")
		p.limitEntries(node, len(keepItems), "keep", maxListEntries)
		for _, item := range keepItems {
			step.Keep = append(step.Keep, p.workspacePath(item, "keep item"))
		}
	}
	if node := fields["env"]; node != nil {
		step.Env = p.runCodeEnv(node, maxEnvEntries)
	}
	if node := fields["secrets"]; node != nil {
		step.Secrets = p.runCodeSecrets(node, step.Env)
	}
	p.fargateSize(fields, step)
	if node := fields["retries_on_interruption"]; node != nil {
		retries := p.integer(node, "retries_on_interruption", 0, MaxRetries)
		step.RetriesOnInterruption = &retries
	}
	if node := fields["cache"]; node != nil {
		step.Cache = p.boolean(node, "cache")
	}
	if node := fields["run_in"]; node != nil {
		step.RunIn = p.runIn(node, step)
		if step.RunIn != "" && step.Cache != nil && *step.Cache {
			p.add(node.Line, "run_in cannot be used together with cache: true: a reused build starts no task, so there is nowhere to run it")
		}
	}
	if node := fields["outputs"]; node != nil {
		step.Outputs = p.outputNames(node)
		if step.Cache != nil && *step.Cache && len(step.Outputs) > 0 {
			p.add(fields["cache"].Line, "outputs cannot be used together with cache: true: a reused build runs no code, so it has no outputs")
		}
	}
}

// ssmCommandStep reads an ssm-command step: command (one text of 1 to 8000
// characters with no NUL byte; written out, so no placeholders), env (the
// run-code rules, at most 20 entries), max_concurrency (1 to 50, default 1) and
// timeout (30s to 1h per instance, default 10m).
func (p *parser) ssmCommandStep(n *yaml.Node, fields map[string]*yaml.Node, step *Step) {
	if node := p.require(fields, n, "command"); node != nil {
		if node.Kind == yaml.SequenceNode {
			p.add(node.Line, "command of an ssm-command step is one text, not a list: write the lines in a block (command: |)")
		} else {
			step.Shell = p.text(node, "command")
			if length := utf8.RuneCountInString(step.Shell); length > SSMCommandMaxChars {
				p.add(node.Line, "command is %d characters, at most %d are allowed", length, SSMCommandMaxChars)
			} else if strings.ContainsRune(step.Shell, 0) {
				p.add(node.Line, "command must not contain a NUL byte")
			}
		}
	}
	if node := fields["env"]; node != nil {
		step.Env = p.runCodeEnv(node, SSMEnvMax)
	}
	if node := fields["max_concurrency"]; node != nil {
		step.MaxConcurrency = p.integer(node, "max_concurrency", SSMDefaultConcurrency, SSMConcurrencyMax)
	} else {
		step.MaxConcurrency = SSMDefaultConcurrency
	}
	if node := fields["timeout"]; node == nil {
		step.Timeout = SSMDefaultTimeout
	} else if step.Timeout < SSMTimeoutMin || step.Timeout > SSMTimeoutMax {
		p.add(node.Line, "timeout %s is outside 30s to 1h on an ssm-command step", step.Timeout)
	}
}

// fargateSize reads cpu and memory and checks that they form a Fargate size,
// the defaults filling what is left out. run-code and the Terragrunt steps take
// the same rules.
func (p *parser) fargateSize(fields map[string]*yaml.Node, step *Step) {
	if node := fields["cpu"]; node != nil {
		step.CPU = p.integer(node, "cpu", 1, 16384)
	}
	if node := fields["memory"]; node != nil {
		step.Memory = p.integer(node, "memory", 1, 122880)
	}
	if fields["cpu"] != nil || fields["memory"] != nil {
		anchor := fields["memory"]
		if anchor == nil {
			anchor = fields["cpu"]
		}
		if problem := FargateSizeProblem(step.EffectiveCPU(), step.EffectiveMemory()); problem != "" {
			p.add(anchor.Line, "%s", problem)
		}
	}
}

// runIn reads the name of a run location: written out, no placeholders.
func (p *parser) runIn(n *yaml.Node, step *Step) string {
	value := p.text(n, "run_in")
	if strings.ContainsAny(value, "{}") {
		p.add(n.Line, "step %q: run_in is written out: it takes no placeholders", step.Name)
		return ""
	}
	if value != "" && !namePattern.MatchString(value) {
		p.add(n.Line, "step %q: run_in %q is invalid: use lower-case letters, digits and hyphens, starting with a letter or digit, at most 63 characters", step.Name, value)
		return ""
	}
	return value
}

// runCodeEnv reads env: at most maxEntries entries, each a name and a template
// value (run-code and ssm-command take the same rules, with their own limit).
func (p *parser) runCodeEnv(n *yaml.Node, maxEntries int) map[string]string {
	fields := p.fields(n, "env")
	if fields == nil {
		return nil
	}
	if len(fields) > maxEntries {
		p.add(n.Line, "env has %d entries, at most %d are allowed", len(fields), maxEntries)
	}
	env := make(map[string]string, len(fields))
	for _, key := range p.orderedKeys(n) {
		name := key.Value
		switch {
		case !envVarNamePattern.MatchString(name):
			p.add(key.Line, "env name %q is invalid: use upper-case letters, digits and underscores, starting with a letter or underscore", name)
		case strings.HasPrefix(name, "YD_"):
			p.add(key.Line, "env name %q is invalid: names starting with YD_ are set by Yumdrake", name)
		case strings.HasPrefix(name, "AWS_"):
			p.add(key.Line, "env name %q is invalid: names starting with AWS_ are reserved; the code gets no AWS credentials", name)
		}
		if node := fields[name]; node != nil {
			env[name] = p.plainTemplate(node, "env "+name)
		}
	}
	return env
}

// runCodeSecrets reads secrets: an environment variable name for each secret
// name. The names follow the rules of env names; neither side takes
// placeholders, and a name may not also be set by env.
func (p *parser) runCodeSecrets(n *yaml.Node, env map[string]string) map[string]string {
	fields := p.fields(n, "secrets")
	if fields == nil {
		return nil
	}
	if len(fields) > maxSecretEntries {
		p.add(n.Line, "secrets has %d entries, at most %d are allowed", len(fields), maxSecretEntries)
	}
	secrets := make(map[string]string, len(fields))
	for _, key := range p.orderedKeys(n) {
		name := key.Value
		switch {
		case !envVarNamePattern.MatchString(name):
			p.add(key.Line, "secrets name %q is invalid: use upper-case letters, digits and underscores, starting with a letter or underscore", name)
		case strings.HasPrefix(name, "YD_"):
			p.add(key.Line, "secrets name %q is invalid: names starting with YD_ are set by Yumdrake", name)
		case strings.HasPrefix(name, "AWS_"):
			p.add(key.Line, "secrets name %q is invalid: names starting with AWS_ are reserved; the code gets no AWS credentials", name)
		}
		if _, clash := env[name]; clash {
			p.add(key.Line, "%q is set by both env and secrets", name)
		}
		node := fields[name]
		if node == nil {
			continue
		}
		value := p.plainString(node, "secret name for "+name)
		if !secretNamePattern.MatchString(value) {
			p.add(node.Line, "secret name %q is invalid: use lower-case letters, digits and underscores, starting with a letter (placeholders are not filled in here)", value)
			continue
		}
		secrets[name] = value
	}
	return secrets
}

// plainTemplate is template for a value that may be empty.
func (p *parser) plainTemplate(n *yaml.Node, context string) string {
	p.noteTemplate(n)
	value := p.plainString(n, context)
	if _, err := ParseTemplate(value); err != nil {
		p.add(n.Line, "%s %q is invalid: %v", context, value, err)
	}
	if len(value) > maxEnvValueBytes {
		p.add(n.Line, "%s is %d bytes, at most %d are allowed", context, len(value), maxEnvValueBytes)
	}
	return value
}

func (p *parser) s3PublishStep(n *yaml.Node, fields map[string]*yaml.Node, step *Step) {
	step.From = p.workspacePath(p.require(fields, n, "from"), "from")
	toNode := p.require(fields, n, "to")
	step.To = p.s3Template(toNode, "to", true, true)
	if key, ok := s3TemplateKey(step.To); ok && key != "" && !strings.HasSuffix(key, "/") {
		p.add(toNode.Line, "to %q must end with /: it names the folder the site is published into", step.To)
	}
	if node := fields["to_account"]; node != nil {
		step.ToAccount = p.accountField(node, "to_account")
	}
	if node := fields["delete"]; node != nil {
		step.Delete = p.boolean(node, "delete")
	}
	if node := fields["last"]; node != nil {
		step.Last = []string{}
		items := p.sequenceOrEmpty(node, "last")
		if len(items) > maxListEntries {
			p.add(node.Line, "last has %d patterns, at most %d are allowed", len(items), maxListEntries)
		}
		for _, item := range items {
			step.Last = append(step.Last, p.glob(item, "last pattern"))
		}
	}
	if node := fields["cache_control"]; node != nil {
		items := p.sequence(node, "cache_control")
		if len(items) > maxListEntries {
			p.add(node.Line, "cache_control has %d rules, at most %d are allowed", len(items), maxListEntries)
		}
		for _, item := range items {
			ruleFields := p.fields(item, "cache_control item", cacheControlFields...)
			rule := CacheControlRule{Match: p.glob(p.require(ruleFields, item, "match"), "cache_control match")}
			if node := p.require(ruleFields, item, "value"); node != nil {
				rule.Value = p.text(node, "cache_control value")
				if len(rule.Value) > maxHeaderValueLength || strings.IndexFunc(rule.Value, unicode.IsControl) >= 0 {
					p.add(node.Line, "cache_control value %q must be at most %d characters without control characters", rule.Value, maxHeaderValueLength)
				}
			}
			step.CacheControl = append(step.CacheControl, rule)
		}
	}
	if node := fields["allow_shrink"]; node != nil {
		step.AllowShrink = p.boolean(node, "allow_shrink")
	}
	if node := fields["replace_all"]; node != nil {
		step.ReplaceAll = p.boolean(node, "replace_all")
	}
}

// glob reads a glob pattern.
func (p *parser) glob(n *yaml.Node, context string) string {
	value := p.text(n, context)
	if value == "" {
		return ""
	}
	if len(value) > maxPatternLength || !ValidGlob(value) {
		p.add(n.Line, "%s %q is not a valid glob (at most %d characters; * ? [..] are the wildcards)", context, value, maxPatternLength)
	}
	return value
}

// distribution reads the required distribution ARN of cf-origin.
func (p *parser) distribution(n *yaml.Node, fields map[string]*yaml.Node, step *Step) {
	if node := p.require(fields, n, "distribution"); node != nil {
		step.Distribution = p.distributionARN(node, "distribution")
	}
}

// distributionARN reads one distribution ARN; context names it in problems
// ("distribution", or "distributions[1]" for an entry of the list).
func (p *parser) distributionARN(node *yaml.Node, context string) string {
	arn := p.template(node, context)
	parts := strings.SplitN(arn, ":", 6)
	if len(parts) > 4 {
		p.refuseRunInAccount(node, context+" account", parts[4])
	}
	// Only the id after the account may take an input: an input before it
	// could write the account, or the colons that place it.
	for _, part := range parts[:min(len(parts), 4)] {
		if names, err := TemplateNames(part); err == nil && usesInputName(names) {
			p.add(node.Line, "%s %q: an account cannot depend on an input", context, arn)
			break
		}
	}
	if arn != "" && !strings.ContainsAny(arn, "{}") && !distributionPattern.MatchString(arn) {
		p.add(node.Line, "%s %q is invalid: expected arn:aws:cloudfront::<account>:distribution/<id>", context, arn)
	}
	return arn
}

// invalidationDistributions reads the distribution or the distributions of
// cf-invalidation: exactly one of the two.
func (p *parser) invalidationDistributions(n *yaml.Node, fields map[string]*yaml.Node, step *Step) {
	single, list := fields["distribution"], fields["distributions"]
	switch {
	case single != nil && list != nil:
		p.add(list.Line, "use either distribution or distributions, not both")
	case single == nil && list == nil:
		p.add(n.Line, `missing required field "distribution" (or "distributions" for a list)`)
	}
	if single != nil {
		step.Distribution = p.distributionARN(single, "distribution")
	}
	if list == nil {
		return
	}
	items := p.sequence(list, "distributions")
	p.limitEntries(list, len(items), "distributions", maxListEntries)
	seen := map[string]bool{}
	for i, item := range items {
		context := fmt.Sprintf("distributions[%d]", i)
		arn := p.distributionARN(item, context)
		if arn != "" && seen[arn] {
			p.add(item.Line, "%s %q is listed twice", context, arn)
		}
		seen[arn] = true
		step.Distributions = append(step.Distributions, arn)
	}
}

// cfOriginStep reads distribution, behaviour and origin.
func (p *parser) cfOriginStep(n *yaml.Node, fields map[string]*yaml.Node, step *Step) {
	p.distribution(n, fields, step)
	if node := p.require(fields, n, "behaviour"); node != nil {
		step.Behaviour = p.template(node, "behaviour")
		if step.Behaviour != "" && !strings.ContainsAny(step.Behaviour, "{}") {
			if problem := BehaviourProblem(step.Behaviour); problem != "" {
				p.add(node.Line, "%s", problem)
			}
		}
	}
	if node := p.require(fields, n, "origin"); node != nil {
		step.Origin = p.template(node, "origin")
		if step.Origin != "" && !strings.ContainsAny(step.Origin, "{}") {
			if problem := OriginIDProblem(step.Origin); problem != "" {
				p.add(node.Line, "%s", problem)
			}
		}
	}
}

func (p *parser) cfInvalidationStep(n *yaml.Node, fields map[string]*yaml.Node, step *Step) {
	p.invalidationDistributions(n, fields, step)
	if node := fields["paths"]; node != nil {
		items := p.sequence(node, "paths")
		if len(items) > maxListEntries {
			p.add(node.Line, "paths has %d entries, at most %d are allowed", len(items), maxListEntries)
		}
		for _, item := range items {
			value := p.template(item, "paths item")
			if value != "" && !strings.HasPrefix(value, "/") && !strings.HasPrefix(value, "{") {
				p.add(item.Line, "paths item %q must start with /", value)
			}
			step.Paths = append(step.Paths, value)
		}
	}
}

// verifyURL reads the address of a verify step or of a health block: text with
// placeholders that starts as an http:// or https:// address.
func (p *parser) verifyURL(node *yaml.Node, context string) string {
	value := p.template(node, context)
	if value != "" && !strings.HasPrefix(value, "http://") && !strings.HasPrefix(value, "https://") && !strings.HasPrefix(value, "{") {
		p.add(node.Line, "%s %q is invalid: expected an http:// or https:// address", context, value)
	}
	return value
}

// expectText reads the text a verify answer must hold.
func (p *parser) expectText(node *yaml.Node, context string) string {
	value := p.text(node, context)
	if len(value) > maxExpectTextBytes {
		p.add(node.Line, "%s is %d bytes, at most %d are allowed", context, len(value), maxExpectTextBytes)
	}
	return value
}

func (p *parser) verifyStep(fields map[string]*yaml.Node, step *Step) {
	if node := fields["health"]; node != nil {
		if on := p.boolean(node, "health"); on != nil {
			step.Health = *on
		}
	}
	if node := fields["url"]; node != nil {
		step.URL = p.verifyURL(node, "url")
		if step.Health {
			p.add(node.Line, "a verify step takes health or url, not both")
		}
	}
	// What the answer must be applies to the address the step asks: its own url
	// or the service's health address.
	if node := fields["expect_status"]; node != nil {
		step.ExpectStatus = p.integer(node, "expect_status", 100, 599)
		if step.URL == "" && !step.Health {
			p.add(node.Line, "expect_status needs url: it is the answer expected from that address")
		}
	}
	if node := fields["expect_text"]; node != nil {
		step.ExpectText = p.expectText(node, "expect_text")
		if step.URL == "" && !step.Health {
			p.add(node.Line, "expect_text needs url: it is the text expected in the answer from that address")
		}
	}
}
