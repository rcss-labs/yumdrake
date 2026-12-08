package spec

import (
	"errors"
	"fmt"
	"reflect"
	"strings"
	"testing"
)

const includeJobFile = "jobs/deploy.yaml"

const includeJobHeader = `apiVersion: yumdrake/v1
kind: Job
job: deploy-backend
title: Deploy backend
folder: Backend
environment:
  labels: [dev]
groups:
  backends:
    label: Backend
    services: [backend-api]
steps:
`

const deployAndVerifyFile = `apiVersion: yumdrake/v1
kind: Steps
params: [group, health_path]
steps:
  - name: deploy
    use: ecs-deploy
    group: "{param.group}"
  - name: verify
    use: verify
    group: "{param.group}"
    url: "https://{service}.{env}.example.com{param.health_path}"
    needs: [deploy]
`

const deployAndVerifyPath = "jobs/shared/deploy-and-verify.yaml"

const includeStepsHeader = "apiVersion: yumdrake/v1\nkind: Steps\n"

// includeRun parses a job made of the given steps text with steps files served
// from files (keys are repository paths), and records every path asked for.
func includeRun(t *testing.T, stepsText string, files map[string]string) (Job, Problems, []string) {
	t.Helper()
	var asked []string
	resolve := func(path string) ([]byte, error) {
		asked = append(asked, path)
		text, ok := files[path]
		if !ok {
			return nil, ErrIncludeNotFound
		}
		return []byte(text), nil
	}
	job, problems := ParseJobWith(includeJobFile, []byte(includeJobHeader+stepsText), resolve)
	return job, problems, asked
}

func stepNames(job Job) []string {
	var names []string
	for _, step := range job.Steps {
		names = append(names, step.Name)
	}
	return names
}

func needNames(step Step) []string {
	var names []string
	for _, need := range step.Needs {
		names = append(names, need.Step)
	}
	return names
}

func stepNamed(t *testing.T, job Job, name string) Step {
	t.Helper()
	step, ok := job.Step(name)
	if !ok {
		t.Fatalf("no step %q in %v", name, stepNames(job))
	}
	return step
}

func lineOf(text, fragment string) int {
	index := strings.Index(text, fragment)
	if index < 0 {
		return 0
	}
	return strings.Count(text[:index], "\n") + 1
}

func requireProblem(t *testing.T, problems Problems, line int, want string) {
	t.Helper()
	for _, problem := range problems {
		if strings.Contains(problem.Message, want) && (line == 0 || problem.Line == line) {
			return
		}
	}
	t.Fatalf("want a problem containing %q at line %d, got %v", want, line, problems)
}

const exampleJobSteps = `  - name: config
    use: copy-config
    group: backends
  - include: shared/deploy-and-verify.yaml
    as: backend
    with: { group: backends, health_path: /health }
    needs: [config]
  - name: announce
    use: copy-config
    group: backends
    needs: [backend]
`

func TestIncludeExpandsTheDesignExample(t *testing.T) {
	job, problems, asked := includeRun(t, exampleJobSteps, map[string]string{deployAndVerifyPath: deployAndVerifyFile})
	if len(problems) > 0 {
		t.Fatalf("problems: %v", problems)
	}
	if want := []string{"config", "backend-deploy", "backend-verify", "announce"}; !reflect.DeepEqual(stepNames(job), want) {
		t.Fatalf("steps = %v, want %v", stepNames(job), want)
	}
	deploy := stepNamed(t, job, "backend-deploy")
	if deploy.Group != "backends" || deploy.Use != "ecs-deploy" {
		t.Errorf("backend-deploy = %+v", deploy)
	}
	if got, want := needNames(deploy), []string{"config"}; !reflect.DeepEqual(got, want) {
		t.Errorf("backend-deploy needs %v, want %v (the include's needs)", got, want)
	}
	verify := stepNamed(t, job, "backend-verify")
	if verify.URL != "https://{service}.{env}.example.com/health" {
		t.Errorf("url = %q: params are filled in and ordinary placeholders stay", verify.URL)
	}
	if got, want := needNames(verify), []string{"backend-deploy"}; !reflect.DeepEqual(got, want) {
		t.Errorf("backend-verify needs %v, want %v (its own needs, renamed, without the include's)", got, want)
	}
	if got, want := needNames(stepNamed(t, job, "announce")), []string{"backend-verify"}; !reflect.DeepEqual(got, want) {
		t.Errorf("announce needs %v, want %v (the include's last step)", got, want)
	}
	if verify.Include == nil || *verify.Include != (StepInclude{File: "shared/deploy-and-verify.yaml", As: "backend", Step: "verify"}) {
		t.Errorf("Include = %+v", verify.Include)
	}
	if stepNamed(t, job, "config").Include != nil {
		t.Error("an ordinary step must not carry an include")
	}
	if want := []string{deployAndVerifyPath}; !reflect.DeepEqual(job.Includes, want) {
		t.Errorf("Includes = %v, want %v", job.Includes, want)
	}
	if want := []string{deployAndVerifyPath}; !reflect.DeepEqual(asked, want) {
		t.Errorf("resolver asked for %v, want %v", asked, want)
	}
	line := lineOf(includeJobHeader+exampleJobSteps, "- include:")
	if deploy.Line != line || verify.Line != line {
		t.Errorf("included steps are at lines %d and %d, want the include's line %d", deploy.Line, verify.Line, line)
	}
}

