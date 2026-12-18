package spec

import (
	"fmt"
	"reflect"
	"regexp"
	"strings"
	"testing"
)

const genericAccounts = `apiVersion: yumdrake/v1
kind: Accounts
accounts:
  - aws_account: "111111111111"
    environments:
      - name: dev-1
        label: dev
  - aws_account: "222222222222"
    environments:
      - name: prod-1
        label: prod
`

const apiService = `apiVersion: yumdrake/v1
kind: Service
name: api
environments:
  dev-1:
    ecs_service: arn:aws:ecs:eu-central-1:111111111111:service/cluster/api
    ecr_repository: 111111111111.dkr.ecr.eu-central-1.amazonaws.com/api
`

const siteService = `apiVersion: yumdrake/v1
kind: Service
name: site
versions:
  from: s3://build-bucket/{version}/{service}.zip
  account: "111111111111"
environments:
  dev-1:
    vars:
      bucket: site-dev
      dist_id: E1DEV
    tomls:
      - name: app.toml
        source_toml_path: s3://cfg/dev/app.toml
        destination_toml_path: s3://site-dev/app.toml
        source_account: "222222222222"
  prod-1:
    vars:
      bucket: site-prod
      dist_id: E1PROD
`

// genericInventory builds the inventory of the two accounts, the ECS service
// "api" and the non-ECS service "site".
// serviceNameLine finds the name of a service in its YAML, for a service the
// helper below has no fixed file name for.
var serviceNameLine = regexp.MustCompile(`(?m)^name: (\S+)$`)

func genericInventory(t *testing.T, services ...string) Inventory {
	t.Helper()
	envs, problems := ParseAccounts("accounts.yaml", []byte(genericAccounts))
	if len(problems) > 0 {
		t.Fatalf("accounts: %v", problems)
	}
	var parsed []Service
	for i, text := range services {
		name := []string{"api", "site", "extra"}[min(i, 2)]
		if match := serviceNameLine.FindStringSubmatch(text); match != nil && i >= 2 {
			name = match[1]
		}
		service, problems := ParseService("services/"+name+".yaml", []byte(text))
		if len(problems) > 0 {
			t.Fatalf("service %d: %v", i, problems)
		}
		parsed = append(parsed, service)
	}
	inv, problems := BuildInventory("accounts.yaml", envs, parsed)
	if len(problems) > 0 {
		t.Fatalf("inventory: %v", problems)
	}
	return inv
}

func jobYAML(groups, steps string) string {
	return `apiVersion: yumdrake/v1
kind: Job
job: frontend
title: Frontend
folder: Web
environment:
  labels: [dev, prod]
groups:
` + groups + `
steps:
` + steps
}

const siteGroup = `  site:
    services: [site]
`

func problemsText(p Problems) string { return p.Error() }

func expectProblem(t *testing.T, problems Problems, fragment string) {
	t.Helper()
	if !strings.Contains(problemsText(problems), fragment) {
		t.Fatalf("want a problem containing %q, got:\n%s", fragment, problemsText(problems))
	}
}

func TestServiceWithoutECSFieldsVarsAndVersionsFromIsValid(t *testing.T) {
	inv := genericInventory(t, apiService, siteService)
	site := inv.Services["site"]
	if site.Versions.From != "s3://build-bucket/{version}/{service}.zip" || site.Versions.Account != "111111111111" {
		t.Errorf("versions = %+v", site.Versions)
	}
	dev := site.Environments["dev-1"]
	if dev.ECSService != "" || dev.ECRRepository != "" || dev.HasECS() {
		t.Errorf("dev block has ECS fields: %+v", dev)
	}
	if dev.Vars["bucket"] != "site-dev" || dev.Vars["dist_id"] != "E1DEV" {
		t.Errorf("vars = %v", dev.Vars)
	}
	if dev.Tomls[0].SourceAccount != "222222222222" {
		t.Errorf("toml source account = %q", dev.Tomls[0].SourceAccount)
	}
	if !inv.Services["api"].Environments["dev-1"].HasECS() {
		t.Error("the api block has ECS fields")
	}
}

