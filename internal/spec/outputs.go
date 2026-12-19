package spec

import (
	"fmt"
	"slices"
	"sort"
	"strings"
	"unicode"
	"unicode/utf8"

	"go.yaml.in/yaml/v3"
)

const outputNamespace = "steps."

// Limits of step outputs.
const (
	MaxOutputs           = 20
	MaxOutputValueLength = 1024 // characters
	MaxOutputsFileBytes  = 16 * 1024
)

// OutputRef is one {steps.<step>.<name>} a step reads, and the field it is in.
type OutputRef struct {
	Step, Name, Field string
}

// FillMode says what text FillOutputs fills.
type FillMode int

const (
	// FillPlain is text written as a template (the form a plan keeps).
	FillPlain FillMode = iota
	// FillJSON is JSON text: a value is inserted JSON-escaped.
	FillJSON
)

// outputReadableFields is the one field of each action that may read an output:
// the fields whose value does not shape the plan (no lock, account, S3 location,
// check or approval depends on it). Everywhere else an output is refused.
var outputReadableFields = map[string]string{
	"run-code":      "env",
	"slack-message": "text",
	"ecs-run-task":  "command",
	"lambda-invoke": "payload",
	"http-request":  "body",
	"ssm-command":   "env",
}

// fixedOutputs is the one table of the outputs the actions other than run-code
// always give, in the order the reference lists them. An action that is not in
// it has none, and a name that is not in its row cannot be read: the reader
// check, the executors and the reference all follow this table.
var fixedOutputs = map[string][]string{
	"lambda-deploy":      {"version", "code_sha256", "versions"},
	"lambda-invoke":      {"status", "result"},
	ActionLambdaAlias:    {"version", "previous", "versions"},
	ActionLambdaShift:    {"version", "previous", "versions"},
	ActionLambdaCheck:    {"invocations", "errors", "error_rate", "throttles", "p99_ms", "iterator_age_ms"},
	"ecs-run-task":       {"task_id", "exit_code"},
	"ecs-deploy":         {"task_definition", "image_digest"},
	"s3-publish":         {"location"},
	"ecr-promote":        {"image_digest", "image_uri", "image_uris"},
	"route53-record":     {"record", "previous", "current"},
	"git-checkout":       {"commit"},
	"github-workflow":    {"run_url", "conclusion"},
	"run-job":            {"run", "result"},
	"http-request":       {"status", "result"},
	"rds-action":         {"snapshot"},
	"ssm-command":        {"command_id", "instances"},
	ActionHelmDiff:       {"add", "change", "remove"},
	ActionHelmUpgrade:    {"revision", "changed"},
	ActionHelmRollback:   {"revision"},
	ActionK8sJob:         {"job", "status", "exit_code"},
	ActionK8sScale:       {"previous_replicas", "previous_min", "previous_max"},
	ActionK8sShutdown:    {"workloads", "cronjobs"},
	ActionK8sResume:      {"workloads", "cronjobs"},
	ActionK8sApply:       {"add", "change", "remove", "changed"},
	ActionK8sCronJob:     {"job", "status"},
	ActionEKSNodegroup:   {"update_id", "status", "changed"},
	ActionEKSAddon:       {"update_id", "version", "changed"},
	UseTerraDuckTelApply: terraDuckTelRunOutputs,
	UseTerraDuckTelPlan:  terraDuckTelRunOutputs,
	UseTerraDuckTelDrift: {"workspace_id", "drifted", "detected_at"},
	UseSnykCheck:         {"digest", "verdict"},
}

// fixedOutputsDo names, for an action whose outputs only some of its do values
// give, the one do value that gives them: rds-action gives its snapshot output
// for do: snapshot only, k8s-cronjob its job and status for do: trigger only. An action that is not here gives its row for every do.
var fixedOutputsDo = map[string]string{"rds-action": "snapshot", ActionK8sCronJob: K8sCronJobTrigger}

// outsideOutputs are the fixed outputs whose value comes from outside
// Yumdrake: what a function chose to answer. Every other fixed output is a
// value Yumdrake itself found or built (a version number, an ARN part, a commit
// id, a status code), which is cleaned and cut but never compared with secrets
// and never refused. Only an output listed here is checked for the secrets of
// the run and for signed links. (github-workflow's run_url and conclusion are
// GitHub's, but they are fixed in shape and carry nothing a function chose.)
var outsideOutputs = map[string][]string{"lambda-invoke": {"result"}, "http-request": {"result"}}

