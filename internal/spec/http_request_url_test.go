package spec

import (
	"strings"
	"testing"
)

const privateAddressProblem = "points at a private address (reach a private network by a host name the operator allows)"

func TestHTTPRequestURLProblem(t *testing.T) {
	for _, tc := range []struct {
		name, url string
		secrets   bool
		want      string // "" means the address is fine
	}{
		{"https", "https://status.example.com/api/maintenance", false, ""},
		{"https with a query and a port", "https://status.example.com:8443/api?x=1", true, ""},
		{"http without secrets", "http://status.example.com/api", false, ""},
		{"http with secrets", "http://status.example.com/api", true, "must be an https address when the step sends secrets"},
		{"another scheme without secrets", "ftp://status.example.com/api", false, "must be an http or https address"},
		{"another scheme with secrets", "ftp://status.example.com/api", true, "must be an https address when the step sends secrets"},
		{"a user name and password", "https://user:pass@status.example.com/api", false, "cannot carry a user name or password"},
		{"a user name only", "https://user@status.example.com/api", false, "cannot carry a user name or password"},
		{"no host", "https:///api", false, "has no host"},
		{"a fragment", "https://status.example.com/api#top", false, "cannot have a fragment"},
		{"an empty fragment", "https://status.example.com/api#", false, "cannot have a fragment"},
		{"localhost", "https://localhost/api", false, "points at localhost"},
		{"localhost in capitals", "https://LOCALHOST:8080/api", false, "points at localhost"},
		{"localhost with a root dot", "https://localhost./api", false, "points at localhost"},
		{"a name under localhost", "https://app.localhost/api", false, "points at localhost"},
		{"loopback", "https://127.0.0.1/api", false, "points at a loopback address"},
		{"loopback elsewhere in 127/8", "https://127.1.2.3/api", false, "points at a loopback address"},
		{"IPv6 loopback", "https://[::1]/api", false, "points at a loopback address"},
		{"IPv4-mapped loopback", "https://[::ffff:127.0.0.1]/api", false, "points at a loopback address"},
		{"metadata address", "https://169.254.169.254/latest/meta-data", false, "points at a link-local address"},
		{"IPv6 link-local", "https://[fe80::1]/api", false, "points at a link-local address"},
		{"IPv6 metadata range", "https://[fd00:ec2::254]/api", false, "points at a cloud metadata address"},
		{"unspecified", "https://0.0.0.0/api", false, "points at an unspecified address"},
		{"10/8", "https://10.1.2.3/api", false, privateAddressProblem},
		{"172.16/12", "https://172.16.0.1/api", false, privateAddressProblem},
		{"192.168/16", "https://192.168.1.1/api", false, privateAddressProblem},
		{"IPv6 unique local", "https://[fc00::1]/api", false, privateAddressProblem},
		{"IPv4-mapped private", "https://[::ffff:10.0.0.1]/api", false, privateAddressProblem},
		{"a public address", "https://93.184.216.34/api", false, ""},
		{"a space in the host", "https://status example.com/api", false, "is not a valid address"},
		{"a line break", "https://status.example.com/api\n", false, "is not a valid address"},
		{"501 characters", "https://status.example.com/" + strings.Repeat("a", 501-len("https://status.example.com/")), false, "is 501 characters, at most 500 are allowed"},
		{"500 characters", "https://status.example.com/" + strings.Repeat("a", 500-len("https://status.example.com/")), false, ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if got := HTTPRequestURLProblem(tc.url, tc.secrets); got != tc.want {
				t.Errorf("HTTPRequestURLProblem(%q, %v) = %q, want %q", tc.url, tc.secrets, got, tc.want)
			}
		})
	}
}

func TestHTTPRequestMethodMustBeOneOfFour(t *testing.T) {
	for _, method := range HTTPRequestMethods() {
		if step := requireHTTPValid(t, "method: "+method, `url: "https://status.example.com/hook"`); step.Method != method {
			t.Errorf("method = %q, want %q", step.Method, method)
		}
	}
	for _, method := range []string{"GET", "HEAD", "OPTIONS", "post", "Post", "TRACE", "PUR"} {
		t.Run(method, func(t *testing.T) {
			requireHTTPProblem(t, `method "`+method+`" is not allowed on an http-request step: use POST, PUT, PATCH or DELETE (verify is the step that only reads)`,
				"method: "+method, `url: "https://status.example.com/hook"`)
		})
	}
	requireHTTPProblem(t, `missing required field "method"`, `url: "https://status.example.com/hook"`)
	requireHTTPProblem(t, "method must be a string", "method: [POST]", `url: "https://status.example.com/hook"`)
}