func TestServiceRejections(t *testing.T) {
	env := func(body string) string {
		return "apiVersion: yumdrake/v1\nkind: Service\nname: site\nenvironments:\n  dev-1:\n" + body
	}
	withVersions := func(versions string) string {
		return "apiVersion: yumdrake/v1\nkind: Service\nname: site\nversions:\n" + versions + "\nenvironments:\n  dev-1:\n    vars: {a: b}\n"
	}
	cases := []struct{ name, text, fragment string }{
		{"ecs without ecr", env("    ecs_service: arn:aws:ecs:eu-central-1:111111111111:service/c/s\n"), `missing required field "ecr_repository"`},
		{"ecr without ecs", env("    ecr_repository: 111111111111.dkr.ecr.eu-central-1.amazonaws.com/api\n"), `missing required field "ecs_service"`},
		{"var name upper case", env("    vars:\n      Bucket: x\n"), `var name "Bucket"`},
		{"var name starts with digit", env("    vars:\n      1a: x\n"), `var name "1a"`},
		{"var name too long", env("    vars:\n      " + strings.Repeat("a", 33) + ": x\n"), "var name"},
		{"var collides with built-in", env("    vars:\n      env: x\n"), `var name "env" is a built-in placeholder`},
		{"var value too long", env("    vars:\n      a: " + strings.Repeat("x", 257) + "\n"), "at most 256"},
		{"var value with control character", env("    vars:\n      a: \"x\\ty\"\n"), "control character"},
		{"var value not a string", env("    vars:\n      a: [1]\n"), "must be a string"},
		{"from without version", withVersions("  from: s3://b/builds/{service}.zip"), "exactly once"},
		{"from with version twice", withVersions("  from: s3://b/{version}/{version}.zip"), "exactly once"},
		{"version not a whole segment", withVersions("  from: s3://b/v{version}/x.zip"), "whole path segment"},
		{"version in the bucket", withVersions("  from: s3://b-{version}/x.zip"), "bucket"},
		{"from is not s3", withVersions("  from: https://b/{version}/x.zip"), "s3://"},
		{"from with unknown placeholder", withVersions("  from: s3://b/{version}/{env}.zip"), "{env}"},
		{"pushed sort with from", withVersions("  from: s3://b/{version}/x.zip\n  sort: pushed"), "sort: pushed"},
		{"versions account without from", withVersions("  account: \"111111111111\""), "versions.account needs versions.from"},
		{"versions account unquoted", withVersions("  from: s3://b/{version}/x.zip\n  account: 111111111111"), "quoted"},
		{"versions account bad", withVersions("  from: s3://b/{version}/x.zip\n  account: \"12\""), "12 digits"},
		{"source account bad", env("    tomls:\n      - name: a\n        source_toml_path: s3://b/a\n        destination_toml_path: s3://c/a\n        source_account: \"1\"\n"), "12 digits"},
		{"source account unquoted", env("    tomls:\n      - name: a\n        source_toml_path: s3://b/a\n        destination_toml_path: s3://c/a\n        source_account: 111111111111\n"), "quoted"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			_, problems := ParseService("services/site.yaml", []byte(tc.text))
			expectProblem(t, problems, tc.fragment)
		})
	}
}

func TestInventoryRejectsUnknownAccounts(t *testing.T) {
	envs, _ := ParseAccounts("accounts.yaml", []byte(genericAccounts))
	cases := []struct{ name, replace, with, fragment string }{
		{"versions account", `account: "111111111111"`, `account: "999999999999"`, "versions.account"},
		{"toml source account", `source_account: "222222222222"`, `source_account: "999999999999"`, "source_account"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			service, problems := ParseService("services/site.yaml", []byte(strings.Replace(siteService, tc.replace, tc.with, 1)))
			if len(problems) > 0 {
				t.Fatal(problems)
			}
			_, problems = BuildInventory("accounts.yaml", envs, []Service{service})
			expectProblem(t, problems, tc.fragment)
			expectProblem(t, problems, "is not an account in")
		})
	}
}

func TestGroupNeedsVersionWhenAStepUsesTheVersionPlaceholder(t *testing.T) {
	steps := `  - name: pull
    use: s3-action
    do: get
    group: site
    from: s3://build-bucket/{version}/site.zip
    to: build/site.zip
  - name: check
    use: verify
    group: site
    url: https://example.com/
`
	job, problems := ParseJob("jobs/frontend.yaml", []byte(jobYAML(siteGroup, steps)))
	if len(problems) > 0 {
		t.Fatal(problems)
	}
	if !job.GroupNeedsVersion("site") {
		t.Error("a step with {version} makes its group need a version")
	}
	steps = strings.Replace(steps, "{version}", "1.0.0", 1)
	job, problems = ParseJob("jobs/frontend.yaml", []byte(jobYAML(siteGroup, steps)))
	if len(problems) > 0 {
		t.Fatal(problems)
	}
	if job.GroupNeedsVersion("site") {
		t.Error("without {version} the group is version-less")
	}
}

