package spec

import (
	"encoding/json"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
)

// httpValidFields is the least an http-request step needs.
var httpValidFields = []string{"method: POST", `url: "https://status.example.com/hook"`}

// httpStepText is an http-request step of the "site" group with the given
// lines of YAML (each one a field).
func httpStepText(fields ...string) string {
	return "  - name: ping\n    use: http-request\n    group: site\n    " + strings.Join(fields, "\n    ") + "\n"
}

// parseHTTPStep reads a job whose only step is an http-request step with the
// given fields and returns that step.
func parseHTTPStep(t *testing.T, fields ...string) (Step, Problems) {
	t.Helper()
	job, problems := ParseJob("jobs/frontend.yaml", []byte(jobYAML(siteGroup, httpStepText(fields...))))
	var step Step
	if len(job.Steps) > 0 {
		step = job.Steps[0]
	}
	return step, problems
}

// requireHTTPProblem parses the fields and requires a problem containing want.
func requireHTTPProblem(t *testing.T, want string, fields ...string) {
	t.Helper()
	_, problems := parseHTTPStep(t, fields...)
	expectProblem(t, problems, want)
}

func requireHTTPValid(t *testing.T, fields ...string) Step {
	t.Helper()
	step, problems := parseHTTPStep(t, fields...)
	if len(problems) > 0 {
		t.Fatalf("want valid, got:\n%s", problemsText(problems))
	}
	return step
}

func TestHTTPRequestIsAnActionWithItsFields(t *testing.T) {
	if !slices.Contains(Actions, ActionHTTPRequest) {
		t.Fatalf("Actions = %v, want it to list %q", Actions, ActionHTTPRequest)
	}
	step := requireHTTPValid(t, "method: PATCH", `url: "https://status.example.com/hook"`,
		"headers: {X-Source: yumdrake}", "secrets: {Authorization: status_page_token}",
		`body: '{"state": "started"}'`, "expect_status: 201", `expect_text: '"ok":true'`, "timeout: 10s")
	if step.Use != "http-request" || step.Method != "PATCH" || step.URL != "https://status.example.com/hook" ||
		step.Headers["X-Source"] != "yumdrake" || step.Secrets["Authorization"] != "status_page_token" ||
		step.Body != `{"state": "started"}` || step.ExpectStatus != 201 || step.ExpectText != `"ok":true` || step.Timeout.String() != "10s" {
		t.Errorf("step = %+v", step)
	}
	if bare := requireHTTPValid(t, httpValidFields...); bare.EffectiveExpectStatus() != 200 || bare.EffectiveHTTPRequestTimeout().String() != "30s" || bare.Body != "" {
		t.Errorf("defaults = %d, %v, %q; want 200, 30s, no body", bare.EffectiveExpectStatus(), bare.EffectiveHTTPRequestTimeout(), bare.Body)
	}
}

func TestHTTPRequestFieldsBelongToTheActionsThatTakeThem(t *testing.T) {
	for _, tc := range []struct{ name, step, want string }{
		{"method on verify", `{name: a, use: verify, group: site, url: "https://x", method: POST}`, "method is only allowed on http-request steps"},
		{"headers on verify", `{name: a, use: verify, group: site, url: "https://x", headers: {X-A: b}}`, "headers is only allowed on http-request steps"},
		{"body on lambda-invoke", `{name: a, use: lambda-invoke, group: site, body: '{}'}`, "body is only allowed on http-request steps"},
		{"url on run-code", `{name: a, use: run-code, group: site, image: "node:22.11-slim", code: x, url: "https://x"}`, "url is only allowed on verify and http-request steps"},
		{"expect_status on lambda-invoke", `{name: a, use: lambda-invoke, group: site, expect_status: 200}`, "expect_status is only allowed on verify and http-request steps"},
		{"expect_text on slack", `{name: a, use: slack-message, group: site, channel: "#a", text: x, expect_text: x}`, "expect_text is only allowed on verify and lambda-invoke and http-request steps"},
		{"secrets on verify", `{name: a, use: verify, group: site, url: "https://x", secrets: {A: b}}`, "secrets is only allowed on run-code and http-request steps"},
		{"payload on http-request", `{name: a, use: http-request, group: site, method: POST, url: "https://x.example.com", payload: '{}'}`, "payload is only allowed on lambda-invoke steps"},
		{"qualifier on http-request", `{name: a, use: http-request, group: site, method: POST, url: "https://x.example.com", qualifier: live}`, "qualifier is only allowed on lambda-invoke steps"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			_, problems := ParseJob("jobs/frontend.yaml", []byte(jobYAML(siteGroup, "  - "+tc.step+"\n")))
			expectProblem(t, problems, tc.want)
		})
	}
}

