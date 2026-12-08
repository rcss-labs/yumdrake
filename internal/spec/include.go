package spec

import (
	"errors"
	"fmt"
	"path"
	"path/filepath"
	"slices"
	"strings"
	"unicode"
	"unicode/utf8"

	"go.yaml.in/yaml/v3"
)

// Limits of includes.
const (
	maxIncludesPerJob     = 20
	maxParamsPerStepsFile = 20
	maxIncludePathBytes   = 512
)

// ErrIncludeNotFound is what a resolver returns for a file that does not exist.
var ErrIncludeNotFound = errors.New("steps file not found")

// ErrIncludeNotReadable is what a resolver returns for a path that exists but
// is not a file that can be read: a folder, a submodule, a file too large.
var ErrIncludeNotReadable = errors.New("steps file is not a readable file")

// IncludeResolver returns the text of a steps file. path is cleaned and
// relative to the repository root.
type IncludeResolver func(path string) (data []byte, err error)

var (
	// includeKeys are the keys of an include item that the schema lists.
	includeKeys = []string{"include", "as", "with"}
	// includeFields are the keys the parser accepts on an include item.
	includeFields = []string{"include", "as", "with", "needs", "when"}
	stepsFileKeys = []string{"params", "steps"}
)

// StepsFile is a parsed file of kind Steps: its param names and, kept as YAML
// until the including job gives the params their values, its steps.
type StepsFile struct {
	File   string
	Params []string
	nodes  []*yaml.Node
}