const fullFrontendSteps = `  - name: pull
    use: s3-action
    do: get
    group: site
    from: s3://build-bucket/{version}/{service}.zip
    from_account: "111111111111"
    to: incoming
    timeout: 5m
  - name: build
    use: run-code
    group: site
    image: node:20.11-alpine
    code: |
      npm ci
      npm run build
    path: incoming
    keep: [incoming/dist]
    env:
      API_URL: https://api.{env}.example.com
    cpu: 2048
    memory: 4096
    retries_on_interruption: 1
    cache: true
    timeout: 30m
    needs: [pull]
  - name: publish
    use: s3-publish
    group: site
    from: incoming/dist
    to: s3://{bucket}/site/
    to_account: "{account}"
    delete: true
    last: ["*.html"]
    cache_control:
      - match: "assets/*"
        value: "max-age=31536000"
    allow_shrink: false
    replace_all: true
    needs: [build]
  - name: invalidate
    use: cf-invalidation
    group: site
    distribution: arn:aws:cloudfront::{account}:distribution/{dist_id}
    paths: ["/*"]
    needs: [publish]
  - name: check
    use: verify
    group: site
    url: https://{bucket}.example.com/
    expect_status: 200
    expect_text: Welcome
    needs: [invalidate]
  - name: clean
    use: s3-action
    do: delete
    group: site
    target: s3://{bucket}/old/
    account: "{account}"
    max_objects: 50
    needs: [check]
  - name: save
    use: s3-action
    do: put
    group: site
    from: incoming/dist
    to: s3://{bucket}/backup/
    to_account: "{account}"
    needs: [clean]
`

func TestFullFrontendJobIsValid(t *testing.T) {
	inv := genericInventory(t, apiService, siteService)
	job, problems := ParseJob("jobs/frontend.yaml", []byte(jobYAML(siteGroup, fullFrontendSteps)))
	if len(problems) > 0 {
		t.Fatalf("parse: %v", problems)
	}
	if problems := ValidateJob(job, inv); len(problems) > 0 {
		t.Fatalf("validate: %v", problems)
	}
	build, _ := job.Step("build")
	if build.Image != "node:20.11-alpine" || build.Path != "incoming" || len(build.Keep) != 1 || build.Env["API_URL"] == "" ||
		build.CPU != 2048 || build.Memory != 4096 || build.Cache == nil || !*build.Cache || build.RetriesOnInterruption == nil || *build.RetriesOnInterruption != 1 {
		t.Errorf("run-code fields = %+v", build)
	}
	publish, _ := job.Step("publish")
	if publish.Delete == nil || !*publish.Delete || len(publish.Last) != 1 || publish.CacheControl[0].Match != "assets/*" || publish.ToAccount != "{account}" || publish.ReplaceAll == nil || !*publish.ReplaceAll {
		t.Errorf("s3-publish fields = %+v", publish)
	}
	check, _ := job.Step("check")
	if check.URL == "" || check.ExpectStatus != 200 || check.ExpectText != "Welcome" {
		t.Errorf("verify fields = %+v", check)
	}
	if clean, _ := job.Step("clean"); clean.MaxObjects != 50 || clean.Target != "s3://{bucket}/old/" {
		t.Errorf("delete fields = %+v", clean)
	}
}

