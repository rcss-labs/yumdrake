package spec

import (
	"strings"
	"testing"
)

func TestParseStrategy(t *testing.T) {
	deploy := func(strategy string) string {
		line := "{name: deploy, use: ecs-deploy, group: backends"
		if strategy != "" {
			line += ", strategy: " + strategy
		}
		return "  - " + line + "}\n"
	}
	cases := []struct {
		name, steps, want, fragment string
	}{
		{"absent", deploy(""), "", ""},
		{"rolling", deploy("rolling"), StrategyRolling, ""},
		{"blue-green", deploy("blue-green"), StrategyBlueGreen, ""},
		{"canary", deploy("canary"), "", `strategy must be rolling or blue-green, found "canary"`},
		{"placeholder", deploy(`"{param.s}"`), "", `strategy is written out: it takes no placeholders`},
		{"on ecs-restart", "  - {name: restart, use: ecs-restart, group: backends, strategy: rolling}\n", "", `strategy is only allowed on ecs-deploy steps, but step "restart" uses "ecs-restart"`},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			job, problems := ParseJob("jobs/api.yaml", []byte(jobYAML(ecsGroup, tc.steps)))
			if tc.fragment != "" {
				expectProblem(t, problems, tc.fragment)
				return
			}
			if len(problems) > 0 {
				t.Fatalf("parse: %v", problems)
			}
			step, _ := job.Step("deploy")
			if step.Strategy != tc.want {
				t.Errorf("Strategy = %q, want %q", step.Strategy, tc.want)
			}
		})
	}
}

func TestParseStrategyReportsOneProblemForANonStringValue(t *testing.T) {
	cases := []struct{ name, strategy string }{
		{"empty", `""`},
		{"list", `[a]`},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			steps := "  - {name: deploy, use: ecs-deploy, group: backends, strategy: " + tc.strategy + "}\n"
			_, problems := ParseJob("jobs/api.yaml", []byte(jobYAML(ecsGroup, steps)))
			count := 0
			for _, problem := range problems {
				if strings.Contains(problem.Message, "strategy") {
					count++
				}
			}
			if count != 1 {
				t.Errorf("got %d strategy problems, want 1:\n%s", count, problemsText(problems))
			}
		})
	}
}