// ParseSteps parses a file of kind Steps. Its steps are read in full only when
// a job includes the file, because `{param.x}` has no value before that.
func ParseSteps(file string, data []byte) (steps StepsFile, problems Problems) {
	p := &parser{file: file}
	defer p.recoverPanic(&problems)
	steps.File = file
	root := p.load(data, "Steps")
	if root == nil {
		return steps, p.problems.Sorted()
	}
	fields := p.fields(root, "steps file", withHeader(stepsFileKeys)...)
	steps.Params = p.params(fields["params"])
	items := p.sequence(p.require(fields, root, "steps"), "steps")
	p.limitEntries(fields["steps"], len(items), "steps", maxStepsPerJob)
	for _, item := range items {
		if isIncludeItem(item) {
			p.add(item.Line, "an include cannot contain include: steps files do not nest")
			continue
		}
		steps.nodes = append(steps.nodes, item)
	}
	declared := func(name string) (string, bool) { return "-", slices.Contains(steps.Params, name) }
	for _, node := range steps.nodes {
		// Which scalars are text with placeholders is for the step parser to say:
		// it notes each field it reads as one. Reading a clone with the params
		// still in it is fine for that; its problems are dropped.
		for _, key := range []string{"use", "do"} {
			if value := mappingValue(node, key); value != nil && strings.Contains(value.Value, "{param.") {
				p.add(value.Line, "{param.%s} cannot be used in %s: the action of a step cannot come from a param", paramNameIn(value.Value), key)
				p.problems[len(p.problems)-1].step = stepNameOf(node)
			}
		}
		if value := mappingValue(node, "health"); value != nil && strings.Contains(value.Value, "{param.") {
			// health picks which service block the step reads, as use picks the action.
			p.add(value.Line, "{param.%s} cannot be used in health: whether a step checks the service's health block cannot come from a param", paramNameIn(value.Value))
			p.problems[len(p.problems)-1].step = stepNameOf(node)
		}
		if use := mappingValue(node, "use"); use != nil && use.Value == "run-job" {
			p.add(use.Line, "run-job cannot be used in a steps file in this version: start another job from a step written in the job file")
			p.problems[len(p.problems)-1].step = stepNameOf(node)
		}
		if value := mappingNode(node, "allow_failure"); value != nil {
			// Whether a failure fails the run is part of the plan the approver reads.
			switch {
			case value.Kind != yaml.ScalarNode:
				p.add(value.Line, "{param.x} cannot be used in allow_failure: it must be written as true or false, found %s", describe(value))
				p.problems[len(p.problems)-1].step = stepNameOf(node)
			case strings.Contains(value.Value, "{param."):
				p.add(value.Line, "{param.%s} cannot be used in allow_failure: whether a step may fail cannot come from a param; write true or false", paramNameIn(value.Value))
				p.problems[len(p.problems)-1].step = stepNameOf(node)
			}
		}
		if use := mappingValue(node, "use"); use != nil && use.Value == "lambda-deploy" {
			// Whether from starts with s3:// picks which checks run on it, as use
			// and do pick them for the whole step.
			if from := mappingValue(node, "from"); from != nil && paramCouldDecideS3Prefix(from.Value) {
				p.add(from.Line, "{param.%s} cannot start from: whether it starts with s3:// decides which checks run on it", paramNameIn(from.Value))
				p.problems[len(p.problems)-1].step = stepNameOf(node)
			}
		}
		clone := cloneNode(node)
		whenNode, payloadNode := mappingValue(clone, "when"), mappingValue(clone, "payload")
		bodyNode := mappingValue(clone, "body")
		reader := &parser{file: file, templates: map[*yaml.Node]bool{}}
		reader.step(clone)
		walkScalars(clone, func(scalar *yaml.Node) {
			replaced, unknown := replaceParams(scalar.Value, declared)
			if len(unknown) > 0 {
				p.add(scalar.Line, "{param.%s} is used, but the params of the file do not list %q", cutRunes(unknown[0], maxExcerptRunes), cutRunes(unknown[0], maxExcerptRunes))
				return
			}
			// In a field that is a template, with a hyphen (which no placeholder
			// name has) in place of each param the text must still be well-formed.
			// Text that is a template only once a value is put in, such as
			// {env{param.x}} with the value }}, is a problem of the file, not
			// something a value may decide. Other fields, such as the code of
			// run-code, are plain text: the param is just replaced.
			if reader.templates[scalar] && replaced != scalar.Value {
				if _, err := ParseTemplate(replaced); err != nil {
					p.add(scalar.Line, "the text %q is not valid once a param is filled in: %v", cutRunes(scalar.Value, maxExcerptRunes), err)
					p.problems[len(p.problems)-1].step = stepNameOf(node)
				} else if !slices.Equal(templateNamesOf(replaced), templateNamesOf(withParamsAs(scalar.Value, "a"))) {
					// A step name may hold a hyphen, so {steps.bui{param.x}.n} is
					// a well-formed placeholder with a hyphen in the param's place.
					p.add(scalar.Line, "the text %q is not valid once a param is filled in: a param cannot complete the name of a placeholder", cutRunes(scalar.Value, maxExcerptRunes))
					p.problems[len(p.problems)-1].step = stepNameOf(node)
				}
			}
			// when, the payload of lambda-invoke and the body of http-request hold
			// placeholders too, but are read in their own way, so they are checked
			// here: a param may give a whole condition or a value, never finish a
			// placeholder's name.
			var err error
			switch scalar {
			case whenNode:
				_, err = ParseTemplate(replaced)
			case payloadNode, bodyNode:
				if !slices.Equal(JSONTemplateNames(replaced), JSONTemplateNames(withParamsAs(scalar.Value, "a"))) {
					err = errors.New("a param cannot complete the name of a placeholder")
				}
			}
			if err != nil && replaced != scalar.Value {
				p.add(scalar.Line, "the text %q is not valid once a param is filled in: %v", cutRunes(scalar.Value, maxExcerptRunes), err)
				p.problems[len(p.problems)-1].step = stepNameOf(node)
			}
		})
	}
	return steps, p.problems.Sorted()
}

// templateNamesOf lists the placeholder names of a text, none when it is not
// a well-formed template.
func templateNamesOf(s string) []string {
	names, _ := TemplateNames(s)
	return names
}

// params reads the optional list of param names.
func (p *parser) params(n *yaml.Node) []string {
	if n == nil {
		return nil
	}
	if n.Kind != yaml.SequenceNode {
		p.add(n.Line, "params must be a list, found %s", describe(n))
		return nil
	}
	p.limitEntries(n, len(n.Content), "params", maxParamsPerStepsFile)
	var names []string
	for _, item := range n.Content {
		name := p.text(item, "param name")
		switch {
		case name == "":
		case !validPlaceholderName(name):
			p.add(item.Line, "param name %q is invalid: use lower-case letters, digits and underscores, starting with a letter", cutRunes(name, maxExcerptRunes))
		case slices.Contains(names, name):
			p.add(item.Line, "param %q is listed more than once", name)
		default:
			names = append(names, name)
		}
	}
	return names
}