func TestStepParseRejections(t *testing.T) {
	cases := []struct{ name, steps, fragment string }{
		{"s3-action without do", "  - {name: a, use: s3-action, group: site}", `missing required field "do"`},
		{"do invalid", "  - {name: a, use: s3-action, group: site, do: sync}", `must be one of get, put, delete`},
		{"do on run-code", "  - {name: a, use: run-code, group: site, image: n:1, code: x, do: get}", "do is only allowed on s3-action"},
		{"get without from", "  - {name: a, use: s3-action, group: site, do: get, to: x}", `missing required field "from"`},
		{"get with target", "  - {name: a, use: s3-action, group: site, do: get, from: \"s3://b/k\", to: x, target: \"s3://b/k\"}", "target is only allowed with do: delete"},
		{"get from not s3", "  - {name: a, use: s3-action, group: site, do: get, from: https://b/k, to: x}", "s3://"},
		{"get with to_account", "  - {name: a, use: s3-action, group: site, do: get, from: \"s3://b/k\", to: x, to_account: \"111111111111\"}", "to_account is only allowed with do: put"},
		{"put with from_account", "  - {name: a, use: s3-action, group: site, do: put, from: x, to: \"s3://bb/k\", from_account: \"111111111111\"}", "from_account is only allowed with do: get"},
		{"delete with empty key", "  - {name: a, use: s3-action, group: site, do: delete, target: \"s3://bucket/\"}", "key"},
		{"delete with only placeholder key", "  - {name: a, use: s3-action, group: site, do: delete, target: \"s3://bucket/{bucket}\"}", "only placeholders"},
		{"delete with max_objects zero", "  - {name: a, use: s3-action, group: site, do: delete, target: \"s3://bucket/x/\", max_objects: 0}", "max_objects"},
		{"max_objects on get", "  - {name: a, use: s3-action, group: site, do: get, from: \"s3://b/k\", to: x, max_objects: 3}", "max_objects is only allowed with do: delete"},
		{"unknown placeholder syntax", "  - {name: a, use: s3-action, group: site, do: delete, target: \"s3://bucket/{x\"}", "unclosed"},
		{"placeholder in workspace path", "  - {name: a, use: s3-action, group: site, do: get, from: \"s3://b/k\", to: \"x/{env}\"}", "placeholder"},
		{"unquoted account", "  - {name: a, use: s3-action, group: site, do: delete, target: \"s3://bucket/x/\", account: 111111111111}", "quoted"},
		{"bad literal account", "  - {name: a, use: s3-action, group: site, do: delete, target: \"s3://bucket/x/\", account: \"12\"}", "12 digits"},
		{"workspace path absolute", "  - {name: a, use: s3-action, group: site, do: get, from: \"s3://b/k\", to: /abs}", "workspace path"},
		{"workspace path dotdot", "  - {name: a, use: s3-action, group: site, do: get, from: \"s3://b/k\", to: a/../b}", "workspace path"},
		{"workspace path empty segment", "  - {name: a, use: s3-action, group: site, do: get, from: \"s3://b/k\", to: a//b}", "workspace path"},
		{"workspace path backslash", "  - {name: a, use: s3-action, group: site, do: get, from: \"s3://b/k\", to: 'a\\b'}", "workspace path"},
		{"workspace path dot segment", "  - {name: a, use: s3-action, group: site, do: get, from: \"s3://b/k\", to: ./a}", "workspace path"},
		{"workspace path too long", "  - {name: a, use: s3-action, group: site, do: get, from: \"s3://b/k\", to: " + strings.Repeat("a", 513) + "}", "512"},
		{"run-code without image", "  - {name: a, use: run-code, group: site, code: x}", `missing required field "image"`},
		{"run-code without code", "  - {name: a, use: run-code, group: site, image: n:1}", `missing required field "code"`},
		{"image latest", "  - {name: a, use: run-code, group: site, image: node:latest, code: x}", "latest"},
		{"image without tag", "  - {name: a, use: run-code, group: site, image: node, code: x}", "tag"},
		{"image with registry port but no tag", "  - {name: a, use: run-code, group: site, image: \"host:5000/node\", code: x}", "tag"},
		{"image by digest is fine but latest with no digest is not", "  - {name: a, use: run-code, group: site, image: \"repo/node:latest\", code: x}", "latest"},
		{"image with placeholder", "  - {name: a, use: run-code, group: site, image: \"node:{env}\", code: x}", "image"},
		{"code too large", "  - {name: a, use: run-code, group: site, image: n:1, code: " + strings.Repeat("x", 16*1024+1) + "}", "16384"},
		{"env name lower case", "  - {name: a, use: run-code, group: site, image: n:1, code: x, env: {api_url: x}}", "env name"},
		{"env name YD_", "  - {name: a, use: run-code, group: site, image: n:1, code: x, env: {YD_X: x}}", "YD_"},
		{"env name AWS_", "  - {name: a, use: run-code, group: site, image: n:1, code: x, env: {AWS_X: x}}", "AWS_"},
		{"secret env name lower case", "  - {name: a, use: run-code, group: site, image: n:1, code: x, secrets: {npm_token: npm_token}}", "secrets name"},
		{"secret env name YD_", "  - {name: a, use: run-code, group: site, image: n:1, code: x, secrets: {YD_X: npm_token}}", "YD_"},
		{"secret env name AWS_", "  - {name: a, use: run-code, group: site, image: n:1, code: x, secrets: {AWS_X: npm_token}}", "AWS_"},
		{"secret name invalid", "  - {name: a, use: run-code, group: site, image: n:1, code: x, secrets: {T: NPM-Token}}", "secret name"},
		{"secret name is a placeholder", "  - {name: a, use: run-code, group: site, image: n:1, code: x, secrets: {T: \"{env}\"}}", "secret name"},
		{"secret collides with env", "  - {name: a, use: run-code, group: site, image: n:1, code: x, env: {T: x}, secrets: {T: npm_token}}", "both env and secrets"},
		{"secrets too many", "  - {name: a, use: run-code, group: site, image: n:1, code: x, secrets: {" + manySecrets(33) + "}}", "at most 32"},
		{"secrets on verify", "  - {name: a, use: verify, group: site, url: \"https://x\", secrets: {T: npm_token}}", "secrets is only allowed on run-code"},
		{"cpu not a fargate size", "  - {name: a, use: run-code, group: site, image: n:1, code: x, cpu: 300}", "cpu"},
		{"memory not valid for cpu", "  - {name: a, use: run-code, group: site, image: n:1, code: x, cpu: 256, memory: 8192}", "memory"},
		{"memory without cpu uses the default cpu", "  - {name: a, use: run-code, group: site, image: n:1, code: x, memory: 1024}", "memory"},
		{"retries too many", "  - {name: a, use: run-code, group: site, image: n:1, code: x, retries_on_interruption: 6}", "retries_on_interruption"},
		{"keep absolute", "  - {name: a, use: run-code, group: site, image: n:1, code: x, keep: [/dist]}", "workspace path"},
		{"keep under .yumdrake", "  - {name: a, use: run-code, group: site, image: n:1, code: x, keep: [.yumdrake/x]}", `workspace path ".yumdrake/x" is reserved: paths under .yumdrake/ are Yumdrake's own`},
		{"keep is .yumdrake", "  - {name: a, use: run-code, group: site, image: n:1, code: x, keep: [.yumdrake]}", `workspace path ".yumdrake" is reserved`},
		{"to under .yumdrake", "  - {name: a, use: s3-action, group: site, do: get, from: \"s3://b/k\", to: .yumdrake/terragrunt/x}", "is reserved"},
		{"keep empty list", "  - {name: a, use: run-code, group: site, image: n:1, code: x, keep: []}", "keep"},
		{"run-code path dotdot", "  - {name: a, use: run-code, group: site, image: n:1, code: x, path: ../x}", "workspace path"},
		{"image on verify", "  - {name: a, use: verify, group: site, url: \"https://x\", image: n:1}", "image is only allowed on run-code"},
		{"publish without to", "  - {name: a, use: s3-publish, group: site, from: x}", `missing required field "to"`},
		{"publish to without slash", "  - {name: a, use: s3-publish, group: site, from: x, to: \"s3://b/site\"}", "must end with /"},
		{"publish to the bucket root", "  - {name: a, use: s3-publish, group: site, from: x, to: \"s3://b-site/\"}", "not the whole bucket"},
		{"publish to a placeholder-only prefix", "  - {name: a, use: s3-publish, group: site, from: x, to: \"s3://b-site/{env}/\"}", "only placeholders"},
		{"publish last empty pattern", "  - {name: a, use: s3-publish, group: site, from: x, to: \"s3://bucket/s/\", last: [\"\"]}", "last"},
		{"publish last bad glob", "  - {name: a, use: s3-publish, group: site, from: x, to: \"s3://bucket/s/\", last: [\"[\"]}", "glob"},
		{"publish cache_control without value", "  - {name: a, use: s3-publish, group: site, from: x, to: \"s3://bucket/s/\", cache_control: [{match: \"*\"}]}", `missing required field "value"`},
		{"publish delete not bool", "  - {name: a, use: s3-publish, group: site, from: x, to: \"s3://bucket/s/\", delete: maybe}", "boolean"},
		{"publish replace_all not bool", "  - {name: a, use: s3-publish, group: site, from: x, to: \"s3://bucket/s/\", replace_all: maybe}", "boolean"},
		{"replace_all on run-code", "  - {name: a, use: run-code, group: site, image: n:1, code: x, replace_all: true}", "replace_all is only allowed on s3-publish"},
		{"delete on run-code", "  - {name: a, use: run-code, group: site, image: n:1, code: x, delete: true}", "delete is only allowed on s3-publish"},
		{"distribution missing", "  - {name: a, use: cf-invalidation, group: site}", `missing required field "distribution"`},
		{"distribution not an arn", "  - {name: a, use: cf-invalidation, group: site, distribution: E123}", "distribution"},
		{"paths not starting with slash", "  - {name: a, use: cf-invalidation, group: site, distribution: \"arn:aws:cloudfront::111111111111:distribution/E1\", paths: [index.html]}", "start with /"},
		{"paths on verify", "  - {name: a, use: verify, group: site, url: \"https://x\", paths: [\"/\"]}", "paths is only allowed on cf-invalidation"},
		{"url not http", "  - {name: a, use: verify, group: site, url: \"ftp://x\"}", "http"},
		{"expect_status out of range", "  - {name: a, use: verify, group: site, url: \"https://x\", expect_status: 99}", "expect_status"},
		{"expect_status without url", "  - {name: a, use: verify, group: site, expect_status: 200}", "expect_status needs url"},
		{"expect_text without url", "  - {name: a, use: verify, group: site, expect_text: ok}", "expect_text needs url"},
		{"url on ecs-restart", "  - {name: a, use: ecs-restart, group: site, url: \"https://x\"}", "url is only allowed on verify"},
		{"expect_text empty", "  - {name: a, use: verify, group: site, url: \"https://x\", expect_text: \"\"}", "expect_text"},
		{"run-code timeout over 6h", "  - {name: a, use: run-code, group: site, image: n:1, code: x, timeout: 6h1m}", "more than 6h on a run-code step"},
		{"timeout on copy-config still refused", "  - {name: a, use: copy-config, group: site, timeout: 1m}", "timeout is not allowed on copy-config"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			_, problems := ParseJob("jobs/frontend.yaml", []byte(jobYAML(siteGroup, tc.steps+"\n")))
			expectProblem(t, problems, tc.fragment)
		})
	}
	t.Run("run-code timeout of 6h is the last one allowed", func(t *testing.T) {
		_, problems := ParseJob("jobs/frontend.yaml", []byte(jobYAML(siteGroup, "  - {name: a, use: run-code, group: site, image: n:1, code: x, timeout: 6h}\n")))
		if len(problems) != 0 {
			t.Fatalf("problems: %v", problems)
		}
	})
}