// givenOnlyOutputs are the fixed outputs that are stored only when the leg
// gives them, instead of as "" like every other. A step that reads one a leg
// did not give fails when its own leg starts, rather than reading "": a
// several-function leg gives versions and no single version, a single-function
// one the opposite, and lambda-check gives only the measures it took.
// lambda-deploy's code_sha256 is not in the list: every single-function deploy
// gives it, so the stored outputs of a single-function service stay what they
// always were.
var givenOnlyOutputs = map[string][]string{
	"lambda-deploy":   {"version", "versions"},
	ActionLambdaAlias: {"version", "previous", "versions"},
	ActionLambdaShift: {"version", "previous", "versions"},
	ActionLambdaCheck: {"error_rate", "p99_ms", "iterator_age_ms"},
}

// GivenOnlyOutput says whether the named fixed output of the action is
// stored only when the leg gives it (see givenOnlyOutputs).
func GivenOnlyOutput(use, name string) bool { return contains(givenOnlyOutputs[use], name) }

// OutsideOutput says whether the named fixed output of the action is a value
// from outside Yumdrake (see outsideOutputs).
func OutsideOutput(use, name string) bool { return contains(outsideOutputs[use], name) }

// FixedOutputs lists the outputs a step of the action always gives, nil for an
// action with none (run-code declares its own). do is the step's do value; an
// action whose outputs belong to one do value only (fixedOutputsDo) gives nil
// for any other. do "" asks for the whole row, which decides whether an action
// has fixed outputs at all (to register and guard it).
func FixedOutputs(use, do string) []string {
	if only, ok := fixedOutputsDo[use]; ok && do != "" && do != only {
		return nil
	}
	return slices.Clone(fixedOutputs[use])
}

// OutputReadableField is the field of the action that may read {steps.x.y}, ""
// for an action with none.
func OutputReadableField(use string) string { return outputReadableFields[use] }

// ParseOutputsFile reads the file a run-code step wrote its outputs to: lines
// of name=value, each name declared and written once, each value at most 1024
// characters of text without control characters. Values are not trimmed (only
// the line break that ends a line goes, "\r\n" too). Any other file is refused
// and gives no value at all. What an error says never repeats a value or a line
// that does not look like a declared name.
func ParseOutputsFile(declared []string, data []byte) (map[string]string, error) {
	if len(data) > MaxOutputsFileBytes {
		return nil, fmt.Errorf("the outputs file is larger than %d KiB", MaxOutputsFileBytes/1024)
	}
	var lines []string
	if len(data) > 0 {
		lines = strings.Split(strings.TrimSuffix(string(data), "\n"), "\n")
	}
	values := make(map[string]string, len(declared))
	firstLine := make(map[string]int, len(declared))
	for i, line := range lines {
		number := i + 1
		line = strings.TrimSuffix(line, "\r")
		name, value, found := strings.Cut(line, "=")
		if !found {
			return nil, fmt.Errorf("line %d: expected name=value", number)
		}
		if !contains(declared, name) {
			if validPlaceholderName(name) && len(name) <= maxVarNameLength {
				return nil, fmt.Errorf("line %d: %q is not a declared output", number, name)
			}
			return nil, fmt.Errorf("line %d: the name before = is not a declared output", number)
		}
		if first, repeated := firstLine[name]; repeated {
			return nil, fmt.Errorf("line %d: output %q is written twice (first on line %d)", number, name, first)
		}
		if !utf8.ValidString(value) {
			return nil, fmt.Errorf("line %d: the value of %q is not valid text", number, name)
		}
		if strings.IndexFunc(value, outputControl) >= 0 {
			return nil, fmt.Errorf("line %d: the value of %q holds a control character", number, name)
		}
		if length := utf8.RuneCountInString(value); length > MaxOutputValueLength {
			return nil, fmt.Errorf("line %d: the value of %q is %d characters, at most %d are allowed", number, name, length, MaxOutputValueLength)
		}
		firstLine[name] = number
		values[name] = value
	}
	var missing []string
	for _, name := range declared {
		if _, written := values[name]; !written {
			missing = append(missing, fmt.Sprintf("%q", name))
		}
	}
	switch len(missing) {
	case 0:
		return values, nil
	case 1:
		return nil, fmt.Errorf("output %s was not written", missing[0])
	}
	return nil, fmt.Errorf("outputs %s were not written", strings.Join(missing, ", "))
}