// mappingValue is the scalar value of key in a mapping node, or nil.
// mappingNode is the value of key in a mapping, whatever its kind.
func mappingNode(n *yaml.Node, key string) *yaml.Node {
	if n.Kind != yaml.MappingNode {
		return nil
	}
	for i := 0; i+1 < len(n.Content); i += 2 {
		if n.Content[i].Value == key {
			return n.Content[i+1]
		}
	}
	return nil
}

func mappingValue(n *yaml.Node, key string) *yaml.Node {
	if n.Kind != yaml.MappingNode {
		return nil
	}
	for i := 0; i+1 < len(n.Content); i += 2 {
		if n.Content[i].Value == key && n.Content[i+1].Kind == yaml.ScalarNode {
			return n.Content[i+1]
		}
	}
	return nil
}

// paramCouldDecideS3Prefix is true when a param stands where "s3://" would
// begin: the text before the first {param.x} is only a start of "s3://".
func paramCouldDecideS3Prefix(text string) bool {
	before, _, found := strings.Cut(text, "{param.")
	return found && len(before) < len("s3://") && strings.HasPrefix("s3://", before)
}

// withParamsAs puts text in place of every {param.x}.
func withParamsAs(s, text string) string {
	replaced, _ := replaceParams(s, func(string) (string, bool) { return text, true })
	return replaced
}

// quotedParamNames lists the params written between the double quotes of a
// condition, where a value holding a quote would end the text early.
func quotedParamNames(text string) []string {
	var names []string
	inQuote := false
	for i := 0; i < len(text); {
		switch {
		case text[i] == '"':
			inQuote = !inQuote
			i++
		case strings.HasPrefix(text[i:], "{{"):
			i += 2
		case strings.HasPrefix(text[i:], "{param."):
			end := strings.IndexByte(text[i:], '}')
			if end < 0 {
				return names
			}
			if inQuote {
				names = append(names, text[i+len("{param."):i+end])
			}
			i += end + 1
		default:
			i++
		}
	}
	return names
}

// stepNameOf is the name of a step node as written, or "" when it has none or
// holds a param.
func stepNameOf(n *yaml.Node) string {
	name := mappingValue(n, "name")
	if name == nil || strings.Contains(name.Value, "{param.") {
		return ""
	}
	return cutRunes(name.Value, maxExcerptRunes)
}

// paramNameIn is the name in the first {param.name} of s, cut for display.
func paramNameIn(s string) string {
	_, rest, _ := strings.Cut(s, "{param.")
	name, _, _ := strings.Cut(rest, "}")
	return cutRunes(name, maxExcerptRunes)
}

func isIncludeItem(n *yaml.Node) bool {
	if n.Kind != yaml.MappingNode {
		return false
	}
	for i := 0; i+1 < len(n.Content); i += 2 {
		if n.Content[i].Kind == yaml.ScalarNode && n.Content[i].Value == "include" {
			return true
		}
	}
	return false
}

// walkScalars calls visit for every scalar value (never a key) under n.
func walkScalars(n *yaml.Node, visit func(*yaml.Node)) {
	switch n.Kind {
	case yaml.ScalarNode:
		visit(n)
	case yaml.MappingNode:
		for i := 1; i < len(n.Content); i += 2 {
			walkScalars(n.Content[i], visit)
		}
	default:
		for _, child := range n.Content {
			walkScalars(child, visit)
		}
	}
}

func cloneNode(n *yaml.Node) *yaml.Node {
	clone := *n
	clone.Content = make([]*yaml.Node, len(n.Content))
	for i, child := range n.Content {
		clone.Content[i] = cloneNode(child)
	}
	return &clone
}

