package spec

import (
	"bytes"
	"errors"
	"fmt"
	"io"
	"net/url"
	"regexp"
	"strconv"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"

	"go.yaml.in/yaml/v3"
)

const (
	apiVersion = "yumdrake/v1"

	// maxInputBytes bounds what the parser will look at; repositories are untrusted.
	maxInputBytes = 1 << 20
	// maxNestingDepth bounds YAML nesting. Real files nest fewer than ten levels.
	maxNestingDepth = 32
)

var (
	namePattern         = regexp.MustCompile(`^[a-z0-9][a-z0-9-]{0,62}$`)
	awsAccountPattern   = regexp.MustCompile(`^\d{12}$`)
	ecsServicePattern   = regexp.MustCompile(`^arn:aws:ecs:[a-z0-9-]+:\d{12}:service/[A-Za-z0-9_-]+/[A-Za-z0-9_-]+$`)
	ecrRepositoryRegexp = regexp.MustCompile(`^\d{12}\.dkr\.ecr\.[a-z0-9-]+\.amazonaws\.com/[a-z0-9._/-]+$`)
	eventBusNamePattern = regexp.MustCompile(`^[/.A-Za-z0-9_-]{1,256}$`)
	awsRegionPattern    = regexp.MustCompile(`^[a-z]{2}(-[a-z]+)+-\d$`)
	yamlLinePattern     = regexp.MustCompile(`line (\d+)`)
	// grafanaDashboardUIDPattern is a Grafana dashboard UID, at most MaxGrafanaDashboardUIDLength long.
	grafanaDashboardUIDPattern = regexp.MustCompile(`^[A-Za-z0-9_-]{1,40}$`)
)

// Accepted keys per mapping. The parser and KnownFields both read these, so
// the published JSON Schemas cannot drift from what the parser accepts.
var (
	headerFields      = []string{"apiVersion", "kind"}
	accountsFile      = []string{"accounts"}
	accountFields     = []string{"aws_account", "environments", "read_only", "run_locations"}
	environmentFields = []string{"name", "label", "config_fallback"}
	serviceFile       = []string{"name", "versions", "environments"}
	versionsFields    = []string{"pattern", "sort", "limit", "from", "account"}
	serviceEnvFields  = []string{"ecs_service", "ecr_repository", "vars", "ec2", "asg", "rds", "events", "lambda", "health", "logs", "cloudwatch_dashboards", "env_files", "tomls"}
	tagSelectorFields = []string{"region", "tags"}
	lambdaFields      = []string{"function", "functions", "region"}
	healthFields      = []string{"url", "expect_status", "expect_text"}
	logsFields        = []string{"group", "region"}
	// eventsSelectorFields is the events block: a tag selector plus the bus.
	eventsSelectorFields = []string{"region", "tags", "bus"}
	envFileFields        = []string{"name", "source_env_path", "destination_env_path"}
	tomlFields           = []string{"name", "source_toml_path", "destination_toml_path", "source_account"}
	jobFile              = []string{"job", "title", "folder", "environment", "inputs", "inputs_title", "triggers", "groups", "approval", "requires", "notify", "steps", "on_failure", "on_success", "always"}
	onFailureFields      = []string{"steps", "restore"}
	stepBlockFields      = []string{"steps"}
	jobEnvironment       = []string{"labels"}
	groupFields          = []string{"label", "services"}
	approvalFields       = []string{"when", "expires", "slack", "from"}
	approvalFromEntry    = []string{"labels", "groups", "users"}
	approvalWhen         = []string{"labels"}
	requiresFields       = []string{"job", "label", "environment", "when", "same_version", "within"}
	requiresWhen         = []string{"labels"}
	notifyFields         = []string{"slack", "on", "webhook", "coralogix", "grafana", "datadog"}
	webhookFields        = []string{"url", "secret"}
	coralogixFields      = []string{"region", "secret", "application"}
	grafanaFields        = []string{"url", "secret", "dashboard_uid"}
	datadogFields        = []string{"site", "secret"}
	stepFields           = []string{
		"name", "use", "group", "max_parallel", "timeout", "stable_for", "count", "needs", "when",
		"approve", "required", "expires",
		"do", "from", "from_account", "to", "to_account", "target", "account", "max_objects",
		"repo", "ref", "fallback_ref", "from_region", "tag", "to_regions", "scan", "signed_by", "workflow", "inputs",
		"image", "code", "path", "keep", "env", "secrets", "cpu", "memory", "retries_on_interruption", "cache", "outputs",
		"delete", "last", "cache_control", "allow_shrink", "replace_all",
		"distribution", "distributions", "paths", "behaviour", "origin",
		"zone", "zone_account", "record", "type", "weights", "alias_target",
		"url", "expect_status", "expect_text", "health",
		"min", "max", "desired",
		"alias", "payload", "qualifier",
		"command", "container", "entrypoint", "strategy", "run_in", "max_concurrency",
		"pattern", "watch",
		"channel", "text", "retry", "batch", "allow_failure", "job", "versions",
		"method", "headers", "body", "all", "allow_destroy", "expect",
		"connection", "workspace", "branch", "variables", "secret_variables", "fail_on", "max_age",
		"cluster", "namespace", "release", "chart", "version", "values", "set", "revision",
		"approve_on", "wait", "allow_unscanned",
		"manifest", "from_cronjob", "workload", "workloads", "replicas", "condition", "selector", "manifests", "kustomize", "allow_prune", "cronjob",
		"nodegroup", "kubernetes_version", "release_version", "addon", "resolve_conflicts", "allow_overwrite",
		"function", "functions", "steps", "interval", "check", "window", "max_error_rate", "max_throttles", "max_p99_ms", "max_iterator_age_ms",
		"alarms", "allow_insufficient_data", "min_invocations",
	}
	inputFields        = []string{"type", "title", "help", "default", "required", "min", "max", "max_length", "pattern", "options"}
	retryFields        = []string{"attempts", "wait"}
	aliasTargetFields  = []string{"name", "zone", "evaluate_target_health"}
	batchFields        = []string{"size", "wait"}
	cacheControlFields = []string{"match", "value"}
	needFields         = []string{"step", "scope"}
)

// withHeader prepends apiVersion and kind to a file's own top-level keys.
func withHeader(own []string) []string {
	return append(append([]string{}, headerFields...), own...)
}

const defaultVersionPattern = `^v?\d+\.\d+\.\d+(-[0-9A-Za-z.]+)?$`

// AccountList is the accounts file, flattened: the environments in file order,
// each carrying its account, and the read-only accounts (read_only: true, no
// environments), which steps may read from but never change.
type AccountList struct {
	Environments []Environment
	ReadOnly     []string
	// RunLocations: account id -> location name -> location.
	RunLocations map[string]map[string]RunLocation
}

// ParseAccounts parses the single accounts file and flattens it: the
// environments come back in file order, each carrying the AWS account of the
// account that lists it. Read-only accounts are left out; see ParseAccountList.
func ParseAccounts(file string, data []byte) (environments []Environment, problems Problems) {
	list, problems := ParseAccountList(file, data)
	return list.Environments, problems
}

// ParseAccountList parses the single accounts file into its environments and
// its read-only accounts.
func ParseAccountList(file string, data []byte) (list AccountList, problems Problems) {
	p := &parser{file: file}
	defer p.recoverPanic(&problems)
	root := p.load(data, "Accounts")
	if root == nil {
		return AccountList{}, p.problems.Sorted()
	}
	fields := p.fields(root, "file", withHeader(accountsFile)...)
	node := p.require(fields, root, "accounts")
	if node != nil && node.Kind == yaml.SequenceNode && len(node.Content) == 0 {
		p.add(node.Line, "no accounts defined: at least one account is required")
	}
	firstLine := map[string]int{}
	for _, item := range p.sequenceOrEmpty(node, "accounts") {
		account, accountEnvs, readOnly, locations := p.account(item)
		if account != "" {
			if first, dup := firstLine[account]; dup {
				p.add(item.Line, "aws_account %q is listed more than once (first on line %d)", account, first)
			} else {
				firstLine[account] = item.Line
			}
		}
		list.Environments = append(list.Environments, accountEnvs...)
		if len(locations) > 0 && account != "" && list.RunLocations[account] == nil {
			if list.RunLocations == nil {
				list.RunLocations = map[string]map[string]RunLocation{}
			}
			list.RunLocations[account] = locations
		}
		if readOnly && account != "" {
			list.ReadOnly = append(list.ReadOnly, account)
		}
	}
	return list, p.problems.Sorted()
}

