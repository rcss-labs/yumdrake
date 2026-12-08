package spec

import (
	"fmt"
	"strings"
	"testing"
)

// httpFieldsWith is the least valid step plus the extra fields.
func httpFieldsWith(extra ...string) []string {
	return append(append([]string{}, httpValidFields...), extra...)
}

func TestHTTPRequestHeaders(t *testing.T) {
	step := requireHTTPValid(t, httpFieldsWith(`headers: {X-Source: "yumdrake-{env}", Accept: application/json, X-Who: "{input.who}", x-ok-1: "a {service} {version}"}`)...)
	if len(step.Headers) != 4 || step.Headers["X-Source"] != "yumdrake-{env}" || step.Headers["X-Who"] != "{input.who}" {
		t.Errorf("headers = %v", step.Headers)
	}
}

func TestHTTPRequestHeaderRules(t *testing.T) {
	var eleven []string
	for i := 0; i < 11; i++ {
		eleven = append(eleven, fmt.Sprintf("X-H%d: v", i))
	}
	var ten []string
	for i := 0; i < 10; i++ {
		ten = append(ten, fmt.Sprintf("X-H%d: v", i))
	}
	for _, tc := range []struct{ name, headers, want string }{
		{"eleven headers", "{" + strings.Join(eleven, ", ") + "}", "headers has 11 entries, at most 10 are allowed"},
		{"a name with a space", `{"X Bad": v}`, `header name "X Bad" is invalid: use letters, digits and - (at most 64 characters)`},
		{"a name with an underscore", `{X_Bad: v}`, `header name "X_Bad" is invalid`},
		{"a name with a colon", `{"X:Bad": v}`, `header name "X:Bad" is invalid`},
		{"a name with a placeholder", `{"X-{env}": v}`, `header name "X-{env}" is invalid`},
		{"a name of 65 characters", `{` + strings.Repeat("a", 65) + `: v}`, "is invalid: use letters, digits and - (at most 64 characters)"},
		{"a value that is empty", `{X-A: ""}`, "header X-A must not be empty"},
		{"a value with a line break", `{X-A: "a\nInjected: b"}`, "header X-A must not contain control characters"},
		{"a value with a tab", `{X-A: "a\tb"}`, "header X-A must not contain control characters"},
		{"a value with a bad placeholder", `{X-A: "{oops"}`, "header X-A "},
		{"a value that is a list", `{X-A: [a]}`, "header X-A must be a string"},
		{"a value of 1001 characters", `{X-A: "` + strings.Repeat("v", 1001) + `"}`, `header "X-A" is 1001 characters, at most 1000 are allowed`},
		{"a step output", `{X-A: "{steps.build.id}"}`, "{steps.build.id} cannot be used in headers"},
		{"the same name twice in another case", `{Accept: a, accept: b}`, `header "accept" repeats header "Accept": header names are not case sensitive`},
		{"not a mapping", `[X-A]`, "headers must be a mapping"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			requireHTTPProblem(t, tc.want, httpFieldsWith("headers: "+tc.headers)...)
		})
	}
	requireHTTPValid(t, httpFieldsWith("headers: {"+strings.Join(ten, ", ")+"}")...)
	requireHTTPValid(t, httpFieldsWith(`headers: {X-A: "`+strings.Repeat("v", 1000)+`"}`)...)
	requireHTTPValid(t, httpFieldsWith("headers: {"+strings.Repeat("a", 64)+": v}")...)
}