// replaceParams replaces every {param.name} of s with lookup(name) in one
// pass: what it inserts is never scanned again. "{{" is a literal brace and is
// left as it is. Names lookup does not know stay in the text and are returned.
func replaceParams(s string, lookup func(name string) (string, bool)) (string, []string) {
	if !strings.Contains(s, "{") {
		return s, nil
	}
	var out strings.Builder
	var unknown []string
	for i := 0; i < len(s); {
		if s[i] == '{' && i+1 < len(s) && s[i+1] == '{' {
			out.WriteString("{{")
			i += 2
			continue
		}
		if s[i] == '{' && strings.HasPrefix(s[i+1:], "param.") {
			if end := strings.IndexByte(s[i:], '}'); end > 0 {
				name := s[i+len("{param.") : i+end]
				if value, ok := lookup(name); ok {
					out.WriteString(value)
				} else {
					unknown = append(unknown, name)
					out.WriteString(s[i : i+end+1])
				}
				i += end + 1
				continue
			}
		}
		out.WriteByte(s[i])
		i++
	}
	return out.String(), unknown
}

// resolveIncludePath checks an include path as written in the job file and
// returns it cleaned and relative to the repository root. The reason is
// non-empty when the path is refused; the resolver is then never called.
func resolveIncludePath(jobFile, include string) (resolved, reason string) {
	switch {
	case len(include) > maxIncludePathBytes:
		return "", fmt.Sprintf("is longer than %d bytes", maxIncludePathBytes)
	case strings.ContainsFunc(include, func(r rune) bool { return unicode.IsControl(r) || unicode.Is(unicode.Cf, r) }):
		return "", "must not contain control or format characters"
	case strings.Contains(include, "%"):
		// The readers refuse it: a path is never decoded.
		return "", "must not contain %"
	case strings.Contains(include, `\`):
		return "", `must use / between folders, not \`
	case strings.Contains(include, ":"):
		return "", "must be a path inside the repository, not an address"
	case strings.HasPrefix(include, "/"):
		return "", "must be relative to the job file's folder and not start with /"
	case slices.Contains(strings.Split(include, "/"), ".."):
		return "", "must not contain a .. part: only files in the job file's folder and below it can be included"
	case !strings.HasSuffix(include, ".yaml"):
		return "", "must end in .yaml"
	}
	job := path.Clean(filepath.ToSlash(jobFile))
	dir := path.Dir(job)
	if dir == "." {
		dir = ""
	}
	resolved = path.Join(dir, include)
	if resolved == job {
		return "", "is the job file itself"
	}
	return resolved, ""
}

// loadedSteps is a steps file read once for the whole job.
type loadedSteps struct {
	steps    StepsFile
	problems Problems // problems of the file, at the lines of the file
	failure  string   // why the file could not be read at all
}

// expansion is one include after it was expanded.
type expansion struct {
	as    string
	line  int
	steps []Step
	last  []string // final names of the steps no other step of the include needs
}

// expander turns the include items of a job's steps into plain steps.
type expander struct {
	p       *parser
	resolve IncludeResolver
	files   map[string]*loadedSteps
	// includes lists the cleaned paths read, in order of first use.
	includes []string
}

func (x *expander) load(resolved string) *loadedSteps {
	if loaded, ok := x.files[resolved]; ok {
		return loaded
	}
	loaded := &loadedSteps{}
	x.files[resolved] = loaded
	x.includes = append(x.includes, resolved)
	if x.resolve == nil {
		loaded.failure = "this reader cannot follow include"
		return loaded
	}
	data, err := x.resolve(resolved)
	switch {
	case errors.Is(err, ErrIncludeNotFound):
		loaded.failure = "the file does not exist"
	case errors.Is(err, ErrIncludeNotReadable):
		loaded.failure = "not a file that can be read (a folder, a submodule, or larger than 1 MB)"
	case err != nil:
		loaded.failure = "cannot read the file: " + err.Error()
	default:
		loaded.steps, loaded.problems = ParseSteps(resolved, data)
	}
	return loaded
}

// stepsWithIncludes reads the items of a job's steps list: ordinary steps as
// they are, include items expanded into ordinary steps. It returns the steps
// and the steps files read.
func (p *parser) stepsWithIncludes(list *yaml.Node, items []*yaml.Node, resolve IncludeResolver) ([]Step, []string) {
	x := &expander{p: p, resolve: resolve, files: map[string]*loadedSteps{}}
	var steps []Step
	var expansions []expansion
	includeCount := 0
	for _, item := range items {
		if !isIncludeItem(item) {
			steps = append(steps, p.step(item))
			continue
		}
		includeCount++
		if includeCount > maxIncludesPerJob {
			continue
		}
		if expanded, ok := x.expand(item); ok {
			expansions = append(expansions, expanded)
			steps = append(steps, expanded.steps...)
		}
	}
	if includeCount > maxIncludesPerJob {
		p.add(list.Line, "steps has %d includes, at most %d are allowed", includeCount, maxIncludesPerJob)
	}
	x.checkNames(steps, expansions)
	resolveNeedsOnIncludes(steps, expansions)
	return steps, x.includes
}

// expand reads one include item. ok is false when it had problems; they are
// already reported.
func (x *expander) expand(item *yaml.Node) (expansion, bool) {
	p := x.p
	fields := p.fields(item, "include", includeFields...)
	if fields == nil {
		return expansion{}, false
	}
	problemsBefore := len(p.problems)
	text := p.text(fields["include"], "include")
	asNode := p.require(fields, item, "as")
	as := p.name(asNode, "as")
	includeWhen := ""
	if node := fields["when"]; node != nil {
		p.refuseOutputsIn(node, "when")
		includeWhen = p.when(node, fmt.Sprintf("include %q", cutRunes(text, maxExcerptRunes)))
	}
	var includeNeeds []Need
	needItems := p.optionalSequence(fields["needs"], "needs")
	p.limitEntries(fields["needs"], len(needItems), "needs", maxNeedsPerStep)
	for _, needItem := range needItems {
		includeNeeds = append(includeNeeds, p.need(needItem))
	}
	if text == "" || len(p.problems) > problemsBefore {
		return expansion{}, false
	}
	shown := cutRunes(text, maxExcerptRunes)
	resolved, reason := resolveIncludePath(p.file, text)
	if reason != "" {
		p.add(item.Line, "include %q %s", shown, reason)
		return expansion{}, false
	}
	loaded := x.load(resolved)
	if loaded.failure != "" {
		p.add(item.Line, "include %q: %s", shown, loaded.failure)
		return expansion{}, false
	}
	if len(loaded.problems) > 0 {
		for _, problem := range loaded.problems {
			if problem.Line > 0 && problem.step != "" {
				p.add(item.Line, "include %q, step %q: %s (line %d of the steps file)", shown, problem.step, problem.Message, problem.Line)
			} else if problem.Line > 0 {
				p.add(item.Line, "include %q: %s (line %d of the steps file)", shown, problem.Message, problem.Line)
			} else {
				p.add(item.Line, "include %q: %s", shown, problem.Message)
			}
		}
		return expansion{}, false
	}
	values, ok := x.paramValues(item, fields["with"], loaded.steps.Params, shown)
	if !ok {
		return expansion{}, false
	}
	return x.expandSteps(item, text, shown, as, includeNeeds, includeWhen, loaded.steps, values)
}

// paramValues checks the `with` mapping against the params of the file.
func (x *expander) paramValues(item, with *yaml.Node, params []string, shown string) (map[string]string, bool) {
	p := x.p
	problemsBefore := len(p.problems)
	values := map[string]string{}
	if with != nil {
		given := p.fields(with, "with")
		for _, key := range p.orderedKeys(with) {
			node := given[key.Value]
			switch {
			case node == nil:
			case !slices.Contains(params, key.Value):
				p.add(key.Line, "include %q: with names %q, which is not a param of the file", shown, cutRunes(key.Value, maxExcerptRunes))
			case node.Kind != yaml.ScalarNode || node.ShortTag() == "!!null":
				p.add(node.Line, "include %q: with value for %q must be text, found %s", shown, key.Value, describe(node))
			case node.ShortTag() != "!!str":
				p.add(node.Line, "include %q: with %q must be text; write it in quotes", shown, key.Value)
			default:
				// The value must be well-formed text on its own, so that {param.x}
				// in it is refused rather than expanded again and a stray brace
				// cannot unbalance the text around it. A value that completes a
				// placeholder from the text around it is caught in ParseSteps,
				// which checks the file's text with a hyphen in place of each
				// param.
				if _, err := ParseTemplate(node.Value); err != nil {
					p.add(node.Line, "include %q: with value for %q is not valid text: %v", shown, key.Value, err)
					continue
				}
				// A value is the same text in every step that uses the param, in
				// fields that may not read an output too.
				if ref := firstOutputRefIn(node.Value); ref != "" {
					p.add(node.Line, "include %q: {%s} cannot be used in a with value: the value is not known when the run is planned", shown, ref)
					continue
				}
				values[key.Value] = node.Value
			}
		}
	}
	for _, name := range params {
		if _, ok := values[name]; !ok && !hasKey(with, name) {
			p.add(item.Line, "include %q: with has no value for param %q", shown, name)
		}
	}
	return values, len(p.problems) == problemsBefore
}

func hasKey(mapping *yaml.Node, key string) bool {
	if mapping == nil || mapping.Kind != yaml.MappingNode {
		return false
	}
	for i := 0; i+1 < len(mapping.Content); i += 2 {
		if mapping.Content[i].Value == key {
			return true
		}
	}
	return false
}

// expandSteps gives the params their values, reads each step of the file as an
// ordinary step and renames it. Problems of a step are reported at the
// include's line, naming the file and the step.
func (x *expander) expandSteps(item *yaml.Node, text, shown, as string, includeNeeds []Need, includeWhen string, file StepsFile, values map[string]string) (expansion, bool) {
	p := x.p
	lookup := func(name string) (string, bool) { value, ok := values[name]; return value, ok }
	result := expansion{as: as, line: item.Line}
	var inner []Step
	for _, original := range file.nodes {
		node := cloneNode(original)
		if when := mappingValue(node, "when"); when != nil {
			for _, name := range quotedParamNames(when.Value) {
				if strings.Contains(values[name], `"`) {
					stepName := stepNameOf(original)
					if stepName == "" {
						stepName = "(unnamed)"
					}
					p.add(item.Line, "include %q, step %q: {param.%s} stands inside a quoted text of when, so its value cannot contain a double quote", shown, stepName, name)
				}
			}
		}
		walkScalars(node, func(scalar *yaml.Node) { scalar.Value, _ = replaceParams(scalar.Value, lookup) })
		sub := &parser{file: p.file}
		step := sub.step(node)
		name := step.Name
		if name == "" {
			name = "(unnamed)"
		}
		for _, problem := range sub.problems {
			p.add(item.Line, "include %q, step %q: %s", shown, name, strings.TrimPrefix(problem.Message, fmt.Sprintf("step %q: ", step.Name)))
		}
		inner = append(inner, step)
	}
	innerNames := make([]string, len(inner))
	needed := map[string]bool{}
	for i, step := range inner {
		innerNames[i] = step.Name
		for _, need := range step.Needs {
			needed[need.Step] = true
		}
	}
	problemsBefore := len(p.problems)
	for _, step := range inner {
		original := step.Name
		for i := range step.Needs {
			if !slices.Contains(innerNames, step.Needs[i].Step) {
				p.add(item.Line, "include %q, step %q: needs %q, which is not a step of the file", shown, original, step.Needs[i].Step)
			}
			step.Needs[i].Step = as + "-" + step.Needs[i].Step
			step.Needs[i].Line = item.Line
		}
		if len(step.Needs) == 0 {
			step.Needs = append([]Need(nil), includeNeeds...)
		}
		prefixOutputRefs(&step, as+"-", innerNames, func(from, name string) {
			p.add(item.Line, "include %q, step %q: reads {steps.%s.%s}, but %q is not a step of the file", shown, original, from, name, from)
		})
		step.Name = as + "-" + original
		if !namePattern.MatchString(step.Name) {
			p.add(item.Line, "include %q, step %q: the name %q is longer than 63 characters", shown, original, step.Name)
		}
		if includeWhen != "" {
			joined, err := joinWhen(step.When, includeWhen)
			if err != nil {
				p.add(item.Line, "include %q, step %q: %v", shown, original, err)
			}
			step.When = joined
		}
		step.Line = item.Line
		step.Include = &StepInclude{File: text, As: as, Step: original}
		result.steps = append(result.steps, step)
		if !needed[original] {
			result.last = append(result.last, step.Name)
		}
	}
	return result, len(p.problems) == problemsBefore
}

