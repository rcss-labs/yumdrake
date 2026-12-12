package spec

import (
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strings"
)

// Built-in placeholder names. Anything else a step writes in braces must be a
// var of the service in the environment the run targets.
var builtinPlaceholders = []string{"env", "label", "service", "version", "account", "run"}

// IsBuiltinPlaceholder says whether name is one of the placeholders Yumdrake
// itself fills in.
func IsBuiltinPlaceholder(name string) bool { return contains(builtinPlaceholders, name) }

// BuiltinPlaceholders lists the built-in names in documentation order.
func BuiltinPlaceholders() []string { return append([]string(nil), builtinPlaceholders...) }

// validPlaceholderName is ^[a-z][a-z0-9_]*$, written out because validation
// checks it for every placeholder of every step in every service and environment.
func validPlaceholderName(name string) bool {
	for i := 0; i < len(name); i++ {
		c := name[i]
		if c >= 'a' && c <= 'z' || i > 0 && (c >= '0' && c <= '9' || c == '_') {
			continue
		}
		return false
	}
	return name != ""
}

// validPlaceholderRef is a placeholder name as written in braces: a plain name,
// input.<name> for a job input, or steps.<step>.<name> for an output of a
// step. Those two namespaces are the only ones with a dot.
func validPlaceholderRef(name string) bool {
	if rest, ok := InputNameOf(name); ok {
		return validPlaceholderName(rest)
	}
	if strings.HasPrefix(name, outputNamespace) {
		_, _, ok := OutputRefOf(name)
		return ok
	}
	return validPlaceholderName(name)
}

// TemplatePart is a run of literal text or one placeholder. Name is empty for
// a literal.
type TemplatePart struct {
	Literal string
	Name    string
}

// ParseTemplate splits s into literals and placeholders. "{{" and "}}" are
// literal braces. It is the one place that knows the syntax: validation and
// substitution both go through it.
func ParseTemplate(s string) ([]TemplatePart, error) {
	var parts []TemplatePart
	var literal strings.Builder
	flush := func() {
		if literal.Len() > 0 {
			parts = append(parts, TemplatePart{Literal: literal.String()})
			literal.Reset()
		}
	}
	for i := 0; i < len(s); i++ {
		switch c := s[i]; c {
		case '{':
			if i+1 < len(s) && s[i+1] == '{' {
				literal.WriteByte('{')
				i++
				continue
			}
			end := strings.IndexByte(s[i+1:], '}')
			if end < 0 {
				return nil, errors.New("unclosed { in the text: write {{ for a literal brace")
			}
			name := s[i+1 : i+1+end]
			switch {
			case name == "":
				return nil, errors.New("empty placeholder {}")
			case strings.HasPrefix(name, "param."):
				return nil, fmt.Errorf("{%s} can only be used in a steps file that a job includes, where `with` gives it a value", cutRunes(name, maxExcerptRunes))
			case !validPlaceholderRef(name):
				return nil, fmt.Errorf("invalid placeholder name {%s}: use lower-case letters, digits and underscores, starting with a letter", cutRunes(name, maxExcerptRunes))
			}
			flush()
			parts = append(parts, TemplatePart{Name: name})
			i += end + 1
		case '}':
			if i+1 < len(s) && s[i+1] == '}' {
				literal.WriteByte('}')
				i++
				continue
			}
			return nil, errors.New("unmatched } in the text: write }} for a literal brace")
		default:
			literal.WriteByte(c)
		}
	}
	flush()
	return parts, nil
}

// TemplateNames lists the placeholder names s uses, in order, with repeats.
func TemplateNames(s string) ([]string, error) {
	parts, err := ParseTemplate(s)
	if err != nil {
		return nil, err
	}
	var names []string
	for _, part := range parts {
		if part.Name != "" {
			names = append(names, part.Name)
		}
	}
	return names, nil
}