// ParseService parses one service file.
func ParseService(file string, data []byte) (service Service, problems Problems) {
	p := &parser{file: file}
	defer p.recoverPanic(&problems)
	root := p.load(data, "Service")
	if root == nil {
		return Service{}, p.problems.Sorted()
	}
	fields := p.fields(root, "service", withHeader(serviceFile)...)
	service = Service{File: file, Environments: map[string]ServiceEnv{}}
	nameNode := p.require(fields, root, "name")
	service.Name = p.name(nameNode, "service name")
	if nameNode != nil {
		service.Line = nameNode.Line
	}
	service.Versions = p.versions(fields["versions"])
	envs := p.fields(p.require(fields, root, "environments"), "environments")
	p.limitEntries(fields["environments"], len(envs), "environments", maxEnvironmentsPerSvc)
	for _, key := range p.orderedKeys(fields["environments"]) {
		p.name(key, "environment name")
		service.Environments[key.Value] = p.serviceEnv(envs[key.Value])
	}
	if node := fields["environments"]; node != nil && len(envs) == 0 {
		p.add(node.Line, "service %q must have at least one environment", service.Name)
	}
	return service, p.problems.Sorted()
}

// ParseJob parses one job file. It cannot follow includes: a job that has one
// gets a problem. Readers that can read the repository use ParseJobWith.
func ParseJob(file string, data []byte) (job Job, problems Problems) {
	return ParseJobWith(file, data, nil)
}

// ParseJobWith parses one job file, reading the steps files its includes name
// through resolve (nil: the reader cannot follow includes). After it returns,
// the job holds plain steps only; see Step.Include and Job.Includes.
func ParseJobWith(file string, data []byte, resolve IncludeResolver) (job Job, problems Problems) {
	p := &parser{file: file}
	defer p.recoverPanic(&problems)
	root := p.load(data, "Job")
	if root == nil {
		return Job{}, p.problems.Sorted()
	}
	fields := p.fields(root, "job", withHeader(jobFile)...)
	job = Job{File: file}
	jobNode := p.require(fields, root, "job")
	job.ID = p.name(jobNode, "job id")
	if job.ID != "" && namePattern.MatchString(job.ID) && !hasLetter(job.ID) {
		p.add(jobNode.Line, "job %q is invalid: %s", job.ID, jobIDNeedsLetter)
	}
	job.Title = p.singleLine(p.require(fields, root, "title"), "title")
	if fields != nil {
		if node, ok := fields["folder"]; ok {
			job.Folder = p.folderPath(node)
		} else {
			p.add(root.Line, "folder is required, for example folder: Backend")
		}
	}

	environment := p.fields(p.require(fields, root, "environment"), "environment", jobEnvironment...)
	labelsNode := p.require(environment, fields["environment"], "labels")
	job.Labels = p.labels(labelsNode, "environment.labels")
	if labelsNode != nil {
		job.LabelsLine = labelsNode.Line
	}

	job.Inputs = []Input{}
	if node := fields["inputs"]; node != nil {
		job.Inputs = p.inputs(node)
	}

	if node := fields["inputs_title"]; node != nil {
		job.InputsTitle = strings.TrimSpace(p.singleLine(node, "inputs_title"))
		switch {
		case node.Kind != yaml.ScalarNode || node.ShortTag() == "!!null":
			// Already reported as not a string.
		case job.InputsTitle == "":
			p.add(node.Line, "inputs_title must not be empty")
		case utf8.RuneCountInString(job.InputsTitle) > maxInputsTitle:
			p.add(node.Line, "inputs_title must be at most %d characters", maxInputsTitle)
		}
		if len(job.Inputs) == 0 {
			p.add(node.Line, "inputs_title needs inputs: it is the heading of the job's questions")
		}
	}

	job.Groups = p.groups(p.require(fields, root, "groups"))

	job.Triggers = []Trigger{}
	if node := fields["triggers"]; node != nil {
		job.Triggers = p.triggers(node)
	}

	if node := fields["approval"]; node != nil {
		job.Approval = p.approval(node)
	}
	if node := fields["requires"]; node != nil {
		job.Requires = p.requires(node, job.ID)
	}
	if node := fields["notify"]; node != nil {
		p.notify(node, &job)
	}

	stepItems := p.sequence(p.require(fields, root, "steps"), "steps")
	job.Steps, job.Includes = p.stepsWithIncludes(fields["steps"], stepItems, resolve)
	p.limitEntries(fields["steps"], len(job.Steps), "steps", maxStepsPerJob)
	if node := fields["on_failure"]; node != nil {
		job.OnFailure = p.onFailure(node)
	}
	if node := fields["on_success"]; node != nil {
		job.OnSuccess = p.stepBlock(node, PhaseOnSuccess)
	}
	if node := fields["always"]; node != nil {
		job.Always = p.stepBlock(node, PhaseAlways)
	}
	p.checkRecordSteps(job)
	return job, p.problems.Sorted()
}

// notify reads the notify block: a Slack channel and a webhook, either or both,
// and the events they are sent.
func (p *parser) notify(node *yaml.Node, job *Job) {
	notify := p.fields(node, "notify", notifyFields...)
	if notify == nil {
		return
	}
	if notify["slack"] == nil && notify["webhook"] == nil && notify["coralogix"] == nil && notify["grafana"] == nil && notify["datadog"] == nil {
		p.add(node.Line, "notify needs slack, webhook, coralogix, grafana or datadog")
	}
	if slack := notify["slack"]; slack != nil {
		channel := p.singleLine(slack, "notify.slack")
		if channel != "" && !strings.HasPrefix(channel, "#") {
			p.add(slack.Line, "notify.slack %q must start with #", channel)
		}
		job.SlackChannel = channel
	}
	if on := notify["on"]; on != nil {
		items := p.sequence(on, "notify.on")
		if len(items) == 0 {
			p.add(on.Line, "notify.on needs at least one event")
		}
		for _, item := range items {
			name := p.text(item, "notify.on event")
			switch {
			case name == "":
			case !contains(NotifyEvents, name):
				p.add(item.Line, "notify.on has the unknown event %s; the events are %s", excerpt(name), strings.Join(NotifyEvents, ", "))
			case contains(job.NotifyOn, name):
				p.add(item.Line, "notify.on lists %q more than once", name)
			default:
				job.NotifyOn = append(job.NotifyOn, name)
			}
		}
	}
	if hook := notify["webhook"]; hook != nil {
		job.Webhook = p.webhook(hook)
	}
	if coralogix := notify["coralogix"]; coralogix != nil {
		job.Coralogix = p.coralogix(coralogix)
	}
	if grafana := notify["grafana"]; grafana != nil {
		job.Grafana = p.grafana(grafana)
	}
	if datadog := notify["datadog"]; datadog != nil {
		job.Datadog = p.datadog(datadog)
	}
}

// grafana reads notify.grafana: the address of the Grafana instance (the rules
// of a webhook address, without a query or fragment), the stored secret that
// holds a service account token, and the dashboard the annotations go on.
func (p *parser) grafana(node *yaml.Node) *Grafana {
	block := &Grafana{Line: node.Line}
	fields := p.fields(node, "notify.grafana", grafanaFields...)
	if fields == nil {
		return block
	}
	if urlNode := p.require(fields, node, "url"); urlNode != nil {
		block.URL = p.singleLine(urlNode, "notify.grafana.url")
		switch problem := WebhookURLProblem(block.URL); {
		case block.URL == "":
		case problem != "":
			p.add(urlNode.Line, "notify.grafana.url %s", problem)
		case hasQueryOrFragment(block.URL):
			p.add(urlNode.Line, "notify.grafana.url cannot have a query or fragment")
		}
	}
	if secret := p.require(fields, node, "secret"); secret != nil {
		block.Secret = p.plainString(secret, "notify.grafana.secret")
		if !secretNamePattern.MatchString(block.Secret) {
			p.add(secret.Line, "notify.grafana.secret %s is invalid: use lower-case letters, digits and underscores, starting with a letter", excerpt(block.Secret))
		}
	}
	if uid := fields["dashboard_uid"]; uid != nil {
		block.DashboardUID = p.plainString(uid, "notify.grafana.dashboard_uid")
		if block.DashboardUID != "" && !grafanaDashboardUIDPattern.MatchString(block.DashboardUID) {
			p.add(uid.Line, "notify.grafana.dashboard_uid %s is not a dashboard UID (letters, digits, - and _, at most %d characters)", excerpt(block.DashboardUID), MaxGrafanaDashboardUIDLength)
		}
	}
	return block
}