func TestIncludeRefusesPathsOutsideTheJobsFolderWithoutCallingTheResolver(t *testing.T) {
	for _, path := range []string{
		"../x.yaml", "/etc/x.yaml", "a/../../x.yaml", "a/../b.yaml", `a\b.yaml`, `..\x.yaml`,
		"https://example.com/x.yaml", "file:///etc/x.yaml", "x.yml", "x.txt", "x", "shared/",
		"a%2e.yaml", "a/%2e%2e/x.yaml", "a\u202eb.yaml", "a\u200bb.yaml",
		"deploy.yaml", "./deploy.yaml", "shared/../deploy.yaml", "a\x00b.yaml", strings.Repeat("a/", 300) + "x.yaml",
	} {
		t.Run(path, func(t *testing.T) {
			steps := fmt.Sprintf("  - include: %q\n    as: shared\n", path)
			_, problems, asked := includeRun(t, steps, map[string]string{})
			if len(problems) == 0 {
				t.Fatal("want a problem")
			}
			if len(asked) > 0 {
				t.Fatalf("the resolver was asked for %v", asked)
			}
			requireProblem(t, problems, lineOf(includeJobHeader+steps, "- include:"), `include "`)
			if strings.Contains(problems.Error(), "unknown field") {
				t.Fatalf("the include was not even recognised: %v", problems)
			}
		})
	}
}

func TestIncludePathIsRelativeToTheJobsFolder(t *testing.T) {
	steps := "  - include: ./shared//deploy-and-verify.yaml\n    as: backend\n    with: { group: backends, health_path: /h }\n"
	_, problems, asked := includeRun(t, steps, map[string]string{deployAndVerifyPath: deployAndVerifyFile})
	if len(problems) > 0 {
		t.Fatalf("problems: %v", problems)
	}
	if want := []string{deployAndVerifyPath}; !reflect.DeepEqual(asked, want) {
		t.Fatalf("resolver asked for %v, want the cleaned %v", asked, want)
	}
}

func TestIncludeProblemInAnIncludedStepIsReportedAtTheIncludeLine(t *testing.T) {
	steps := "  - include: shared/deploy-and-verify.yaml\n    as: backend\n    with: { group: Bad Group, health_path: /h }\n"
	_, problems, _ := includeRun(t, steps, map[string]string{deployAndVerifyPath: deployAndVerifyFile})
	line := lineOf(includeJobHeader+steps, "- include:")
	requireProblem(t, problems, line, `include "shared/deploy-and-verify.yaml", step "deploy": step group "Bad Group" is invalid`)
	requireProblem(t, problems, line, `include "shared/deploy-and-verify.yaml", step "verify": `)
	for _, problem := range problems {
		if problem.File != includeJobFile || problem.Line != line {
			t.Errorf("problem %+v is not at the job file's include line %d", problem, line)
		}
	}
}

func TestIncludeProblemFoundOnlyByValidationNamesTheFileAndStep(t *testing.T) {
	envs, services := validModel(t)
	inv, inventoryProblems := BuildInventory(testAccountsFile, envs, services)
	if len(inventoryProblems) > 0 {
		t.Fatalf("inventory: %v", inventoryProblems)
	}
	steps := "  - include: shared/deploy-and-verify.yaml\n    as: backend\n    with: { group: missing, health_path: /h }\n"
	job, problems, _ := includeRun(t, steps, map[string]string{deployAndVerifyPath: deployAndVerifyFile})
	if len(problems) > 0 {
		t.Fatalf("problems: %v", problems)
	}
	line := lineOf(includeJobHeader+steps, "- include:")
	requireProblem(t, ValidateJob(job, inv), line, `include "shared/deploy-and-verify.yaml", step "deploy": step "backend-deploy" uses group "missing"`)
}

func TestIncludeSteppingFileProblemsAreProblemsOfTheJob(t *testing.T) {
	steps := "  - include: shared/s.yaml\n    as: s\n"
	line := lineOf(includeJobHeader+steps, "- include:")
	cases := map[string]struct {
		files map[string]string
		want  string
	}{
		"missing":        {map[string]string{}, `include "shared/s.yaml": the file does not exist`},
		"not yaml":       {map[string]string{"jobs/shared/s.yaml": "a: [b"}, `include "shared/s.yaml"`},
		"wrong kind":     {map[string]string{"jobs/shared/s.yaml": strings.Replace(deployAndVerifyFile, "kind: Steps", "kind: Job", 1)}, `wrong kind "Job", expected "Steps"`},
		"nested include": {map[string]string{"jobs/shared/s.yaml": includeStepsHeader + "steps:\n  - include: other.yaml\n    as: o\n"}, `an include cannot contain include`},
		"unknown field":  {map[string]string{"jobs/shared/s.yaml": includeStepsHeader + "steps:\n  - name: a\n    use: ecs-deploy\n    group: g\n    bogus: 1\n"}, `unknown field "bogus"`},
		"no steps":       {map[string]string{"jobs/shared/s.yaml": includeStepsHeader + "steps: []\n"}, `steps must not be empty`},
	}
	for name, tc := range cases {
		t.Run(name, func(t *testing.T) {
			_, problems, _ := includeRun(t, steps, tc.files)
			requireProblem(t, problems, line, tc.want)
		})
	}
}

func TestIncludeResolverErrorsAreProblemsOfTheJob(t *testing.T) {
	cases := []struct {
		name    string
		resolve func(string) ([]byte, error) // nil parses without a resolver
		want    string
	}{
		{"not a readable file", func(string) ([]byte, error) { return nil, ErrIncludeNotReadable }, `include "s.yaml": not a file that can be read (a folder, a submodule, or larger than 1 MB)`},
		{"a read error other than not found", func(string) ([]byte, error) { return nil, errors.New("disk on fire") }, `include "s.yaml": cannot read the file: disk on fire`},
		{"a reader that cannot follow an include", nil, `include "s.yaml": this reader cannot follow include`},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			text := []byte(includeJobHeader + "  - include: s.yaml\n    as: s\n")
			var problems Problems
			if tc.resolve == nil {
				_, problems = ParseJob(includeJobFile, text)
			} else {
				_, problems = ParseJobWith(includeJobFile, text, tc.resolve)
			}
			requireProblem(t, problems, 0, tc.want)
		})
	}
}