func TestHTTPRequestRefusesTheHeadersYumdrakeSets(t *testing.T) {
	for _, name := range []string{
		"Host", "host", "HOST", "Content-Length", "Content-Type", "content-type", "Transfer-Encoding", "Connection", "Upgrade", "Expect",
		"TE", "te", "Trailer", "User-Agent", "user-agent", "Proxy-Connection", "Proxy-Foo", "proxy-authorization", "Proxy-Authorization",
	} {
		t.Run(name, func(t *testing.T) {
			requireHTTPProblem(t, fmt.Sprintf("header %q is set by Yumdrake", name), httpFieldsWith(fmt.Sprintf("headers: {%s: v}", name))...)
			requireHTTPProblem(t, fmt.Sprintf("header %q is set by Yumdrake", name), httpFieldsWith(fmt.Sprintf("secrets: {%s: a_secret}", name))...)
		})
	}
	// Names that only start like a refused one are fine.
	requireHTTPValid(t, httpFieldsWith("headers: {X-Host: v, Hosting: v, Content-Language: v, Teapot: v, Proxy: v}")...)
}

func TestHTTPRequestSendsCredentialsOnlyThroughSecrets(t *testing.T) {
	for _, name := range []string{"Authorization", "authorization", "AUTHORIZATION", "Cookie", "cookie", "X-Api-Key", "x-api-key", "X-Auth-Token", "X-AUTH-TOKEN"} {
		t.Run(name, func(t *testing.T) {
			requireHTTPProblem(t, fmt.Sprintf("header %q carries a credential: put it under secrets", name), httpFieldsWith(fmt.Sprintf("headers: {%s: v}", name))...)
			// Under secrets it is exactly where it belongs.
			if step := requireHTTPValid(t, httpFieldsWith(fmt.Sprintf("secrets: {%s: a_secret}", name))...); step.Secrets[name] != "a_secret" {
				t.Errorf("secrets = %v", step.Secrets)
			}
		})
	}
}

func TestHTTPRequestSecrets(t *testing.T) {
	step := requireHTTPValid(t, httpFieldsWith("headers: {X-Source: yumdrake}", "secrets: {Authorization: status_page_token, X-Token: other_1}")...)
	if len(step.Secrets) != 2 || step.Secrets["Authorization"] != "status_page_token" || step.Secrets["X-Token"] != "other_1" {
		t.Errorf("secrets = %v", step.Secrets)
	}
	var six, five []string
	for i := 0; i < 6; i++ {
		six = append(six, fmt.Sprintf("X-S%d: s%d", i, i))
		if i < 5 {
			five = append(five, fmt.Sprintf("X-S%d: s%d", i, i))
		}
	}
	for _, tc := range []struct{ name, secrets, want string }{
		{"six secrets", "{" + strings.Join(six, ", ") + "}", "secrets has 6 entries, at most 5 are allowed"},
		{"a header name with a space", `{"X Bad": a_secret}`, `header name "X Bad" is invalid: use letters, digits and - (at most 64 characters)`},
		{"a header name with a placeholder", `{"X-{env}": a_secret}`, `header name "X-{env}" is invalid`},
		{"a secret name in capitals", `{X-A: Bad}`, `secret name "Bad" is invalid: use lower-case letters, digits and underscores, starting with a letter (placeholders are not filled in here)`},
		{"a secret name with a hyphen", `{X-A: bad-name}`, `secret name "bad-name" is invalid`},
		{"a secret name with a placeholder", `{X-A: "tok_{env}"}`, `secret name "tok_{env}" is invalid`},
		{"a secret name that starts with a digit", `{X-A: 1abc}`, `secret name "1abc" is invalid`},
		{"an empty secret name", `{X-A: ""}`, `secret name "" is invalid`},
		{"the same header twice in another case", `{X-A: one, x-a: two}`, `header "x-a" repeats header "X-A": header names are not case sensitive`},
		{"not a mapping", `[a]`, "secrets must be a mapping"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			requireHTTPProblem(t, tc.want, httpFieldsWith("secrets: "+tc.secrets)...)
		})
	}
	requireHTTPValid(t, httpFieldsWith("secrets: {"+strings.Join(five, ", ")+"}")...)
	requireHTTPValid(t, httpFieldsWith("secrets: {X-A: "+"a"+strings.Repeat("b", 62)+"}")...)
}

