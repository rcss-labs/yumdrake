package spec

import (
	"fmt"
	"math"
	"regexp"
	"strconv"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"

	"go.yaml.in/yaml/v3"
)

// Limits of the Lambda steps' fields.
const (
	// MaxLambdaAlarms is the most alarms a lambda-check names.
	MaxLambdaAlarms = 10
	// maxLambdaAlarmName is CloudWatch's limit for an alarm name.
	maxLambdaAlarmName = 255
	// maxLambdaVersionDigits is the longest a published version number is
	// taken to be (LambdaVersionsOutputLength counts 10 digits).
	maxLambdaVersionDigits = 10
	// maxLambdaBound caps the numeric bounds of a check at what fits an int32.
	maxLambdaBound = math.MaxInt32
)

// lambdaVersionPattern is a published version number: whole, from 1, written
// without a sign or leading zero ($LATEST is not a version).
var lambdaVersionPattern = regexp.MustCompile(`^[1-9][0-9]*$`)

// lambdaCheckKeys are the fields that make up a LambdaCheck. lambda-check
// takes them on the step; a lambda-shift takes them in check:, without
// window and wait.
var lambdaCheckKeys = []string{"window", "max_error_rate", "max_throttles", "max_p99_ms", "max_iterator_age_ms", "alarms", "allow_insufficient_data", "min_invocations", "wait"}

// lambdaShiftCheckKeys are the fields a lambda-shift's check: takes.
var lambdaShiftCheckKeys = []string{"max_error_rate", "max_throttles", "max_p99_ms", "max_iterator_age_ms", "alarms", "allow_insufficient_data", "min_invocations"}

// lambdaToFields are the keys of the to: mapping of lambda-alias and lambda-shift.
var lambdaToFields = []string{"version", "alias", "step"}

const lambdaConditionList = "max_error_rate, max_throttles, max_p99_ms, max_iterator_age_ms or alarms"

// lambdaFunctionNames reads a list of function names: 1 to MaxLambdaFunctions,
// each a function name as the block writes it, none twice.
func (p *parser) lambdaFunctionNames(n *yaml.Node, context string) []string {
	items := p.sequence(n, context)
	p.limitEntries(n, len(items), context, MaxLambdaFunctions)
	var names []string
	seen := map[string]bool{}
	for _, item := range items {
		name := p.matching(item, context, functionNamePattern, lambdaFunctionNameRule)
		switch {
		case name == "":
		case seen[name]:
			p.add(item.Line, "%s names %q twice", context, name)
		default:
			seen[name] = true
			names = append(names, name)
		}
	}
	return names
}

const lambdaFunctionNameRule = "a function name (letters, digits, - and _, at most 64 characters), not an ARN and without a qualifier"

// lambdaSelector reads function: and functions: of a Lambda step into
// step.Lambda.Functions (the step's own Lambda is made when needed).
func (p *parser) lambdaSelector(n *yaml.Node, fields map[string]*yaml.Node, step *Step) {
	one, many := fields["function"], fields["functions"]
	var names []string
	switch {
	case one != nil && many != nil:
		p.add(n.Line, "step %q takes function or functions, not both", step.Name)
		return
	case one != nil:
		if name := p.matching(one, "function", functionNamePattern, lambdaFunctionNameRule); name != "" {
			names = []string{name}
		}
	case many != nil:
		names = p.lambdaFunctionNames(many, "functions")
	default:
		return
	}
	if len(names) > 0 {
		if step.Lambda == nil {
			step.Lambda = &LambdaStep{}
		}
		step.Lambda.Functions = names
	}
}

// lambdaStep reads the fields of lambda-alias, lambda-shift and lambda-check.
// The fields each use does not take were refused before (see stepFieldUses).
func (p *parser) lambdaStep(n *yaml.Node, fields map[string]*yaml.Node, step *Step) {
	if step.Lambda == nil {
		step.Lambda = &LambdaStep{}
	}
	p.lambdaSelector(n, fields, step)
	switch step.Use {
	case ActionLambdaAlias, ActionLambdaShift:
		if node := p.require(fields, n, "alias"); node != nil {
			step.Alias = p.text(node, "alias")
			if problem := AliasProblem(step.Alias); step.Alias != "" && problem != "" {
				p.add(node.Line, "%s", problem)
			}
		}
		step.Lambda.To = p.lambdaTarget(n, fields, step)
	}
	switch step.Use {
	case ActionLambdaShift:
		p.lambdaShift(n, fields, step)
	case ActionLambdaCheck:
		p.lambdaCheckStep(n, fields, step)
	}
}