// hasQueryOrFragment says whether a webhook-rule address carries a query or a
// fragment, including an empty one ("?" or "#" alone).
func hasQueryOrFragment(raw string) bool {
	if strings.ContainsAny(raw, "?#") {
		return true
	}
	u, err := url.Parse(raw)
	return err == nil && (u.RawQuery != "" || u.Fragment != "")
}

// datadog reads notify.datadog: the Datadog site of the account and the stored
// secret that holds its API key.
func (p *parser) datadog(node *yaml.Node) *Datadog {
	block := &Datadog{Line: node.Line}
	fields := p.fields(node, "notify.datadog", datadogFields...)
	if fields == nil {
		return block
	}
	if siteNode := p.require(fields, node, "site"); siteNode != nil {
		block.Site = p.singleLine(siteNode, "notify.datadog.site")
		if block.Site != "" && !contains(DatadogSites, block.Site) {
			p.add(siteNode.Line, "notify.datadog.site %q is not a Datadog site; the sites are %s", block.Site, strings.Join(DatadogSites, ", "))
		}
	}
	if secret := p.require(fields, node, "secret"); secret != nil {
		block.Secret = p.plainString(secret, "notify.datadog.secret")
		if !secretNamePattern.MatchString(block.Secret) {
			p.add(secret.Line, "notify.datadog.secret %s is invalid: use lower-case letters, digits and underscores, starting with a letter", excerpt(block.Secret))
		}
	}
	return block
}

// coralogix reads notify.coralogix: the region of the Coralogix account, the
// stored secret that holds its API key, and the application the tags are put on.
func (p *parser) coralogix(node *yaml.Node) *Coralogix {
	block := &Coralogix{Line: node.Line}
	fields := p.fields(node, "notify.coralogix", coralogixFields...)
	if fields == nil {
		return block
	}
	if regionNode := p.require(fields, node, "region"); regionNode != nil {
		block.Region = p.singleLine(regionNode, "notify.coralogix.region")
		if block.Region != "" && !contains(CoralogixRegions, block.Region) {
			p.add(regionNode.Line, "notify.coralogix.region %q is not a Coralogix region; the regions are %s", block.Region, strings.Join(CoralogixRegions, ", "))
		}
	}
	if secret := p.require(fields, node, "secret"); secret != nil {
		block.Secret = p.plainString(secret, "notify.coralogix.secret")
		if !secretNamePattern.MatchString(block.Secret) {
			p.add(secret.Line, "notify.coralogix.secret %s is invalid: use lower-case letters, digits and underscores, starting with a letter", excerpt(block.Secret))
		}
	}
	if application := fields["application"]; application != nil {
		block.Application = p.singleLine(application, "notify.coralogix.application")
		if length := utf8.RuneCountInString(block.Application); length > MaxCoralogixApplicationLength {
			p.add(application.Line, "notify.coralogix.application is %d characters, at most %d are allowed", length, MaxCoralogixApplicationLength)
		}
	}
	return block
}

// webhook reads notify.webhook.
func (p *parser) webhook(node *yaml.Node) *Webhook {
	hook := &Webhook{Line: node.Line}
	fields := p.fields(node, "notify.webhook", webhookFields...)
	if fields == nil {
		return hook
	}
	if urlNode := p.require(fields, node, "url"); urlNode != nil {
		hook.URL = p.singleLine(urlNode, "notify.webhook.url")
		if problem := WebhookURLProblem(hook.URL); hook.URL != "" && problem != "" {
			p.add(urlNode.Line, "notify.webhook.url %s", problem)
		}
	}
	if secret := fields["secret"]; secret != nil {
		hook.Secret = p.plainString(secret, "notify.webhook.secret")
		if hook.Secret != "" && !secretNamePattern.MatchString(hook.Secret) {
			p.add(secret.Line, "notify.webhook.secret %q is invalid: use lower-case letters, digits and underscores, starting with a letter", excerpt(hook.Secret))
		}
	}
	return hook
}

// onFailure reads the on_failure block: steps (see phaseSteps) and restore.
func (p *parser) onFailure(n *yaml.Node) *OnFailure {
	fields := p.fields(n, "on_failure", onFailureFields...)
	if fields == nil {
		return nil
	}
	if len(fields) == 0 {
		p.add(n.Line, "on_failure must set steps, restore or both")
		return nil
	}
	block := &OnFailure{Line: n.Line}
	if node := fields["restore"]; node != nil {
		if restore := p.boolean(node, "restore"); restore != nil {
			block.Restore = *restore
		}
	}
	block.Steps = p.phaseSteps(fields["steps"], PhaseOnFailure)
	return block
}

// stepBlock reads the on_success or always block: steps and nothing else.
func (p *parser) stepBlock(n *yaml.Node, phase string) *StepBlock {
	fields := p.fields(n, phase, stepBlockFields...)
	if fields == nil {
		return nil
	}
	if len(fields) == 0 {
		p.add(n.Line, "%s must set steps", phase)
		return nil
	}
	return &StepBlock{Line: n.Line, Steps: p.phaseSteps(fields["steps"], phase)}
}

// phaseSteps reads the steps of a block that runs after the run (on_failure,
// on_success or always): at most MaxStepsPerBlock, none of the actions that
// deploy a version, no include. Each step is marked with its phase.
func (p *parser) phaseSteps(node *yaml.Node, phase string) []Step {
	if node == nil {
		return nil
	}
	where := phase + ".steps"
	items := p.sequence(node, where)
	p.limitEntries(node, len(items), where, MaxStepsPerBlock)
	var steps []Step
	for _, item := range items {
		if isIncludeItem(item) {
			p.add(item.Line, "include is not allowed in %s in this version: write the steps out", where)
			continue
		}
		step := p.step(item)
		if step.Batch != nil {
			p.add(item.Line, "batch is not allowed on steps of %s: they run after the run and are not rolled out in batches", phase)
		}
		if step.Use == "run-job" {
			p.add(item.Line, "step %q uses run-job, which %s does not allow in this version: start another job from the ordinary steps", step.Name, where)
		}
		switch phase {
		case PhaseOnFailure:
			step.OnFailure = true
		case PhaseOnSuccess:
			step.OnSuccess = true
		case PhaseAlways:
			step.Always = true
		}
		if contains(OnFailureForbiddenActions, step.Use) {
			why := "they cannot deploy a version"
			if phase == PhaseOnFailure {
				why = "undoing a deploy is what restore is for"
			}
			p.add(item.Line, "step %q uses %s, which %s does not allow: %s", step.Name, step.Use, where, why)
		}
		steps = append(steps, step)
	}
	return steps
}

// parser accumulates problems for one file.
type parser struct {
	file     string
	problems Problems
	// templates, when set, collects the nodes the parser reads as text with
	// placeholders (see template and plainTemplate), so a caller can ask which
	// fields of a step are templates without keeping a list of its own.
	templates map[*yaml.Node]bool
}

func (p *parser) add(line int, format string, args ...any) {
	p.problems = append(p.problems, Problem{File: p.file, Line: line, Message: boundMessage(fmt.Sprintf(format, args...))})
}

// recoverPanic turns an unexpected panic into a problem so hostile input can
// never crash the caller.
func (p *parser) recoverPanic(out *Problems) {
	if r := recover(); r != nil {
		p.add(0, "internal parser error: %v", r)
		*out = p.problems.Sorted()
	}
}

// load decodes the document into a yaml.Node tree, rejecting everything that is
// not one mapping with the expected apiVersion and kind. It returns nil when the
// file cannot be examined further.
func (p *parser) load(data []byte, wantKind string) *yaml.Node {
	if len(data) > maxInputBytes {
		p.add(0, "file is %d bytes, larger than the %d byte limit", len(data), maxInputBytes)
		return nil
	}
	decoder := yaml.NewDecoder(bytes.NewReader(data))
	var document yaml.Node
	if err := decoder.Decode(&document); err != nil {
		if errors.Is(err, io.EOF) {
			p.add(1, "file is empty")
		} else {
			p.yamlError(err)
			p.hintUnquotedWhen(data)
		}
		return nil
	}
	var extra yaml.Node
	switch err := decoder.Decode(&extra); {
	case err == nil:
		line := extra.Line
		if len(extra.Content) > 0 {
			line = extra.Content[0].Line
		}
		p.add(max(line, 1), "more than one YAML document in the file; use exactly one")
		return nil
	case !errors.Is(err, io.EOF):
		p.yamlError(err)
		return nil
	}

	if !p.checkTree(&document, 0) {
		return nil
	}
	root := &document
	p.refuseReservedRunToken(root)
	if root.Kind == yaml.DocumentNode && len(root.Content) == 1 {
		root = root.Content[0]
	}
	if root.Kind != yaml.MappingNode {
		p.add(max(root.Line, 1), "the top level must be a mapping, found %s", describe(root))
		return nil
	}

	return p.checkHeader(root, wantKind)
}

