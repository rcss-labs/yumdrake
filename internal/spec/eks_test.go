package spec

import (
	"slices"
	"strings"
	"testing"
	"time"
)

// eksStepLine is an eks-* step. Each field is written as a flow-mapping entry
// and replaces the valid default with the same key; "!key" removes the default.
func eksStepLine(use string, fields ...string) string {
	type entry struct{ key, text string }
	defaults := []entry{{"run_in", "run_in: ai-use1"}, {"cluster", "cluster: prod-1"}}
	switch use {
	case ActionEKSNodegroup:
		defaults = append(defaults, entry{"nodegroup", "nodegroup: workers"}, entry{"do", "do: update-version"}, entry{"kubernetes_version", `kubernetes_version: "1.30"`})
	case ActionEKSAddon:
		defaults = append(defaults, entry{"addon", "addon: vpc-cni"}, entry{"version", "version: v1.18.3-eksbuild.1"})
	}
	key := func(field string) string { return strings.TrimPrefix(strings.SplitN(field, ":", 2)[0], "!") }
	line := "  - {name: ek, use: " + use + ", group: site"
	for _, d := range defaults {
		overridden := false
		for _, f := range fields {
			if key(f) == d.key {
				overridden = true
			}
		}
		if !overridden {
			line += ", " + d.text
		}
	}
	for _, f := range fields {
		if !strings.HasPrefix(f, "!") {
			line += ", " + f
		}
	}
	return line + "}\n"
}

func parseEKSJob(use string, fields ...string) (Job, Problems) {
	return ParseJob("jobs/frontend.yaml", []byte(jobYAML(siteGroup, eksStepLine(use, fields...))))
}

func eksStepOf(t *testing.T, use string, fields ...string) Step {
	t.Helper()
	job, problems := parseEKSJob(use, fields...)
	if len(problems) > 0 {
		t.Fatalf("parse: %v", problems)
	}
	for _, step := range job.Steps {
		if step.Name == "ek" {
			return step
		}
	}
	t.Fatal("no step ek")
	return Step{}
}

func TestEKSNodegroupParses(t *testing.T) {
	step := eksStepOf(t, ActionEKSNodegroup, `release_version: 1.30.4-20241109`, "timeout: 90m", "approve: {groups: [platform]}")
	e := step.EKS
	if e == nil || step.RunIn != "ai-use1" || step.Do != EKSUpdateVersion || step.Timeout != 90*time.Minute {
		t.Fatalf("step = %+v eks = %+v", step, e)
	}
	if e.Cluster != "prod-1" || e.Nodegroup != "workers" || e.KubernetesVersion != "1.30" || e.ReleaseVersion != "1.30.4-20241109" {
		t.Errorf("eks = %+v", e)
	}
	if step.Approvers == nil || !slices.Equal(step.Approvers.Groups, []string{"platform"}) {
		t.Errorf("approvers = %+v", step.Approvers)
	}
	if got := eksStepOf(t, ActionEKSNodegroup).EKS; got.ReleaseVersion != "" || got.KubernetesVersion != "1.30" {
		t.Errorf("kubernetes_version alone = %+v", got)
	}
	if got := eksStepOf(t, ActionEKSNodegroup, "!kubernetes_version", "release_version: 1.30.4-20241109").EKS; got.KubernetesVersion != "" || got.ReleaseVersion != "1.30.4-20241109" {
		t.Errorf("release_version alone = %+v", got)
	}
	if got := eksStepOf(t, ActionEKSNodegroup).Approvers; got != nil {
		t.Errorf("approvers without approve = %+v", got)
	}

	scale := eksStepOf(t, ActionEKSNodegroup, "do: scale", "!kubernetes_version", "min: 2", "max: 10", "desired: 4")
	if scale.Do != EKSScale || scale.Min != "2" || scale.Max != "10" || scale.Desired != "4" {
		t.Errorf("scale = %+v", scale)
	}
	one := eksStepOf(t, ActionEKSNodegroup, "do: scale", "!kubernetes_version", "desired: 0")
	if one.Min != "" || one.Max != "" || one.Desired != "0" {
		t.Errorf("desired 0 = %+v", one)
	}

	placed := eksStepOf(t, ActionEKSNodegroup, `nodegroup: "{label}-workers"`, `kubernetes_version: "{k8s}"`, `release_version: "{release}"`)
	if e := placed.EKS; e.Nodegroup != "{label}-workers" || e.KubernetesVersion != "{k8s}" || e.ReleaseVersion != "{release}" {
		t.Errorf("placeholders = %+v", e)
	}
	sizes := eksStepOf(t, ActionEKSNodegroup, "do: scale", "!kubernetes_version", `min: "{lo}"`, `max: "{hi}"`)
	if sizes.Min != "{lo}" || sizes.Max != "{hi}" {
		t.Errorf("size placeholders = %+v", sizes)
	}
}

