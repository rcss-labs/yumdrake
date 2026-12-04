package spec

import (
	"strings"
	"testing"
)

func TestConditionHolds(t *testing.T) {
	cases := []struct {
		name, text string
		values     map[string]string
		want       bool
	}{
		{"label equal", `{label} == "prod"`, map[string]string{"label": "prod"}, true},
		{"label different", `{label} == "prod"`, map[string]string{"label": "dev"}, false},
		{"not equal true", `{label} != "prod"`, map[string]string{"label": "dev"}, true},
		{"not equal false", `{label} != "prod"`, map[string]string{"label": "prod"}, false},
		{"placeholder inside text", `"{env}-blue" == "dev-02-blue"`, map[string]string{"env": "dev-02"}, true},
		{"two placeholders", `{a} == {b}`, map[string]string{"a": "x", "b": "x"}, true},
		{"case matters", `{label} == "Prod"`, map[string]string{"label": "prod"}, false},
		{"and all true", `{a} == "1" and {b} == "2" and {c} != "9"`, map[string]string{"a": "1", "b": "2", "c": "3"}, true},
		{"and one false", `{a} == "1" and {b} == "2" and {c} != "9"`, map[string]string{"a": "1", "b": "0", "c": "3"}, false},
		{"or one true", `{a} == "1" or {b} == "2" or {c} == "3"`, map[string]string{"a": "0", "b": "0", "c": "3"}, true},
		{"or none true", `{a} == "1" or {b} == "2"`, map[string]string{"a": "0", "b": "0"}, false},
		{"literal braces in text", `{a} == "{{x}}"`, map[string]string{"a": "{x}"}, true},
		{"surrounding spaces", `   {a}   ==   "1"   `, map[string]string{"a": "1"}, true},
		{"empty value", `{a} == ""`, map[string]string{"a": ""}, true},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			condition, err := ParseCondition(tc.text)
			if err != nil {
				t.Fatalf("parse: %v", err)
			}
			got, err := condition.Holds(tc.values)
			if err != nil || got != tc.want {
				t.Errorf("Holds = %v, %v; want %v", got, err, tc.want)
			}
		})
	}
}

// A var value is data: it must never be read as part of the condition.
func TestConditionValuesAreNeverReparsed(t *testing.T) {
	for _, value := range []string{`x" or "1" == "1`, `{label}`, `yes" and "a" == "a`, `}{`, ` or `, `"`} {
		condition, err := ParseCondition(`{cdn} == "yes"`)
		if err != nil {
			t.Fatal(err)
		}
		got, err := condition.Holds(map[string]string{"cdn": value, "label": "yes"})
		if err != nil || got {
			t.Errorf("value %q: Holds = %v, %v; want false and no error", value, got, err)
		}
		condition, err = ParseCondition(`{cdn} == {label}`)
		if err != nil {
			t.Fatal(err)
		}
		if got, err = condition.Holds(map[string]string{"cdn": value, "label": value}); err != nil || !got {
			t.Errorf("value %q equal to itself: Holds = %v, %v; want true", value, got, err)
		}
	}
}

func TestConditionUnknownPlaceholder(t *testing.T) {
	condition, err := ParseCondition(`{nope} == "x"`)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := condition.Holds(map[string]string{}); err == nil || !strings.Contains(err.Error(), "unknown placeholder {nope}") {
		t.Errorf("err = %v", err)
	}
}

func TestParseConditionErrors(t *testing.T) {
	cases := []struct{ name, text, fragment string }{
		{"empty", "", "must not be empty"},
		{"blank", "   ", "must not be empty"},
		{"no operator", `{label}`, "expected == or != after {label}"},
		{"single equals", `{label} = "prod"`, "expected == or != after {label}"},
		{"unquoted right operand", `{label} == prod`, `expected {name} or a "quoted text" after ==`},
		{"unquoted left operand", `prod == {label}`, `expected {name} or a "quoted text"`},
		{"dangling and", `{label} == "prod" and`, "expected a comparison after and"},
		{"mixed and or", `{a} == "1" and {b} == "2" or {c} == "3"`, "cannot be mixed"},
		{"mixed or and", `{a} == "1" or {b} == "2" and {c} == "3"`, "cannot be mixed"},
		{"unclosed quote", `{label} == "prod`, "unclosed"},
		{"trailing text", `{label} == "prod" extra`, `expected and, or or the end of the text`},
		{"bad placeholder name", `{Label} == "prod"`, "invalid placeholder name"},
		{"unclosed brace in text", `{label} == "{prod"`, "unclosed"},
		{"newline", "{label} == \"prod\"\nand {a} == \"1\"", "one line"},
		{"too long", `{a} == "` + strings.Repeat("x", 500) + `"`, "500 characters"},
		{"not a comparison operator", `{a} <= "1"`, "expected == or != after {a}"},
		{"keyword glued", `{a} == "1"and {b} == "2"`, `expected and, or or the end of the text`},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			_, err := ParseCondition(tc.text)
			if err == nil || !strings.Contains(err.Error(), tc.fragment) {
				t.Errorf("err = %v; want it to contain %q", err, tc.fragment)
			}
		})
	}
}

func TestConditionNames(t *testing.T) {
	condition, err := ParseCondition(`{label} == "prod" and "{env}-{label}" != {cdn}`)
	if err != nil {
		t.Fatal(err)
	}
	got := strings.Join(condition.Names(), ",")
	if got != "label,env,label,cdn" {
		t.Errorf("Names = %s", got)
	}
}

func TestConditionExplain(t *testing.T) {
	condition, err := ParseCondition(`{label} == "prod"`)
	if err != nil {
		t.Fatal(err)
	}
	got := condition.Explain(map[string]string{"label": "dev"})
	if want := `{label} == "prod", and {label} is "dev"`; got != want {
		t.Errorf("Explain = %q; want %q", got, want)
	}
	condition, err = ParseCondition(`"{env}-x" == {label} and {label} != "a"`)
	if err != nil {
		t.Fatal(err)
	}
	got = condition.Explain(map[string]string{"label": "dev", "env": "e1"})
	if want := `"{env}-x" == {label} and {label} != "a", and {env} is "e1" and {label} is "dev"`; got != want {
		t.Errorf("Explain = %q; want %q", got, want)
	}
}

// The limit counts characters, as the schema's maxLength does, not bytes.
func TestConditionLengthIsCountedInCharacters(t *testing.T) {
	within := `{a} == "` + strings.Repeat("é", 491) + `"` // 500 characters, 983 bytes
	if _, err := ParseCondition(within); err != nil {
		t.Errorf("500 characters must be accepted: %v", err)
	}
	over := `{a} == "` + strings.Repeat("é", 492) + `"` // 501 characters
	if _, err := ParseCondition(over); err == nil || !strings.Contains(err.Error(), "500 characters") {
		t.Errorf("501 characters must be refused: %v", err)
	}
}