// Substitute replaces every placeholder of s with its value. A placeholder
// without a value is an error. Values are inserted as they are and never
// scanned again.
func Substitute(s string, values map[string]string) (string, error) {
	return (*templateCache)(nil).substitute(s, values)
}

// templateCache remembers the parsed parts of the template texts of one step,
// so that evaluating the step for many services and environments parses each
// text once. It is made for one validation of one step and dropped with it,
// so it holds only the texts that step writes. A nil cache parses every time.
// It is not safe for concurrent use.
type templateCache struct {
	parsed map[string]parsedTemplate
}

type parsedTemplate struct {
	parts     []TemplatePart
	err       error
	hasOutput bool
}

func newTemplateCache() *templateCache {
	return &templateCache{parsed: map[string]parsedTemplate{}}
}

func (c *templateCache) parse(s string) parsedTemplate {
	if c != nil {
		if found, ok := c.parsed[s]; ok {
			return found
		}
	}
	parts, err := ParseTemplate(s)
	template := parsedTemplate{parts: parts, err: err, hasOutput: err == nil && hasOutputRef(parts)}
	if c != nil {
		c.parsed[s] = template
	}
	return template
}

// substitute is Substitute with the parse served from the cache.
func (c *templateCache) substitute(s string, values map[string]string) (string, error) {
	template := c.parse(s)
	if template.err != nil {
		return "", template.err
	}
	return substituteParts(template.parts, values)
}

func substituteParts(parts []TemplatePart, values map[string]string) (string, error) {
	var out strings.Builder
	for _, part := range parts {
		if part.Name == "" {
			out.WriteString(part.Literal)
			continue
		}
		value, ok := values[part.Name]
		if !ok {
			return "", fmt.Errorf("unknown placeholder {%s}", part.Name)
		}
		out.WriteString(value)
	}
	return out.String(), nil
}

// splitJSONText splits text that is JSON with placeholders into literals and
// placeholders. JSON has braces of its own, so only "{" + a valid placeholder
// name + "}" is a placeholder; every other brace is literal and there is no
// escape. It never fails.
func splitJSONText(s string) []TemplatePart {
	var parts []TemplatePart
	literalFrom := 0
	for i := 0; i < len(s); i++ {
		if s[i] != '{' {
			continue
		}
		end := strings.IndexByte(s[i+1:], '}')
		if end < 0 {
			break
		}
		name := s[i+1 : i+1+end]
		if !validPlaceholderRef(name) {
			continue
		}
		if i > literalFrom {
			parts = append(parts, TemplatePart{Literal: s[literalFrom:i]})
		}
		parts = append(parts, TemplatePart{Name: name})
		i += end + 1
		literalFrom = i + 1
	}
	if literalFrom < len(s) {
		parts = append(parts, TemplatePart{Literal: s[literalFrom:]})
	}
	return parts
}

// JSONTemplateNames lists the placeholder names JSON text uses, in order.
func JSONTemplateNames(s string) []string {
	var names []string
	for _, part := range splitJSONText(s) {
		if part.Name != "" {
			names = append(names, part.Name)
		}
	}
	return names
}

// JSONPlaceholder is a placeholder of JSON text and whether it sits inside a
// JSON string.
type JSONPlaceholder struct {
	Name     string
	InString bool
}

// JSONPlaceholders lists the placeholders of JSON text in order, each with
// whether a JSON string is open at that point.
func JSONPlaceholders(s string) []JSONPlaceholder {
	var out []JSONPlaceholder
	inString := false
	for _, part := range splitJSONText(s) {
		if part.Name != "" {
			out = append(out, JSONPlaceholder{Name: part.Name, InString: inString})
			continue
		}
		inString = endsInString(part.Literal, inString)
	}
	return out
}