func TestValidateJobFrontendRejections(t *testing.T) {
	inv := genericInventory(t, apiService, siteService)
	apiGroup := "  api:\n    services: [api]\n"
	cases := []struct {
		name, groups, steps, fragment string
	}{
		{"ECS action on a service without ECS fields", siteGroup, "  - {name: r, use: ecs-restart, group: site}\n", `service "site" has no ecs_service in environment "dev-1"`},
		{"ecs-deploy on a non-ECS service", siteGroup, "  - {name: r, use: ecs-deploy, group: site}\n", "has no ecs_service"},
		{"ecs-shutdown on a non-ECS service", siteGroup, "  - {name: r, use: ecs-shutdown, group: site}\n", "has no ecs_service"},
		{"verify with neither ECS nor url", siteGroup, "  - {name: v, use: verify, group: site}\n", "needs an ECS service or a url"},
		{"unknown placeholder", siteGroup, "  - {name: v, use: verify, group: site, url: \"https://{nope}.example.com\"}\n", `{nope}`},
		{"placeholder naming a var another service has", "  site:\n    services: [site, api]\n", "  - {name: v, use: verify, group: site, url: \"https://{bucket}.example.com\"}\n", `service "api"`},
		{"literal account not in accounts", siteGroup, "  - {name: d, use: s3-action, do: delete, group: site, target: \"s3://b-x/y/\", account: \"999999999999\"}\n", "999999999999"},
		{"placeholder account resolving to junk", siteGroup, "  - {name: d, use: s3-action, do: delete, group: site, target: \"s3://b-x/y/\", account: \"{bucket}\"}\n", "12 digits"},
		{"distribution account not in accounts", siteGroup, "  - {name: c, use: cf-invalidation, group: site, distribution: \"arn:aws:cloudfront::999999999999:distribution/E1\"}\n", "999999999999"},
		{"reads a path nothing wrote", siteGroup, "  - {name: p, use: s3-publish, group: site, from: dist, to: \"s3://{bucket}/site/\"}\n", `reads "dist"`},
		{"reads a path only an unrelated step wrote", siteGroup, "  - {name: w, use: s3-action, do: get, group: site, from: \"s3://b-x/k\", to: dist}\n  - {name: p, use: s3-publish, group: site, from: dist, to: \"s3://{bucket}/site/\"}\n", `reads "dist"`},
		{"writer in another group does not count", siteGroup + apiGroup, "  - {name: w, use: s3-action, do: get, group: api, from: \"s3://b-x/k\", to: dist}\n  - {name: p, use: s3-publish, group: site, from: dist, to: \"s3://{bucket}/site/\", needs: [w]}\n", `reads "dist"`},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			job, problems := ParseJob("jobs/frontend.yaml", []byte(jobYAML(tc.groups, tc.steps)))
			if len(problems) > 0 {
				t.Fatalf("parse: %v", problems)
			}
			problems = ValidateJob(job, inv)
			if len(problems) == 0 {
				t.Fatalf("want a problem containing %q, got none", tc.fragment)
			}
			expectProblem(t, problems, tc.fragment)
		})
	}
}

