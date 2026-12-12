package spec

import (
	"fmt"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"unicode"
	"unicode/utf8"

	"go.yaml.in/yaml/v3"
)

// Types of a job input.
const (
	InputText    = "text"
	InputInteger = "integer"
	InputBoolean = "boolean"
	InputChoice  = "choice"
)

// Limits of job inputs.
const (
	MaxInputsPerJob      = 20
	MaxInputTextLength   = 500 // default and ceiling of max_length
	MinInputOptions      = 2
	MaxInputOptions      = 50
	maxInputTitleLength  = 100
	maxInputHelpLength   = 500
	maxInputPatternBytes = 200
	maxInputOptionLength = 100
	maxInputInteger      = 1_000_000_000 // integers are kept within +/- this
	inputNamespace       = "input."
)

var inputTypes = []string{InputText, InputInteger, InputBoolean, InputChoice}

// Input is one question a job asks of the person starting a run. Its value
// fills {input.<name>} in step fields and in when. Values are not secret.
type Input struct {
	Name  string `json:"name"`
	Type  string `json:"type"`
	Title string `json:"title"`
	Help  string `json:"help,omitempty"`
	// Default is the value used when none is given, as text; nil means none.
	Default  *string `json:"default,omitempty"`
	Required bool    `json:"required,omitempty"`
	// Min and Max bound an integer.
	Min *int `json:"min,omitempty"`
	Max *int `json:"max,omitempty"`
	// MaxLength is the most characters of a text value (0 only in a job
	// written before the field existed, read as MaxInputTextLength).
	MaxLength int `json:"max_length,omitempty"`
	// Pattern is a regular expression the whole text value must match.
	Pattern string   `json:"pattern,omitempty"`
	Options []string `json:"options,omitempty"`
	Line    int      `json:"line,omitempty"`
}

// InputPlaceholder is the placeholder name a job input is filled in under.
func InputPlaceholder(name string) string { return inputNamespace + name }

// InputNameOf returns the input a placeholder name refers to.
func InputNameOf(placeholder string) (string, bool) {
	return strings.CutPrefix(placeholder, inputNamespace)
}

// InputValuesForPlaceholders maps each input value to its placeholder name, to
// be merged into the values a template is filled in with.
func InputValuesForPlaceholders(inputs map[string]string) map[string]string {
	out := make(map[string]string, len(inputs))
	for name, value := range inputs {
		out[InputPlaceholder(name)] = value
	}
	return out
}

// usesInputName says whether a list of placeholder names has an input.
func usesInputName(names []string) bool {
	for _, name := range names {
		if _, ok := InputNameOf(name); ok {
			return true
		}
	}
	return false
}

// WhenUsesInput says whether the step's when reads an input.
func (s Step) WhenUsesInput() bool {
	if s.When == "" {
		return false
	}
	condition, err := ParseCondition(s.When)
	return err == nil && usesInputName(condition.Names())
}

// Input looks an input up by name.
func (j Job) Input(name string) (Input, bool) {
	for _, input := range j.Inputs {
		if input.Name == name {
			return input, true
		}
	}
	return Input{}, false
}

func (i Input) maxLength() int {
	if i.MaxLength > 0 {
		return i.MaxLength
	}
	return MaxInputTextLength
}

// inputPatternOf compiles the pattern so that it must match the whole value.
func inputPatternOf(pattern string) (*regexp.Regexp, error) {
	return regexp.Compile(`^(?:` + pattern + `)$`)
}

// textValueProblem says what is wrong with a text, ignoring the declaration:
// braces and control characters are never allowed, so a value can never form a
// placeholder or break out of the line it is shown on.
func textValueProblem(value string) string {
	switch {
	case strings.ContainsAny(value, "{}"):
		return "must not contain braces"
	case strings.IndexFunc(value, unicode.IsControl) >= 0:
		return "must not contain control characters"
	}
	return ""
}

// CheckValue checks one given value against the declaration, as a run's
// inputs are checked: "" when it is allowed, else the problem, naming the input.
func (i Input) CheckValue(value string) string { return i.checkValue(value) }