// outputControl is true for the characters an output may not hold: control
// characters, and format and line or paragraph separators (a right-to-left
// override could make what the page shows differ from what is stored).
func outputControl(r rune) bool {
	return unicode.IsControl(r) || unicode.In(r, unicode.Cf, unicode.Zl, unicode.Zp)
}

// CleanOutputValue makes the text an action reports into a value that meets the
// limits of an output: invalid UTF-8 and the characters an output may not hold
// are removed, then it is cut to MaxOutputValueLength characters. cut says it
// was cut. A value an action reports is stored like this and never fails the
// step that did its work (the file of a run-code step, which the code writes,
// is refused instead: see ParseOutputsFile).
func CleanOutputValue(text string) (value string, cut bool) {
	text = strings.ToValidUTF8(text, "")
	text = strings.Map(func(r rune) rune {
		if outputControl(r) {
			return -1
		}
		return r
	}, text)
	if utf8.RuneCountInString(text) <= MaxOutputValueLength {
		return text, false
	}
	return string([]rune(text)[:MaxOutputValueLength]), true
}

// OutputRefs lists the outputs a step reads, in the order of its fields.
func (j Job) OutputRefs(step Step) []OutputRef {
	var refs []OutputRef
	for _, field := range step.templateFields() {
		names, err := field.names()
		if err != nil {
			continue
		}
		for _, name := range names {
			if from, output, ok := OutputRefOf(name); ok {
				refs = append(refs, OutputRef{Step: from, Name: output, Field: field.name})
			}
		}
	}
	return refs
}

// OutputFields lists the fields of the step that read an output: the fields a
// plan marks "filled in during the run".
func (s Step) OutputFields() []string {
	var fields []string
	for _, field := range s.templateFields() {
		names, err := field.names()
		if err != nil {
			continue
		}
		for _, name := range names {
			if IsOutputRef(name) {
				fields = append(fields, field.name)
				break
			}
		}
	}
	return fields
}

// OutputNames lists the outputs of the step: the ones a run-code or
// terragrunt-apply step declares,
// the fixed ones of any other action.
func (s Step) OutputNames() []string {
	if s.Use == "run-code" || s.Use == ActionTerragruntApply {
		return s.Outputs
	}
	return FixedOutputs(s.Use, s.Do)
}

// HasOutput says whether the step gives an output of this name.
func (s Step) HasOutput(name string) bool { return contains(s.OutputNames(), name) }

// outputNames reads the outputs list of a run-code step.
func (p *parser) outputNames(n *yaml.Node) []string {
	items := p.sequence(n, "outputs")
	p.limitEntries(n, len(items), "outputs", MaxOutputs)
	var names []string
	for _, item := range items {
		name := p.text(item, "output name")
		switch {
		case name == "":
		case len(name) > maxVarNameLength || !validPlaceholderName(name):
			p.add(item.Line, "output name %s is invalid: use lower-case letters, digits and underscores, starting with a letter, at most %d characters", excerpt(name), maxVarNameLength)
		case contains(names, name):
			p.add(item.Line, "output %q is listed more than once", name)
		default:
			names = append(names, name)
		}
	}
	return names
}

// firstOutputRefIn is the first {steps.x.y} written in a scalar text, "" for
// none. It looks for the shape anywhere, an escaped brace included: the fields
// that refuse an output refuse the look of one too.
func firstOutputRefIn(text string) string {
	if !strings.Contains(text, "{steps.") {
		return ""
	}
	for _, part := range splitJSONText(text) {
		if part.Name != "" && IsOutputRef(part.Name) {
			return part.Name
		}
	}
	return ""
}

// refuseOutputsIn reports an output written anywhere under n (a value or a
// key), once, naming the field.
func (p *parser) refuseOutputsIn(n *yaml.Node, field string) {
	var found string
	var line int
	var walk func(*yaml.Node)
	walk = func(node *yaml.Node) {
		if found != "" {
			return
		}
		if node.Kind == yaml.ScalarNode {
			if ref := firstOutputRefIn(node.Value); ref != "" {
				found, line = ref, node.Line
			}
			return
		}
		for _, child := range node.Content {
			walk(child)
		}
	}
	walk(n)
	if found != "" {
		p.add(line, "{%s} cannot be used in %s: the value is not known when the run is planned", found, field)
	}
}