// A param value that completes a placeholder is refused, both in the steps
// file read on its own and once the include fills the value in.
func TestAParamCannotCompleteAPlaceholder(t *testing.T) {
	cases := []struct {
		name         string
		step         string // the step of the steps file, written under steps:
		parseKey     string // text on the line the steps file's problem is reported at; empty means any line
		parseMsg     string // wanted of the steps file read on its own; empty means any problem
		with         string
		includeMsg   string // wanted of the including job; empty means not checked
		includeAtUse bool   // the including job's problem is reported on the include line
		fine         string // the same step written with a param that only gives a value
	}{
		{name: "when", step: "  - name: a\n    use: ecs-deploy\n    group: backends\n    when: '{lab{param.x}} == \"a\"'\n",
			parseKey: "when:", parseMsg: "is not valid once a param is filled in", with: "el", includeMsg: `include "s.yaml", step "a": the text`, includeAtUse: true},
		{name: "payload", step: "  - name: a\n    use: lambda-invoke\n    group: backends\n    payload: '{\"k\": \"{pre_{param.x}}\"}'\n",
			parseKey: "payload:", parseMsg: "is not valid once a param is filled in", with: "el", includeMsg: `include "s.yaml", step "a": the text`, includeAtUse: true,
			fine: "  - name: a\n    use: lambda-invoke\n    group: backends\n    payload: '{\"k\": \"{param.x}-{service}\"}'\n"},
		{name: "body", step: "  - name: a\n    use: http-request\n    group: backends\n    method: POST\n    url: \"https://status.example.com/hook\"\n    body: '{\"k\": \"{pre_{param.x}}\"}'\n",
			parseKey: "body:", parseMsg: "is not valid once a param is filled in",
			fine: "  - name: a\n    use: http-request\n    group: backends\n    method: POST\n    url: \"https://status.example.com/hook\"\n    body: '{\"k\": \"{param.x}-{service}\"}'\n"},
		{name: "env value of run-code", step: "  - name: a\n    use: run-code\n    group: backends\n    image: node:22\n    code: echo\n    env:\n      MODE: \"{env{param.x}}\"\n",
			parseMsg: "is not valid once a param is filled in"},
		{name: "url completed by the value", step: "  - name: a\n    use: verify\n    group: backends\n    url: \"https://{env{param.x}}\"\n",
			with: "'}}'", includeMsg: `include "s.yaml"`},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			file := includeStepsHeader + "params: [x]\nsteps:\n" + tc.step
			_, problems := ParseSteps("s.yaml", []byte(file))
			if tc.parseMsg != "" {
				line := 0
				if tc.parseKey != "" {
					line = lineOf(file, tc.parseKey)
				}
				requireProblem(t, problems, line, tc.parseMsg)
			} else if len(problems) == 0 {
				t.Fatal("ParseSteps accepted text that is a template only through a param value")
			}
			if tc.includeMsg != "" {
				steps := "  - include: s.yaml\n    as: s\n    with: { x: " + tc.with + " }\n"
				_, problems, _ = includeRun(t, steps, map[string]string{"jobs/s.yaml": file})
				line := 0
				if tc.includeAtUse {
					line = lineOf(includeJobHeader+steps, "- include:")
				}
				requireProblem(t, problems, line, tc.includeMsg)
			}
			if tc.fine != "" {
				fine := includeStepsHeader + "params: [x]\nsteps:\n" + tc.fine
				if _, problems := ParseSteps("s.yaml", []byte(fine)); len(problems) > 0 {
					t.Fatalf("a param that only gives a value is fine: %v", problems)
				}
			}
		})
	}
	t.Run("a param in the ref and the inputs of a github-workflow step", func(t *testing.T) {
		const path = "jobs/shared/e2e.yaml"
		const use = "  - {include: shared/e2e.yaml, as: x, with: {branch: release/1, suite: smoke}}\n"
		file := includeStepsHeader + `params: [branch, suite]
steps:
  - {name: e2e, use: github-workflow, group: backends, repo: example-org/e2e, workflow: smoke.yml, ref: "{param.branch}", inputs: {suite: "{param.suite}"}}
`
		job, problems, _ := includeRun(t, use, map[string]string{path: file})
		if len(problems) > 0 {
			t.Fatalf("parse: %v", problems)
		}
		step, ok := job.Step("x-e2e")
		if !ok || step.Ref != "release/1" || step.Inputs["suite"] != "smoke" {
			t.Fatalf("step = %+v", step)
		}
		bad := strings.Replace(file, `{param.suite}`, `{param.other}`, 1)
		_, problems, _ = includeRun(t, use, map[string]string{path: bad})
		expectProblem(t, problems, "params of the file do not list")
	})
}