// joinWhen puts the when of an include on a step: the step's own condition and
// the include's, joined with and. A step with no condition gets the include's.
// Joining is refused when either is a list joined by or, because the result
// would mix and with or.
func joinWhen(own, included string) (string, error) {
	if own == "" {
		return included, nil
	}
	for _, text := range []string{own, included} {
		if condition, err := ParseCondition(text); err == nil && condition.anyOf {
			return own, fmt.Errorf("when %q cannot be joined with the when of the include, %q: and and or cannot be mixed in one condition, so use only and in both", own, included)
		}
	}
	joined := own + " and " + included
	if utf8.RuneCountInString(joined) > MaxConditionLength {
		return own, fmt.Errorf("the when of the step and of the include together are longer than %d characters", MaxConditionLength)
	}
	return joined, nil
}

// checkNames reports names that two steps of the job would share once the
// includes are expanded, and an `as` that is also a step's name or another
// include's `as`. A clash between two steps written in the job file is left to
// ValidateJob, as before.
func (x *expander) checkNames(steps []Step, expansions []expansion) {
	p := x.p
	seen := map[string]bool{}
	for _, step := range steps {
		if seen[step.Name] && step.Name != "" && step.Include != nil {
			p.add(step.Line, "include %q, step %q: the name %q is already used by another step of the job", step.Include.File, step.Include.Step, step.Name)
		} else if seen[step.Name] && step.Name != "" && hasIncludedStepNamed(steps, step.Name) {
			p.add(step.Line, "step %q: the name %q is already used by a step an include adds", step.Name, step.Name)
		}
		seen[step.Name] = true
	}
	aliases := map[string]bool{}
	for _, expanded := range expansions {
		switch {
		case expanded.as == "":
		case aliases[expanded.as]:
			p.add(expanded.line, "as %q is already used by another include of the job", expanded.as)
		case seen[expanded.as]:
			p.add(expanded.line, "as %q is already used by a step of the job", expanded.as)
		}
		aliases[expanded.as] = true
	}
}

