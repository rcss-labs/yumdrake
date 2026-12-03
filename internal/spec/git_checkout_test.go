package spec

import (
	"strings"
	"testing"
)

const checkoutStep = `  - {name: co, use: git-checkout, group: site, repo: example-org/example-app, ref: "{version}", to: app}
`

func TestGitCheckoutStepParses(t *testing.T) {
	job, problems := ParseJob("jobs/frontend.yaml", []byte(jobYAML(siteGroup, checkoutStep)))
	if len(problems) > 0 {
		t.Fatalf("parse: %v", problems)
	}
	co, ok := job.Step("co")
	if !ok || co.Use != "git-checkout" || co.Repo != "example-org/example-app" || co.Ref != "{version}" || co.To != "app" {
		t.Fatalf("step = %+v", co)
	}
	if !co.UsesWorkspace() || !ActionUsesWorkspace("git-checkout") {
		t.Error("git-checkout writes the workspace")
	}
	if got := co.WorkspaceWrites(); len(got) != 1 || got[0] != "app" {
		t.Errorf("writes = %v", got)
	}
	if len(co.WorkspaceReads()) != 0 {
		t.Errorf("reads = %v", co.WorkspaceReads())
	}
	if !co.NeedsVersion() {
		t.Error("a ref written as {version} needs a version")
	}
	if class, err := co.ChangeClass(); err != nil || class != ChangesNoAccount {
		t.Errorf("change class = %q, %v", class, err)
	}
}

func TestGitCheckoutParseRejections(t *testing.T) {
	cases := []struct{ name, steps, fragment string }{
		{"missing repo", "  - {name: co, use: git-checkout, group: site, ref: main, to: app}", `missing required field "repo"`},
		{"missing ref", "  - {name: co, use: git-checkout, group: site, repo: example-org/example-app, to: app}", `missing required field "ref"`},
		{"missing to", "  - {name: co, use: git-checkout, group: site, repo: example-org/example-app, ref: main}", `missing required field "to"`},
		{"repo without owner", "  - {name: co, use: git-checkout, group: site, repo: example-app, ref: main, to: app}", "owner/name"},
		{"repo with a third part", "  - {name: co, use: git-checkout, group: site, repo: a/b/c, ref: main, to: app}", "owner/name"},
		{"repo with a space", "  - {name: co, use: git-checkout, group: site, repo: \"a b/c\", ref: main, to: app}", "owner/name"},
		{"repo dot dot", "  - {name: co, use: git-checkout, group: site, repo: ../c, ref: main, to: app}", "owner/name"},
		{"placeholder in repo", "  - {name: co, use: git-checkout, group: site, repo: \"example-org/{service}\", ref: main, to: app}", "placeholders are not allowed"},
		{"placeholder in to", "  - {name: co, use: git-checkout, group: site, repo: example-org/example-app, ref: main, to: \"app/{env}\"}", "placeholder"},
		{"bad to", "  - {name: co, use: git-checkout, group: site, repo: example-org/example-app, ref: main, to: /abs}", "workspace path"},
		{"bad placeholder syntax in ref", "  - {name: co, use: git-checkout, group: site, repo: example-org/example-app, ref: \"{version\", to: app}", "unclosed"},
		{"repo on s3-publish", "  - {name: a, use: s3-publish, group: site, from: x, to: \"s3://bucket/s/\", repo: example-org/example-app}", "repo is only allowed on git-checkout"},
		{"ref on run-code", "  - {name: a, use: run-code, group: site, image: n:1, code: x, ref: main}", "ref is only allowed on git-checkout"},
		{"from on git-checkout", "  - {name: co, use: git-checkout, group: site, repo: example-org/example-app, ref: main, to: app, from: x}", "from is only allowed on s3-action and s3-publish"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			_, problems := ParseJob("jobs/frontend.yaml", []byte(jobYAML(siteGroup, tc.steps+"\n")))
			expectProblem(t, problems, tc.fragment)
		})
	}
}