func TestIncludeParams(t *testing.T) {
	stepsFile := func(params, body string) string {
		return includeStepsHeader + "params: " + params + "\nsteps:\n  - name: a\n    use: verify\n    group: backends\n    url: " + body + "\n"
	}
	run := func(params, body, with string) (Job, Problems) {
		steps := "  - include: s.yaml\n    as: s\n" + with
		job, problems, _ := includeRun(t, steps, map[string]string{"jobs/s.yaml": stepsFile(params, body)})
		return job, problems
	}

	t.Run("a value with an ordinary placeholder is filled in later", func(t *testing.T) {
		job, problems := run("[host]", `"https://{param.host}/x"`, "    with: { host: '{env}.example.com' }\n")
		if len(problems) > 0 {
			t.Fatalf("problems: %v", problems)
		}
		if got := job.Steps[0].URL; got != "https://{env}.example.com/x" {
			t.Errorf("url = %q", got)
		}
	})
	t.Run("a value naming a param is refused, never expanded twice", func(t *testing.T) {
		_, problems := run("[host, other]", `"https://{param.host}/x"`, "    with: { host: '{param.other}', other: y }\n")
		requireProblem(t, problems, 0, `with value for "host"`)
	})
	t.Run("braces that would join into a placeholder are refused", func(t *testing.T) {
		_, problems := run("[host]", `"https://{param.host}env}/x"`, "    with: { host: '{' }\n")
		requireProblem(t, problems, 0, "is not valid once a param is filled in")
	})
	t.Run("an escaped brace pair stays text", func(t *testing.T) {
		job, problems := run("[host]", `"https://{param.host}/x"`, "    with: { host: '{{param.other}}' }\n")
		if len(problems) > 0 {
			t.Fatalf("problems: %v", problems)
		}
		if got := job.Steps[0].URL; got != "https://{{param.other}}/x" {
			t.Errorf("url = %q", got)
		}
	})
	t.Run("a param is replaced wherever it stands, also several times", func(t *testing.T) {
		job, problems := run("[a]", `"https://{param.a}.{param.a}"`, "    with: { a: h }\n")
		if len(problems) > 0 || job.Steps[0].URL != "https://h.h" {
			t.Fatalf("url = %q, problems %v", job.Steps[0].URL, problems)
		}
	})
	t.Run("a missing param", func(t *testing.T) {
		_, problems := run("[a, b]", `"https://{param.a}.{param.b}"`, "    with: { a: h }\n")
		requireProblem(t, problems, 0, `with has no value for param "b"`)
	})
	t.Run("a param the file does not declare", func(t *testing.T) {
		_, problems := run("[a]", `"https://{param.a}"`, "    with: { a: h, c: x }\n")
		requireProblem(t, problems, 0, `with names "c", which is not a param of the file`)
	})
	t.Run("with missing altogether", func(t *testing.T) {
		_, problems := run("[a]", `"https://{param.a}"`, "")
		requireProblem(t, problems, 0, `with has no value for param "a"`)
	})
	t.Run("a value that is a list", func(t *testing.T) {
		_, problems := run("[a]", `"https://{param.a}"`, "    with: { a: [x] }\n")
		requireProblem(t, problems, 0, `with value for "a" must be text`)
	})
	t.Run("a value that is not a YAML string", func(t *testing.T) {
		_, problems := run("[x, y]", `"https://h/{param.x}{param.y}"`, "    with: { x: 5, y: true }\n")
		requireProblem(t, problems, 0, `with "x" must be text; write it in quotes`)
		requireProblem(t, problems, 0, `with "y" must be text; write it in quotes`)
	})
	t.Run("a param used in the file but not declared", func(t *testing.T) {
		_, problems := run("[a]", `"https://{param.zzz}"`, "    with: { a: h }\n")
		requireProblem(t, problems, 0, `{param.zzz}`)
	})
	t.Run("a param outside a steps file", func(t *testing.T) {
		steps := "  - name: a\n    use: verify\n    group: backends\n    url: \"https://{param.a}\"\n"
		_, problems, _ := includeRun(t, steps, nil)
		requireProblem(t, problems, lineOf(includeJobHeader+steps, "url:"), "{param.a} can only be used in a steps file")
	})
	t.Run("a param name must follow the placeholder name rule, at most 20", func(t *testing.T) {
		_, problems := ParseSteps("s.yaml", []byte(includeStepsHeader+"params: [Bad-Name]\nsteps:\n  - name: a\n    use: ecs-deploy\n    group: g\n"))
		requireProblem(t, problems, 0, "Bad-Name")
		var names []string
		for i := range 21 {
			names = append(names, fmt.Sprintf("p%d", i))
		}
		_, problems = ParseSteps("s.yaml", []byte(includeStepsHeader+"params: ["+strings.Join(names, ", ")+"]\nsteps:\n  - name: a\n    use: ecs-deploy\n    group: g\n"))
		requireProblem(t, problems, 0, "at most 20")
	})
}

