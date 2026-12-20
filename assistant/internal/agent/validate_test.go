package agent

import (
	"encoding/json"
	"strings"
	"testing"
)

const sampleSchema = `{
  "type": "object",
  "properties": {
    "kind": {"type": "string", "enum": ["run", "cancel"]},
    "run_id": {"type": "integer", "minimum": 1, "maximum": 1000},
    "reason": {"type": "string", "minLength": 1, "maxLength": 5},
    "flag": {"type": "boolean"},
    "tags": {"type": "array", "items": {"type": "string"}}
  },
  "required": ["kind"],
  "additionalProperties": false
}`

func TestValidateArgs(t *testing.T) {
	cases := []struct {
		name    string
		args    string
		wantErr string // empty: valid
	}{
		{"valid", `{"kind":"run","run_id":7,"reason":"ok","flag":true,"tags":["a"]}`, ""},
		{"only required", `{"kind":"cancel"}`, ""},
		{"missing required", `{"run_id":7}`, "kind"},
		{"wrong type", `{"kind":5}`, "kind"},
		{"not in enum", `{"kind":"approve"}`, "kind"},
		{"extra property", `{"kind":"run","sneaky":1}`, "sneaky"},
		{"fraction is not an integer", `{"kind":"run","run_id":1.5}`, "run_id"},
		{"integer written 2.0 is accepted", `{"kind":"run","run_id":2.0}`, ""},
		{"below minimum", `{"kind":"run","run_id":0}`, "run_id"},
		{"above maximum", `{"kind":"run","run_id":1001}`, "run_id"},
		{"string for integer", `{"kind":"run","run_id":"7"}`, "run_id"},
		{"too short", `{"kind":"run","reason":""}`, "reason"},
		{"too long", `{"kind":"run","reason":"abcdef"}`, "reason"},
		{"bad array item", `{"kind":"run","tags":[1]}`, "tags"},
		{"not an object", `[1]`, "object"},
		{"not json", `{`, "JSON"},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			err := validateArgs(json.RawMessage(sampleSchema), json.RawMessage(c.args))
			if c.wantErr == "" {
				if err != nil {
					t.Fatalf("unexpected error: %v", err)
				}
				return
			}
			if err == nil || !strings.Contains(err.Error(), c.wantErr) {
				t.Fatalf("error = %v, want one mentioning %q", err, c.wantErr)
			}
		})
	}
}

func TestValidateArgsTreatsEmptyAsNoArguments(t *testing.T) {
	const noArgs = `{"type":"object","properties":{},"additionalProperties":false}`
	for _, args := range []string{"", "null", "{}"} {
		if err := validateArgs(json.RawMessage(noArgs), json.RawMessage(args)); err != nil {
			t.Errorf("args %q: %v", args, err)
		}
	}
	if err := validateArgs(json.RawMessage(sampleSchema), nil); err == nil {
		t.Error("missing required property must fail for empty arguments")
	}
}

func TestValidateErrorNeverEchoesValues(t *testing.T) {
	err := validateArgs(json.RawMessage(sampleSchema), json.RawMessage(`{"kind":"hunter2-secret"}`))
	if err == nil || strings.Contains(err.Error(), "hunter2-secret") {
		t.Fatalf("error must exist and not repeat the value: %v", err)
	}
}

func TestValidateArgsEnforcesArrayLimits(t *testing.T) {
	schema := json.RawMessage(`{"type":"object","properties":{"ids":{"type":"array","minItems":2,"maxItems":3,"uniqueItems":true,"items":{"type":"integer"}}},"additionalProperties":false}`)
	cases := map[string]string{
		`{"ids":[1,2]}`:     "",
		`{"ids":[1]}`:       "ids",
		`{"ids":[1,2,3,4]}`: "ids",
		`{"ids":[1,1]}`:     "ids",
		`{}`:                "",
	}
	for args, want := range cases {
		err := validateArgs(schema, json.RawMessage(args))
		if want == "" && err != nil || want != "" && (err == nil || !strings.Contains(err.Error(), want)) {
			t.Errorf("%s: err = %v, want containing %q", args, err, want)
		}
	}
}