// checkHeader verifies apiVersion and kind. A wrong kind stops parsing because
// every other field would be reported against the wrong schema.
func (p *parser) checkHeader(root *yaml.Node, wantKind string) *yaml.Node {
	values := map[string]*yaml.Node{}
	for i := 0; i+1 < len(root.Content); i += 2 {
		values[root.Content[i].Value] = root.Content[i+1]
	}
	if node := values["apiVersion"]; node == nil {
		p.add(root.Line, "missing required field %q (expected %q)", "apiVersion", apiVersion)
	} else if node.Kind != yaml.ScalarNode || node.Value != apiVersion {
		p.add(node.Line, "unsupported apiVersion %q, expected %q", node.Value, apiVersion)
	}
	node := values["kind"]
	switch {
	case node == nil:
		p.add(root.Line, "missing required field %q (expected %q)", "kind", wantKind)
		return nil
	case node.Kind != yaml.ScalarNode || node.Value != wantKind:
		p.add(node.Line, "wrong kind %q, expected %q", node.Value, wantKind)
		return nil
	}
	return root
}

// checkTree rejects aliases and over-deep nesting. Aliases are refused outright:
// expanding them is how small documents become enormous ones.
func (p *parser) checkTree(n *yaml.Node, depth int) bool {
	if depth > maxNestingDepth {
		p.add(n.Line, "YAML is nested deeper than %d levels", maxNestingDepth)
		return false
	}
	if n.Kind == yaml.AliasNode {
		p.add(n.Line, "YAML alias *%s is not allowed", cutRunes(n.Value, maxExcerptRunes))
		return false
	}
	for _, child := range n.Content {
		if !p.checkTree(child, depth+1) {
			return false
		}
	}
	return true
}

var (
	whenKeyLine = regexp.MustCompile(`^(\s*)(- )?when:\s*\{`)
	itemLine    = regexp.MustCompile(`^(\s*)- `)
	nameKeyLine = regexp.MustCompile(`^\s*(?:- )?name:\s*(.+?)\s*$`)
)

// hintUnquotedWhen adds the likely cause of a YAML error: the when of a step
// that starts with { and is not quoted, which YAML reads as the start of a
// mapping. Only a when inside the top-level steps list counts (the approval
// block has a when of its own), and the problem names the step when its name
// can be read.
func (p *parser) hintUnquotedWhen(data []byte) {
	lines := strings.Split(string(data), "\n")
	inSteps := false
	for i, line := range lines {
		if line != "" && line[0] != ' ' && line[0] != '\t' && line[0] != '#' && line[0] != '-' {
			inSteps = strings.HasPrefix(line, "steps:")
			continue
		}
		match := whenKeyLine.FindStringSubmatch(line)
		if !inSteps || match == nil {
			continue
		}
		keyColumn := len(match[1])
		if match[2] != "" {
			keyColumn += 2
		}
		if name := stepNameAround(lines, i, keyColumn); name != "" {
			p.add(i+1, "step %q: when must be a quoted text, for example %s", name, whenExample)
		} else {
			p.add(i+1, "when must be a quoted text, for example %s", whenExample)
		}
		return
	}
}

// stepNameAround reads the name of the step item that holds line i, whose key is
// at keyColumn. The item starts at the nearest line that begins a list item to
// the left of the key, or at i itself when the key starts the item.
func stepNameAround(lines []string, i, keyColumn int) string {
	start := i
	if !strings.HasPrefix(strings.TrimSpace(lines[i]), "- ") {
		for start = i - 1; start >= 0; start-- {
			if m := itemLine.FindStringSubmatch(lines[start]); m != nil && len(m[1])+2 <= keyColumn {
				break
			}
		}
	}
	if start < 0 {
		return ""
	}
	for j := start; j < len(lines); j++ {
		if j > start {
			if m := itemLine.FindStringSubmatch(lines[j]); m != nil && len(m[1])+2 <= keyColumn {
				break // the next item
			}
			if t := strings.TrimSpace(lines[j]); t != "" && len(lines[j])-len(strings.TrimLeft(lines[j], " ")) < keyColumn {
				break // a line outside the item
			}
		}
		if m := nameKeyLine.FindStringSubmatch(lines[j]); m != nil {
			name := strings.Trim(m[1], `"'`)
			if name == "" || strings.ContainsAny(name, "{}[]#") {
				return ""
			}
			return name
		}
	}
	return ""
}

func (p *parser) yamlError(err error) {
	message := strings.TrimPrefix(err.Error(), "yaml: ")
	line := 1
	if match := yamlLinePattern.FindStringSubmatch(message); match != nil {
		if parsed, convErr := strconv.Atoi(match[1]); convErr == nil && parsed > 0 {
			line = parsed
		}
	}
	p.add(line, "invalid YAML: %s", message)
}

func describe(n *yaml.Node) string {
	switch n.Kind {
	case yaml.MappingNode:
		return "a mapping"
	case yaml.SequenceNode:
		return "a list"
	case yaml.ScalarNode:
		if n.ShortTag() == "!!null" {
			return "nothing"
		}
		return "a text value" // never the value: it may be a secret in a file that is not a Yumdrake file
	}
	return "an unsupported value"
}

// fields returns a mapping's values by key, reporting non-mappings, non-scalar
// keys, duplicate keys and keys outside allowed. The result is nil when n is
// nil or not a mapping.
func (p *parser) fields(n *yaml.Node, context string, allowed ...string) map[string]*yaml.Node {
	if n == nil {
		return nil
	}
	if n.Kind != yaml.MappingNode {
		p.add(n.Line, "%s must be a mapping, found %s", context, describe(n))
		return nil
	}
	result := make(map[string]*yaml.Node, len(n.Content)/2)
	for i := 0; i+1 < len(n.Content); i += 2 {
		key, value := n.Content[i], n.Content[i+1]
		if key.Kind != yaml.ScalarNode {
			p.add(key.Line, "%s has a key that is not a plain word", context)
			continue
		}
		if _, seen := result[key.Value]; seen {
			p.add(key.Line, "duplicate field %q in %s", key.Value, context)
			continue
		}
		if len(allowed) > 0 && !contains(allowed, key.Value) {
			p.add(key.Line, "unknown field %q in %s (allowed: %s)", key.Value, context, strings.Join(allowed, ", "))
			continue
		}
		result[key.Value] = value
	}
	return result
}

// orderedKeys lists a mapping's key nodes in file order, skipping repeats.
func (p *parser) orderedKeys(n *yaml.Node) []*yaml.Node {
	if n == nil || n.Kind != yaml.MappingNode {
		return nil
	}
	var keys []*yaml.Node
	seen := map[string]bool{}
	for i := 0; i+1 < len(n.Content); i += 2 {
		key := n.Content[i]
		if key.Kind == yaml.ScalarNode && !seen[key.Value] {
			seen[key.Value] = true
			keys = append(keys, key)
		}
	}
	return keys
}

// require returns fields[key], reporting it at parent's line when absent.
func (p *parser) require(fields map[string]*yaml.Node, parent *yaml.Node, key string) *yaml.Node {
	if fields == nil {
		return nil
	}
	node, ok := fields[key]
	if !ok {
		line := 0
		if parent != nil {
			line = parent.Line
		}
		p.add(line, "missing required field %q", key)
		return nil
	}
	return node
}

func (p *parser) sequence(n *yaml.Node, context string) []*yaml.Node {
	if n == nil {
		return nil
	}
	if n.Kind != yaml.SequenceNode {
		p.add(n.Line, "%s must be a list, found %s", context, describe(n))
		return nil
	}
	if len(n.Content) == 0 {
		p.add(n.Line, "%s must not be empty", context)
	}
	return n.Content
}