// refuseOutputsOutsideReadableFields is the one place that keeps an output out
// of the fields that shape the plan: every field of the step but the one the
// action may read an output in (and the code of run-code or the command of
// ssm-command, which are shell text that is never filled in) is looked at,
// whatever it is.
func (p *parser) refuseOutputsOutsideReadableFields(fields map[string]*yaml.Node, use string) {
	keys := make([]string, 0, len(fields))
	for key := range fields {
		keys = append(keys, key)
	}
	sort.Strings(keys)
	for _, key := range keys {
		if key == "code" || key == "outputs" || outputReadableFields[use] == key || (use == "ssm-command" && key == "command") {
			continue
		}
		p.refuseOutputsIn(fields[key], key)
	}
}

// validateOutputUses checks every output a step reads: the step that writes it
// is in the same group (a run-job step, which has none, may be read from any
// group), declares it and is waited for, and runs for every
// service and environment where the reader runs.
func validateOutputUses(job Job, inv Inventory, add addProblem) {
	graph := newStepGraph(job.AllSteps())
	samples := job.SampleInputs()
	reported := map[string]bool{}
	report := func(line int, format string, args ...any) {
		message := fmt.Sprintf(format, args...)
		if !reported[message] {
			reported[message] = true
			add(line, "%s", message)
		}
	}
	for _, reader := range job.AllSteps() {
		seen := map[string]bool{}
		for _, ref := range job.OutputRefs(reader) {
			if key := ref.Step + "." + ref.Name; seen[key] {
				continue
			} else {
				seen[key] = true
			}
			producer, exists := graph.steps[ref.Step]
			if !exists {
				report(reader.Line, "step %q uses {steps.%s.%s}, but there is no step %q", reader.Name, ref.Step, ref.Name, ref.Step)
				continue
			}
			if producer.Phase() != reader.Phase() {
				// Steps wait only for steps of their own block, and a step of
				// another block may not have run (a failed or skipped step
				// writes nothing, a block runs only for some outcomes): the
				// plan cannot prove it did. This is checked before the
				// outputs of the producer are.
				report(reader.Line, "%s", outputAcrossBlocks(reader, producer, ref))
				continue
			}
			if !producer.HasOutput(ref.Name) {
				switch names := producer.OutputNames(); {
				case producer.Use == "run-code" || producer.Use == ActionTerragruntApply:
					report(reader.Line, "step %q declares no output %q", ref.Step, ref.Name)
				case len(names) == 0 && fixedOutputsDo[producer.Use] != "":
					report(reader.Line, "step %q (%s, do: %s) has no outputs; do: %s has: %s", ref.Step, producer.Use, producer.Do, fixedOutputsDo[producer.Use], strings.Join(fixedOutputs[producer.Use], ", "))
				case len(names) == 0:
					report(reader.Line, "step %q (%s) has no outputs", ref.Step, producer.Use)
				default:
					report(reader.Line, "step %q (%s) has no output %q; it has: %s", ref.Step, producer.Use, ref.Name, strings.Join(names, ", "))
				}
			}
			if producer.AllowFailure && producer.Name != reader.Name {
				report(reader.Line, "%s", readsAllowedMessage(reader.Name, producer.Name))
			}
			switch {
			case slicesIndexName(graph.neededSameGroup(reader), ref.Step) >= 0:
			case producer.Use == "run-job" && graph.reachSetHas(reader, ref.Step):
				// A run-job step has no group and one leg for the run: its outputs
				// are one value per run, read by any step that has waited for it.
			case graph.reachSetHas(reader, ref.Step):
				report(reader.Line, "step %q uses {steps.%s.%s}, but step %q is in group %q, not in group %q", reader.Name, ref.Step, ref.Name, ref.Step, producer.Group, reader.Group)
			default:
				report(reader.Line, "step %q uses {steps.%s.%s}, but does not need step %q", reader.Name, ref.Step, ref.Name, ref.Step)
			}
			if producer.When == "" || producer.Name == reader.Name {
				continue
			}
			group, ok := job.Group(reader.Group)
			if !ok {
				continue
			}
			for _, environment := range inv.Environments {
				if !contains(job.Labels, environment.Label) {
					continue
				}
				for _, name := range group.Services {
					block, inEnvironment := inv.Services[name].Environments[environment.Name]
					if !inEnvironment {
						continue
					}
					values := PlaceholderValuesWithInputs(environment, name, block.Vars, "1.0.0", "1", samples)
					if runs, err := reader.maybeRunsFor(block, values); err != nil || !runs {
						continue
					}
					if runs, err := producer.maybeRunsFor(block, values); err == nil && !runs {
						report(reader.Line, "step %q uses {steps.%s.%s}, but step %q, which writes it, is skipped by its when for service %q in environment %q", reader.Name, ref.Step, ref.Name, ref.Step, name, environment.Name)
					}
				}
			}
		}
	}
}