func TestHTTPRequestHeaderSetByBothHeadersAndSecrets(t *testing.T) {
	requireHTTPProblem(t, `"X-Token" is set by both headers and secrets`, httpFieldsWith("headers: {X-Token: v}", "secrets: {X-Token: a_secret}")...)
	requireHTTPProblem(t, `"x-token" is set by both headers and secrets`, httpFieldsWith("headers: {X-Token: v}", "secrets: {x-token: a_secret}")...)
	requireHTTPValid(t, httpFieldsWith("headers: {X-Token: v}", "secrets: {X-Other: a_secret}")...)
}

func TestHTTPRequestSecretsNeedHTTPS(t *testing.T) {
	requireHTTPProblem(t, "url must be an https address when the step sends secrets", "method: POST", `url: "http://status.example.com/hook"`, "secrets: {Authorization: tok}")
	requireHTTPValid(t, "method: POST", `url: "http://status.example.com/hook"`, "headers: {X-A: b}")
}

func TestHTTPRequestHeaderValuesAreCheckedAgainOnceFilledIn(t *testing.T) {
	for _, tc := range []struct {
		name    string
		headers map[string]string
		values  map[string]string
		problem string // "" means valid
	}{
		{"fine", map[string]string{"X-A": "v-{env}"}, map[string]string{"env": "dev"}, ""},
		{"a line break injects a header", map[string]string{"X-A": "{input.who}"}, map[string]string{"input.who": "bob\r\nX-Injected: yes"}, `header "X-A" has a control character once the placeholders are filled in`},
		{"a bare line feed", map[string]string{"X-A": "a{v}"}, map[string]string{"v": "\n"}, `header "X-A" has a control character once the placeholders are filled in`},
		{"a tab", map[string]string{"X-A": "a{v}"}, map[string]string{"v": "\t"}, `header "X-A" has a control character once the placeholders are filled in`},
		{"too long", map[string]string{"X-A": "{v}"}, map[string]string{"v": strings.Repeat("v", 1001)}, `header "X-A" is 1001 characters once the placeholders are filled in, at most 1000 are allowed`},
		{"exactly 1000", map[string]string{"X-A": "{v}"}, map[string]string{"v": strings.Repeat("v", 1000)}, ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			step := Step{Use: "http-request", URL: "https://status.example.com/hook", Headers: tc.headers}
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
}

func TestExpandingAnHTTPRequestLeavesTheStepsHeadersAlone(t *testing.T) {
	step := Step{Use: "http-request", URL: "https://{env}.example.com/hook", Headers: map[string]string{"X-A": "{env}"}, Secrets: map[string]string{"Authorization": "tok"}}
	filled, err := step.Expand(map[string]string{"env": "dev"})
	if err != nil {
		t.Fatal(err)
	}
	if filled.Headers["X-A"] != "dev" || filled.URL != "https://dev.example.com/hook" || filled.Secrets["Authorization"] != "tok" {
		t.Errorf("filled = %+v", filled)
	}
	if step.Headers["X-A"] != "{env}" || step.URL != "https://{env}.example.com/hook" {
		t.Errorf("the original changed: %+v", step)
	}
	if _, err := (Step{Use: "http-request", Headers: map[string]string{"X-A": "{nope}"}}).Expand(map[string]string{}); err == nil || !strings.Contains(err.Error(), "header X-A") {
		t.Errorf("an unknown placeholder in a header = %v, want an error naming the header", err)
	}
}

func TestAnInputInAHeaderMustBeDeclared(t *testing.T) {
	inv := genericInventory(t, apiService, siteService)
	job, problems := ParseJob("jobs/frontend.yaml", []byte(jobYAML(siteGroup, httpStepText(httpFieldsWith(`headers: {X-Who: "{input.who}"}`)...))))
	if len(problems) > 0 {
		t.Fatalf("parse: %v", problems)
	}
	expectProblem(t, ValidateJob(job, inv), `{input.who} is not an input of this job`)
}
