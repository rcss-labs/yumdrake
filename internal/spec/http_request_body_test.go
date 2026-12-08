package spec

import (
	"encoding/json"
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