func TestWorkspaceReadIsSatisfiedByATransitiveWriter(t *testing.T) {
	inv := genericInventory(t, apiService, siteService)
	steps := `  - {name: w, use: s3-action, do: get, group: site, from: "s3://b-x/k/", to: incoming}
  - {name: mid, use: verify, group: site, url: "https://x.example.com", needs: [w]}
  - {name: p, use: s3-publish, group: site, from: incoming, to: "s3://{bucket}/site/", needs: [mid]}
`
	job, problems := ParseJob("jobs/frontend.yaml", []byte(jobYAML(siteGroup, steps)))
	if len(problems) > 0 {
		t.Fatal(problems)
	}
	if problems := ValidateJob(job, inv); len(problems) > 0 {
		t.Fatalf("the path an earlier step wrote is available to a later one: %v", problems)
	}
}

func TestWorkspaceReadNeedsTheExactPathThatWasWritten(t *testing.T) {
	inv := genericInventory(t, apiService, siteService)
	for name, read := range map[string]string{"a path inside a written folder": "incoming/dist", "a folder above a written path": "incoming"} {
		written := "incoming"
		if read == "incoming" {
			written = "incoming/dist"
		}
		steps := "  - {name: w, use: s3-action, do: get, group: site, from: \"s3://b-x/k/\", to: " + written + "}\n" +
			"  - {name: p, use: s3-publish, group: site, from: " + read + ", to: \"s3://{bucket}/site/\", needs: [w]}\n"
		job, problems := ParseJob("jobs/frontend.yaml", []byte(jobYAML(siteGroup, steps)))
		if len(problems) > 0 {
			t.Fatal(problems)
		}
		t.Run(name, func(t *testing.T) {
			expectProblem(t, ValidateJob(job, inv), `reads "`+read+`" from the workspace, but no step it needs writes that path`)
		})
	}
	if WorkspaceCovers("a", "a/b") || WorkspaceCovers("a/b", "a") || !WorkspaceCovers("a/b", "a/b") {
		t.Error("WorkspaceCovers must accept the exact path only")
	}
}