// lambdaTarget reads to: of lambda-alias (version or alias) and lambda-shift
// (version, alias or step): a mapping with exactly one key.
func (p *parser) lambdaTarget(n *yaml.Node, fields map[string]*yaml.Node, step *Step) *LambdaTarget {
	node := p.require(fields, n, "to")
	to := p.fields(node, "to", lambdaToFields...)
	if to == nil {
		return nil
	}
	options := "version, alias"
	if step.Use == ActionLambdaShift {
		options += ", step"
	} else if stepNode := to["step"]; stepNode != nil {
		p.add(stepNode.Line, "to.step is only allowed on lambda-shift steps, but step %q uses %q", step.Name, step.Use)
		delete(to, "step")
		if len(to) == 0 {
			return nil
		}
	}
	switch {
	case len(to) == 0:
		p.add(node.Line, "to needs exactly one of %s", options)
		return nil
	case len(to) > 1:
		p.add(node.Line, "to takes exactly one of %s", options)
		return nil
	}
	target := &LambdaTarget{}
	if versionNode := to["version"]; versionNode != nil {
		target.Version = p.lambdaVersion(versionNode)
	}
	if aliasNode := to["alias"]; aliasNode != nil {
		target.Alias = p.text(aliasNode, "to.alias")
		if problem := AliasProblem(target.Alias); target.Alias != "" && problem != "" {
			p.add(aliasNode.Line, "%s", problem)
		} else if target.Alias != "" && target.Alias == step.Alias {
			p.add(aliasNode.Line, "to.alias %q must differ from alias: an alias cannot point at itself", target.Alias)
		}
	}
	if stepNode := to["step"]; stepNode != nil {
		target.Step = p.name(stepNode, "to.step")
	}
	return target
}

// lambdaVersion reads a version number written as a number or as text.
func (p *parser) lambdaVersion(n *yaml.Node) string {
	if n.Kind != yaml.ScalarNode || (n.ShortTag() != "!!int" && n.ShortTag() != "!!str") {
		p.add(n.Line, "to.version must be a whole number of 1 or more, found %s", describe(n))
		return ""
	}
	if !lambdaVersionPattern.MatchString(n.Value) || len(n.Value) > maxLambdaVersionDigits {
		p.add(n.Line, "to.version %q is not a published version: use a whole number of 1 or more (not $LATEST), at most %d digits", n.Value, maxLambdaVersionDigits)
		return ""
	}
	return n.Value
}

// lambdaWholeMinutes reads a duration of whole minutes from 1m to max.
func (p *parser) lambdaWholeMinutes(n *yaml.Node, context string, max time.Duration) time.Duration {
	value := p.duration(n, context)
	if value == 0 {
		return 0
	}
	if value < time.Minute || value > max || value%time.Minute != 0 {
		p.add(n.Line, "%s must be whole minutes between 1m and %s, found %s", context, shortDuration(max), n.Value)
		return 0
	}
	return value
}

// lambdaShift reads steps, interval, check and the timeout of a lambda-shift.
func (p *parser) lambdaShift(n *yaml.Node, fields map[string]*yaml.Node, step *Step) {
	l := step.Lambda
	l.Steps = p.lambdaShiftSteps(p.require(fields, n, "steps"))
	if node := fields["interval"]; node != nil {
		l.Interval = p.lambdaWholeMinutes(node, "interval", MaxLambdaShiftInterval)
	}
	if node := fields["check"]; node != nil {
		l.Check = p.lambdaShiftCheck(node)
	}
	if node := fields["timeout"]; node != nil && step.Timeout > 0 && len(l.Steps) > 0 {
		least := l.ShiftIntervalsTime() + time.Minute
		if step.Timeout < least {
			p.add(node.Line, "timeout %s is too short for %d steps with an interval of %s: it must be at least %s (each step waits the interval plus %s for CloudWatch, plus one minute)",
				step.Timeout, len(l.Steps), l.EffectiveInterval(), least, LambdaMetricsLag)
		}
	}
}