func TestHTTPRequestURLIsRequiredAndChecked(t *testing.T) {
	requireHTTPProblem(t, `missing required field "url"`, "method: POST")
	for _, tc := range []struct{ name, url, want string }{
		{"http with secrets", `"http://status.example.com/hook"`, "url must be an https address when the step sends secrets"},
		{"a placeholder host, http, with secrets", `"http://{env}.example.com/hook"`, "url must be an https address when the step sends secrets"},
		{"user name", `"https://user:pass@status.example.com/hook"`, "url cannot carry a user name or password"},
		{"fragment", `"https://status.example.com/hook#x"`, "url cannot have a fragment"},
		{"localhost", `"https://localhost/hook"`, "url points at localhost"},
		{"loopback", `"https://127.0.0.1/hook"`, "url points at a loopback address"},
		{"metadata", `"https://169.254.169.254/hook"`, "url points at a link-local address"},
		{"private", `"https://10.0.0.5/hook"`, "url " + privateAddressProblem},
		{"no scheme", `"status.example.com/hook"`, `url "status.example.com/hook" is invalid: expected an http:// or https:// address`},
		{"no scheme with a placeholder", `"{env}.example.com/hook"`, ""},
		{"too long", `"https://status.example.com/` + strings.Repeat("a", 480) + `"`, "url is 507 characters, at most 500 are allowed"},
		{"an input", `"https://status.example.com/{input.who}"`, "url cannot use {input.who}: the address is fixed by the files; put the value in the body"},
		{"an input as the host", `"https://{input.host}/hook"`, "url cannot use {input.host}: the address is fixed by the files; put the value in the body"},
		{"a step output", `"https://status.example.com/{steps.build.id}"`, "{steps.build.id} cannot be used in url"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			fields := []string{"method: POST", "url: " + tc.url}
			if strings.Contains(tc.name, "secrets") {
				fields = append(fields, "secrets: {X-Token: status_token}")
			}
			if tc.want == "" {
				if _, problems := parseHTTPStep(t, fields...); strings.Contains(problemsText(problems), "url") {
					t.Errorf("unexpected url problem:\n%s", problemsText(problems))
				}
				return
			}
			requireHTTPProblem(t, tc.want, fields...)
		})
	}
	// Placeholders of the files work anywhere in the address.
	for _, url := range []string{
		`"https://status.example.com/{env}/{service}/{version}"`, `"https://{env}.example.com/hook"`, `"https://status.example.com/{label}"`,
		`"https://status.example.com/{account}"`,
	} {
		step := requireHTTPValid(t, "method: DELETE", "url: "+url, "secrets: {Authorization: status_token}")
		if step.URL == "" {
			t.Errorf("url %s was lost", url)
		}
	}
}

func TestHTTPRequestURLIsCheckedAgainOnceFilledIn(t *testing.T) {
	for _, tc := range []struct {
		name    string
		step    Step
		values  map[string]string
		problem string // a fragment, "" means valid
	}{
		{"fine", Step{URL: "https://{env}.example.com/hook"}, map[string]string{"env": "dev"}, ""},
		{"a var names localhost", Step{URL: "https://{host}/hook"}, map[string]string{"host": "localhost"}, `url points at localhost once the placeholders are filled in`},
		{"a var names a private address", Step{URL: "https://{host}/hook"}, map[string]string{"host": "10.1.2.3"}, `url ` + privateAddressProblem + ` once the placeholders are filled in`},
		{"a var names the metadata address", Step{URL: "https://{host}/hook"}, map[string]string{"host": "169.254.169.254"}, `url points at a link-local address once the placeholders are filled in`},
		{"a var gives a user name", Step{URL: "https://{host}/hook"}, map[string]string{"host": "me:pw@example.com"}, `url cannot carry a user name or password once the placeholders are filled in`},
		{"a var gives a fragment", Step{URL: "https://example.com/{path}"}, map[string]string{"path": "a#b"}, `url cannot have a fragment once the placeholders are filled in`},
		{"a var turns http into the scheme", Step{URL: "{scheme}://example.com/hook", Secrets: map[string]string{"X-Token": "t"}}, map[string]string{"scheme": "http"}, `url must be an https address when the step sends secrets once the placeholders are filled in`},
		{"a var makes it too long", Step{URL: "https://example.com/{path}"}, map[string]string{"path": strings.Repeat("a", 500)}, `url is 520 characters, at most 500 are allowed once the placeholders are filled in`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			step := tc.step
			step.Use = "http-request"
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

const localhostService = `apiVersion: yumdrake/v1
kind: Service
name: site
environments:
  dev-1:
    vars:
      host: localhost
`

func TestAFilledInHTTPRequestURLIsCheckedWhenTheFilesAreRead(t *testing.T) {
	inv := genericInventory(t, apiService, localhostService)
	job, problems := ParseJob("jobs/frontend.yaml", []byte(jobYAML(siteGroup, httpStepText("method: POST", `url: "https://{host}/hook"`))))
	if len(problems) > 0 {
		t.Fatalf("parse: %v", problems)
	}
	expectProblem(t, ValidateJob(job, inv), `url points at localhost once the placeholders are filled in`)
}

func TestHTTPRequestExpectedAnswer(t *testing.T) {
	if step := requireHTTPValid(t, append([]string{"expect_status: 599"}, httpValidFields...)...); step.EffectiveExpectStatus() != 599 {
		t.Errorf("status = %d", step.EffectiveExpectStatus())
	}
	requireHTTPValid(t, append([]string{"expect_status: 100"}, httpValidFields...)...)
	requireHTTPProblem(t, "expect_status is 99, must be between 100 and 599", append([]string{"expect_status: 99"}, httpValidFields...)...)
	requireHTTPProblem(t, "expect_status is 600, must be between 100 and 599", append([]string{"expect_status: 600"}, httpValidFields...)...)
	requireHTTPProblem(t, "expect_status must be a whole number", append([]string{`expect_status: "2xx"`}, httpValidFields...)...)
	requireHTTPValid(t, append([]string{"expect_text: '" + strings.Repeat("x", 1024) + "'"}, httpValidFields...)...)
	requireHTTPProblem(t, "expect_text is 1025 bytes, at most 1024 are allowed", append([]string{"expect_text: '" + strings.Repeat("x", 1025) + "'"}, httpValidFields...)...)
	// Bytes, not characters: 513 two-byte letters are 1026 bytes.
	requireHTTPProblem(t, "expect_text is 1026 bytes, at most 1024 are allowed", append([]string{"expect_text: '" + strings.Repeat("é", 513) + "'"}, httpValidFields...)...)
}