func TestIncludeNeedsOnTheIncludeAndFromOutside(t *testing.T) {
	// a -> b, a -> c: the last steps are b and c; d needs a.
	file := includeStepsHeader + `steps:
  - name: a
    use: ecs-deploy
    group: backends
  - name: b
    use: ecs-deploy
    group: backends
    needs: [a]
  - name: c
    use: ecs-deploy
    group: backends
    needs: [a]
`
	files := map[string]string{"jobs/s.yaml": file}

	t.Run("only steps with no inner needs get the include's needs", func(t *testing.T) {
		steps := "  - name: first\n    use: copy-config\n    group: backends\n  - include: s.yaml\n    as: s\n    needs: [first]\n"
		job, problems, _ := includeRun(t, steps, files)
		if len(problems) > 0 {
			t.Fatalf("problems: %v", problems)
		}
		if got := needNames(stepNamed(t, job, "s-a")); !reflect.DeepEqual(got, []string{"first"}) {
			t.Errorf("s-a needs %v", got)
		}
		if got := needNames(stepNamed(t, job, "s-b")); !reflect.DeepEqual(got, []string{"s-a"}) {
			t.Errorf("s-b needs %v, want only its own", got)
		}
	})
	t.Run("a step needing the include needs its last steps, keeping the scope", func(t *testing.T) {
		steps := "  - include: s.yaml\n    as: s\n  - name: after\n    use: copy-config\n    group: backends\n    needs:\n      - step: s\n        scope: service\n"
		job, problems, _ := includeRun(t, steps, files)
		if len(problems) > 0 {
			t.Fatalf("problems: %v", problems)
		}
		after := stepNamed(t, job, "after")
		if got := needNames(after); !reflect.DeepEqual(got, []string{"s-b", "s-c"}) {
			t.Errorf("after needs %v", got)
		}
		for _, need := range after.Needs {
			if need.Scope != "service" {
				t.Errorf("need %+v lost its scope", need)
			}
		}
	})
	t.Run("a step may name one step of the include", func(t *testing.T) {
		steps := "  - include: s.yaml\n    as: s\n  - name: after\n    use: copy-config\n    group: backends\n    needs: [s-a]\n"
		job, problems, _ := includeRun(t, steps, files)
		if len(problems) > 0 {
			t.Fatalf("problems: %v", problems)
		}
		if got := needNames(stepNamed(t, job, "after")); !reflect.DeepEqual(got, []string{"s-a"}) {
			t.Errorf("after needs %v", got)
		}
	})
	t.Run("an include may need another include, listed later too", func(t *testing.T) {
		steps := "  - include: s.yaml\n    as: second\n    needs: [first]\n  - include: s.yaml\n    as: first\n"
		job, problems, _ := includeRun(t, steps, files)
		if len(problems) > 0 {
			t.Fatalf("problems: %v", problems)
		}
		if got := needNames(stepNamed(t, job, "second-a")); !reflect.DeepEqual(got, []string{"first-b", "first-c"}) {
			t.Errorf("second-a needs %v", got)
		}
	})
	t.Run("the same file twice is read once", func(t *testing.T) {
		steps := "  - include: s.yaml\n    as: one\n  - include: s.yaml\n    as: two\n"
		_, problems, asked := includeRun(t, steps, files)
		if len(problems) > 0 || len(asked) != 1 {
			t.Fatalf("problems %v, resolver asked %v", problems, asked)
		}
	})
	t.Run("an inner need of a step the file does not have", func(t *testing.T) {
		bad := includeStepsHeader + "steps:\n  - name: a\n    use: ecs-deploy\n    group: backends\n    needs: [zzz]\n"
		_, problems, _ := includeRun(t, "  - include: s.yaml\n    as: s\n", map[string]string{"jobs/s.yaml": bad})
		requireProblem(t, problems, 0, `include "s.yaml", step "a": needs "zzz", which is not a step of the file`)
	})
}

func TestIncludeNameClashesAreProblems(t *testing.T) {
	file := includeStepsHeader + "steps:\n  - name: b\n    use: ecs-deploy\n    group: backends\n"
	files := map[string]string{"jobs/s.yaml": file}
	ordinary := func(name string) string {
		return "  - name: " + name + "\n    use: copy-config\n    group: backends\n"
	}
	cases := map[string]string{
		"an ordinary step first":   ordinary("a-b") + "  - include: s.yaml\n    as: a\n",
		"an ordinary step after":   "  - include: s.yaml\n    as: a\n" + ordinary("a-b"),
		"two includes, one as":     "  - include: s.yaml\n    as: a\n  - include: s.yaml\n    as: a\n",
		"as equal to a step name":  ordinary("a") + "  - include: s.yaml\n    as: a\n",
		"as equal to a final name": "  - include: s.yaml\n    as: a\n  - include: s.yaml\n    as: a-b\n",
	}
	for name, steps := range cases {
		t.Run(name, func(t *testing.T) {
			_, problems, _ := includeRun(t, steps, files)
			if len(problems) == 0 {
				t.Fatal("want a problem")
			}
			if !strings.Contains(problems.Error(), "already used") || !strings.Contains(problems.Error(), `"a`) {
				t.Errorf("problems do not name the clash: %v", problems)
			}
		})
	}
	t.Run("two different files under one as", func(t *testing.T) {
		one := includeStepsHeader + "steps:\n  - name: a\n    use: ecs-deploy\n    group: backends\n"
		two := includeStepsHeader + "steps:\n  - name: b\n    use: ecs-deploy\n    group: backends\n"
		steps := "  - include: one.yaml\n    as: same\n  - include: two.yaml\n    as: same\n"
		_, problems, _ := includeRun(t, steps, map[string]string{"jobs/one.yaml": one, "jobs/two.yaml": two})
		requireProblem(t, problems, lineOf(includeJobHeader+steps, "- include: two.yaml"), `as "same" is already used by another include of the job`)
	})
	t.Run("a prefixed name too long for a step name", func(t *testing.T) {
		long := strings.Repeat("x", 62)
		_, problems, _ := includeRun(t, "  - include: s.yaml\n    as: "+long+"\n", files)
		requireProblem(t, problems, 0, `step "b"`)
	})
}