func TestGitCheckoutValidation(t *testing.T) {
	inv := genericInventory(t, apiService, siteService)
	cases := []struct {
		name, steps, fragment string // fragment "" means valid
	}{
		{"unknown placeholder in ref", "  - {name: co, use: git-checkout, group: site, repo: example-org/example-app, ref: \"release/{nope}\", to: app}\n", "{nope}"},
		{"var placeholder in ref is fine", "  - {name: co, use: git-checkout, group: site, repo: example-org/example-app, ref: \"{bucket}\", to: app}\n", ""},
		{"build reads the checkout", checkoutStep + "  - {name: build, use: run-code, group: site, image: n:1, code: x, path: app, keep: [app/dist], needs: [co]}\n", ""},
		{"build without needs does not see the checkout", checkoutStep + "  - {name: build, use: run-code, group: site, image: n:1, code: x, path: app, keep: [dist]}\n", `reads "app"`},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			job, problems := ParseJob("jobs/frontend.yaml", []byte(jobYAML(siteGroup, tc.steps)))
			if len(problems) > 0 {
				t.Fatalf("parse: %v", problems)
			}
			problems = ValidateJob(job, inv)
			if tc.fragment == "" {
				if len(problems) > 0 {
					t.Fatalf("validate: %v", problems)
				}
				return
			}
			expectProblem(t, problems, tc.fragment)
		})
	}
}

func TestGitCheckoutRefIsCheckedOnceFilledIn(t *testing.T) {
	for _, ref := range []string{"", "a..b", "x\ty", "-leading", "has space", "../x"} {
		step := Step{Use: "git-checkout", Repo: "example-org/example-app", Ref: ref, To: "app"}
		if problems := step.CheckExpanded(); len(problems) == 0 {
			t.Errorf("ref %q was accepted", ref)
		}
	}
	for _, ref := range []string{"v1.2.3", "release/1.0", "dev", "feature/x_y-z"} {
		step := Step{Use: "git-checkout", Repo: "example-org/example-app", Ref: ref, To: "app"}
		if problems := step.CheckExpanded(); len(problems) > 0 {
			t.Errorf("ref %q: %v", ref, problems)
		}
	}
}

func TestGitCheckoutIsAKnownActionOfTheSchemaFields(t *testing.T) {
	found := map[string]bool{}
	for _, path := range KnownFields("Job") {
		found[path] = true
	}
	for _, want := range []string{"steps[].repo", "steps[].ref"} {
		if !found[want] {
			t.Errorf("%s is not a known field", want)
		}
	}
}

func githubVersionsService(versions string) string {
	return "apiVersion: yumdrake/v1\nkind: Service\nname: site\nversions:\n" + versions + "\nenvironments:\n  dev-1:\n    vars: {a: b}\n"
}

func TestVersionsFromGitHub(t *testing.T) {
	service, problems := ParseService("services/site.yaml", []byte(githubVersionsService("  from: github://example-org/example-app\n  pattern: '^(dev|release/.+)$'\n  limit: 20")))
	if len(problems) > 0 {
		t.Fatalf("parse: %v", problems)
	}
	if service.Versions.From != "github://example-org/example-app" || service.Versions.Pattern != "^(dev|release/.+)$" || service.Versions.Limit != 20 || service.Versions.Sort != "semver" {
		t.Errorf("versions = %+v", service.Versions)
	}
	if repo, ok := service.Versions.GitHubRepo(); !ok || repo != "example-org/example-app" {
		t.Errorf("GitHubRepo = %q, %v", repo, ok)
	}
	if _, ok := (VersionRule{From: "s3://b/{version}/"}).GitHubRepo(); ok {
		t.Error("an s3 location is not a repository")
	}
}

func TestVersionsFromGitHubRejections(t *testing.T) {
	cases := []struct{ name, versions, fragment string }{
		{"sort pushed", "  from: github://example-org/example-app\n  sort: pushed", "pushed cannot be used with versions.from"},
		{"account", "  from: github://example-org/example-app\n  account: \"111111111111\"", "versions.account cannot be used with a github:// versions.from"},
		{"no repo name", "  from: github://example-org", "github://<owner>/<repo>"},
		{"path after repo", "  from: github://example-org/example-app/branches", "github://<owner>/<repo>"},
		{"placeholder", "  from: \"github://example-org/{service}\"", "github://<owner>/<repo>"},
		{"other scheme", "  from: gcs://example-org/example-app", "s3://"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			_, problems := ParseService("services/site.yaml", []byte(githubVersionsService(tc.versions)))
			if len(problems) == 0 || !strings.Contains(problems.Error(), tc.fragment) {
				t.Fatalf("want %q, got %v", tc.fragment, problems)
			}
		})
	}
}