// lambdaShiftSteps reads the percentages: 1 to MaxLambdaShiftSteps whole
// numbers from 1 to 100, strictly ascending, the last 100.
func (p *parser) lambdaShiftSteps(n *yaml.Node) []int {
	items := p.sequence(n, "steps")
	p.limitEntries(n, len(items), "steps", MaxLambdaShiftSteps)
	var steps []int
	valid := true
	for _, item := range items {
		before := len(p.problems)
		value := p.integer(item, "steps entry", 1, 100)
		if len(p.problems) > before {
			valid = false
		}
		steps = append(steps, value)
	}
	if !valid || len(steps) == 0 {
		return nil
	}
	for i := 1; i < len(steps); i++ {
		if steps[i] <= steps[i-1] {
			p.add(items[i].Line, "steps must be strictly ascending, found %d after %d", steps[i], steps[i-1])
			return nil
		}
	}
	if steps[len(steps)-1] != 100 {
		p.add(n.Line, "the last entry of steps must be 100: the alias ends on the new version, found %d", steps[len(steps)-1])
		return nil
	}
	return steps
}

// lambdaShiftCheck reads the check: mapping of a lambda-shift: the fields of a
// lambda-check except window and wait, which each interval and the shift's own
// timeout replace.
func (p *parser) lambdaShiftCheck(n *yaml.Node) *LambdaCheck {
	fields := p.fields(n, "check", lambdaCheckKeys...)
	if fields == nil {
		return nil
	}
	for _, key := range []string{"window", "wait"} {
		if node := fields[key]; node != nil {
			p.add(node.Line, "%s is not allowed in a lambda-shift check: each interval is its window, and the shift's timeout bounds its wait", key)
			delete(fields, key)
		}
	}
	return p.lambdaCheck(n, fields, "check.", "check")
}

// lambdaCheckStep reads the check fields at the top of a lambda-check step.
func (p *parser) lambdaCheckStep(n *yaml.Node, fields map[string]*yaml.Node, step *Step) {
	step.Lambda.Check = p.lambdaCheck(n, fields, "", "lambda-check")
	if node := fields["qualifier"]; node != nil {
		step.Qualifier = p.text(node, "qualifier")
		if problem := QualifierProblem(step.Qualifier); step.Qualifier != "" && problem != "" {
			p.add(node.Line, "%s", problem)
		}
	}
	if node := fields["timeout"]; node != nil && !step.Lambda.Check.Wait {
		p.add(node.Line, "timeout is only allowed with wait: true on lambda-check, because without wait it evaluates once")
	}
}

// lambdaCheck reads the conditions of a check from fields (prefix names them in
// messages, subject names the whole). A check must set a condition.
func (p *parser) lambdaCheck(n *yaml.Node, fields map[string]*yaml.Node, prefix, subject string) *LambdaCheck {
	c := &LambdaCheck{}
	if node := fields["window"]; node != nil {
		c.Window = p.lambdaWholeMinutes(node, prefix+"window", MaxLambdaCheckWindow)
	}
	if node := fields["max_error_rate"]; node != nil {
		c.MaxErrorRate = p.lambdaPercent(node, prefix+"max_error_rate")
	}
	c.MaxThrottles = p.lambdaBound(fields["max_throttles"], prefix+"max_throttles", 0)
	c.MaxP99Ms = p.lambdaBound(fields["max_p99_ms"], prefix+"max_p99_ms", 1)
	c.MaxIteratorAgeMs = p.lambdaBound(fields["max_iterator_age_ms"], prefix+"max_iterator_age_ms", 1)
	c.MinInvocations = p.lambdaBound(fields["min_invocations"], prefix+"min_invocations", 0)
	if node := fields["alarms"]; node != nil {
		c.Alarms = p.lambdaAlarms(node, prefix+"alarms")
	}
	if node := fields["allow_insufficient_data"]; node != nil {
		if value := p.boolean(node, prefix+"allow_insufficient_data"); value != nil {
			c.AllowInsufficientData = *value
		}
	}
	if node := fields["wait"]; node != nil {
		if value := p.boolean(node, prefix+"wait"); value != nil {
			c.Wait = *value
		}
	}
	if !c.HasCondition() && !writesAny(fields, lambdaConditionKeys) {
		p.add(n.Line, "%s needs at least one of %s", subject, lambdaConditionList)
	}
	return c
}