// limitEntries reports a list or mapping with more than max entries, at the
// line of its node (nil is a field that is not there).
func (p *parser) limitEntries(n *yaml.Node, count int, context string, max int) {
	if n != nil && count > max {
		p.add(n.Line, "%s has %d entries, at most %d are allowed", context, count, max)
	}
}

// singleLine is text for a field that is one line of display text: control
// characters (an ESC would reach the terminal of whoever lists the job) are refused.
// maxInputsTitle is the longest heading a job may give its inputs.
const maxInputsTitle = 80

func (p *parser) singleLine(n *yaml.Node, context string) string {
	value := p.text(n, context)
	if strings.IndexFunc(value, unicode.IsControl) >= 0 {
		p.add(n.Line, "%s must not contain control characters", context)
	}
	return value
}

// text reads a scalar as a string; nil or null yields "" (already reported
// as missing when required).
func (p *parser) text(n *yaml.Node, context string) string {
	if n == nil {
		return ""
	}
	if n.Kind != yaml.ScalarNode || n.ShortTag() == "!!null" {
		p.add(n.Line, "%s must be a string, found %s", context, describe(n))
		return ""
	}
	if n.Value == "" {
		p.add(n.Line, "%s must not be empty", context)
	}
	return n.Value
}

// configName is a config item's name. It becomes part of the key of the stored
// copy, so it must be one path segment.
func (p *parser) configName(n *yaml.Node, context string) string {
	value := p.singleLine(n, context)
	if strings.Contains(value, "/") {
		p.add(n.Line, "%s %q must not contain \"/\"", context, value)
	}
	return value
}

const jobIDNeedsLetter = "a job id needs at least one letter, so it cannot be confused with a job's number"

func hasLetter(s string) bool { return strings.ContainsAny(s, "abcdefghijklmnopqrstuvwxyz") }

// ValidJobID reports whether id is a well-formed job id (the `job:` line of a job file): a name with at
// least one letter, because an id of digits only could be taken for a job's number.
func ValidJobID(id string) bool { return namePattern.MatchString(id) && hasLetter(id) }

func (p *parser) name(n *yaml.Node, context string) string {
	value := p.text(n, context)
	if value != "" && !namePattern.MatchString(value) {
		p.add(n.Line, "%s %q is invalid: use lower-case letters, digits and hyphens, starting with a letter or digit, at most 63 characters", context, value)
	}
	return value
}

// folderPath reads a job's folder: 1 to MaxFolderDepth names separated by "/",
// each 1 to MaxFolderNameLength characters once trimmed, without control
// characters. It returns the names trimmed and joined with "/", or "" when there
// is a problem.
func (p *parser) folderPath(n *yaml.Node) string {
	value := p.text(n, "folder")
	if value == "" {
		return ""
	}
	parts := strings.Split(value, "/")
	if len(parts) > MaxFolderDepth {
		p.add(n.Line, "folder %q has %d levels, at most %d are allowed", value, len(parts), MaxFolderDepth)
		return ""
	}
	for i, part := range parts {
		part = strings.TrimSpace(part)
		parts[i] = part
		switch {
		case part == "":
			p.add(n.Line, "folder %q must not have an empty part: write names separated by single /", value)
			return ""
		case utf8.RuneCountInString(part) > MaxFolderNameLength:
			p.add(n.Line, "folder %q has a name longer than %d characters; each name is at most %d characters", value, MaxFolderNameLength, MaxFolderNameLength)
			return ""
		case strings.IndexFunc(part, unicode.IsControl) >= 0:
			p.add(n.Line, "folder %q must not contain control characters", value)
			return ""
		}
	}
	return strings.Join(parts, "/")
}

func (p *parser) oneOf(n *yaml.Node, context string, allowed []string) string {
	value := p.text(n, context)
	if value != "" && !contains(allowed, value) {
		p.add(n.Line, "%s %q is invalid: must be one of %s", context, value, strings.Join(allowed, ", "))
	}
	return value
}

// label reads one label and checks it against the shared label rule.
func (p *parser) label(n *yaml.Node) string {
	value := p.text(n, "label")
	if value != "" && !ValidLabel(value) {
		p.add(n.Line, "label %q is invalid: %s", value, LabelRule)
	}
	return value
}

func (p *parser) labels(n *yaml.Node, context string) []string {
	var labels []string
	items := p.sequence(n, context)
	p.limitEntries(n, len(items), context, maxListEntries)
	for _, item := range items {
		labels = append(labels, p.label(item))
	}
	return labels
}

// boolean reads a YAML true or false.
func (p *parser) boolean(n *yaml.Node, context string) *bool {
	if n == nil {
		return nil
	}
	if n.Kind != yaml.ScalarNode || n.ShortTag() != "!!bool" {
		p.add(n.Line, "%s must be a boolean (true or false), found %s", context, describe(n))
		return nil
	}
	value := n.Value == "true"
	return &value
}

func (p *parser) integer(n *yaml.Node, context string, minimum, maximum int) int {
	if n == nil {
		return 0
	}
	var value int
	if n.Kind != yaml.ScalarNode || n.ShortTag() != "!!int" || n.Decode(&value) != nil {
		p.add(n.Line, "%s must be a whole number, found %s", context, describe(n))
		return 0
	}
	if value < minimum || value > maximum {
		p.add(n.Line, "%s is %d, must be between %d and %d", context, value, minimum, maximum)
	}
	return value
}

func (p *parser) duration(n *yaml.Node, context string) time.Duration {
	if n == nil {
		return 0
	}
	value := p.text(n, context)
	if value == "" {
		return 0
	}
	parsed, err := time.ParseDuration(value)
	if err != nil {
		p.add(n.Line, "%s %q is not a duration such as 15m or 24h", context, value)
		return 0
	}
	if parsed <= 0 {
		p.add(n.Line, "%s %q must be greater than zero", context, value)
	}
	return parsed
}

func (p *parser) matching(n *yaml.Node, context string, pattern *regexp.Regexp, expected string) string {
	value := p.text(n, context)
	if value != "" && !pattern.MatchString(value) {
		p.add(n.Line, "%s %q is invalid: expected %s", context, value, expected)
	}
	return value
}

// s3Location checks s3://<bucket>/<key> with a non-empty bucket and key.
func (p *parser) s3Location(n *yaml.Node, context string) string {
	value := p.text(n, context)
	if value == "" {
		return ""
	}
	rest, ok := strings.CutPrefix(value, "s3://")
	bucket, key, hasKey := strings.Cut(rest, "/")
	if !ok || !hasKey || bucket == "" || key == "" {
		p.add(n.Line, "%s %q is invalid: expected s3://<bucket>/<key>", context, value)
	}
	return value
}

// sequenceOrEmpty is sequence for lists whose emptiness the caller reports
// with a message of its own.
func (p *parser) sequenceOrEmpty(n *yaml.Node, context string) []*yaml.Node {
	if n != nil && n.Kind == yaml.SequenceNode && len(n.Content) == 0 {
		return nil
	}
	return p.sequence(n, context)
}

// account reads one account entry and returns its AWS account id with its
// environments, each already stamped with that id, whether it is read-only,
// and its run locations.
func (p *parser) account(n *yaml.Node) (string, []Environment, bool, map[string]RunLocation) {
	fields := p.fields(n, "account", accountFields...)
	var id string
	if node := p.require(fields, n, "aws_account"); node != nil {
		if node.Kind == yaml.ScalarNode && node.ShortTag() != "!!str" {
			p.add(node.Line, "aws_account %s must be written as a quoted string such as \"111111111111\"", excerpt(node.Value))
		} else {
			id = p.matching(node, "aws_account", awsAccountPattern, "exactly 12 digits")
		}
	}
	if flag := p.boolean(fields["read_only"], "read_only"); flag != nil && *flag {
		if fields["environments"] != nil {
			p.add(fields["environments"].Line, "account %q is read_only, so it has no environments: remove environments or read_only", id)
		}
		if node := fields["run_locations"]; node != nil {
			keys := p.orderedKeys(node)
			for _, key := range keys {
				p.add(key.Line, "account %q is read_only, so it cannot have run location %q: nothing may change a read-only account", id, key.Value)
			}
			if len(keys) == 0 { // written as something other than a mapping, or empty
				p.add(node.Line, "account %q is read_only, so it cannot have run_locations: nothing may change a read-only account", id)
			}
		}
		return id, nil, true, nil
	}
	var locations map[string]RunLocation
	if node := fields["run_locations"]; node != nil {
		locations = p.runLocations(node, id)
	}
	envsNode := p.require(fields, n, "environments")
	if envsNode != nil && envsNode.Kind == yaml.SequenceNode && len(envsNode.Content) == 0 {
		if id == "" {
			p.add(envsNode.Line, "account must have at least one environment")
		} else {
			p.add(envsNode.Line, "account %q must have at least one environment", id)
		}
	}
	var environments []Environment
	for _, item := range p.sequenceOrEmpty(envsNode, "environments") {
		environment := p.environment(item)
		environment.AWSAccount = id
		environments = append(environments, environment)
	}
	return id, environments, false, locations
}

