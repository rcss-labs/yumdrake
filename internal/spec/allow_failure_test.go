package spec

import "testing"

func TestAllowFailureParsesOnStepsThatMayFail(t *testing.T) {
	bodies := []string{
		`use: verify, url: "https://x"`,
		`use: cf-invalidation, distribution: "arn:aws:cloudfront::111111111111:distribution/E1"`,
		`use: slack-message, channel: "#x", text: hi`,
		`use: run-code, image: n:1, code: x`,
	}
	for _, body := range bodies {
		t.Run(body, func(t *testing.T) {
			job, problems := parseSteps(t, "  - {name: a, group: site, "+body+", allow_failure: true}\n  - {name: b, group: site, use: verify, url: \"https://x\", allow_failure: false}\n  - {name: c, group: site, use: verify, url: \"https://x\"}")
			if len(problems) > 0 {
				t.Fatalf("parse: %v", problems)
			}
			if !job.Steps[0].AllowFailure || job.Steps[1].AllowFailure || job.Steps[2].AllowFailure {
				t.Fatalf("allow_failure = %v %v %v, want true false false", job.Steps[0].AllowFailure, job.Steps[1].AllowFailure, job.Steps[2].AllowFailure)
			}
		})
	}
}

func TestAllowFailureIsRefusedOnTheActionsThatChangeWhatRunsInProduction(t *testing.T) {
	for _, use := range []string{"copy-config", "ecs-deploy", "lambda-deploy", "s3-publish", "ecr-promote", "cf-origin"} {
		t.Run(use, func(t *testing.T) {
			_, problems := parseSteps(t, "  - {name: a, use: "+use+", group: site, allow_failure: true}")
			expectProblem(t, problems, "allow_failure is not allowed on "+use+" steps: a failed deploy must fail the run")
		})
	}
}

func TestAllowFailureMustBeALiteralBoolean(t *testing.T) {
	for _, value := range []string{`"true"`, `yes`, `1`, `[true]`} {
		_, problems := parseSteps(t, "  - {name: a, use: verify, group: site, url: \"https://x\", allow_failure: "+value+"}")
		expectProblem(t, problems, "allow_failure must be a boolean")
	}
}

func TestAllowFailureIsAllowedInOnFailureSteps(t *testing.T) {
	job, problems := ParseJob("jobs/frontend.yaml", []byte(onFailureJob("  steps:\n    - {name: tell, use: slack-message, group: site, channel: \"#x\", text: hi, allow_failure: true}\n")))
	if len(problems) > 0 {
		t.Fatalf("parse: %v", problems)
	}
	if !job.OnFailure.Steps[0].AllowFailure {
		t.Fatal("allow_failure was not read on an on_failure step")
	}
}

func TestAllowFailureInAStepsFileIsLiteralOnly(t *testing.T) {
	file := includeStepsHeader + "steps:\n  - name: warm\n    use: verify\n    group: backends\n    url: https://x.example.com\n    allow_failure: true\n"
	if _, problems := ParseSteps("s.yaml", []byte(file)); len(problems) > 0 {
		t.Fatalf("a steps file may declare allow_failure: %v", problems)
	}
	job, problems, _ := includeRun(t, "  - include: s.yaml\n    as: s\n", map[string]string{"jobs/s.yaml": file})
	if len(problems) > 0 || !job.Steps[0].AllowFailure {
		t.Fatalf("included step lost allow_failure: %v %+v", problems, job.Steps)
	}

	// A param cannot give it: neither quoted nor bare.
	for _, written := range []string{`"{param.x}"`, `{param.x}`} {
		param := includeStepsHeader + "params: [x]\nsteps:\n  - name: warm\n    use: verify\n    group: backends\n    url: https://x.example.com\n    allow_failure: " + written + "\n"
		if _, problems := ParseSteps("s.yaml", []byte(param)); len(problems) == 0 {
			t.Errorf("allow_failure: %s in a steps file was accepted", written)
		}
		_, problems, _ := includeRun(t, "  - include: s.yaml\n    as: s\n    with: { x: 'true' }\n", map[string]string{"jobs/s.yaml": param})
		expectProblem(t, problems, "{param.x} cannot be used in allow_failure")
	}

	// And a param cannot turn a deploy step into one that carries it: the action
	// of a step never comes from a param.
	smuggled := includeStepsHeader + "params: [x]\nsteps:\n  - name: ship\n    use: \"{param.x}\"\n    group: backends\n    allow_failure: true\n"
	_, problems, _ = includeRun(t, "  - include: s.yaml\n    as: s\n    with: { x: ecs-deploy }\n", map[string]string{"jobs/s.yaml": smuggled})
	expectProblem(t, problems, "the action of a step cannot come from a param")
}