// checkValue checks one given, non-absent value against the declaration.
func (i Input) checkValue(value string) string {
	switch i.Type {
	case InputInteger:
		number, err := strconv.Atoi(value)
		if err != nil || strconv.Itoa(number) != value || number < -maxInputInteger || number > maxInputInteger {
			return fmt.Sprintf("input %q must be a whole number, found %s", i.Name, excerpt(value))
		}
		low, high := -maxInputInteger, maxInputInteger
		if i.Min != nil {
			low = *i.Min
		}
		if i.Max != nil {
			high = *i.Max
		}
		if number < low || number > high {
			return fmt.Sprintf("input %q is %d, must be between %d and %d", i.Name, number, low, high)
		}
	case InputBoolean:
		if value != "true" && value != "false" {
			return fmt.Sprintf("input %q must be true or false", i.Name)
		}
	case InputChoice:
		if !contains(i.Options, value) {
			return fmt.Sprintf("input %q must be one of %s", i.Name, strings.Join(i.Options, ", "))
		}
	default:
		if problem := textValueProblem(value); problem != "" {
			return fmt.Sprintf("input %q %s", i.Name, problem)
		}
		if length := utf8.RuneCountInString(value); length > i.maxLength() {
			return fmt.Sprintf("input %q is %d characters, at most %d are allowed", i.Name, length, i.maxLength())
		}
		if i.Pattern != "" && value != "" {
			if re, err := inputPatternOf(i.Pattern); err == nil && !re.MatchString(value) {
				return fmt.Sprintf("input %q does not match the pattern %s", i.Name, i.Pattern)
			}
		}
	}
	return ""
}

// CheckInputs checks the values a person gave against the job's inputs and
// returns the final value of every input as text: a given value, else the
// default, else (for a text or boolean input that is not required) the empty
// text or false. Unknown names, missing required inputs and values that break
// a rule are each named in problems; final is nil then.
func (j Job) CheckInputs(given map[string]string) (final map[string]string, problems []string) {
	declared := make(map[string]bool, len(j.Inputs))
	for _, input := range j.Inputs {
		declared[input.Name] = true
	}
	for _, name := range sortedStringKeys(given) {
		if !declared[name] {
			problems = append(problems, fmt.Sprintf("input %s is not an input of this job", excerpt(name)))
		}
	}
	final = make(map[string]string, len(j.Inputs))
	for _, input := range j.Inputs {
		value, isGiven := given[input.Name]
		if !isGiven {
			switch {
			case input.Default != nil:
				value = *input.Default
			case input.Required:
				problems = append(problems, fmt.Sprintf("input %q is required", input.Name))
				continue
			case input.Type == InputBoolean:
				value = "false"
			}
		}
		if value == "" && input.Type == InputText {
			if input.Required {
				problems = append(problems, fmt.Sprintf("input %q is required", input.Name))
				continue
			}
			final[input.Name] = ""
			continue
		}
		if problem := input.checkValue(value); problem != "" {
			problems = append(problems, problem)
			continue
		}
		final[input.Name] = value
	}
	if len(problems) > 0 {
		return nil, problems
	}
	return final, nil
}

// SampleInputs gives every input a value to check steps with when the files
// are read: its default; else its minimum (0 without one), its first option,
// false, or a one-letter text.
func (j Job) SampleInputs() map[string]string {
	samples := make(map[string]string, len(j.Inputs))
	for _, input := range j.Inputs {
		switch {
		case input.Default != nil && (*input.Default != "" || input.Type != InputText):
			samples[input.Name] = *input.Default
		case input.Type == InputInteger && input.Min != nil:
			samples[input.Name] = strconv.Itoa(*input.Min)
		case input.Type == InputInteger && input.Max != nil && *input.Max < 0:
			samples[input.Name] = strconv.Itoa(*input.Max)
		case input.Type == InputInteger:
			samples[input.Name] = "0"
		case input.Type == InputChoice && len(input.Options) > 0:
			samples[input.Name] = input.Options[0]
		case input.Type == InputBoolean:
			samples[input.Name] = "false"
		default:
			samples[input.Name] = "a"
		}
	}
	return samples
}

// emptyMeansNotGiven are the fields where an empty filled-in value is read as
// "not given" and so changes what the step does: the sizes of ecs-scale and of
// asg-action set. (An empty account would also mean "not given", but accounts
// refuse inputs.) Everywhere else an empty value is a value, such as the empty
// text of an optional input, and the shape checks decide.
var emptyMeansNotGiven = []string{"min", "max", "desired"}

// EmptiedByInputs lists the fields of the step, among emptyMeansNotGiven, that
// write an {input.x} and come out empty once filled in from values, each as a
// sentence naming the field and the inputs.
func (s Step) EmptiedByInputs(values map[string]string) []string {
	var problems []string
	for _, field := range s.templateFields() {
		if !contains(emptyMeansNotGiven, field.name) {
			continue
		}
		names, err := field.names()
		if err != nil {
			continue
		}
		var inputs []string
		for _, name := range names {
			if input, ok := InputNameOf(name); ok && !contains(inputs, input) {
				inputs = append(inputs, fmt.Sprintf("%q", input))
			}
		}
		if len(inputs) == 0 {
			continue
		}
		if filled, err := Substitute(*field.value, values); err == nil && filled == "" {
			problems = append(problems, fmt.Sprintf("%s is empty because input %s is empty", field.name, strings.Join(inputs, " and ")))
		}
	}
	return problems
}