func hasIncludedStepNamed(steps []Step, name string) bool {
	for _, step := range steps {
		if step.Name == name && step.Include != nil {
			return true
		}
	}
	return false
}

// resolveNeedsOnIncludes replaces a need on an include's `as` by a need on
// each of the include's last steps, keeping the scope.
func resolveNeedsOnIncludes(steps []Step, expansions []expansion) {
	last := map[string][]string{}
	for _, expanded := range expansions {
		last[expanded.as] = expanded.last
	}
	for i := range steps {
		var needs []Need
		for _, need := range steps[i].Needs {
			targets, isInclude := last[need.Step]
			if !isInclude {
				needs = appendNeed(needs, need)
				continue
			}
			for _, target := range targets {
				resolved := need
				resolved.Step = target
				needs = appendNeed(needs, resolved)
			}
		}
		steps[i].Needs = needs
	}
}

func appendNeed(needs []Need, need Need) []Need {
	for _, existing := range needs {
		if existing.Step == need.Step && existing.Scope == need.Scope {
			return needs
		}
	}
	return append(needs, need)
}

// wrapIncludedProblems words a problem found in an expanded job about a step
// that came from an include the same way the parser words its own: at the
// include's line, naming the file and the step as the steps file calls it.
func wrapIncludedProblems(job Job, problems Problems) Problems {
	for i, problem := range problems {
		if strings.HasPrefix(problem.Message, "steps form a dependency cycle") {
			for _, step := range job.Steps {
				if step.Include != nil && step.Line == problem.Line {
					problems[i].Message = boundMessage(fmt.Sprintf("include %q: %s", step.Include.File, problem.Message))
					break
				}
			}
			continue
		}
		for _, step := range job.Steps {
			if step.Include != nil && step.Line == problem.Line && strings.HasPrefix(problem.Message, fmt.Sprintf("step %q", step.Name)) {
				problems[i].Message = boundMessage(fmt.Sprintf("include %q, step %q: %s", step.Include.File, step.Include.Step, problem.Message))
				break
			}
		}
	}
	return problems
}
