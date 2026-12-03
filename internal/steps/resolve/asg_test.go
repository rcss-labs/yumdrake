package resolve_test

import (
	"fmt"
	"strings"
	"testing"

	"github.com/rcss-labs/yumdrake/internal/spec"
)

func workersTags(extra ...string) map[string]string {
	tags := map[string]string{"Role": "workers"}
	for i := 0; i+1 < len(extra); i += 2 {
		tags[extra[i]] = extra[i+1]
	}
	return tags
}

func asgStep(do string) spec.Step {
	return spec.Step{Name: "pool", Use: "asg-action", Do: do, Group: "box"}
}

func setStep(min, max, desired string) spec.Step {
	step := asgStep("set")
	step.Min, step.Max, step.Desired = min, max, desired
	return step
}

func TestASGActionPlanListsTheGroupsWithSizesRecordedSizesAndRefreshState(t *testing.T) {
	step := setStep("1", "", "3")
	h, task := newTaggedHarness(t, []spec.Step{step})
	h.asg.groups = []fakeGroup{
		{name: "workers-b", tags: workersTags("yumdrake:resume", "min=0/max=4/desired=2/run=9"), min: 0, max: 0, desired: 0},
		{name: "workers-a", tags: workersTags(), min: 1, max: 4, desired: 2, refresh: "InProgress"},
		{name: "other", tags: map[string]string{"Role": "other"}, min: 1, max: 1, desired: 1},
	}
	_, m := h.run(t, task)
	plan := serviceOf(t, m, "jump").Steps[0]
	if plan.Use != "asg-action" || plan.Do != "set" || plan.Region != taggedRegion || plan.Tags["Role"] != "workers" || len(plan.Groups) != 2 {
		t.Fatalf("plan = %+v", plan)
	}
	a, b := plan.Groups[0], plan.Groups[1]
	if a.Name != "workers-a" || a.Min != 1 || a.Max != 4 || a.Desired != 2 || a.Recorded != nil || !a.Refreshing {
		t.Errorf("group a = %+v", a)
	}
	if b.Name != "workers-b" || b.Recorded == nil || *b.Recorded.Min != 0 || *b.Recorded.Max != 4 || *b.Recorded.Desired != 2 || b.Refreshing {
		t.Errorf("group b = %+v (recorded %+v)", b, b.Recorded)
	}
	if plan.Set == nil || *plan.Set.Min != 1 || plan.Set.Max != nil || *plan.Set.Desired != 3 {
		t.Errorf("set = %+v", plan.Set)
	}
	if lonely := serviceOf(t, m, "lonely"); len(lonely.Steps) != 0 {
		t.Errorf("a service without the block got a plan: %+v", lonely.Steps)
	}
}