func TestIncludeWhen(t *testing.T) {
	file := includeStepsHeader + "params: [cond, value]\nsteps:\n" +
		"  - name: plain\n    use: ecs-deploy\n    group: backends\n" +
		"  - name: own\n    use: ecs-deploy\n    group: backends\n    when: '{label} == \"prod\"'\n" +
		"  - name: ownor\n    use: ecs-deploy\n    group: backends\n    when: '{label} == \"a\" or {label} == \"b\"'\n" +
		"  - name: whole\n    use: ecs-deploy\n    group: backends\n    when: \"{param.cond}\"\n" +
		"  - name: part\n    use: ecs-deploy\n    group: backends\n    when: '{env} == \"{param.value}\"'\n"
	files := map[string]string{"jobs/s.yaml": file}
	const with = "    with: { cond: '{label} == \"x\"', value: eu }\n"

	t.Run("a step with no when gets the include's, a step with one gets both", func(t *testing.T) {
		steps := "  - include: s.yaml\n    as: s\n" + with + "    when: '{env} != \"dev\"'\n"
		// Left out: the steps that would mix and with or are checked below.
		job, problems, _ := includeRun(t, steps, map[string]string{"jobs/s.yaml": strings.Replace(file, "{label} == \"a\" or {label} == \"b\"", "{label} == \"a\"", 1)})
		if len(problems) > 0 {
			t.Fatalf("problems: %v", problems)
		}
		want := map[string]string{
			"s-plain": `{env} != "dev"`,
			"s-own":   `{label} == "prod" and {env} != "dev"`,
			"s-ownor": `{label} == "a" and {env} != "dev"`,
			"s-whole": `{label} == "x" and {env} != "dev"`,
			"s-part":  `{env} == "eu" and {env} != "dev"`,
		}
		for name, when := range want {
			if got := stepNamed(t, job, name).When; got != when {
				t.Errorf("%s: when = %q, want %q", name, got, when)
			}
		}
	})
	t.Run("a param gives a whole when or part of one without a when on the include", func(t *testing.T) {
		job, problems, _ := includeRun(t, "  - include: s.yaml\n    as: s\n"+with, map[string]string{"jobs/s.yaml": strings.Replace(file, "{label} == \"a\" or {label} == \"b\"", "{label} == \"a\"", 1)})
		if len(problems) > 0 {
			t.Fatalf("problems: %v", problems)
		}
		if got := stepNamed(t, job, "s-plain").When; got != "" {
			t.Errorf("plain: when = %q, want none", got)
		}
		if got, want := stepNamed(t, job, "s-whole").When, `{label} == "x"`; got != want {
			t.Errorf("whole: when = %q, want %q", got, want)
		}
		if got, want := stepNamed(t, job, "s-part").When, `{env} == "eu"`; got != want {
			t.Errorf("part: when = %q, want %q", got, want)
		}
	})
	t.Run("and and or are not mixed", func(t *testing.T) {
		steps := "  - include: s.yaml\n    as: s\n" + with + "    when: '{env} != \"dev\"'\n"
		_, problems, _ := includeRun(t, steps, files)
		requireProblem(t, problems, lineOf(includeJobHeader+steps, "- include:"), `include "s.yaml", step "ownor": when`)
		requireProblem(t, problems, lineOf(includeJobHeader+steps, "- include:"), `include "s.yaml", step "ownor": when "{label} == \"a\" or {label} == \"b\"" cannot be joined with the when of the include, "{env} != \"dev\"": and and or cannot be mixed in one condition, so use only and in both`)
		orInclude := "  - include: s.yaml\n    as: s\n" + with + "    when: '{env} == \"a\" or {env} == \"b\"'\n"
		_, problems, _ = includeRun(t, orInclude, files)
		requireProblem(t, problems, lineOf(includeJobHeader+orInclude, "- include:"), `step "own"`)
	})
	t.Run("a bad when on the include is a problem at its line", func(t *testing.T) {
		steps := "  - include: s.yaml\n    as: s\n" + with + "    when: '{version} == \"1\"'\n"
		_, problems, _ := includeRun(t, steps, files)
		requireProblem(t, problems, lineOf(includeJobHeader+steps, "when:"), `include "s.yaml": when cannot use {version}`)
		unquoted := "  - include: s.yaml\n    as: s\n" + with + "    when: true\n"
		_, problems, _ = includeRun(t, unquoted, files)
		requireProblem(t, problems, lineOf(includeJobHeader+unquoted, "when:"), `include "s.yaml": when must be a quoted text`)
	})
	t.Run("a bad when in an included step names the step once", func(t *testing.T) {
		bad := includeStepsHeader + "steps:\n  - name: a\n    use: ecs-deploy\n    group: backends\n    when: '{version} == \"1\"'\n"
		steps := "  - include: s.yaml\n    as: s\n"
		_, problems, _ := includeRun(t, steps, map[string]string{"jobs/s.yaml": bad})
		requireProblem(t, problems, 0, `include "s.yaml", step "a": when cannot use {version}`)
		if strings.Contains(problems.Error(), `step "a": step "a"`) {
			t.Errorf("the step is named twice: %v", problems)
		}
	})
	t.Run("the two conditions together may not be too long", func(t *testing.T) {
		long := "{env} == \"" + strings.Repeat("x", 300) + "\""
		steps := "  - include: s.yaml\n    as: s\n    when: '" + long + "'\n"
		files := map[string]string{"jobs/s.yaml": includeStepsHeader + "steps:\n  - name: a\n    use: ecs-deploy\n    group: backends\n    when: '" + long + "'\n"}
		_, problems, _ := includeRun(t, steps, files)
		requireProblem(t, problems, lineOf(includeJobHeader+steps, "- include:"), `include "s.yaml", step "a": the when of the step and of the include together are longer than 500 characters`)
	})
	t.Run("a param inside a quoted text cannot hold a quote", func(t *testing.T) {
		file := includeStepsHeader + "params: [v, w]\nsteps:\n  - name: a\n    use: ecs-deploy\n    group: backends\n    when: '{env} == \"{param.v}\"'\n" +
			"  - name: b\n    use: ecs-deploy\n    group: backends\n    when: \"{param.w}\"\n"
		bad := "  - include: s.yaml\n    as: s\n    with: { v: 'x\" or {label} == \"y', w: '{label} == \"y\"' }\n"
		_, problems, _ := includeRun(t, bad, map[string]string{"jobs/s.yaml": file})
		requireProblem(t, problems, lineOf(includeJobHeader+bad, "- include:"), `include "s.yaml", step "a": {param.v} stands inside a quoted text of when, so its value cannot contain a double quote`)
		good := "  - include: s.yaml\n    as: s\n    with: { v: eu, w: '{label} == \"y\" or {env} == \"z\"' }\n"
		job, problems, _ := includeRun(t, good, map[string]string{"jobs/s.yaml": file})
		if len(problems) > 0 {
			t.Fatalf("problems: %v", problems)
		}
		if got := stepNamed(t, job, "s-a").When; got != `{env} == "eu"` {
			t.Errorf("a: when = %q", got)
		}
		if got := stepNamed(t, job, "s-b").When; got != `{label} == "y" or {env} == "z"` {
			t.Errorf("b: when = %q", got)
		}
	})
}