// TestTheNewerActionsHaveTheirOwnRules holds the per-action properties of the
// actions added after the first set: where the action is listed, whether it
// needs a version or the ECS fields, and how it is classified.
func TestTheNewerActionsHaveTheirOwnRules(t *testing.T) {
	plain := func(use string) func(*testing.T) Step {
		return func(*testing.T) Step { return Step{Use: use} }
	}
	cases := []struct {
		name         string
		use          string
		step         func(*testing.T) Step
		internal     bool // listed in InternalActions and not in Actions
		needsECS     bool
		class        ChangeClass // empty means the class is not asserted
		refusesRetry bool
		extra        func(*testing.T, Step)
	}{
		{name: "cf-origin", use: "cf-origin", step: func(*testing.T) Step {
			return Step{Use: "cf-origin", Distribution: originDistribution}
		}},
		{name: "restore-cf-origin is internal", use: "restore-cf-origin", step: plain("restore-cf-origin"), internal: true},
		{name: "ecs-scale", use: "ecs-scale", step: plain("ecs-scale"), needsECS: true, class: ChangesOwnAccountOnly},
		{name: "ecs-run-task", use: "ecs-run-task", step: plain("ecs-run-task"), needsECS: true, class: ChangesOwnAccountOnly},
		{name: "events-rule", use: "events-rule", step: plain("events-rule"), class: ChangesOwnAccountOnly},
		{name: "http-request", use: ActionHTTPRequest, step: func(t *testing.T) Step {
			return requireHTTPValid(t, httpValidFields...)
		}, extra: func(t *testing.T, step Step) {
			if step.SelectorKind() != "" || !step.AppliesTo(ServiceEnv{}) || len(step.AccountFields()) != 0 {
				t.Errorf("selector %q, applies %v, accounts %v", step.SelectorKind(), step.AppliesTo(ServiceEnv{}), step.AccountFields())
			}
		}},
		{name: "log-check", use: "log-check", step: plain("log-check"), class: ChangesNoAccount, refusesRetry: true, extra: func(t *testing.T, step Step) {
			if step.DeploysImage() {
				t.Error("log-check deploys no image")
			}
		}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if tc.internal {
				if !contains(InternalActions, tc.use) || contains(Actions, tc.use) {
					t.Errorf("%s is an internal action", tc.use)
				}
			} else if !contains(Actions, tc.use) || contains(InternalActions, tc.use) {
				t.Errorf("%s is a job action", tc.use)
			}
			step := tc.step(t)
			if ActionNeedsVersion(tc.use) || step.NeedsVersion() {
				t.Errorf("%s does not need a version by itself", tc.use)
			}
			if tc.internal {
				return
			}
			if ActionNeedsECS(tc.use) != tc.needsECS || step.NeedsECS() != tc.needsECS {
				t.Errorf("%s needs ECS fields = %v, want %v", tc.use, step.NeedsECS(), tc.needsECS)
			}
			if tc.class != "" {
				if class, err := step.ChangeClass(); err != nil || class != tc.class {
					t.Errorf("class = %q, %v, want %q", class, err, tc.class)
				}
			}
			if tc.refusesRetry && retryAllowed(step) == "" {
				t.Errorf("%s must refuse retry", tc.use)
			}
			if tc.extra != nil {
				tc.extra(t, step)
			}
		})
	}
}

func TestExistingActionsKeepTheirRules(t *testing.T) {
	cases := []struct {
		use  string
		want bool
	}{
		{"copy-config", true}, {"ecs-deploy", true}, {"ecs-restart", false}, {"verify", false}, {"ecs-shutdown", false},
		{"ecs-resume", false}, {"s3-action", false}, {"run-code", false}, {"s3-publish", false}, {"cf-invalidation", false},
	}
	for _, tc := range cases {
		if got := ActionNeedsVersion(tc.use); got != tc.want {
			t.Errorf("ActionNeedsVersion(%q) = %v, want %v", tc.use, got, tc.want)
		}
	}
	for _, use := range []string{"ecs-deploy", "ecs-restart", "ecs-shutdown", "ecs-resume"} {
		if !ActionNeedsECS(use) {
			t.Errorf("%s needs ECS fields", use)
		}
	}
	for _, use := range []string{"copy-config", "verify", "s3-action", "run-code", "s3-publish", "cf-invalidation"} {
		if ActionNeedsECS(use) {
			t.Errorf("%s does not always need ECS fields", use)
		}
	}
}