func TestEKSAddonParses(t *testing.T) {
	step := eksStepOf(t, ActionEKSAddon)
	e := step.EKS
	if e == nil || e.Cluster != "prod-1" || e.Addon != "vpc-cni" || e.Version != "v1.18.3-eksbuild.1" || e.ResolveConflicts != "" || e.AllowOverwrite {
		t.Fatalf("eks = %+v", e)
	}
	if e.EffectiveResolveConflicts() != EKSConflictsNone {
		t.Errorf("effective = %q", e.EffectiveResolveConflicts())
	}
	preserve := eksStepOf(t, ActionEKSAddon, "resolve_conflicts: preserve", "timeout: 30m").EKS
	if preserve.ResolveConflicts != EKSConflictsPreserve || preserve.AllowOverwrite {
		t.Errorf("preserve = %+v", preserve)
	}
	overwrite := eksStepOf(t, ActionEKSAddon, "resolve_conflicts: overwrite", "allow_overwrite: true", `addon: "{name}"`, `version: "{ver}"`)
	if o := overwrite.EKS; o.ResolveConflicts != EKSConflictsOverwrite || !o.AllowOverwrite || o.Addon != "{name}" || o.Version != "{ver}" {
		t.Errorf("overwrite = %+v", o)
	}
	if got := eksStepOf(t, ActionEKSAddon, "approve: {users: [alice@example.org]}").Approvers; got == nil {
		t.Error("approve not read")
	}
	for _, version := range []string{"1.2.3", "v1.2.3-eksbuild.1", "v1.2.3+build.4", "v1.2.3-eksbuild.1+x"} {
		eksStepOf(t, ActionEKSAddon, "version: "+version)
	}
}