// outputAcrossBlocks words the refusal of an output read between two blocks.
func outputAcrossBlocks(reader, producer Step, ref OutputRef) string {
	use := fmt.Sprintf("step %q uses {steps.%s.%s}, but step %q ", reader.Name, ref.Step, ref.Name, ref.Step)
	switch {
	case reader.Phase() == PhaseOnFailure:
		// A failure step runs only once ordinary legs failed, so the other
		// producer may never have run.
		return use + "is not a step of on_failure.steps and may not have run when the run fails"
	case producer.Phase() == PhaseOnFailure:
		return use + "is a step of on_failure.steps, which runs only after the run failed"
	case reader.Phase() != PhaseRun:
		return use + fmt.Sprintf("is not a step of %s and may not have run when the run reaches it", blockName(reader.Phase()))
	default:
		return use + fmt.Sprintf("is a step of %s, which runs only after the ordinary steps", blockName(producer.Phase()))
	}
}

// blockName is how a phase is written in a job file: the ordinary steps are
// "steps", the others are the blocks of that name.
func blockName(phase string) string {
	if phase == PhaseRun {
		return "steps"
	}
	return phase + ".steps"
}

func slicesIndexName(steps []Step, name string) int {
	for i, step := range steps {
		if step.Name == name {
			return i
		}
	}
	return -1
}

// reachSetHas says whether reader needs the named step, directly or through
// others, in any group.
func (g *stepGraph) reachSetHas(reader Step, name string) bool {
	g.reach(reader.Name)
	return g.reachSet[reader.Name][name]
}

// prefixOutputRefs puts the include's prefix in front of the step name of every
// output the readable fields of an included step read, so that
// {steps.build.bundle} of a steps file names the step the include calls
// <as>-build. A step the file does not have is reported through missing.
func prefixOutputRefs(step *Step, prefix string, own []string, missing func(step, name string)) {
	rename := func(text string, jsonText bool) string {
		return rewriteOutputRefs(text, jsonText, func(from, name string) string {
			if !contains(own, from) {
				missing(from, name)
				return from
			}
			return prefix + from
		})
	}
	for name, value := range step.Env {
		step.Env[name] = rename(value, false)
	}
	step.Text = rename(step.Text, false)
	for i := range step.Command {
		step.Command[i] = rename(step.Command[i], false)
	}
	step.Payload = rename(step.Payload, true)
}

// rewriteOutputRefs gives each {steps.<step>.<name>} of text the step name
// rename returns, and writes everything else back as it was.
func rewriteOutputRefs(text string, jsonText bool, rename func(step, name string) string) string {
	rewritten := func(name string) string {
		step, output, _ := OutputRefOf(name)
		return "{" + outputNamespace + rename(step, output) + "." + output + "}"
	}
	if jsonText {
		if !readsAsOutput(text) {
			return text
		}
		var out strings.Builder
		for _, part := range splitJSONText(text) {
			switch {
			case part.Name == "":
				out.WriteString(part.Literal)
			case IsOutputRef(part.Name):
				out.WriteString(rewritten(part.Name))
			default:
				out.WriteString("{" + part.Name + "}")
			}
		}
		return out.String()
	}
	parts, err := ParseTemplate(text)
	if err != nil || !hasOutputRef(parts) {
		return text
	}
	var out strings.Builder
	for _, part := range parts {
		switch {
		case part.Name == "":
			out.WriteString(escapeBraces(part.Literal))
		case IsOutputRef(part.Name):
			out.WriteString(rewritten(part.Name))
		default:
			out.WriteString("{" + part.Name + "}")
		}
	}
	return out.String()
}

// OutputRefsIn lists the outputs a text the plan kept reads ({steps.a.b}), in
// order, with repeats; Field is empty. mode says how the text was kept: JSON
// text (a payload) keeps its braces as written, other text doubles the literal
// ones.
func OutputRefsIn(text string, mode FillMode) []OutputRef {
	var names []string
	if mode == FillJSON {
		names = JSONTemplateNames(text)
	} else if found, err := TemplateNames(text); err == nil {
		names = found
	}
	var refs []OutputRef
	for _, name := range names {
		if step, output, ok := OutputRefOf(name); ok {
			refs = append(refs, OutputRef{Step: step, Name: output})
		}
	}
	return refs
}