func (p *parser) environment(n *yaml.Node) Environment {
	environment := Environment{Line: n.Line}
	fields := p.fields(n, "environment", environmentFields...)
	environment.Name = p.name(p.require(fields, n, "name"), "environment name")
	environment.Label = p.label(p.require(fields, n, "label"))
	environment.ConfigFallback = p.boolean(fields["config_fallback"], "config_fallback")
	return environment
}

func (p *parser) versions(n *yaml.Node) VersionRule {
	rule := VersionRule{Pattern: defaultVersionPattern, Sort: "semver", Limit: 100}
	if n == nil {
		return rule
	}
	fields := p.fields(n, "versions", versionsFields...)
	if node := fields["pattern"]; node != nil {
		if pattern := p.text(node, "versions.pattern"); pattern != "" {
			if _, err := regexp.Compile(pattern); err != nil {
				p.add(node.Line, "versions.pattern %q is not a valid regular expression: %s", pattern, regexpProblem(err))
			}
			rule.Pattern = pattern
		}
	}
	if node := fields["sort"]; node != nil {
		if sortOrder := p.oneOf(node, "versions.sort", []string{"semver", "pushed"}); sortOrder != "" {
			rule.Sort = sortOrder
		}
	}
	if node := fields["limit"]; node != nil {
		rule.Limit = p.integer(node, "versions.limit", 1, 1000)
	}
	if node := fields["from"]; node != nil {
		rule.From = p.versionsFrom(node)
		if rule.Sort == "pushed" && fields["sort"] != nil {
			what := "an S3 listing"
			if _, ok := rule.GitHubRepo(); ok {
				what = "a list of branches"
			}
			p.add(fields["sort"].Line, "versions.sort: pushed cannot be used with versions.from: %s has no push time; use semver", what)
		}
	}
	if node := fields["account"]; node != nil {
		rule.Account = p.quotedAccount(node, "versions.account")
		if fields["from"] == nil {
			p.add(node.Line, "versions.account needs versions.from: it names the account whose role lists that location")
		} else if _, ok := rule.GitHubRepo(); ok {
			p.add(node.Line, "versions.account cannot be used with a github:// versions.from: the repository's GitHub connection (Admin, GitHub) lists the branches")
		}
	}
	return rule
}

// versionsFrom checks s3://<bucket>/<key template> with {version} once, as a
// whole path segment of the key, and optionally {service}.
func (p *parser) versionsFrom(n *yaml.Node) string {
	value := p.text(n, "versions.from")
	if value == "" {
		return ""
	}
	if strings.HasPrefix(value, GitHubScheme) {
		if err := ValidRepo(strings.TrimPrefix(value, GitHubScheme)); err != nil {
			p.add(n.Line, "versions.from %q is invalid: expected github://<owner>/<repo> with both written out (%v)", value, err)
		}
		return value
	}
	parts, err := ParseTemplate(value)
	if err != nil {
		p.add(n.Line, "versions.from %q is invalid: %v", value, err)
		return value
	}
	key, ok := s3TemplateKey(value)
	if !ok {
		p.add(n.Line, "versions.from %q is invalid: expected s3://<bucket>/<key template> or github://<owner>/<repo>", value)
		return value
	}
	bucket := strings.TrimSuffix(strings.TrimPrefix(value, "s3://"), "/"+key)
	if strings.ContainsAny(bucket, "{}") {
		p.add(n.Line, "versions.from %q is invalid: the bucket must be written out, without placeholders", value)
	} else if !bucketNamePattern.MatchString(bucket) {
		p.add(n.Line, "versions.from %q is invalid: %q is not a valid bucket name", value, bucket)
	}
	versionCount := 0
	for _, part := range parts {
		switch part.Name {
		case "":
		case "version":
			versionCount++
		case "service":
		default:
			p.add(n.Line, "versions.from %q is invalid: {%s} is not available here; only {version} and {service} are", value, part.Name)
		}
	}
	if versionCount != 1 {
		p.add(n.Line, "versions.from %q must contain {version} exactly once", value)
		return value
	}
	whole := false
	for _, segment := range strings.Split(key, "/") {
		if segment == "{version}" {
			whole = true
		}
	}
	if !whole {
		if strings.Contains(bucket, "version") {
			p.add(n.Line, "versions.from %q is invalid: {version} cannot be in the bucket", value)
		} else {
			p.add(n.Line, "versions.from %q is invalid: {version} must be a whole path segment, such as .../{version}/...", value)
		}
	}
	return value
}

// quotedAccount reads a 12-digit AWS account id written as a quoted string.
func (p *parser) quotedAccount(n *yaml.Node, context string) string {
	if n.Kind == yaml.ScalarNode && n.ShortTag() != "!!str" {
		p.add(n.Line, "%s %s must be written as a quoted string such as \"111111111111\"", context, excerpt(n.Value))
		return ""
	}
	return p.matching(n, context, awsAccountPattern, "exactly 12 digits")
}

func (p *parser) serviceEnv(n *yaml.Node) ServiceEnv {
	env := ServiceEnv{Line: n.Line}
	fields := p.fields(n, "service environment", serviceEnvFields...)
	// ecs_service and ecr_repository come as a pair: both, or neither (a service
	// that only owns files and vars, such as a static site).
	// A lambda block lets ecr_repository stand alone: it is then the repository
	// of the function's container image, and there is no ECS service.
	imageOfFunction := fields != nil && fields["lambda"] != nil && fields["ecs_service"] == nil && fields["ecr_repository"] != nil
	switch {
	case imageOfFunction:
		env.ECRRepository = p.matching(fields["ecr_repository"], "ecr_repository", ecrRepositoryRegexp,
			"a full URI such as <account>.dkr.ecr.<region>.amazonaws.com/<repository>")
	case fields != nil && (fields["ecs_service"] != nil || fields["ecr_repository"] != nil):
		env.ECSService = p.matching(p.require(fields, n, "ecs_service"), "ecs_service", ecsServicePattern,
			"a full ARN such as arn:aws:ecs:<region>:<account>:service/<cluster>/<service>")
		env.ECRRepository = p.matching(p.require(fields, n, "ecr_repository"), "ecr_repository", ecrRepositoryRegexp,
			"a full URI such as <account>.dkr.ecr.<region>.amazonaws.com/<repository>")
	}
	env.Vars = p.vars(fields["vars"])
	env.EC2 = p.tagSelector(fields["ec2"], "ec2")
	env.ASG = p.tagSelector(fields["asg"], "asg")
	env.RDS = p.tagSelector(fields["rds"], "rds")
	env.Events = p.tagSelector(fields["events"], "events")
	env.Lambda = p.lambdaBlock(fields["lambda"])
	env.Health = p.healthBlock(fields["health"])
	env.Logs = p.logsBlock(fields["logs"])
	env.CloudWatchDashboards = p.cloudWatchDashboards(fields["cloudwatch_dashboards"])
	envFiles := p.optionalSequence(fields["env_files"], "env_files")
	p.limitEntries(fields["env_files"], len(envFiles), "env_files", maxListEntries)
	for _, item := range envFiles {
		itemFields := p.fields(item, "env file", envFileFields...)
		file := EnvFile{Line: item.Line}
		file.Name = p.configName(p.require(itemFields, item, "name"), "env file name")
		file.Source = p.sourceEnvPath(p.require(itemFields, item, "source_env_path"))
		file.Destination = p.s3Location(p.require(itemFields, item, "destination_env_path"), "destination_env_path")
		env.EnvFiles = append(env.EnvFiles, file)
	}
	tomls := p.optionalSequence(fields["tomls"], "tomls")
	p.limitEntries(fields["tomls"], len(tomls), "tomls", maxListEntries)
	for _, item := range tomls {
		itemFields := p.fields(item, "toml", tomlFields...)
		toml := Toml{Line: item.Line}
		toml.Name = p.configName(p.require(itemFields, item, "name"), "toml name")
		toml.Source = p.s3Location(p.require(itemFields, item, "source_toml_path"), "source_toml_path")
		toml.Destination = p.s3Location(p.require(itemFields, item, "destination_toml_path"), "destination_toml_path")
		if node := itemFields["source_account"]; node != nil {
			toml.SourceAccount = p.quotedAccount(node, "source_account")
		}
		env.Tomls = append(env.Tomls, toml)
	}
	return env
}