func TestEKSStepProblems(t *testing.T) {
	ng, ad := ActionEKSNodegroup, ActionEKSAddon
	scale := []string{"do: scale", "!kubernetes_version"}
	with := func(base []string, more ...string) []string { return append(slices.Clone(base), more...) }
	cases := []struct {
		name, use string
		fields    []string
		fragment  string
	}{
		{"nodegroup without run_in", ng, []string{"!run_in"}, `missing required field "run_in"`},
		{"nodegroup without cluster", ng, []string{"!cluster"}, `missing required field "cluster"`},
		{"nodegroup without nodegroup", ng, []string{"!nodegroup"}, `missing required field "nodegroup"`},
		{"nodegroup without do", ng, []string{"!do"}, `missing required field "do"`},
		{"addon without run_in", ad, []string{"!run_in"}, `missing required field "run_in"`},
		{"addon without cluster", ad, []string{"!cluster"}, `missing required field "cluster"`},
		{"addon without addon", ad, []string{"!addon"}, `missing required field "addon"`},
		{"addon without version", ad, []string{"!version"}, `missing required field "version"`},
		{"run_in with a placeholder", ng, []string{`run_in: "{env}"`}, "run_in is written out"},
		{"cluster with a placeholder", ng, []string{`cluster: "{env}"`}, `cluster "{env}" is invalid`},
		{"addon cluster with a placeholder", ad, []string{`cluster: "{env}"`}, `cluster "{env}" is invalid`},
		{"bad nodegroup", ng, []string{"nodegroup: -workers"}, `nodegroup "-workers" is invalid`},
		{"long nodegroup", ng, []string{"nodegroup: " + strings.Repeat("a", 64)}, "nodegroup"},
		{"unknown do", ng, []string{"do: delete"}, `do "delete" is invalid: must be one of update-version, scale`},
		{"kubernetes_version as a float", ng, []string{"kubernetes_version: 1.30"}, `quote`},
		{"kubernetes_version latest", ng, []string{"kubernetes_version: latest"}, `kubernetes_version "latest" is invalid`},
		{"kubernetes_version with a patch", ng, []string{`kubernetes_version: "1.30.1"`}, `kubernetes_version "1.30.1" is invalid`},
		{"release_version bad", ng, []string{"release_version: latest"}, `release_version "latest" is invalid`},
		{"update-version without either", ng, []string{"!kubernetes_version"}, "kubernetes_version or release_version"},
		{"scale without sizes", ng, scale, "none of min, max, desired"},
		{"min on update-version", ng, []string{"min: 1"}, "min is only allowed with do: scale"},
		{"max on update-version", ng, []string{"max: 1"}, "max is only allowed with do: scale"},
		{"kubernetes_version on scale", ng, with(scale, "desired: 1", "kubernetes_version: \"1.30\""), "kubernetes_version is only allowed with do: update-version"},
		{"release_version on scale", ng, with(scale, "desired: 1", "release_version: 1.30.4-20241109"), "release_version is only allowed with do: update-version"},
		{"max 0", ng, with(scale, "max: 0"), "a node group's max must be at least 1"},
		{"min above max", ng, with(scale, "min: 5", "max: 3"), "min 5 is above max 3"},
		{"desired above max", ng, with(scale, "desired: 5", "max: 3"), "desired 5 is above max 3"},
		{"min above desired", ng, with(scale, "min: 5", "desired: 3"), "min 5 is above desired 3"},
		{"size too large", ng, with(scale, "max: 10001"), "max is 10001"},
		{"size is text", ng, with(scale, "max: many"), "max must be a whole number or a placeholder"},
		{"addon latest", ad, []string{"version: latest"}, `version "latest" is invalid`},
		{"addon version range", ad, []string{`version: "^1.2.3"`}, "is invalid"},
		{"addon version too long", ad, []string{"version: v1.2.3-" + strings.Repeat("a", 130)}, "is invalid"},
		{"bad addon name", ad, []string{"addon: VPC_CNI"}, `addon "VPC_CNI" is invalid`},
		{"resolve_conflicts bogus", ad, []string{"resolve_conflicts: merge"}, `resolve_conflicts "merge" is invalid: must be one of none, preserve, overwrite`},
		{"overwrite without allow_overwrite", ad, []string{"resolve_conflicts: overwrite"}, "allow_overwrite: true"},
		{"allow_overwrite with preserve", ad, []string{"resolve_conflicts: preserve", "allow_overwrite: true"}, "allow_overwrite is only allowed with resolve_conflicts: overwrite"},
		{"allow_overwrite without resolve_conflicts", ad, []string{"allow_overwrite: true"}, "allow_overwrite is only allowed with resolve_conflicts: overwrite"},
		{"allow_overwrite false with overwrite", ad, []string{"resolve_conflicts: overwrite", "allow_overwrite: false"}, "allow_overwrite: true"},
		{"allow_overwrite quoted", ad, []string{"resolve_conflicts: overwrite", `allow_overwrite: "true"`}, "allow_overwrite must be a boolean"},
		{"allow_overwrite placeholder", ad, []string{"resolve_conflicts: overwrite", `allow_overwrite: "{ok}"`}, "allow_overwrite must be a boolean"},
		{"nodegroup field on addon", ad, []string{"nodegroup: workers"}, "nodegroup is only allowed on eks-nodegroup steps"},
		{"do on addon", ad, []string{"do: scale"}, "do is only allowed on"},
		{"addon field on nodegroup", ng, []string{"addon: vpc-cni"}, "addon is only allowed on eks-addon steps"},
		{"resolve_conflicts on nodegroup", ng, []string{"resolve_conflicts: none"}, "resolve_conflicts is only allowed on eks-addon steps"},
		{"nodegroup timeout 7h", ng, []string{"timeout: 7h"}, "timeout 7h is more than 6h on an eks-nodegroup step"},
		{"addon timeout 7h", ad, []string{"timeout: 7h"}, "timeout 7h is more than 6h on an eks-addon step"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			_, problems := parseEKSJob(tc.use, tc.fields...)
			if !strings.Contains(problems.Error(), tc.fragment) {
				t.Errorf("problems = %q, want %q", problems.Error(), tc.fragment)
			}
		})
	}
}

func TestEKSFieldsOnOtherStepsAreRefused(t *testing.T) {
	for _, field := range []string{"nodegroup: workers", "kubernetes_version: \"1.30\"", "release_version: 1.30.4-20241109", "addon: vpc-cni", "resolve_conflicts: none", "allow_overwrite: true"} {
		_, problems := parseHelmJob(helmCheckout + helmStepLine(ActionHelmDiff, field))
		if !strings.Contains(problems.Error(), strings.SplitN(field, ":", 2)[0]+" is only allowed on") {
			t.Errorf("%s on helm-diff: problems = %q", field, problems.Error())
		}
	}
}