// endsInString says whether a JSON string is open after literal, given whether
// one was open before it.
func endsInString(literal string, inString bool) bool {
	for i := 0; i < len(literal); i++ {
		switch {
		case inString && literal[i] == '\\':
			i++
		case literal[i] == '"':
			inString = !inString
		}
	}
	return inString
}

// jsonEscaped is text as it is written inside a JSON string, without the quotes.
func jsonEscaped(text string) string {
	var out strings.Builder
	encoder := json.NewEncoder(&out)
	encoder.SetEscapeHTML(false)
	if err := encoder.Encode(text); err != nil {
		return text
	}
	return strings.TrimSuffix(strings.TrimSuffix(out.String(), "\n"), `"`)[1:]
}

// SubstituteJSONText fills in the placeholders of JSON text (see
// splitJSONText). The value of an {input.x} inside a JSON string is escaped, so
// whatever a person typed stays one string value; outside a string it is
// inserted as it is (the files only allow that for integer and boolean inputs).
// The other placeholders are inserted as they are: their values (an
// environment, a service, a version) hold no quote, so a value that did hold
// one could still make the text invalid JSON; the caller checks the result.
//
// The outputs of steps are kept as written, to be filled in by FillOutputs
// when the run reaches the step. A value that would then read as one is refused,
// so that a value can never be taken for a placeholder.
func SubstituteJSONText(s string, values map[string]string) (string, error) {
	var out strings.Builder
	inString := false
	hasOutput := readsAsOutput(s)
	for _, part := range splitJSONText(s) {
		if part.Name == "" {
			out.WriteString(part.Literal)
			inString = endsInString(part.Literal, inString)
			continue
		}
		if IsOutputRef(part.Name) {
			out.WriteString("{" + part.Name + "}")
			continue
		}
		value, ok := values[part.Name]
		if !ok {
			return "", fmt.Errorf("unknown placeholder {%s}", part.Name)
		}
		if hasOutput && readsAsOutput(value) {
			return "", fmt.Errorf("the value of {%s} holds the text of an output placeholder, which would be filled in as one", part.Name)
		}
		if _, isInput := InputNameOf(part.Name); isInput && inString {
			value = jsonEscaped(value)
		}
		out.WriteString(value)
	}
	// The text around a value can complete a placeholder the value began: the
	// output placeholders must be exactly those the template wrote.
	if !slices.Equal(outputRefNames(out.String()), outputRefNames(s)) {
		return "", errors.New("a value filled in here would form an output placeholder with the text around it")
	}
	return out.String(), nil
}

// SubstituteKeepingOutputs is Substitute for the plan: every placeholder is
// filled in except the outputs of steps, which only exist once the run is
// under way. A text with an output comes back as a template again, in which
// every brace of a literal or of a filled-in value is written doubled, so
// that FillOutputs reads back exactly the outputs and nothing else. A text
// with no output is filled in as Substitute does.
func SubstituteKeepingOutputs(s string, values map[string]string) (string, error) {
	return (*templateCache)(nil).substituteKeepingOutputs(s, values)
}

// substituteKeepingOutputs is SubstituteKeepingOutputs with the parse served
// from the cache.
func (c *templateCache) substituteKeepingOutputs(s string, values map[string]string) (string, error) {
	template := c.parse(s)
	if template.err != nil {
		return "", template.err
	}
	parts := template.parts
	if !template.hasOutput {
		out, err := substituteParts(parts, values)
		if err != nil {
			return "", err
		}
		if strings.IndexByte(out, '{') < 0 {
			return out, nil
		}
		// A value must not make the text read as an output placeholder, alone or
		// with the text around it: the field would be marked and filled in.
		if names, err := TemplateNames(out); err == nil && namesHoldOutput(names) {
			return "", fmt.Errorf("a value filled in here would form an output placeholder")
		}
		return out, nil
	}
	var out strings.Builder
	for _, part := range parts {
		switch {
		case part.Name == "":
			out.WriteString(escapeBraces(part.Literal))
		case IsOutputRef(part.Name):
			out.WriteString("{" + part.Name + "}")
		default:
			value, ok := values[part.Name]
			if !ok {
				return "", fmt.Errorf("unknown placeholder {%s}", part.Name)
			}
			out.WriteString(escapeBraces(value))
		}
	}
	return out.String(), nil
}