// lambdaBlock reads a lambda block: the function's name (function) or the
// names of several (functions), and the region. It returns
// nil when the block is absent.
func (p *parser) lambdaBlock(n *yaml.Node) *LambdaBlock {
	if n == nil {
		return nil
	}
	block := &LambdaBlock{Line: n.Line}
	fields := p.fields(n, "lambda", lambdaFields...)
	if fields == nil {
		return block
	}
	switch listNode := fields["functions"]; {
	case listNode != nil && fields["function"] != nil:
		p.add(n.Line, "lambda takes function or functions, not both")
	case listNode != nil:
		block.Functions = p.lambdaFunctionNames(listNode, "lambda.functions")
		if length := LambdaVersionsOutputLength(block.Functions); length > MaxLambdaVersionsOutput {
			p.add(listNode.Line, "lambda.functions names functions whose versions output could be %d characters, at most %d are allowed: use fewer or shorter names", length, MaxLambdaVersionsOutput)
		}
	default:
		block.Function = p.matching(p.require(fields, n, "function"), "lambda.function", functionNamePattern, lambdaFunctionNameRule)
	}
	block.Region = p.matching(p.require(fields, n, "region"), "lambda.region", awsRegionPattern, "a region such as eu-central-1")
	return block
}

// healthBlock reads a health block: the address of the service and what its
// answer must be. The address follows the rules of the url of a verify step. It
// returns nil when the block is absent.
func (p *parser) healthBlock(n *yaml.Node) *HealthBlock {
	if n == nil {
		return nil
	}
	block := &HealthBlock{Line: n.Line}
	fields := p.fields(n, "health", healthFields...)
	if fields == nil {
		return block
	}
	if node := p.require(fields, n, "url"); node != nil {
		if !p.healthURLHasNoRunPlaceholder(node) {
			block.URL = p.verifyURL(node, "health.url")
		}
	}
	if node := fields["expect_status"]; node != nil {
		block.ExpectStatus = p.integer(node, "health.expect_status", 100, 599)
	}
	if node := fields["expect_text"]; node != nil {
		block.ExpectText = p.expectText(node, "health.expect_text")
	}
	return block
}

// healthURLHasNoRunPlaceholder reports (and adds a problem for) a placeholder in
// the address of a health block that the service itself cannot fill in. The
// block belongs to the inventory, so only {env}, {label}, {service}, {account}
// and plain names (the service's vars, checked when a job uses the block) are
// allowed; anything else, of any present or future kind ({input.x}, {version},
// {run}, {steps.x.y}, {param.x}, ...), is refused.
func (p *parser) healthURLHasNoRunPlaceholder(node *yaml.Node) bool {
	text := strings.NewReplacer("{{", "", "}}", "").Replace(node.Value)
	found := false
	for _, m := range anyPlaceholderPattern.FindAllStringSubmatch(text, -1) {
		name := m[1]
		if name == "version" || name == "run" || !validPlaceholderName(name) {
			p.add(node.Line, "health.url uses {%s}, but the health block cannot use it: it belongs to the service, so only {env}, {label}, {service}, {account} and the service's vars work there", name)
			found = true
		}
	}
	return found
}

var anyPlaceholderPattern = regexp.MustCompile(`\{([^{}]*)\}`)

// logsBlock reads a logs block: the name and region of the CloudWatch log group
// the log-check step reads. It returns nil when the block is absent.
func (p *parser) logsBlock(n *yaml.Node) *LogsBlock {
	if n == nil {
		return nil
	}
	block := &LogsBlock{Line: n.Line}
	fields := p.fields(n, "logs", logsFields...)
	if fields == nil {
		return block
	}
	block.Group = p.matching(p.require(fields, n, "group"), "logs.group", logGroupNamePattern,
		"a log group name (letters, digits and . - _ / #, at most 512 characters)")
	block.Region = p.matching(p.require(fields, n, "region"), "logs.region", awsRegionPattern, "a region such as eu-central-1")
	return block
}

// maxCloudWatchDashboards is the most dashboards an environment may annotate.
const maxCloudWatchDashboards = 10

// dashboardNamePattern is a CloudWatch dashboard name.
var dashboardNamePattern = regexp.MustCompile(`^[A-Za-z0-9_-]{1,255}$`)

// cloudWatchDashboards reads cloudwatch_dashboards: the names of the dashboards
// that get a deploy annotation, in file order. It returns nil when the field is absent.
func (p *parser) cloudWatchDashboards(n *yaml.Node) []string {
	if n == nil {
		return nil
	}
	if n.Kind == yaml.SequenceNode && len(n.Content) == 0 {
		p.add(n.Line, "cloudwatch_dashboards needs at least one dashboard")
		return nil
	}
	items := p.sequence(n, "cloudwatch_dashboards")
	p.limitEntries(n, len(items), "cloudwatch_dashboards", maxCloudWatchDashboards)
	var names []string
	for _, item := range items {
		name := p.text(item, "cloudwatch_dashboards entry")
		switch {
		case name == "":
		case !dashboardNamePattern.MatchString(name):
			p.add(item.Line, "cloudwatch_dashboards entry %s is not a dashboard name (letters, digits, - and _, at most 255 characters)", excerpt(name))
		case contains(names, name):
			p.add(item.Line, "cloudwatch_dashboards lists %q more than once", name)
		default:
			names = append(names, name)
		}
	}
	return names
}

// tagSelector reads an ec2, asg or events block: a region and the tags every matching
// resource carries. It returns nil when the block is absent.
func (p *parser) tagSelector(n *yaml.Node, context string) *TagSelector {
	if n == nil {
		return nil
	}
	selector := &TagSelector{Line: n.Line}
	allowed := tagSelectorFields
	if context == "events" {
		allowed = eventsSelectorFields
	}
	fields := p.fields(n, context, allowed...)
	if fields == nil {
		return selector
	}
	if busNode := fields["bus"]; busNode != nil {
		selector.Bus = p.matching(busNode, context+".bus", eventBusNamePattern, "an event bus name of letters, digits, / . - and _, at most 256 characters")
	}
	selector.Region = p.matching(p.require(fields, n, "region"), context+".region", awsRegionPattern, "a region such as eu-central-1")
	if tagsNode := p.require(fields, n, "tags"); tagsNode != nil {
		selector.Tags = p.selectorTags(tagsNode, context)
	}
	return selector
}

// selectorTags reads the tags of a selector, held to the AWS tag limits.
func (p *parser) selectorTags(n *yaml.Node, context string) map[string]string {
	fields := p.fields(n, context+".tags")
	if fields == nil {
		return nil
	}
	switch {
	case len(fields) < minSelectorTags:
		p.add(n.Line, "%s.tags has %d entries, at least %d is required", context, len(fields), minSelectorTags)
	case len(fields) > maxSelectorTags:
		p.add(n.Line, "%s.tags has %d entries, at most %d are allowed", context, len(fields), maxSelectorTags)
	}
	tags := make(map[string]string, len(fields))
	for _, key := range p.orderedKeys(n) {
		name := key.Value
		switch {
		case name == "":
			p.add(key.Line, "%s tag key must not be empty", context)
		case utf8.RuneCountInString(name) > maxTagKeyLength:
			p.add(key.Line, "%s tag key %q is %d characters, at most %d are allowed", context, excerpt(name), utf8.RuneCountInString(name), maxTagKeyLength)
		case strings.HasPrefix(name, "aws:"):
			p.add(key.Line, "%s tag key %q must not start with aws:", context, name)
		case strings.IndexFunc(name, unicode.IsControl) >= 0:
			p.add(key.Line, "%s tag key must not contain a control character", context)
		}
		node := fields[name]
		if node == nil {
			continue
		}
		value := p.text(node, context+" tag "+excerpt(name))
		if length := utf8.RuneCountInString(value); length > maxTagValueLength {
			p.add(node.Line, "%s tag %s is %d characters, at most %d are allowed", context, excerpt(name), length, maxTagValueLength)
		}
		if strings.IndexFunc(value, unicode.IsControl) >= 0 {
			p.add(node.Line, "%s tag %s must not contain a control character", context, excerpt(name))
		}
		tags[name] = value
	}
	return tags
}

