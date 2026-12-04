package spec

import (
	"errors"
	"fmt"
	"strings"
	"unicode/utf8"
)

// MaxConditionLength is the longest text of a step's when.
const MaxConditionLength = 500

// Condition is a parsed step `when`: comparisons of two operands with == or !=,
// all joined by "and" or all joined by "or". Operands are a {placeholder} or a
// double-quoted text that may hold placeholders.
//
// Operands are filled in one at a time and compared as text. A value is never
// read as part of the condition, so a var holding a quote, a brace or the word
// "or" cannot change its meaning.
type Condition struct {
	text        string
	comparisons []comparison
	anyOf       bool // joined by "or"; false means "and"
}

type comparison struct {
	left, right operand
	negated     bool // !=
}

type operand struct {
	source string         // as written, for messages
	parts  []TemplatePart // the text of the operand with its placeholders
}

// ParseCondition parses the text of a step's when. Errors say what was expected
// and where.
func ParseCondition(text string) (Condition, error) {
	if strings.ContainsAny(text, "\r\n") {
		return Condition{}, errors.New("must be on one line")
	}
	if utf8.RuneCountInString(text) > MaxConditionLength { // characters, as the schema's maxLength counts
		return Condition{}, fmt.Errorf("is longer than %d characters", MaxConditionLength)
	}
	if strings.TrimSpace(text) == "" {
		return Condition{}, errors.New("must not be empty")
	}
	c := conditionParser{text: text}
	c.skipSpaces()
	condition := Condition{text: strings.TrimSpace(text)}
	joiner := ""
	for {
		item, err := c.comparison()
		if err != nil {
			return Condition{}, err
		}
		condition.comparisons = append(condition.comparisons, item)
		c.skipSpaces()
		if c.done() {
			break
		}
		word := c.keyword()
		if word == "" {
			return Condition{}, c.errorf("expected and, or or the end of the text")
		}
		if joiner != "" && joiner != word {
			return Condition{}, c.errorf("and and or cannot be mixed in one condition: use only %s", joiner)
		}
		joiner = word
		c.skipSpaces()
		if c.done() {
			return Condition{}, c.errorf("expected a comparison after %s", word)
		}
	}
	condition.anyOf = joiner == "or"
	return condition, nil
}

type conditionParser struct {
	text string
	pos  int
}

func (c *conditionParser) done() bool { return c.pos >= len(c.text) }

func (c *conditionParser) skipSpaces() {
	for !c.done() && (c.text[c.pos] == ' ' || c.text[c.pos] == '\t') {
		c.pos++
	}
}

func (c *conditionParser) errorf(format string, args ...any) error {
	return fmt.Errorf("%s (at character %d)", fmt.Sprintf(format, args...), c.pos+1)
}

// keyword consumes "and" or "or" when it stands alone between spaces.
func (c *conditionParser) keyword() string {
	for _, word := range []string{"and", "or"} {
		rest := c.text[c.pos:]
		if !strings.HasPrefix(rest, word) {
			continue
		}
		if len(rest) == len(word) || rest[len(word)] == ' ' || rest[len(word)] == '\t' {
			if c.pos == 0 || c.text[c.pos-1] != ' ' && c.text[c.pos-1] != '\t' {
				return "" // glued to the operand before it
			}
			c.pos += len(word)
			return word
		}
	}
	return ""
}

func (c *conditionParser) comparison() (comparison, error) {
	left, err := c.operand("")
	if err != nil {
		return comparison{}, err
	}
	c.skipSpaces()
	rest := c.text[c.pos:]
	var item comparison
	switch {
	case strings.HasPrefix(rest, "=="):
	case strings.HasPrefix(rest, "!="):
		item.negated = true
	default:
		return comparison{}, c.errorf("expected == or != after %s", left.source)
	}
	operator := rest[:2]
	c.pos += 2
	c.skipSpaces()
	right, err := c.operand(operator)
	if err != nil {
		return comparison{}, err
	}
	item.left, item.right = left, right
	return item, nil
}

// operand reads a {name} or a "quoted text"; after names the operator before
// it, for the message.
func (c *conditionParser) operand(after string) (operand, error) {
	expected := `expected {name} or a "quoted text"`
	if after != "" {
		expected += " after " + after
	}
	if c.done() {
		return operand{}, c.errorf("%s", expected)
	}
	start := c.pos
	switch c.text[c.pos] {
	case '{':
		end := strings.IndexByte(c.text[c.pos:], '}')
		if end < 0 || strings.HasPrefix(c.text[c.pos:], "{{") {
			return operand{}, c.errorf("%s", expected)
		}
		source := c.text[c.pos : c.pos+end+1]
		parts, err := ParseTemplate(source)
		if err != nil {
			return operand{}, c.errorf("%v", err)
		}
		c.pos += end + 1
		return operand{source: source, parts: parts}, nil
	case '"':
		end := strings.IndexByte(c.text[c.pos+1:], '"')
		if end < 0 {
			return operand{}, c.errorf("unclosed quote: a quoted text ends with a double quote")
		}
		inner := c.text[c.pos+1 : c.pos+1+end]
		parts, err := ParseTemplate(inner)
		if err != nil {
			c.pos++
			return operand{}, c.errorf("%v", err)
		}
		c.pos += end + 2
		return operand{source: c.text[start:c.pos], parts: parts}, nil
	}
	return operand{}, c.errorf("%s", expected)
}

// fill returns the text of the operand with its placeholders filled in.
func (o operand) fill(values map[string]string) (string, error) {
	var out strings.Builder
	for _, part := range o.parts {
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

// Holds evaluates the condition. The error is for a placeholder without a
// value; every operand is filled in, so the answer does not depend on the
// order of the comparisons.
func (c Condition) Holds(values map[string]string) (bool, error) {
	all, any := true, false
	for _, item := range c.comparisons {
		left, err := item.left.fill(values)
		if err != nil {
			return false, err
		}
		right, err := item.right.fill(values)
		if err != nil {
			return false, err
		}
		holds := (left == right) != item.negated
		all = all && holds
		any = any || holds
	}
	if c.anyOf {
		return any, nil
	}
	return all, nil
}

// Names lists the placeholder names the condition uses, in order, with repeats.
func (c Condition) Names() []string {
	var names []string
	for _, item := range c.comparisons {
		for _, o := range []operand{item.left, item.right} {
			for _, part := range o.parts {
				if part.Name != "" {
					names = append(names, part.Name)
				}
			}
		}
	}
	return names
}

// Explain is the text after "when" in a skipped line: the condition as written,
// then the value of each placeholder it uses, once, in order. A placeholder
// without a value is left out.
func (c Condition) Explain(values map[string]string) string {
	var seen []string
	var facts []string
	for _, name := range c.Names() {
		if contains(seen, name) {
			continue
		}
		seen = append(seen, name)
		if value, ok := values[name]; ok {
			facts = append(facts, fmt.Sprintf("{%s} is %q", name, value))
		}
	}
	if len(facts) == 0 {
		return c.text
	}
	return c.text + ", and " + strings.Join(facts, " and ")
}
