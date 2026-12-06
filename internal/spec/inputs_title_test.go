package spec

import (
	"strings"
	"testing"
)

const oneInput = "  reason:\n    type: text\n"

func TestInputsTitleNamesTheBlockOfQuestions(t *testing.T) {
	steps := "  - {name: restart, use: ecs-restart, group: site}\n"
	withTitle := func(title, inputs string) string {
		text := jobYAML(siteGroup, steps)
		if inputs != "" {
			text = withInputs(inputs, siteGroup, steps)
		}
		return strings.Replace(text, "groups:\n", "inputs_title: "+title+"\ngroups:\n", 1)
	}

	job, problems := ParseJob("jobs/site.yaml", []byte(withTitle(`"Frontend custom branch version only"`, oneInput)))
	if len(problems) > 0 {
		t.Fatalf("parse: %v", problems)
	}
	if job.InputsTitle != "Frontend custom branch version only" {
		t.Errorf("InputsTitle = %q", job.InputsTitle)
	}

	// Without the line the title is empty, and the form keeps its own heading.
	job, problems = ParseJob("jobs/site.yaml", []byte(withInputs(oneInput, siteGroup, steps)))
	if len(problems) > 0 || job.InputsTitle != "" {
		t.Errorf("no inputs_title: InputsTitle = %q, problems %v", job.InputsTitle, problems)
	}

	for name, tc := range map[string]struct{ text, want string }{
		"a title with no inputs to name": {withTitle("Extras", ""), "inputs_title needs inputs"},
		"an empty title":                 {withTitle(`""`, oneInput), "inputs_title must not be empty"},
		"a title that is too long":       {withTitle(strings.Repeat("x", 81), oneInput), "inputs_title must be at most 80 characters"},
		"a title that is not text":       {withTitle("[a, b]", oneInput), "inputs_title must be a string"},
	} {
		_, problems := ParseJob("jobs/site.yaml", []byte(tc.text))
		found := false
		for _, problem := range problems {
			found = found || strings.Contains(problem.Message, tc.want)
		}
		if !found {
			t.Errorf("%s: problems = %v, want one saying %q", name, problems, tc.want)
		}
	}
}
