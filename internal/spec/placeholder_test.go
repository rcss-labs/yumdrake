package spec

import (
	"reflect"
	"strings"
	"testing"
)

func TestParseTemplate(t *testing.T) {
	cases := []struct {
		name    string
		input   string
		want    []TemplatePart
		wantErr string
	}{
		{name: "empty", input: "", want: nil},
		{name: "literal only", input: "s3://bucket/key", want: []TemplatePart{{Literal: "s3://bucket/key"}}},
		{name: "one placeholder", input: "{version}", want: []TemplatePart{{Name: "version"}}},
		{
			name:  "mixed",
			input: "s3://b-{env}/{version}/{service}.zip",
			want: []TemplatePart{
				{Literal: "s3://b-"}, {Name: "env"}, {Literal: "/"}, {Name: "version"}, {Literal: "/"}, {Name: "service"}, {Literal: ".zip"},
			},
		},
		{name: "escaped braces", input: "a{{b}}c", want: []TemplatePart{{Literal: "a{b}c"}}},
		{name: "escaped next to placeholder", input: "{{{env}}}", want: []TemplatePart{{Literal: "{"}, {Name: "env"}, {Literal: "}"}}},
		{name: "var name with digits and underscore", input: "{site_url2}", want: []TemplatePart{{Name: "site_url2"}}},
		{name: "unclosed", input: "a{env", wantErr: "unclosed"},
		{name: "unclosed at end", input: "a{", wantErr: "unclosed"},
		{name: "stray closing brace", input: "a}b", wantErr: "unmatched"},
		{name: "empty placeholder", input: "a{}b", wantErr: "empty placeholder"},
		{name: "upper case name", input: "{Env}", wantErr: "invalid placeholder name"},
		{name: "name with space", input: "{ env }", wantErr: "invalid placeholder name"},
		{name: "name with dash", input: "{a-b}", wantErr: "invalid placeholder name"},
		{name: "name starting with digit", input: "{1a}", wantErr: "invalid placeholder name"},
		{name: "nested brace", input: "{a{b}}", wantErr: "invalid placeholder name"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got, err := ParseTemplate(tc.input)
			if tc.wantErr != "" {
				if err == nil || !strings.Contains(err.Error(), tc.wantErr) {
					t.Fatalf("ParseTemplate(%q) error = %v, want one containing %q", tc.input, err, tc.wantErr)
				}
				return
			}
			if err != nil {
				t.Fatalf("ParseTemplate(%q): %v", tc.input, err)
			}
			if !reflect.DeepEqual(got, tc.want) {
				t.Errorf("ParseTemplate(%q) = %#v, want %#v", tc.input, got, tc.want)
			}
		})
	}
}

func TestSubstitute(t *testing.T) {
	values := map[string]string{"env": "prod", "version": "1.2.3", "bucket": "site-bucket"}
	cases := []struct {
		name, input, want, wantErr string
	}{
		{name: "no placeholder", input: "plain", want: "plain"},
		{name: "several", input: "s3://{bucket}/{version}/{env}/", want: "s3://site-bucket/1.2.3/prod/"},
		{name: "escaped braces stay literal", input: "{{env}}={env}", want: "{env}=prod"},
		{name: "the value is not parsed again", input: "{bucket}", want: "site-bucket"},
		{name: "unknown name", input: "{nope}", wantErr: "unknown placeholder {nope}"},
		{name: "bad syntax", input: "{env", wantErr: "unclosed"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got, err := Substitute(tc.input, values)
			if tc.wantErr != "" {
				if err == nil || !strings.Contains(err.Error(), tc.wantErr) {
					t.Fatalf("Substitute(%q) error = %v, want one containing %q", tc.input, err, tc.wantErr)
				}
				return
			}
			if err != nil || got != tc.want {
				t.Errorf("Substitute(%q) = %q, %v; want %q", tc.input, got, err, tc.want)
			}
		})
	}
}

func TestSubstituteDoesNotRescanValues(t *testing.T) {
	got, err := Substitute("{a}", map[string]string{"a": "{b}", "b": "x"})
	if err != nil || got != "{b}" {
		t.Fatalf("got %q, %v; a value that looks like a placeholder must stay as it is", got, err)
	}
}

func TestSubstituteKeepingOutputsRefusesAValueThatFormsAnOutput(t *testing.T) {
	_, err := SubstituteKeepingOutputs("{a}", map[string]string{"a": "{steps.x.y}"})
	if err == nil || !strings.Contains(err.Error(), "would form an output placeholder") {
		t.Fatalf("error = %v; a value that forms an output placeholder must be refused", err)
	}
}

func TestTemplateNames(t *testing.T) {
	names, err := TemplateNames("{env}/{version}/{env}/{{x}}")
	if err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(names, []string{"env", "version", "env"}) {
		t.Errorf("names = %v", names)
	}
}

func TestBuiltinPlaceholders(t *testing.T) {
	for _, name := range []string{"env", "label", "service", "version", "account", "run"} {
		if !IsBuiltinPlaceholder(name) {
			t.Errorf("%q must be built in", name)
		}
	}
	if IsBuiltinPlaceholder("bucket") {
		t.Error("bucket is not built in")
	}
}