func TestASGActionChecks(t *testing.T) {
	many := func(n int) []fakeGroup {
		var groups []fakeGroup
		for i := 0; i < n; i++ {
			groups = append(groups, fakeGroup{name: fmt.Sprintf("g-%02d", i), tags: workersTags(), min: 1, max: 2, desired: 1})
		}
		return groups
	}
	one := func(min, max, desired int32, extra ...string) []fakeGroup {
		return []fakeGroup{{name: "g", tags: workersTags(extra...), min: min, max: max, desired: desired}}
	}
	count := func(do string, n int) spec.Step { s := asgStep(do); s.Count = n; return s }
	cases := []struct {
		name      string
		step      spec.Step
		groups    []fakeGroup
		checkName string
		status    string
		detail    string
	}{
		{"none found", asgStep("stop"), nil, "groups found pool", "failed", "no Auto Scaling group in eu-central-1 has the tags Role=workers"},
		{"21 groups", asgStep("stop"), many(21), "group limit pool", "failed", "21 groups match, at most 20 are allowed"},
		{"20 groups", asgStep("stop"), many(20), "group limit pool", "passed", ""},
		{"set ok", setStep("1", "4", "2"), one(1, 4, 2), "sizes valid pool", "passed", ""},
		// Review focus 4: only desired is given, and it is above the group's own max.
		{"desired above the current max", setStep("", "", "5"), one(1, 4, 2), "sizes valid pool", "failed", `group "g": desired 5 is above max 4`},
		{"min above the current desired", setStep("3", "", ""), one(1, 4, 2), "sizes valid pool", "failed", `group "g": min 3 is above desired 2`},
		{"max below the current desired", setStep("", "1", ""), one(1, 4, 2), "sizes valid pool", "failed", `group "g": desired 2 is above max 1`},
		{"start with a record", asgStep("start"), one(0, 0, 0, "yumdrake:resume", "min=1/max=4/desired=2/run=3"), "count fits pool", "passed", ""},
		{"start with nothing recorded and instances", asgStep("start"), one(1, 4, 2), "count fits pool", "passed", ""},
		{"start empty with no count", asgStep("start"), one(0, 4, 0), "count fits pool", "failed", `nothing recorded the sizes of group "g", and the step has no count`},
		{"start empty with a count over max", count("start", 5), one(0, 4, 0), "count fits pool", "failed", `count 5 is above max 4 of group "g"`},
		{"start empty with a count under min", count("start", 1), one(2, 4, 0), "count fits pool", "failed", `count 1 is below min 2 of group "g"`},
		{"start empty with a fitting count", count("start", 2), one(0, 4, 0), "count fits pool", "passed", ""},
		{"refresh under way", asgStep("refresh"), []fakeGroup{{name: "g", tags: workersTags(), min: 1, max: 2, desired: 1, refresh: "Pending"}}, "no refresh in progress pool", "failed", `group "g" already has an instance refresh in progress`},
		{"refresh finished before", asgStep("refresh"), []fakeGroup{{name: "g", tags: workersTags(), min: 1, max: 2, desired: 1, refresh: "Successful"}}, "no refresh in progress pool", "passed", ""},
		{"a record that cannot be read", asgStep("stop"), one(1, 4, 2, "yumdrake:resume", "garbage"), "groups found pool", "failed", `group "g" has a yumdrake:resume tag that cannot be read`},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			h, task := newTaggedHarness(t, []spec.Step{tc.step})
			h.asg.groups = tc.groups
			_, m := h.run(t, task)
			c, ok := check(m, "jump", tc.checkName)
			if !ok {
				t.Fatalf("no check %q in %+v", tc.checkName, m.Checks)
			}
			if c.Status != tc.status || !strings.Contains(c.Detail, tc.detail) {
				t.Errorf("check = %+v, want %s containing %q", c, tc.status, tc.detail)
			}
		})
	}
}

// A denied DescribeInstanceRefreshes is reported under its own name, so the person adds the right permission.
func TestASGActionPlanNamesTheActionWhoseCallWasDenied(t *testing.T) {
	h, task := newTaggedHarness(t, []spec.Step{asgStep("stop")})
	h.asg.groups = []fakeGroup{{name: "g", tags: workersTags(), min: 1, max: 4, desired: 2}}
	h.asg.deniedRefreshes = true
	_, m := h.run(t, task)
	c, ok := check(m, "jump", "groups found pool")
	if !ok || c.Status != "failed" || !strings.Contains(c.Detail, "autoscaling:DescribeInstanceRefreshes failed: AccessDenied") {
		t.Errorf("check = %+v", c)
	}
}

func TestASGActionPlanPinsTheCountOfAStart(t *testing.T) {
	step := asgStep("start")
	step.Count = 2
	h, task := newTaggedHarness(t, []spec.Step{step})
	h.asg.groups = []fakeGroup{{name: "g", tags: workersTags(), min: 0, max: 4, desired: 0}}
	_, m := h.run(t, task)
	plan := serviceOf(t, m, "jump").Steps[0]
	if plan.Count != 2 || len(plan.Groups) != 1 {
		t.Errorf("plan = %+v", plan)
	}
}