func TestAStepThatReadsWhatAnAllowedStepWritesIsRefused(t *testing.T) {
	inv := genericInventory(t, apiService, siteService)
	steps := func(allow string) string {
		return "  - {name: w, use: s3-action, do: get, group: site, from: \"s3://b-x/k/\", to: incoming" + allow + "}\n" +
			"  - {name: p, use: run-code, group: site, image: \"node:20.13.1\", path: incoming, code: \"true\", needs: [w]}\n"
	}
	job, problems := ParseJob("jobs/frontend.yaml", []byte(jobYAML(siteGroup, steps(", allow_failure: true"))))
	if len(problems) > 0 {
		t.Fatal(problems)
	}
	expectProblem(t, ValidateJob(job, inv), `step "p" reads what step "w" writes, and "w" may fail`)

	job, problems = ParseJob("jobs/frontend.yaml", []byte(jobYAML(siteGroup, steps(""))))
	if len(problems) > 0 {
		t.Fatal(problems)
	}
	if problems := ValidateJob(job, inv); len(problems) > 0 {
		t.Fatalf("without allow_failure the read is fine: %v", problems)
	}
}

func TestAStepThatReadsAnOutputOfAnAllowedStepIsRefused(t *testing.T) {
	inv := genericInventory(t, apiService, siteService)
	steps := "  - {name: w, use: run-code, group: site, image: \"node:20.13.1\", code: \"true\", outputs: [bundle], allow_failure: true}\n" +
		"  - {name: p, use: run-code, group: site, image: \"node:20.13.1\", code: \"true\", env: {B: \"{steps.w.bundle}\"}, needs: [w]}\n"
	job, problems := ParseJob("jobs/frontend.yaml", []byte(jobYAML(siteGroup, steps)))
	if len(problems) > 0 {
		t.Fatal(problems)
	}
	expectProblem(t, ValidateJob(job, inv), `step "p" reads what step "w" writes, and "w" may fail`)
}

func TestKnownFieldsListAllowFailureOnEveryStep(t *testing.T) {
	for _, kind := range []string{"Job", "Steps"} {
		if !contains(KnownFields(kind), "steps[].allow_failure") {
			t.Errorf("%s: steps[].allow_failure is not a known field", kind)
		}
	}
	if !contains(KnownFields("Job"), "on_failure.steps[].allow_failure") {
		t.Error("on_failure.steps[].allow_failure is not a known field")
	}
}

// A reader of an allowed step is refused in every block, not only in steps.
func TestAReaderOfAnAllowedStepIsRefusedInEveryBlock(t *testing.T) {
	const writer = `    - {name: w, use: run-code, group: site, image: "node:20.13.1", code: "true", outputs: [bundle], allow_failure: true}` + "\n"
	const reader = `    - {name: p, use: run-code, group: site, image: "node:20.13.1", code: "true", env: {B: "{steps.w.bundle}"}, needs: [w]}` + "\n"
	for _, block := range []string{"on_failure", "on_success", "always"} {
		t.Run(block, func(t *testing.T) {
			text := jobYAML(siteGroup, `  - {name: first, use: run-code, group: site, image: "node:20.13.1", code: "true"}`+"\n") +
				block + ":\n  steps:\n" + writer + reader
			job, problems := ParseJob("jobs/frontend.yaml", []byte(text))
			if len(problems) > 0 {
				t.Fatalf("parse: %v", problems)
			}
			expectProblem(t, ValidateJob(job, genericInventory(t, apiService, siteService)), `step "p" reads what step "w" writes, and "w" may fail`)
		})
	}
}