func sortedStringKeys(m map[string]string) []string {
	keys := make([]string, 0, len(m))
	for key := range m {
		keys = append(keys, key)
	}
	sort.Strings(keys)
	return keys
}

// validateInputUses reports every {input.x} a step uses (in a field or in when)
// that the job does not declare.
func validateInputUses(job Job, add addProblem) {
	for _, step := range job.AllSteps() {
		var names []string
		for _, field := range step.templateFields() {
			found, err := field.names()
			if err == nil {
				names = append(names, found...)
			}
		}
		// The JSON text of a step: an input that is not a number or a boolean
		// must be inside a string, or it would not be one value.
		jsonText, field := "", ""
		switch step.Use {
		case "lambda-invoke":
			jsonText, field = step.Payload, "payload"
		case ActionHTTPRequest:
			jsonText, field = step.Body, "body"
		}
		for _, placeholder := range JSONPlaceholders(jsonText) {
			name, isInput := InputNameOf(placeholder.Name)
			if !isInput || placeholder.InString {
				continue
			}
			if input, declared := job.Input(name); declared && input.Type != InputInteger && input.Type != InputBoolean {
				add(step.Line, "step %q: input %q is %s input and must be inside quotes in the %s", step.Name, name, article(input.Type), field)
			}
		}
		if step.When != "" {
			if condition, err := ParseCondition(step.When); err == nil {
				names = append(names, condition.Names()...)
			}
		}
		reported := map[string]bool{}
		for _, name := range names {
			input, ok := InputNameOf(name)
			if !ok || reported[name] {
				continue
			}
			reported[name] = true
			if _, declared := job.Input(input); !declared {
				add(step.Line, "step %q: {%s} is not an input of this job", step.Name, name)
			}
		}
	}
}

// inputs reads the inputs mapping of a job, keeping file order.
func (p *parser) inputs(n *yaml.Node) []Input {
	fields := p.fields(n, "inputs")
	p.limitEntries(n, len(fields), "inputs", MaxInputsPerJob)
	inputs := []Input{} // `inputs: {}` is an empty list too, never null
	for _, key := range p.orderedKeys(n) {
		node := fields[key.Value]
		if node == nil {
			continue
		}
		if len(key.Value) > maxVarNameLength || !validPlaceholderName(key.Value) {
			p.add(key.Line, "input name %s is invalid: use lower-case letters, digits and underscores, starting with a letter, at most %d characters", excerpt(key.Value), maxVarNameLength)
			continue
		}
		inputs = append(inputs, p.input(key.Value, key.Line, node))
	}
	return inputs
}

var inputFieldsOfType = map[string][]string{
	"min": {InputInteger}, "max": {InputInteger},
	"max_length": {InputText}, "pattern": {InputText},
	"options": {InputChoice},
}

func (p *parser) input(name string, line int, n *yaml.Node) Input {
	context := "input " + name
	fields := p.fields(n, context, inputFields...)
	input := Input{Name: name, Title: name, Line: line}
	say := func(node *yaml.Node, format string, args ...any) {
		p.add(node.Line, "input %q: %s", name, fmt.Sprintf(format, args...))
	}
	if node := p.require(fields, n, "type"); node != nil {
		input.Type = p.oneOf(node, context+" type", inputTypes)
	}
	if !contains(inputTypes, input.Type) {
		return input
	}
	for _, field := range []string{"min", "max", "max_length", "pattern", "options"} {
		if node := fields[field]; node != nil && !contains(inputFieldsOfType[field], input.Type) {
			say(node, "%s takes %s input", field, article(inputFieldsOfType[field][0]))
			delete(fields, field)
		}
	}
	if node := fields["title"]; node != nil {
		if title := p.singleLine(node, context+" title"); title != "" {
			input.Title = title
			if utf8.RuneCountInString(title) > maxInputTitleLength {
				say(node, "title is longer than %d characters", maxInputTitleLength)
			}
		}
	}
	if node := fields["help"]; node != nil {
		input.Help = p.singleLine(node, context+" help")
		if utf8.RuneCountInString(input.Help) > maxInputHelpLength {
			say(node, "help is longer than %d characters", maxInputHelpLength)
		}
	}
	if node := fields["required"]; node != nil {
		if required := p.boolean(node, context+" required"); required != nil {
			input.Required = *required
		}
	}
	switch input.Type {
	case InputInteger:
		if node := fields["min"]; node != nil {
			value := p.integer(node, context+" min", -maxInputInteger, maxInputInteger)
			input.Min = &value
		}
		if node := fields["max"]; node != nil {
			value := p.integer(node, context+" max", -maxInputInteger, maxInputInteger)
			input.Max = &value
		}
		if input.Min != nil && input.Max != nil && *input.Min > *input.Max {
			say(fields["min"], "min %d is above max %d", *input.Min, *input.Max)
		}
	case InputText:
		input.MaxLength = MaxInputTextLength
		if node := fields["max_length"]; node != nil {
			if value := p.integer(node, context+" max_length", 1, MaxInputTextLength); value >= 1 && value <= MaxInputTextLength {
				input.MaxLength = value
			}
		}
		if node := fields["pattern"]; node != nil {
			input.Pattern = p.singleLine(node, context+" pattern")
			switch {
			case len(input.Pattern) > maxInputPatternBytes:
				say(node, "pattern is longer than %d bytes", maxInputPatternBytes)
			case input.Pattern != "":
				_, alone := regexp.Compile(input.Pattern)
				_, wrapped := inputPatternOf(input.Pattern)
				if err := alone; err != nil || wrapped != nil {
					if err == nil {
						err = wrapped
					}
					say(node, "pattern is not a valid regular expression: %v", err)
					input.Pattern = ""
				}
			}
		}
	case InputChoice:
		input.Options = p.inputOptions(name, n, fields["options"])
	}
	if node := fields["default"]; node != nil {
		if value, ok := p.inputDefault(input, node); ok {
			input.Default = &value
		}
	}
	if (input.Type == InputInteger || input.Type == InputChoice) && fields["default"] == nil && !input.Required {
		p.add(n.Line, "input %q: %s input needs a default or required: true", name, article(input.Type))
	}
	return input
}