func TestEKSStepsAreGenericWithAnOwnAccountChange(t *testing.T) {
	for _, use := range EKSActions {
		step := eksStepOf(t, use)
		class, err := step.ChangeClass()
		if err != nil || class != ChangesOwnAccountOnly {
			t.Errorf("%s class = %q, %v", use, class, err)
		}
		if step.NeedsVersion() || step.UsesWorkspace() {
			t.Errorf("%s needs a version or the workspace", use)
		}
	}
	if got := eksStepOf(t, ActionEKSNodegroup, "allow_failure: true").AllowFailure; !got {
		t.Error("allow_failure refused on eks-nodegroup")
	}
	if got := eksStepOf(t, ActionEKSAddon, "allow_failure: true").AllowFailure; !got {
		t.Error("allow_failure refused on eks-addon")
	}
}

func TestEKSFixedOutputs(t *testing.T) {
	want := map[string][]string{
		ActionEKSNodegroup: {"update_id", "status", "changed"},
		ActionEKSAddon:     {"update_id", "version", "changed"},
	}
	for use, outputs := range want {
		if got := fixedOutputs[use]; !slices.Equal(got, outputs) {
			t.Errorf("%s outputs = %v, want %v", use, got, outputs)
		}
	}
}

func TestEKSLock(t *testing.T) {
	if got, want := eksStepOf(t, ActionEKSNodegroup).EKSLock("111111111111"), "eks:111111111111:prod-1:nodegroup/workers"; got != want {
		t.Errorf("nodegroup lock = %q, want %q", got, want)
	}
	if got, want := eksStepOf(t, ActionEKSAddon).EKSLock("111111111111"), "eks:111111111111:prod-1:addon/vpc-cni"; got != want {
		t.Errorf("addon lock = %q, want %q", got, want)
	}
}

func TestEKSFieldsAreFilledInAndCheckedAgain(t *testing.T) {
	step := eksStepOf(t, ActionEKSNodegroup, `nodegroup: "{label}-workers"`, `kubernetes_version: "{k8s}"`, `release_version: "{release}"`)
	for _, name := range []string{"label", "k8s", "release"} {
		if !slices.Contains(step.Placeholders(), name) {
			t.Errorf("placeholders = %v, missing %s", step.Placeholders(), name)
		}
	}
	filled, err := step.Expand(map[string]string{"label": "blue", "k8s": "1.30", "release": "1.30.4-20241109"})
	if err != nil {
		t.Fatalf("expand: %v", err)
	}
	if e := filled.EKS; e.Nodegroup != "blue-workers" || e.KubernetesVersion != "1.30" || e.ReleaseVersion != "1.30.4-20241109" {
		t.Errorf("filled = %+v", e)
	}
	if step.EKS.Nodegroup != "{label}-workers" {
		t.Errorf("Expand changed the original: %+v", step.EKS)
	}
	if problems := filled.CheckExpanded(); len(problems) > 0 {
		t.Errorf("problems for good values: %v", problems)
	}
	if got, want := filled.EKSLock("1"), "eks:1:prod-1:nodegroup/blue-workers"; got != want {
		t.Errorf("lock = %q, want %q", got, want)
	}

	bad := []struct {
		name   string
		values map[string]string
		want   string
	}{
		{"bad nodegroup", map[string]string{"label": "-x", "k8s": "1.30", "release": "1.30.4-20241109"}, `nodegroup "-x-workers" is invalid once the placeholders are filled in`},
		{"latest kubernetes_version", map[string]string{"label": "a", "k8s": "latest", "release": "1.30.4-20241109"}, `kubernetes_version "latest" is invalid once the placeholders are filled in`},
		{"patch kubernetes_version", map[string]string{"label": "a", "k8s": "1.30.2", "release": "1.30.4-20241109"}, `kubernetes_version "1.30.2" is invalid`},
		{"bad release_version", map[string]string{"label": "a", "k8s": "1.30", "release": "newest"}, `release_version "newest" is invalid once the placeholders are filled in`},
	}
	for _, tc := range bad {
		t.Run(tc.name, func(t *testing.T) {
			got, err := step.Expand(tc.values)
			if err != nil {
				t.Fatalf("expand: %v", err)
			}
			if problems := strings.Join(got.CheckExpanded(), "\n"); !strings.Contains(problems, tc.want) {
				t.Errorf("problems = %q, want %q", problems, tc.want)
			}
		})
	}

	// A placeholder that fills in to nothing leaves update-version with no target.
	empty, err := eksStepOf(t, ActionEKSNodegroup, `kubernetes_version: "{k8s}"`).Expand(map[string]string{"k8s": ""})
	if err == nil {
		if problems := strings.Join(empty.CheckExpanded(), "\n"); !strings.Contains(problems, "kubernetes_version or release_version") {
			t.Errorf("empty targets: problems = %q", problems)
		}
	}
}

