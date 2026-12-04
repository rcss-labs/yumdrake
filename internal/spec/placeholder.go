package spec

import (
	"encoding/json"
	"errors"
	"fmt"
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
// or input.<name> for a job input. The input namespace is the only one with a dot.
func validPlaceholderRef(name string) bool {
	if rest, ok := InputNameOf(name); ok {
		return validPlaceholderName(rest)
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
	parts, err := ParseTemplate(s)
	if err != nil {
		return "", err
	}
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
func SubstituteJSONText(s string, values map[string]string) (string, error) {
	var out strings.Builder
	inString := false
	for _, part := range splitJSONText(s) {
		if part.Name == "" {
			out.WriteString(part.Literal)
			inString = endsInString(part.Literal, inString)
			continue
		}
		value, ok := values[part.Name]
		if !ok {
			return "", fmt.Errorf("unknown placeholder {%s}", part.Name)
		}
		if _, isInput := InputNameOf(part.Name); isInput && inString {
			value = jsonEscaped(value)
		}
		out.WriteString(value)
	}
	return out.String(), nil
}