func article(kind string) string {
	if kind == InputInteger {
		return "an " + kind
	}
	return "a " + kind
}

// inputOptions reads the options of a choice.
func (p *parser) inputOptions(name string, parent, node *yaml.Node) []string {
	if node == nil {
		p.add(parent.Line, "input %q: a choice input needs options", name)
		return nil
	}
	items := p.sequence(node, "input "+name+" options")
	switch {
	case len(items) > MaxInputOptions:
		p.add(node.Line, "input %q: options has %d entries, at most %d are allowed", name, len(items), MaxInputOptions)
		return nil
	case len(items) < MinInputOptions:
		p.add(node.Line, "input %q: options has %d entries, at least %d are needed", name, len(items), MinInputOptions)
	}
	var options []string
	for _, item := range items {
		option := p.text(item, "input "+name+" option")
		switch {
		case option == "":
		case textValueProblem(option) != "":
			p.add(item.Line, "input %q: option %s %s", name, excerpt(option), textValueProblem(option))
		case utf8.RuneCountInString(option) > maxInputOptionLength:
			p.add(item.Line, "input %q: option %s is longer than %d characters", name, excerpt(option), maxInputOptionLength)
		case contains(options, option):
			p.add(item.Line, "input %q: option %q is listed more than once", name, option)
		default:
			options = append(options, option)
		}
	}
	return options
}

// inputDefault reads a default and checks it against the declaration. The
// value is returned as text.
func (p *parser) inputDefault(input Input, node *yaml.Node) (string, bool) {
	say := func(format string, args ...any) {
		p.add(node.Line, "input %q: %s", input.Name, fmt.Sprintf(format, args...))
	}
	if node.Kind != yaml.ScalarNode || node.ShortTag() == "!!null" {
		say("default must be a single value, found %s", describe(node))
		return "", false
	}
	value := node.Value
	switch input.Type {
	case InputInteger:
		var number int
		if node.ShortTag() != "!!int" || node.Decode(&number) != nil {
			say("default must be a whole number, found %s", describe(node))
			return "", false
		}
		value = strconv.Itoa(number)
		switch {
		case input.Min != nil && number < *input.Min:
			say("default %d is below min %d", number, *input.Min)
			return "", false
		case input.Max != nil && number > *input.Max:
			say("default %d is above max %d", number, *input.Max)
			return "", false
		case number < -maxInputInteger || number > maxInputInteger:
			say("default %d is outside the range of an input", number)
			return "", false
		}
	case InputBoolean:
		var flag bool
		if node.ShortTag() != "!!bool" || node.Decode(&flag) != nil {
			say("default must be true or false, found %s", describe(node))
			return "", false
		}
		value = strconv.FormatBool(flag)
	case InputChoice:
		if !contains(input.Options, value) {
			say("default %s is not one of the options", excerpt(value))
			return "", false
		}
	default:
		if problem := textValueProblem(value); problem != "" {
			say("default %s", problem)
			return "", false
		}
		if length := utf8.RuneCountInString(value); length > input.maxLength() {
			say("default is %d characters, at most %d are allowed", length, input.maxLength())
			return "", false
		}
		if input.Pattern != "" && value != "" {
			if re, err := inputPatternOf(input.Pattern); err == nil && !re.MatchString(value) {
				say("default %s does not match the pattern %s", excerpt(value), input.Pattern)
				return "", false
			}
		}
	}
	return value, true
}