func TestHTTPRequestFieldsAreKnownToTheFileKinds(t *testing.T) {
	for kind, prefixes := range map[string][]string{
		"Job":   {"steps[].", "on_failure.steps[].", "on_success.steps[].", "always.steps[]."},
		"Steps": {"steps[]."},
	} {
		known := KnownFields(kind)
		for _, prefix := range prefixes {
			for _, field := range []string{"method", "headers", "headers.*", "body", "url", "secrets.*"} {
				if !slices.Contains(known, prefix+field) {
					t.Errorf("KnownFields(%q) lacks %q", kind, prefix+field)
				}
			}
		}
	}
}

// useEnums finds every enum of the `use` property of a step in a schema.
func useEnums(node any, out *[][]string) {
	switch value := node.(type) {
	case map[string]any:
		if properties, ok := value["properties"].(map[string]any); ok {
			if use, ok := properties["use"].(map[string]any); ok {
				if values, ok := use["enum"].([]any); ok {
					var names []string
					for _, name := range values {
						names = append(names, name.(string))
					}
					*out = append(*out, names)
				}
			}
		}
		for _, child := range value {
			useEnums(child, out)
		}
	case []any:
		for _, child := range value {
			useEnums(child, out)
		}
	}
}

func TestSchemasListTheHTTPRequestAction(t *testing.T) {
	for _, kind := range []string{"Job", "Steps"} {
		schema := loadSchema(t, kind)
		var enums [][]string
		useEnums(schema, &enums)
		if len(enums) == 0 {
			t.Fatalf("%s schema has no use enum", kind)
		}
		for _, names := range enums {
			if !slices.Equal(slices.Sorted(slices.Values(names)), slices.Sorted(slices.Values(Actions))) {
				t.Errorf("%s schema use enum = %v, want the actions %v", kind, names, Actions)
			}
		}
		raw, err := os.ReadFile(filepath.Join("..", "..", "schemas", schemaKinds[kind]+".schema.json")) //nolint:gosec // fixed schema path inside the repository
		if err != nil {
			t.Fatal(err)
		}
		var parsed struct {
			Defs map[string]struct {
				Properties map[string]struct {
					Description string `json:"description"`
				} `json:"properties"`
			} `json:"$defs"`
		}
		if err := json.Unmarshal(raw, &parsed); err != nil {
			t.Fatal(err)
		}
		described := map[string]string{}
		for _, def := range parsed.Defs {
			for name, property := range def.Properties {
				described[name] += property.Description
			}
		}
		for _, field := range []string{"method", "headers", "body", "url", "secrets", "expect_status", "expect_text", "timeout"} {
			if !strings.Contains(described[field], "http-request") {
				t.Errorf("%s schema: the description of %q does not mention http-request", kind, field)
			}
		}
	}
}

func TestHTTPRequestChangesOwnAccountOnlyAndIsNotReadOnly(t *testing.T) {
	class, err := Step{Use: "http-request"}.ChangeClass()
	if err != nil || class != ChangesOwnAccountOnly {
		t.Errorf("class = %q, %v; want %q", class, err, ChangesOwnAccountOnly)
	}
	if slices.Contains(readOnlyActions, "http-request") {
		t.Error("http-request sends a change, so it is not a read-only action")
	}
}

func TestHTTPRequestOutputs(t *testing.T) {
	if got := FixedOutputs("http-request", ""); !slices.Equal(got, []string{"status", "result"}) {
		t.Errorf("FixedOutputs = %v, want status and result", got)
	}
	if !OutsideOutput("http-request", "result") || OutsideOutput("http-request", "status") {
		t.Error("result comes from outside Yumdrake, status does not")
	}
	if got := OutputReadableField("http-request"); got != "body" {
		t.Errorf("OutputReadableField = %q, want body", got)
	}
}