func TestIncludeItemFields(t *testing.T) {
	files := map[string]string{"jobs/s.yaml": includeStepsHeader + "steps:\n  - name: a\n    use: ecs-deploy\n    group: backends\n"}
	t.Run("as is required", func(t *testing.T) {
		_, problems, _ := includeRun(t, "  - include: s.yaml\n", files)
		requireProblem(t, problems, 0, `missing required field "as"`)
	})
	t.Run("as is a step name", func(t *testing.T) {
		_, problems, _ := includeRun(t, "  - include: s.yaml\n    as: Bad_Name\n", files)
		requireProblem(t, problems, 0, `Bad_Name`)
	})
	t.Run("another step field next to include is unknown", func(t *testing.T) {
		_, problems, _ := includeRun(t, "  - include: s.yaml\n    as: s\n    group: backends\n", files)
		requireProblem(t, problems, 0, `unknown field "group"`)
	})
	t.Run("include must be text", func(t *testing.T) {
		_, problems, _ := includeRun(t, "  - include: [s.yaml]\n    as: s\n", files)
		requireProblem(t, problems, 0, "include")
	})
}

func TestIncludeLimits(t *testing.T) {
	one := includeStepsHeader + "steps:\n  - name: a\n    use: ecs-deploy\n    group: backends\n"
	t.Run("at most 20 includes", func(t *testing.T) {
		var steps strings.Builder
		for i := range 21 {
			fmt.Fprintf(&steps, "  - include: s.yaml\n    as: s%d\n", i)
		}
		_, problems, _ := includeRun(t, steps.String(), map[string]string{"jobs/s.yaml": one})
		requireProblem(t, problems, 0, "21 includes, at most 20 are allowed")
	})
	t.Run("20 includes are fine", func(t *testing.T) {
		var steps strings.Builder
		for i := range 20 {
			fmt.Fprintf(&steps, "  - include: s.yaml\n    as: s%d\n", i)
		}
		if _, problems, _ := includeRun(t, steps.String(), map[string]string{"jobs/s.yaml": one}); len(problems) > 0 {
			t.Fatalf("problems: %v", problems)
		}
	})
	t.Run("the expanded job keeps the limit of 200 steps", func(t *testing.T) {
		var file strings.Builder
		file.WriteString(includeStepsHeader + "steps:\n")
		for i := range 101 {
			fmt.Fprintf(&file, "  - name: a%d\n    use: ecs-deploy\n    group: backends\n", i)
		}
		steps := "  - include: s.yaml\n    as: one\n  - include: s.yaml\n    as: two\n"
		_, problems, _ := includeRun(t, steps, map[string]string{"jobs/s.yaml": file.String()})
		requireProblem(t, problems, 0, "202 entries, at most 200 are allowed")
	})
}

func TestIncludeCycleThroughIncludesNeedsNamesTheInclude(t *testing.T) {
	one := includeStepsHeader + "steps:\n  - name: a\n    use: ecs-deploy\n    group: backends\n"
	steps := "  - include: one.yaml\n    as: first\n    needs: [second]\n  - include: one.yaml\n    as: second\n    needs: [first]\n"
	job, problems, _ := includeRun(t, steps, map[string]string{"jobs/one.yaml": one})
	if len(problems) > 0 {
		t.Fatalf("problems: %v", problems)
	}
	envs, services := validModel(t)
	inv, _ := BuildInventory(testAccountsFile, envs, services)
	requireProblem(t, ValidateJob(job, inv), 0, `include "one.yaml": steps form a dependency cycle`)
}

func TestIncludeParamInRunCodeCodeIsPlainTextNextToShellBraces(t *testing.T) {
	const code = "echo ${HOME} MSG\nawk '{print $1}' file\n"
	step := func(text string) string {
		return "  - name: build\n    use: run-code\n    group: backends\n    image: node:22\n    code: |\n" +
			"      " + strings.ReplaceAll(strings.TrimSuffix(text, "\n"), "\n", "\n      ") + "\n"
	}
	byHand, problems, _ := includeRun(t, step(strings.Replace(code, "MSG", "hello", 1)), nil)
	if len(problems) > 0 {
		t.Fatalf("the same step written by hand is refused: %v", problems)
	}

	file := includeStepsHeader + "params: [msg]\nsteps:\n" + step(strings.Replace(code, "MSG", "{param.msg}", 1))
	included, problems, _ := includeRun(t, "  - include: s.yaml\n    as: s\n    with: { msg: hello }\n", map[string]string{"jobs/s.yaml": file})
	if len(problems) > 0 {
		t.Fatalf("the steps file is refused: %v", problems)
	}
	if got, want := included.Steps[0].Code, byHand.Steps[0].Code; got != want {
		t.Fatalf("code = %q, want the text of the step written by hand, %q", got, want)
	}
	if _, problems := ParseSteps("s.yaml", []byte(file)); len(problems) > 0 {
		t.Fatalf("ParseSteps: %v", problems)
	}
}