var lambdaConditionKeys = []string{"max_error_rate", "max_throttles", "max_p99_ms", "max_iterator_age_ms", "alarms"}

// writesAny says whether one of the condition fields is written, so that a
// condition that was refused is not reported a second time as missing.
func writesAny(fields map[string]*yaml.Node, keys []string) bool {
	for _, key := range keys {
		if fields[key] != nil {
			return true
		}
	}
	return false
}

// lambdaBound reads an optional whole number from minimum to maxLambdaBound.
func (p *parser) lambdaBound(n *yaml.Node, context string, minimum int) *int64 {
	if n == nil {
		return nil
	}
	before := len(p.problems)
	value := p.integer(n, context, minimum, maxLambdaBound)
	if len(p.problems) > before {
		return nil
	}
	bound := int64(value)
	return &bound
}

// lambdaPercent reads max_error_rate: a number from 0 to 100.
func (p *parser) lambdaPercent(n *yaml.Node, context string) *float64 {
	if n.Kind != yaml.ScalarNode || (n.ShortTag() != "!!int" && n.ShortTag() != "!!float") {
		p.add(n.Line, "%s must be a number from 0 to 100, found %s", context, describe(n))
		return nil
	}
	value, err := strconv.ParseFloat(strings.ReplaceAll(n.Value, "_", ""), 64)
	if err != nil || math.IsNaN(value) || value < 0 || value > 100 {
		p.add(n.Line, "%s must be a number from 0 to 100, found %s", context, n.Value)
		return nil
	}
	return &value
}

// lambdaAlarms reads CloudWatch alarm names, written out as they are.
func (p *parser) lambdaAlarms(n *yaml.Node, context string) []string {
	items := p.sequence(n, context)
	p.limitEntries(n, len(items), context, MaxLambdaAlarms)
	var names []string
	seen := map[string]bool{}
	for _, item := range items {
		name := p.text(item, context)
		switch {
		case name == "":
		case utf8.RuneCountInString(name) > maxLambdaAlarmName:
			p.add(item.Line, "%s has a name of %d characters, at most %d are allowed", context, utf8.RuneCountInString(name), maxLambdaAlarmName)
		case strings.IndexFunc(name, unicode.IsControl) >= 0:
			p.add(item.Line, "%s has a name with a control character", context)
		case strings.ContainsAny(name, "{}"):
			p.add(item.Line, "%s %q has a placeholder: an alarm is named as it is written, without placeholders", context, name)
		case seen[name]:
			p.add(item.Line, "%s names %q twice", context, name)
		default:
			seen[name] = true
			names = append(names, name)
		}
	}
	return names
}

// lambdaFunctionProblems are what a step's function selector gets wrong for one
// service, whose lambda block is block: a lambda-invoke that names no function
// on a block with several, or names one the block lacks.
func (s Step) lambdaFunctionProblems(block LambdaBlock, service, environment string) []string {
	var problems []string
	if s.Use == "lambda-invoke" && block.Multi() && (s.Lambda == nil || len(s.Lambda.Functions) == 0) {
		problems = append(problems, fmt.Sprintf("step %q uses lambda-invoke on service %q, which has several functions in environment %q: name one with function:", s.Name, service, environment))
	}
	_, missing := s.LambdaTargets(block)
	for _, name := range missing {
		problems = append(problems, fmt.Sprintf("step %q names function %q, which service %q does not have in environment %q", s.Name, name, service, environment))
	}
	return problems
}
