package spec

import (
	"encoding/json"
	"fmt"
	"strings"
	"testing"
)

func TestHTTPRequestBody(t *testing.T) {
	step := requireHTTPValid(t, httpFieldsWith(`body: '{"state": "started", "service": "{service}", "version": "{version}", "n": 1}'`)...)
	if step.Body != `{"state": "started", "service": "{service}", "version": "{version}", "n": 1}` {
		t.Errorf("body = %q", step.Body)
	}
	// No body: nothing is sent, on any method.
	for _, method := range HTTPRequestMethods() {
		if step := requireHTTPValid(t, "method: "+method, `url: "https://status.example.com/hook"`); step.Body != "" {
			t.Errorf("%s: body = %q, want none", method, step.Body)
		}
		requireHTTPValid(t, "method: "+method, `url: "https://status.example.com/hook"`, `body: '{}'`)
	}
	requireHTTPValid(t, httpFieldsWith(`body: '[1, 2, {"a": null}]'`)...)
	requireHTTPValid(t, httpFieldsWith(`body: '"just a string"'`)...)
}

func TestHTTPRequestBodyRules(t *testing.T) {
	for _, tc := range []struct{ name, body, want string }{
		{"not JSON when written out", `'{oops'`, "body is not valid JSON"},
		{"empty", `""`, "body must not be empty"},
		{"too long when written out", `'"` + strings.Repeat("x", 6000) + `"'`, "body is 6002 characters, at most 6000 are allowed"},
		{"too long with a placeholder", `'{"a": "{service}", "b": "` + strings.Repeat("x", 6000) + `"}'`, "characters, at most 6000 are allowed"},
		{"a list", `[1]`, "body must be a string"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			requireHTTPProblem(t, tc.want, httpFieldsWith("body: "+tc.body)...)
		})
	}
	requireHTTPValid(t, httpFieldsWith(`body: '"`+strings.Repeat("x", 5998)+`"'`)...)
	// Multibyte characters count once.
	requireHTTPValid(t, httpFieldsWith(`body: '"`+strings.Repeat("é", 5998)+`"'`)...)
}

func TestHTTPRequestBodyIsCheckedAgainOnceFilledIn(t *testing.T) {
	for _, tc := range []struct {
		name, body string
		values     map[string]string
		problem    string // "" means valid
	}{
		{"fine", `{"a": "{env}"}`, map[string]string{"env": "dev"}, ""},
		{"a var holding a quote breaks the JSON and is refused", `{"say": "{quoted}"}`, map[string]string{"quoted": `say "hi"`}, "body is not valid JSON once the placeholders are filled in"},
		{"a var that is a brace outside a string", `{"a": {raw}}`, map[string]string{"raw": "{"}, "body is not valid JSON once the placeholders are filled in"},
		{"a var that makes it too long", `{"a": "{big}"}`, map[string]string{"big": strings.Repeat("x", 6000)}, "body is 6009 characters once the placeholders are filled in, at most 6000 are allowed"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			step := Step{Use: "http-request", URL: "https://status.example.com/hook", Body: tc.body}
			filled, err := step.Expand(tc.values)
			if err != nil {
				t.Fatal(err)
			}
			problems := filled.CheckExpanded()
			if tc.problem == "" {
				if len(problems) > 0 {
					t.Errorf("problems = %v", problems)
				}
				return
			}
			if len(problems) != 1 || !strings.Contains(problems[0], tc.problem) {
				t.Errorf("problems = %v, want one containing %q", problems, tc.problem)
			}
		})
	}
	// A body that fills in to something that is not JSON is the one case a
	// filled-in check exists for: a value holding a quote in a position that
	// is not a string.
	step := Step{Use: "http-request", URL: "https://status.example.com/hook", Body: `{"a": {n}}`}
	filled, err := step.Expand(map[string]string{"n": `"x`})
	if err != nil {
		t.Fatal(err)
	}
	if problems := filled.CheckExpanded(); len(problems) != 1 || !strings.Contains(problems[0], "body is not valid JSON once the placeholders are filled in: a value that holds a quote or a brace can break it") {
		t.Errorf("problems = %v", problems)
	}
}

func httpBodyStep(body string) Step {
	return Step{Name: "ping", Use: "http-request", Group: "site", Method: "POST", URL: "https://status.example.com/hook", Body: body}
}

func filledBody(t *testing.T, body string, values map[string]string) map[string]any {
	t.Helper()
	filled, err := httpBodyStep(body).Expand(values)
	if err != nil {
		t.Fatalf("Expand: %v", err)
	}
	var parsed map[string]any
	if err := json.Unmarshal([]byte(filled.Body), &parsed); err != nil {
		t.Fatalf("filled body %q is not JSON: %v", filled.Body, err)
	}
	return parsed
}