func TestEKSScaleSizesAreCheckedAfterExpansion(t *testing.T) {
	step := eksStepOf(t, ActionEKSNodegroup, "do: scale", "!kubernetes_version", `min: "{lo}"`, `max: "{hi}"`, `desired: "{want}"`)
	good, err := step.Expand(map[string]string{"lo": "1", "hi": "5", "want": "3"})
	if err != nil {
		t.Fatalf("expand: %v", err)
	}
	if problems := good.CheckExpanded(); len(problems) > 0 {
		t.Errorf("problems for good sizes: %v", problems)
	}
	bad := []struct {
		name         string
		lo, hi, want string
		fragment     string
	}{
		{"max 0", "0", "0", "0", "a node group's max must be at least 1"},
		{"max 00", "0", "00", "0", `max "00" is not a whole number`},
		{"min above max", "6", "5", "6", "min 6 is above max 5"},
		{"not a number", "x", "5", "3", `min "x" is not a whole number`},
		{"too large", "1", "10001", "3", `max "10001" is not a whole number`},
	}
	for _, tc := range bad {
		t.Run(tc.name, func(t *testing.T) {
			got, err := step.Expand(map[string]string{"lo": tc.lo, "hi": tc.hi, "want": tc.want})
			if err != nil {
				t.Fatalf("expand: %v", err)
			}
			if problems := strings.Join(got.CheckExpanded(), "\n"); !strings.Contains(problems, tc.fragment) {
				t.Errorf("problems = %q, want %q", problems, tc.fragment)
			}
		})
	}
}

func TestEKSAddonFieldsAreFilledInAndCheckedAgain(t *testing.T) {
	step := eksStepOf(t, ActionEKSAddon, `addon: "{name}"`, `version: "{ver}"`)
	good, err := step.Expand(map[string]string{"name": "coredns", "ver": "v1.11.1-eksbuild.9"})
	if err != nil {
		t.Fatalf("expand: %v", err)
	}
	if problems := good.CheckExpanded(); len(problems) > 0 {
		t.Errorf("problems for good values: %v", problems)
	}
	if got, want := good.EKSLock("1"), "eks:1:prod-1:addon/coredns"; got != want {
		t.Errorf("lock = %q, want %q", got, want)
	}
	bad := []struct{ name, addon, version, fragment string }{
		{"upper case addon", "CoreDNS", "v1.11.1", `addon "CoreDNS" is invalid once the placeholders are filled in`},
		{"latest", "coredns", "latest", `version "latest" is invalid once the placeholders are filled in`},
		{"range", "coredns", "~1.11", `version "~1.11" is invalid once the placeholders are filled in`},
	}
	for _, tc := range bad {
		t.Run(tc.name, func(t *testing.T) {
			got, err := step.Expand(map[string]string{"name": tc.addon, "ver": tc.version})
			if err != nil {
				t.Fatalf("expand: %v", err)
			}
			if problems := strings.Join(got.CheckExpanded(), "\n"); !strings.Contains(problems, tc.fragment) {
				t.Errorf("problems = %q, want %q", problems, tc.fragment)
			}
		})
	}
}

func TestEKSAddonVersionFilledInIsLimitedTo128Characters(t *testing.T) {
	step := eksStepOf(t, ActionEKSAddon, `addon: "{name}"`, `version: "{ver}"`)
	long := func(n int) string { return "v1.2.3-" + strings.Repeat("a", n-len("v1.2.3-")) }
	for version, wantProblem := range map[string]bool{long(128): false, long(129): true} {
		got, err := step.Expand(map[string]string{"name": "coredns", "ver": version})
		if err != nil {
			t.Fatalf("expand: %v", err)
		}
		problems := strings.Join(got.CheckExpanded(), "\n")
		if has := strings.Contains(problems, "is invalid once the placeholders are filled in"); has != wantProblem {
			t.Errorf("a %d-character version: problems = %q, want a problem: %v", len(version), problems, wantProblem)
		}
	}
}

func TestNonEKSStepHasNoEKSLock(t *testing.T) {
	if got := helmStepOf(t, ActionHelmUpgrade).EKSLock("1"); got != "" {
		t.Errorf("helm step lock = %q, want none", got)
	}
}