func namesHoldOutput(names []string) bool {
	for _, name := range names {
		if IsOutputRef(name) {
			return true
		}
	}
	return false
}

// outputRefNames lists the output placeholders of JSON text, in order.
func outputRefNames(s string) []string {
	var refs []string
	for _, name := range JSONTemplateNames(s) {
		if IsOutputRef(name) {
			refs = append(refs, name)
		}
	}
	return refs
}

func escapeBraces(s string) string {
	if !strings.ContainsAny(s, "{}") {
		return s
	}
	return strings.NewReplacer("{", "{{", "}", "}}").Replace(s)
}

func hasOutputRef(parts []TemplatePart) bool {
	for _, part := range parts {
		if part.Name != "" && IsOutputRef(part.Name) {
			return true
		}
	}
	return false
}

// IsOutputRef says whether a placeholder name is steps.<step>.<name>.
func IsOutputRef(name string) bool {
	_, _, ok := OutputRefOf(name)
	return ok
}

// OutputRefOf splits steps.<step>.<name>. A step name has no dot and neither
// has an output name, so the first dot after "steps." divides them.
func OutputRefOf(placeholder string) (step, name string, ok bool) {
	rest, found := strings.CutPrefix(placeholder, outputNamespace)
	if !found {
		return "", "", false
	}
	step, name, found = strings.Cut(rest, ".")
	if !found || !namePattern.MatchString(step) || !validPlaceholderName(name) {
		return "", "", false
	}
	return step, name, true
}

// readsAsOutput says whether text, taken as JSON text with placeholders,
// holds an output placeholder.
func readsAsOutput(s string) bool {
	for _, part := range splitJSONText(s) {
		if part.Name != "" && IsOutputRef(part.Name) {
			return true
		}
	}
	return false
}

// FillOutputs fills in the {steps.<step>.<name>} placeholders of a text the
// plan kept (see SubstituteKeepingOutputs) with values[step][name]. A value is
// data: it is inserted as it is (FillPlain) or JSON-escaped (FillJSON, where an
// output must sit inside a JSON string) and is never read for placeholders.
// Errors name the placeholder, never a value.
func FillOutputs(text string, values map[string]map[string]string, mode FillMode) (string, error) {
	lookup := func(name string) (string, error) {
		step, output, _ := OutputRefOf(name)
		value, ok := values[step][output]
		if !ok {
			return "", fmt.Errorf("no value for {%s}", name)
		}
		return value, nil
	}
	var out strings.Builder
	if mode == FillJSON {
		inString := false
		for _, part := range splitJSONText(text) {
			switch {
			case part.Name == "":
				out.WriteString(part.Literal)
				inString = endsInString(part.Literal, inString)
			case !IsOutputRef(part.Name):
				out.WriteString("{" + part.Name + "}") // text that came from a filled-in value
			default:
				value, err := lookup(part.Name)
				if err != nil {
					return "", err
				}
				if !inString {
					return "", fmt.Errorf("{%s} can only be used inside a JSON string", part.Name)
				}
				out.WriteString(jsonEscaped(value))
			}
		}
		return out.String(), nil
	}
	parts, err := ParseTemplate(text)
	if err != nil {
		return "", err
	}
	for _, part := range parts {
		switch {
		case part.Name == "":
			out.WriteString(part.Literal)
		case !IsOutputRef(part.Name):
			return "", fmt.Errorf("unknown placeholder {%s}", part.Name)
		default:
			value, err := lookup(part.Name)
			if err != nil {
				return "", err
			}
			out.WriteString(value)
		}
	}
	return out.String(), nil
}