func TestAnInputInABodyStaysOneJSONString(t *testing.T) {
	hostile := `a","admin":true,"x":"` + "\\\n"
	got := filledBody(t, `{"who": "{input.n}", "env": "{env}"}`, map[string]string{"input.n": hostile, "env": "dev"})
	if len(got) != 2 || got["who"] != hostile || got["env"] != "dev" {
		t.Errorf("body = %v, want the text kept as one string", got)
	}
	got = filledBody(t, `{"count": {input.n}, "on": {input.flag}}`, map[string]string{"input.n": "7", "input.flag": "true"})
	if got["count"] != float64(7) || got["on"] != true {
		t.Errorf("body = %#v, want a number and a boolean", got)
	}
}

func TestABodyInputIsCheckedWhenTheFilesAreRead(t *testing.T) {
	job := Job{Inputs: []Input{
		{Name: "text", Type: InputText}, {Name: "pick", Type: InputChoice, Options: []string{"a", "b"}},
		{Name: "n", Type: InputInteger}, {Name: "flag", Type: InputBoolean},
	}}
	problemsOf := func(body string) string {
		job.Steps = []Step{httpBodyStep(body)}
		var got []string
		validateInputUses(job, func(_ int, format string, args ...any) { got = append(got, fmt.Sprintf(format, args...)) })
		return strings.Join(got, "; ")
	}
	for _, ok := range []string{`{"a": "{input.text}"}`, `{"a": {input.n}, "b": {input.flag}}`, `{"a": "x{input.pick}y"}`} {
		if got := problemsOf(ok); got != "" {
			t.Errorf("%s: unexpected problem %q", ok, got)
		}
	}
	for body, want := range map[string]string{
		`{"a": {input.text}}`:   `input "text" is a text input and must be inside quotes in the body`,
		`{"a": {input.pick}}`:   `input "pick" is a choice input and must be inside quotes in the body`,
		`{"a": "{input.nope}"}`: `{input.nope} is not an input of this job`,
	} {
		if got := problemsOf(body); !strings.Contains(got, want) {
			t.Errorf("%s: problems %q lack %q", body, got, want)
		}
	}
}

func TestABodyMayReadAStepOutputButTheAddressAndHeadersMayNot(t *testing.T) {
	inv := genericInventory(t, apiService, siteService)
	reader := func(fields ...string) string {
		return checkoutProducer + "  - name: ping\n    use: http-request\n    group: site\n    needs: [co]\n    method: POST\n    " + strings.Join(fields, "\n    ") + "\n"
	}
	job, problems := ParseJob("jobs/frontend.yaml", []byte(jobYAML(siteGroup, reader(`url: "https://status.example.com/hook"`, `body: '{"commit": "{steps.co.commit}"}'`))))
	if len(problems) > 0 {
		t.Fatalf("parse: %v", problems)
	}
	if problems := ValidateJob(job, inv); len(problems) > 0 {
		t.Errorf("validate: %v", problems)
	}
	step, _ := job.Step("ping")
	if got := step.OutputFields(); len(got) != 1 || got[0] != "body" {
		t.Errorf("OutputFields = %v, want body", got)
	}
	filled, err := step.Expand(map[string]string{"service": "site"})
	if err != nil || !strings.Contains(filled.Body, "{steps.co.commit}") {
		t.Errorf("a body keeps the output as written until the leg starts: %q, %v", filled.Body, err)
	}
	_, problems = ParseJob("jobs/frontend.yaml", []byte(jobYAML(siteGroup, reader(`url: "https://status.example.com/{steps.co.commit}"`))))
	expectProblem(t, problems, "{steps.co.commit} cannot be used in url")
	_, problems = ParseJob("jobs/frontend.yaml", []byte(jobYAML(siteGroup, reader(`url: "https://status.example.com/hook"`, `headers: {X-C: "{steps.co.commit}"}`))))
	expectProblem(t, problems, "{steps.co.commit} cannot be used in headers")
	// The step that writes it must be waited for, as for any reader.
	job, _ = ParseJob("jobs/frontend.yaml", []byte(jobYAML(siteGroup, strings.Replace(reader(`url: "https://status.example.com/hook"`, `body: '{"c": "{steps.co.commit}"}'`), "needs: [co]\n    ", "", 1))))
	expectProblem(t, ValidateJob(job, inv), `step "ping" uses {steps.co.commit}, but does not need step "co"`)
}

func TestAParamCannotCompleteAPlaceholderInABody(t *testing.T) {
	file := includeStepsHeader + "params: [x]\nsteps:\n  - name: a\n    use: http-request\n    group: backends\n    method: POST\n    url: \"https://status.example.com/hook\"\n    body: '{\"k\": \"{pre_{param.x}}\"}'\n"
	_, problems := ParseSteps("s.yaml", []byte(file))
	requireProblem(t, problems, lineOf(file, "body:"), "is not valid once a param is filled in")
	fine := includeStepsHeader + "params: [x]\nsteps:\n  - name: a\n    use: http-request\n    group: backends\n    method: POST\n    url: \"https://status.example.com/hook\"\n    body: '{\"k\": \"{param.x}-{service}\"}'\n"
	if _, problems := ParseSteps("s.yaml", []byte(fine)); len(problems) > 0 {
		t.Fatalf("a param that only gives a value is fine: %v", problems)
	}
}