// vars reads a service environment's vars: names to short strings.
func (p *parser) vars(n *yaml.Node) map[string]string {
	if n == nil {
		return nil
	}
	fields := p.fields(n, "vars")
	if fields == nil {
		return nil
	}
	if len(fields) > maxVarsPerEnvironment {
		p.add(n.Line, "vars has %d entries, at most %d are allowed", len(fields), maxVarsPerEnvironment)
	}
	vars := make(map[string]string, len(fields))
	for _, key := range p.orderedKeys(n) {
		name := key.Value
		switch {
		case IsBuiltinPlaceholder(name):
			p.add(key.Line, "var name %q is a built-in placeholder; pick another name", name)
		case len(name) > maxVarNameLength || !varNamePattern.MatchString(name):
			p.add(key.Line, "var name %q is invalid: use lower-case letters, digits and underscores, starting with a letter, at most %d characters", name, maxVarNameLength)
		}
		node := fields[name]
		if node == nil {
			continue
		}
		value := p.plainString(node, "var "+name)
		if len(value) > maxVarValueLength {
			p.add(node.Line, "var %s is %d bytes, at most %d are allowed", name, len(value), maxVarValueLength)
		}
		if strings.IndexFunc(value, unicode.IsControl) >= 0 {
			p.add(node.Line, "var %s must not contain a control character", name)
		}
		vars[name] = value
	}
	return vars
}

// plainString reads a scalar as a string, accepting the empty string.
func (p *parser) plainString(n *yaml.Node, context string) string {
	if n.Kind != yaml.ScalarNode || n.ShortTag() == "!!null" {
		p.add(n.Line, "%s must be a string, found %s", context, describe(n))
		return ""
	}
	return n.Value
}

// optionalSequence is sequence for optional fields, where an absent field is fine.
func (p *parser) optionalSequence(n *yaml.Node, context string) []*yaml.Node {
	if n == nil {
		return nil
	}
	return p.sequence(n, context)
}

// sourceEnvPath checks <owner>/<repo>/<path>: at least three non-empty parts.
func (p *parser) sourceEnvPath(n *yaml.Node) string {
	value := p.text(n, "source_env_path")
	if value == "" {
		return ""
	}
	parts := strings.Split(value, "/")
	valid := len(parts) >= 3
	for _, part := range parts {
		valid = valid && part != ""
	}
	if !valid {
		p.add(n.Line, "source_env_path %q is invalid: expected <owner>/<repo>/<path>", value)
		return value
	}
	// Refused, never cleaned: a path that needs cleaning could name a file
	// outside the repository the line says it reads.
	for _, part := range parts {
		if part == "." || part == ".." || strings.ContainsAny(part, "\\%") ||
			strings.IndexFunc(part, unicode.IsControl) >= 0 {
			p.add(n.Line, "source_env_path %q is invalid: the path must not contain a %q or %q segment, a backslash, a percent sign or a control character", value, ".", "..")
			break
		}
	}
	return value
}

// groups reads the groups mapping, keeping file order.
func (p *parser) groups(n *yaml.Node) []Group {
	fields := p.fields(n, "groups")
	if n != nil && len(fields) == 0 && n.Kind == yaml.MappingNode {
		p.add(n.Line, "groups must not be empty")
	}
	var groups []Group
	p.limitEntries(n, len(fields), "groups", maxGroupsPerJob)
	for _, key := range p.orderedKeys(n) {
		node := fields[key.Value]
		if node == nil {
			continue
		}
		group := Group{ID: p.name(key, "group id"), Line: key.Line}
		values := p.fields(node, "group "+key.Value, groupFields...)
		if labelNode := values["label"]; labelNode != nil {
			group.Label = p.singleLine(labelNode, "group label")
		}
		serviceItems := p.sequence(p.require(values, node, "services"), "group services")
		p.limitEntries(values["services"], len(serviceItems), "group services", maxServicesPerGroup)
		for _, service := range serviceItems {
			group.Services = append(group.Services, p.name(service, "service name"))
		}
		groups = append(groups, group)
	}
	return groups
}

func (p *parser) approval(n *yaml.Node) *Approval {
	fields := p.fields(n, "approval", approvalFields...)
	approval := &Approval{Expires: 24 * time.Hour}
	when := p.fields(p.require(fields, n, "when"), "approval.when", approvalWhen...)
	labelsNode := p.require(when, fields["when"], "labels")
	approval.Labels = p.labels(labelsNode, "approval.when.labels")
	if labelsNode != nil {
		approval.Line = labelsNode.Line
	}
	if node := fields["expires"]; node != nil {
		if expires := p.duration(node, "approval.expires"); expires > 0 {
			approval.Expires = expires
		}
	}
	if node := fields["from"]; node != nil {
		approval.From = p.approvalFrom(node)
	}
	if node := fields["slack"]; node != nil {
		// An unquoted #channel is a YAML comment, so the value is null: report it
		// as an empty channel rather than as a missing string.
		channel := ""
		if node.ShortTag() != "!!null" {
			channel = p.singleLine(node, "approval.slack")
		}
		if channel == ApprovalSlackNone || (len(channel) > 1 && strings.HasPrefix(channel, "#") && !strings.ContainsFunc(channel, unicode.IsSpace)) {
			approval.Slack = channel
		} else {
			p.add(node.Line, "approval.slack %q must be a channel starting with # or none", channel)
		}
	}
	return approval
}

// approvalFrom reads approval.from: one {groups, users} mapping that applies to
// every label of approval.when, or a list of {labels, groups, users} entries,
// each naming approvers for the labels it lists.
func (p *parser) approvalFrom(n *yaml.Node) []ApprovalFrom {
	if n.Kind == yaml.MappingNode {
		approvers := p.approvers(n, "approval.from")
		if approvers == nil {
			return nil
		}
		return []ApprovalFrom{{Approvers: *approvers}}
	}
	var entries []ApprovalFrom
	seen := map[string]bool{}
	for _, item := range p.sequence(n, "approval.from") {
		fields := p.fields(item, "approval.from entry", approvalFromEntry...)
		if fields == nil {
			continue
		}
		labels := p.labels(p.require(fields, item, "labels"), "approval.from labels")
		for _, label := range labels {
			if seen[label] {
				p.add(item.Line, "approval.from names label %q twice", label)
			}
			seen[label] = true
		}
		approvers := p.approverNames(item, fields, "approval.from entry")
		if approvers != nil && len(labels) > 0 {
			entries = append(entries, ApprovalFrom{Labels: labels, Approvers: *approvers})
		}
	}
	return entries
}

// need reads a needs item: a bare step name or a {step, scope} mapping.
func (p *parser) need(n *yaml.Node) Need {
	if n.Kind == yaml.ScalarNode {
		return Need{Step: p.name(n, "needs step"), Scope: "step", Line: n.Line}
	}
	fields := p.fields(n, "needs item", needFields...)
	need := Need{Scope: "step", Line: n.Line}
	need.Step = p.name(p.require(fields, n, "step"), "needs step")
	if node := fields["scope"]; node != nil {
		if scope := p.oneOf(node, "needs scope", []string{"step", "service"}); scope != "" {
			need.Scope = scope
		}
	}
	return need
}

func contains(values []string, want string) bool {
	for _, value := range values {
		if value == want {
			return true
		}
	}
	return false
}

// ReservedRunToken is text that stands for the number of a started run in the
// plan of a job another job starts; written anywhere else it would become that
// number, so it is refused wherever text is read.
const ReservedRunToken = "YUMDRAKE-STARTED-RUN-NUMBER"

// ContainsReservedRunToken says whether the text holds ReservedRunToken.
func ContainsReservedRunToken(text string) bool { return strings.Contains(text, ReservedRunToken) }

// refuseReservedRunToken refuses ReservedRunToken in any key or value of the file.
func (p *parser) refuseReservedRunToken(n *yaml.Node) {
	if n == nil {
		return
	}
	if n.Kind == yaml.ScalarNode && ContainsReservedRunToken(n.Value) {
		p.add(max(n.Line, 1), "the text %s is reserved and cannot be used", ReservedRunToken)
	}
	for _, child := range n.Content {
		p.refuseReservedRunToken(child)
	}
}
