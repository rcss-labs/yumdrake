package spec

import (
	"strings"
	"testing"
)

const includeInputsBlock = `inputs:
  reason: {type: text, required: true}
  tier: {type: choice, options: [a, b], default: a}
`

// includeInputsRun is includeRun for a job that declares inputs.
func includeInputsRun(t *testing.T, stepsText string, files map[string]string) (Job, Problems, string) {
	t.Helper()
	text := strings.Replace(includeJobHeader, "groups:\n", includeInputsBlock+"groups:\n", 1) + stepsText
	job, problems := ParseJobWith(includeJobFile, []byte(text), func(path string) ([]byte, error) {
		if content, ok := files[path]; ok {
			return []byte(content), nil
		}
		return nil, ErrIncludeNotFound
	})
	return job, problems, text
}

const sharedPath = "jobs/shared/s.yaml"

func stepsFileWith(params, step string) string {
	return includeStepsHeader + params + "steps:\n" + step
}

func TestAStepsFileMayUseAnInputOfTheIncludingJob(t *testing.T) {
	file := stepsFileWith("", "  - {name: say, use: slack-message, group: backends, channel: \"#ops\", text: \"why: {input.reason}\"}\n")
	steps := "  - include: shared/s.yaml\n    as: s\n"
	job, problems, text := includeInputsRun(t, steps, map[string]string{sharedPath: file})
	if len(problems) > 0 {
		t.Fatalf("parse: %v", problems)
	}
	envs, services := validModel(t)
	inv, _ := BuildInventory(testAccountsFile, envs, services)
	if problems := ValidateJob(job, inv); len(problems) > 0 {
		t.Errorf("a declared input: %v", problems)
	}

	// An input the job does not declare is a problem at the include's line, naming the file and the step.
	bad := stepsFileWith("", "  - {name: say, use: slack-message, group: backends, channel: \"#ops\", text: \"{input.nope}\"}\n")
	job, problems, text = includeInputsRun(t, steps, map[string]string{sharedPath: bad})
	if len(problems) > 0 {
		t.Fatalf("parse: %v", problems)
	}
	requireProblem(t, ValidateJob(job, inv), lineOf(text, "- include:"), `include "shared/s.yaml", step "say": step "s-say": {input.nope} is not an input of this job`)
}

func TestAWithValueMayHoldAnInput(t *testing.T) {
	file := stepsFileWith("params: [msg]\n", "  - {name: say, use: slack-message, group: backends, channel: \"#ops\", text: \"{param.msg}\"}\n")
	steps := "  - include: shared/s.yaml\n    as: s\n    with: {msg: \"why: {input.reason}\"}\n"
	job, problems, _ := includeInputsRun(t, steps, map[string]string{sharedPath: file})
	if len(problems) > 0 {
		t.Fatalf("parse: %v", problems)
	}
	step := stepNamed(t, job, "s-say")
	filled, err := step.Expand(map[string]string{"input.reason": "peak"})
	if err != nil || filled.Text != "why: peak" {
		t.Errorf("filled text = %q, %v", filled.Text, err)
	}
	// A param still may not finish the name of a placeholder, dotted or not.
	for _, text := range []string{"{input.{param.msg}}", "{in{param.msg}}"} {
		bad := stepsFileWith("params: [msg]\n", "  - {name: say, use: slack-message, group: backends, channel: \"#ops\", text: \""+text+"\"}\n")
		if _, problems := ParseSteps(sharedPath, []byte(bad)); len(problems) == 0 {
			t.Errorf("%s: a param finishing a placeholder name was accepted", text)
		}
	}
	// A value naming an unknown input is the job's problem when it is validated.
	steps = "  - include: shared/s.yaml\n    as: s\n    with: {msg: \"{input.nope}\"}\n"
	job, problems, _ = includeInputsRun(t, steps, map[string]string{sharedPath: file})
	envs, services := validModel(t)
	inv, _ := BuildInventory(testAccountsFile, envs, services)
	if len(problems) > 0 {
		t.Fatalf("parse: %v", problems)
	}
	requireProblem(t, ValidateJob(job, inv), 0, `{input.nope} is not an input of this job`)
}

func TestAStepsFileCannotDeclareInputs(t *testing.T) {
	file := includeStepsHeader + "inputs:\n  x: {type: text}\nsteps:\n  - {name: say, use: slack-message, group: backends, channel: \"#ops\", text: hi}\n"
	if _, problems := ParseSteps(sharedPath, []byte(file)); len(problems) == 0 || !strings.Contains(problems.Error(), `unknown field "inputs"`) {
		t.Errorf("problems = %v, want inputs refused as an unknown field", problems)
	}
}

func TestAnInputGivenThroughAParamIntoAnAccountIsRefused(t *testing.T) {
	file := stepsFileWith("params: [acct]\n", "  - {name: del, use: s3-action, group: backends, do: delete, target: \"s3://b/p/\", account: \"{param.acct}\"}\n")
	steps := "  - include: shared/s.yaml\n    as: s\n    with: {acct: \"{input.reason}\"}\n"
	_, problems, text := includeInputsRun(t, steps, map[string]string{sharedPath: file})
	requireProblem(t, problems, lineOf(text, "- include:"), "an account cannot depend on an input")
}

func TestAParamInQuotesOfAWhenStillRefusesADoubleQuoteWhenTheValueIsAnInput(t *testing.T) {
	file := stepsFileWith("params: [tier]\n", "  - {name: say, use: slack-message, group: backends, channel: \"#ops\", text: hi, when: '{input.tier} == \"{param.tier}\"'}\n")
	run := func(value string) Problems {
		steps := "  - include: shared/s.yaml\n    as: s\n    with: {tier: '" + value + "'}\n"
		_, problems, _ := includeInputsRun(t, steps, map[string]string{sharedPath: file})
		return problems
	}
	if problems := run("{input.tier}"); len(problems) > 0 {
		t.Errorf("an input as the value: %v", problems)
	}
	if problems := run(`a"b`); len(problems) == 0 {
		t.Error("a value with a double quote inside quotes was accepted")
	}
}

// An input's value is data in a when: it is compared whole, never read again
// as condition text, whatever quotes or keywords it holds.
func TestAnInputValueInAWhenIsComparedAsData(t *testing.T) {
	condition, err := ParseCondition(`{input.x} == "a"`)
	if err != nil {
		t.Fatal(err)
	}
	for _, value := range []string{`a" and {input.x} == "a`, `a" or "1" == "1`, `a`, `"`} {
		holds, err := condition.Holds(map[string]string{"input.x": value})
		if err != nil || holds != (value == "a") {
			t.Errorf("value %q: holds = %v, %v", value, holds, err)
		}
	}
	// And inside a quoted text of the condition.
	quoted, err := ParseCondition(`"pre-{input.x}" == "pre-a"`)
	if err != nil {
		t.Fatal(err)
	}
	if holds, _ := quoted.Holds(map[string]string{"input.x": `a" or "1" == "1`}); holds {
		t.Error("a value holding a quote and or changed the condition")
	}
}