func TestHTTPRequestTimeout(t *testing.T) {
	requireHTTPProblem(t, "timeout 10m is more than 5m on an http-request step", append([]string{"timeout: 10m"}, httpValidFields...)...)
	requireHTTPProblem(t, "timeout 1h is more than 5m on an http-request step", append([]string{"timeout: 1h"}, httpValidFields...)...)
	requireHTTPProblem(t, "timeout 5m1s is more than 5m on an http-request step", append([]string{"timeout: 5m1s"}, httpValidFields...)...)
	for _, ok := range []string{"30s", "5m"} {
		requireHTTPValid(t, append([]string{"timeout: " + ok}, httpValidFields...)...)
	}
}

func TestHTTPRequestRefusesRetry(t *testing.T) {
	requireHTTPProblem(t, "retry is not allowed on http-request steps: repeating them is not known to be safe",
		append([]string{"retry: {attempts: 2}"}, httpValidFields...)...)
}

func TestHTTPRequestWorksWithWhenNeedsMaxParallelAndAllowFailure(t *testing.T) {
	requireHTTPValid(t, append([]string{`when: '{label} == "prod"'`, "max_parallel: 2", "allow_failure: true", "needs: [first]"}, httpValidFields...)...)
}

func TestHTTPRequestIsAllowedInEveryBlockAndInStepsFiles(t *testing.T) {
	const closing = "      name: close\n      use: http-request\n      group: site\n      method: POST\n      url: \"https://status.example.com/hook\"\n      allow_failure: true\n"
	for _, block := range []string{"on_failure", "on_success", "always"} {
		t.Run(block, func(t *testing.T) {
			text := jobYAML(siteGroup, "  - {name: v, use: verify, group: site, url: \"https://x\"}\n") + block + ":\n  steps:\n    -\n" + closing
			job, problems := ParseJob("jobs/frontend.yaml", []byte(text))
			if len(problems) > 0 {
				t.Fatalf("problems:\n%s", problemsText(problems))
			}
			if step, ok := job.Step("close"); !ok || step.Use != "http-request" || !step.AllowFailure {
				t.Errorf("step = %+v, %v", step, ok)
			}
		})
	}
	file := includeStepsHeader + "steps:\n  - name: close\n    use: http-request\n    group: site\n    method: POST\n    url: \"https://status.example.com/hook\"\n"
	if _, problems := ParseSteps("s.yaml", []byte(file)); len(problems) > 0 {
		t.Errorf("a steps file may use it: %v", problems)
	}
}

func TestHTTPRequestNeedsAVersionOnlyWhenAFieldWritesIt(t *testing.T) {
	plain := requireHTTPValid(t, httpValidFields...)
	if plain.NeedsVersion() {
		t.Error("a request that writes no {version} needs none")
	}
	withBody := requireHTTPValid(t, "method: POST", `url: "https://status.example.com/hook"`, `body: '{"version": "{version}"}'`)
	withURL := requireHTTPValid(t, "method: POST", `url: "https://status.example.com/{version}"`)
	withHeader := requireHTTPValid(t, "method: POST", `url: "https://status.example.com/hook"`, `headers: {X-Version: "{version}"}`)
	for name, step := range map[string]Step{"body": withBody, "url": withURL, "header": withHeader} {
		if !step.NeedsVersion() {
			t.Errorf("a %s that writes {version} makes the step need one", name)
		}
	}
}

func TestHTTPRequestHasNoAccountAndAppliesToEveryService(t *testing.T) {
	step := requireHTTPValid(t, httpValidFields...)
	if step.SelectorKind() != "" || !step.AppliesTo(ServiceEnv{}) || step.NeedsECS() || len(step.AccountFields()) != 0 {
		t.Errorf("selector %q, applies %v, ecs %v, accounts %v", step.SelectorKind(), step.AppliesTo(ServiceEnv{}), step.NeedsECS(), step.AccountFields())
	}
}