func TestIncludeActionCannotComeFromAParam(t *testing.T) {
	cases := map[string]struct{ step, want string }{
		"use": {"  - name: a\n    use: \"{param.x}\"\n    group: backends\n    url: \"https://{env{param.x}}\"\n", "{param.x} cannot be used in use: the action of a step cannot come from a param"},
		"do":  {"  - name: a\n    use: s3-action\n    do: \"{param.x}\"\n    group: backends\n", "{param.x} cannot be used in do: the action of a step cannot come from a param"},
	}
	for name, tc := range cases {
		t.Run(name, func(t *testing.T) {
			file := includeStepsHeader + "params: [x]\nsteps:\n" + tc.step
			_, problems := ParseSteps("s.yaml", []byte(file))
			requireProblem(t, problems, 0, tc.want)
			steps := "  - include: s.yaml\n    as: s\n    with: { x: '}}' }\n"
			_, problems, _ = includeRun(t, steps, map[string]string{"jobs/s.yaml": file})
			requireProblem(t, problems, lineOf(includeJobHeader+steps, "- include:"), `include "s.yaml", step "a": `+tc.want)
		})
	}
}

func TestIncludedWhenRetryAndSlackMessageExpandLikeStepsWrittenInTheJob(t *testing.T) {
	steps := func(prefix, channel, text, cond, attempts string) string {
		return "  - name: " + prefix + "check\n    use: verify\n    group: backends\n    url: https://{service}.example.com/health\n    retry: { attempts: " + attempts + ", wait: 5s }\n" +
			"  - name: " + prefix + "prod-only\n    use: ecs-restart\n    group: backends\n    when: '" + cond + "'\n" +
			"  - name: " + prefix + "tell\n    use: slack-message\n    group: backends\n    channel: \"" + channel + "\"\n    text: \"" + text + "\"\n"
	}
	byHand, problems, _ := includeRun(t, steps("s-", "#deploys", "Deployed {service} to {env}: ok", `{label} == "prod"`, "3"), nil)
	if len(problems) > 0 {
		t.Fatalf("the same steps written in the job are refused: %v", problems)
	}
	file := includeStepsHeader + "params: [channel, word, cond]\nsteps:\n" + steps("", "{param.channel}", "Deployed {service} to {env}: {param.word}", "{param.cond}", "3")
	included, problems, _ := includeRun(t, "  - include: s.yaml\n    as: s\n    with: { channel: '#deploys', word: ok, cond: '{label} == \"prod\"' }\n", map[string]string{"jobs/s.yaml": file})
	if len(problems) > 0 {
		t.Fatalf("the steps file is refused: %v", problems)
	}
	if _, problems := ParseSteps("s.yaml", []byte(file)); len(problems) > 0 {
		t.Fatalf("ParseSteps: %v", problems)
	}
	plain := func(job Job) []Step {
		out := append([]Step(nil), job.Steps...)
		for i := range out {
			out[i].Line, out[i].Include = 0, nil
		}
		return out
	}
	if got, want := plain(included), plain(byHand); !reflect.DeepEqual(got, want) {
		t.Fatalf("included steps = %+v\nwant the steps written in the job = %+v", got, want)
	}
	if byHand.Steps[0].Retry == nil || byHand.Steps[1].When == "" || byHand.Steps[2].Channel == "" {
		t.Fatalf("the steps written by hand lost retry, when or channel: %+v", byHand.Steps)
	}
}

func TestIncludeLambdaDeployFromCannotStartWithAParam(t *testing.T) {
	step := func(from string) string {
		return includeStepsHeader + "params: [x]\nsteps:\n  - name: ship\n    use: lambda-deploy\n    group: backends\n    from: \"" + from + "\"\n"
	}
	const want = `{param.x} cannot start from: whether it starts with s3:// decides which checks run on it`
	for _, from := range []string{"{param.x}", "{param.x}/build", "s{param.x}"} {
		file := step(from)
		_, problems := ParseSteps("s.yaml", []byte(file))
		requireProblem(t, problems, lineOf(file, "from:"), want)
	}
	steps := "  - include: s.yaml\n    as: s\n    with: { x: 's3://bucket/code.zip' }\n"
	_, problems, _ := includeRun(t, steps, map[string]string{"jobs/s.yaml": step("{param.x}")})
	requireProblem(t, problems, lineOf(includeJobHeader+steps, "- include:"), `include "s.yaml", step "ship": `+want+fmt.Sprintf(" (line %d of the steps file)", lineOf(step("{param.x}"), "from:")))

	// Only lambda-deploy is held to this: s3-action get has from too, but its do decides.
	other := includeStepsHeader + "params: [x]\nsteps:\n  - name: get\n    use: s3-action\n    do: get\n    group: backends\n    from: \"{param.x}\"\n    to: out\n"
	if _, problems := ParseSteps("s.yaml", []byte(other)); len(problems) > 0 {
		t.Errorf("a from that starts with a param on s3-action is refused: %v", problems)
	}

	for _, from := range []string{"s3://{param.x}/code.zip", "build/{param.x}", "./{param.x}"} {
		if _, problems := ParseSteps("s.yaml", []byte(step(from))); len(problems) > 0 {
			t.Errorf("from %q is refused: %v", from, problems)
		}
	}
}
