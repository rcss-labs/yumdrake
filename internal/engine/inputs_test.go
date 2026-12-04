package engine

import (
	"slices"
	"strings"
	"testing"

	"github.com/rcss-labs/yumdrake/internal/spec"
)

func TestBuildDecidesAWhenOnAnInputWithItsRealValue(t *testing.T) {
	job, inv := whenFixture(
		spec.Step{Name: "restart", Use: "ecs-restart", Group: "g"},
		spec.Step{Name: "invalidate", Use: "ecs-restart", Group: "g", When: `{input.clear_cdn} == "true"`},
	)
	job.Inputs = []spec.Input{{Name: "clear_cdn", Type: spec.InputBoolean, Title: "clear_cdn"}}

	built, problems := BuildWithInputs(job, inv, "staging", bothServices(), map[string]string{"clear_cdn": "true"})
	if len(problems) > 0 || len(built.Steps) != 2 || len(built.Skipped) != 0 {
		t.Fatalf("true: steps = %d, skipped = %+v, problems = %v", len(built.Steps), built.Skipped, problems)
	}
	built, problems = BuildWithInputs(job, inv, "staging", bothServices(), map[string]string{"clear_cdn": "false"})
	if len(problems) > 0 || len(built.Steps) != 1 {
		t.Fatalf("false: steps = %d, problems = %v", len(built.Steps), problems)
	}
	want := `{input.clear_cdn} == "true", and {input.clear_cdn} is "false"`
	if len(built.Skipped) != 1 || built.Skipped[0].Reason != want {
		t.Errorf("skipped = %+v, want the reason %q", built.Skipped, want)
	}
	// Without the value the placeholder has none: Build alone reports it.
	if _, problems = Build(job, inv, "staging", bothServices()); len(problems) == 0 {
		t.Error("a when on an input needs the input's value")
	}
}

// Review focus 1: a filled-in field with a shape is checked again when the run
// is created, and the problem names the step and the field.
func TestBuildChecksTheShapeOfAFieldFilledFromAnInput(t *testing.T) {
	job, inv := whenFixture(spec.Step{Name: "check", Use: "verify", Group: "g", URL: "{input.address}"})
	job.Inputs = []spec.Input{{Name: "address", Type: spec.InputText, Title: "address", MaxLength: 100}}
	_, problems := BuildWithInputs(job, inv, "staging", bothServices(), map[string]string{"address": "not a url"})
	text := problems.Error()
	if !strings.Contains(text, `step "check"`) || !strings.Contains(text, `url "not a url" is not an http or https address once the placeholders are filled in`) {
		t.Fatalf("problems = %q", text)
	}
	if _, problems = BuildWithInputs(job, inv, "staging", bothServices(), map[string]string{"address": "https://example.com"}); len(problems) > 0 {
		t.Errorf("a good address: %v", problems)
	}
}

func TestBuildLocksWhatAnInputFillsIn(t *testing.T) {
	job, inv := whenFixture(spec.Step{Name: "publish", Use: "s3-publish", Group: "g", From: "out", To: "s3://site/{input.dir}/"})
	job.Inputs = []spec.Input{{Name: "dir", Type: spec.InputText, Title: "dir", MaxLength: 20}}
	one := Selection{"g": {Services: map[string]string{"one": ""}}}
	built, problems := BuildWithInputs(job, inv, "staging", one, map[string]string{"dir": "blue"})
	if len(problems) > 0 {
		t.Fatalf("problems: %v", problems)
	}
	if !slices.Contains(built.Resources, "s3://site/blue/") {
		t.Errorf("resources = %v, want the filled-in location", built.Resources)
	}
}

func TestBuildWithoutInputsIsBuild(t *testing.T) {
	job, inv := whenFixture(spec.Step{Name: "restart", Use: "ecs-restart", Group: "g"})
	a, problemsA := Build(job, inv, "staging", bothServices())
	b, problemsB := BuildWithInputs(job, inv, "staging", bothServices(), nil)
	if len(problemsA) > 0 || len(problemsB) > 0 || len(a.Legs) != len(b.Legs) || len(a.Steps) != len(b.Steps) {
		t.Errorf("Build and BuildWithInputs(nil) differ: %v %v", problemsA, problemsB)
	}
}

// A typed empty value must not silently remove a field: an empty desired size
// reads as "not given", and the step would plan with no size.
func TestBuildRefusesAFieldThatAnInputFillsWithNothing(t *testing.T) {
	cases := []struct {
		name  string
		step  spec.Step
		field string
		named bool // the problem names the input (a size); a message text is refused by its own shape check
	}{
		{"ecs-scale size", spec.Step{Name: "scale", Use: "ecs-scale", Group: "g", Desired: "{input.n}"}, "desired", true},
		{"slack-message text", spec.Step{Name: "say", Use: "slack-message", Group: "g", Channel: "#ops", Text: "{input.n}"}, "text", false},
	}
	for _, c := range cases {
		job, inv := whenFixture(c.step)
		job.Inputs = []spec.Input{{Name: "n", Type: spec.InputText, Title: "n", MaxLength: 20}}
		_, problems := BuildWithInputs(job, inv, "staging", bothServices(), map[string]string{"n": ""})
		text := problems.Error()
		for _, fragment := range []string{`step "` + c.step.Name + `"`, c.field, "empty"} {
			if !strings.Contains(text, fragment) {
				t.Errorf("%s: problems %q lack %q", c.name, text, fragment)
			}
		}
		if c.named && !strings.Contains(text, `input "n"`) {
			t.Errorf("%s: problems %q do not name the input", c.name, text)
		}
		if _, problems = BuildWithInputs(job, inv, "staging", bothServices(), map[string]string{"n": "3"}); len(problems) > 0 {
			t.Errorf("%s: a given value: %v", c.name, problems)
		}
	}
}

// An optional text input is the empty text by design: only a size field reads
// empty as "not given", so elsewhere an empty value is accepted and planned as
// empty text.
func TestBuildAcceptsAnEmptyOptionalInputWhereEmptyIsAValue(t *testing.T) {
	steps := []spec.Step{
		{Name: "code", Use: "run-code", Group: "g", Image: "img:1", Env: map[string]string{"NOTE": "{input.n}"}},
		{Name: "migrate", Use: "ecs-run-task", Group: "g", Command: []string{"migrate", "{input.n}"}},
	}
	for _, step := range steps {
		job, inv := whenFixture(step)
		job.Inputs = []spec.Input{{Name: "n", Type: spec.InputText, Title: "n", MaxLength: 20}}
		if _, problems := BuildWithInputs(job, inv, "staging", bothServices(), map[string]string{"n": ""}); len(problems) > 0 {
			t.Errorf("%s: an empty optional input is refused: %v", step.Name, problems)
		}
	}
}