// A run-code step works on a disk: files put inside its folder, and a folder
// written above it, are what it runs on, so they satisfy its read.
func TestRunCodeReadsWhatLiesInItsFolder(t *testing.T) {
	inv := genericInventory(t, apiService, siteService)
	run := func(written string) []Problem {
		steps := "  - {name: w, use: s3-action, do: get, group: site, from: \"s3://b-x/k/app.zip\", to: " + written + "}\n" +
			"  - {name: build, use: run-code, group: site, image: \"node:20.13.1\", path: src, code: \"true\", needs: [w]}\n"
		job, problems := ParseJob("jobs/frontend.yaml", []byte(jobYAML(siteGroup, steps)))
		if len(problems) > 0 {
			t.Fatal(problems)
		}
		return ValidateJob(job, inv)
	}
	for _, written := range []string{"src", "src/app.zip", "src/deep/app.zip"} {
		if problems := run(written); len(problems) > 0 {
			t.Errorf("a step that wrote %q feeds a run-code step in src: %v", written, problems)
		}
	}
	for _, written := range []string{"other/app.zip", "srcs/app.zip", "app.zip"} {
		expectProblem(t, run(written), `reads "src" from the workspace, but no step it needs writes that path`)
	}
	if !WorkspaceUnder("src/a", "src") || !WorkspaceUnder("src", "src/a") || !WorkspaceUnder("src", "src") || WorkspaceUnder("srcs/a", "src") || WorkspaceUnder("a", "src") {
		t.Error("WorkspaceUnder must accept the folder, what lies in it and what holds it, and nothing else")
	}
}

// Two writers of one path that nothing orders cannot be verified at run time
// (which one is meant is not known), and running again never helps: refuse the job.
func TestTwoUnorderedWritersOfAReadWorkspacePathAreRefused(t *testing.T) {
	inv := genericInventory(t, apiService, siteService)
	writers := "  - {name: w1, use: s3-action, do: get, group: site, from: \"s3://b-x/k1\", to: dist}\n" +
		"  - {name: w2, use: s3-action, do: get, group: site, from: \"s3://b-x/k2\", to: dist}\n"
	publish := func(needs string) string {
		return "  - {name: p, use: s3-publish, group: site, from: dist, to: \"s3://{bucket}/site/\", needs: " + needs + "}\n"
	}
	parse := func(steps string) Job {
		job, problems := ParseJob("jobs/frontend.yaml", []byte(jobYAML(siteGroup, steps)))
		if len(problems) > 0 {
			t.Fatal(problems)
		}
		return job
	}
	expectProblem(t, ValidateJob(parse(writers+publish("[w1, w2]")), inv),
		`step "p" reads "dist" from the workspace, but steps "w1" and "w2" both write it and neither waits for the other; make one need the other`)

	chained := "  - {name: w1, use: s3-action, do: get, group: site, from: \"s3://b-x/k1\", to: dist}\n" +
		"  - {name: w2, use: s3-action, do: get, group: site, from: \"s3://b-x/k2\", to: dist, needs: [w1]}\n"
	if problems := ValidateJob(parse(chained+publish("[w2]")), inv); len(problems) > 0 {
		t.Errorf("a chain (the later writer needs the earlier) is valid: %v", problems)
	}
}

func manySecrets(n int) string {
	var entries []string
	for i := 0; i < n; i++ {
		entries = append(entries, fmt.Sprintf("S%d: s%d", i, i))
	}
	return strings.Join(entries, ", ")
}

func TestRunCodeSecretsParseAsEnvNameToSecretName(t *testing.T) {
	steps := "  - {name: build, use: run-code, group: site, image: n:1, code: x, env: {A: b}, secrets: {NPM_TOKEN: npm_token, _X: db_password}}"
	job, problems := ParseJob("jobs/frontend.yaml", []byte(jobYAML(siteGroup, steps)))
	if len(problems) > 0 {
		t.Fatalf("parse: %v", problems)
	}
	build, _ := job.Step("build")
	want := map[string]string{"NPM_TOKEN": "npm_token", "_X": "db_password"}
	if !reflect.DeepEqual(build.Secrets, want) {
		t.Errorf("Secrets = %v, want %v", build.Secrets, want)
	}
	expanded, err := build.Expand(map[string]string{"env": "prod"})
	if err != nil || !reflect.DeepEqual(expanded.Secrets, want) {
		t.Errorf("Expand changed Secrets: %v, %v", expanded.Secrets, err)
	}
}
