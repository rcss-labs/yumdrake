package spec

import (
	"slices"
	"strings"
	"testing"
	"time"
)

const helmCheckout = "  - {name: co, use: git-checkout, group: site, repo: example-org/infra, ref: main, to: infra}\n"

const helmOCIChart = `oci://123456789012.dkr.ecr.eu-west-1.amazonaws.com/charts/web`

// helmStepLine is a helm step that needs the checkout. Each field is written as
// a flow-mapping entry and replaces the valid default with the same key; a
// field written as "!key" removes the default instead.
func helmStepLine(use string, fields ...string) string {
	type entry struct{ key, text string }
	defaults := []entry{
		{"run_in", "run_in: ai-use1"},
		{"cluster", "cluster: prod-eks"},
		{"namespace", "namespace: web"},
		{"release", "release: web"},
	}
	switch use {
	case ActionHelmDiff, ActionHelmUpgrade:
		defaults = append(defaults, entry{"chart", "chart: " + helmOCIChart}, entry{"version", `version: "1.4.2"`})
	case ActionHelmUninstall:
		defaults = append(defaults, entry{"approve", "approve: {groups: [platform]}"})
	}
	key := func(field string) string { return strings.TrimPrefix(strings.SplitN(field, ":", 2)[0], "!") }
	var kept []entry
	for _, d := range defaults {
		overridden := false
		for _, f := range fields {
			if key(f) == d.key {
				overridden = true
			}
		}
		if !overridden {
			kept = append(kept, d)
		}
	}
	line := "  - {name: hm, use: " + use + ", group: site, needs: [co]"
	for _, d := range kept {
		line += ", " + d.text
	}
	for _, f := range fields {
		if !strings.HasPrefix(f, "!") {
			line += ", " + f
		}
	}
	return line + "}\n"
}

func parseHelmJob(steps string) (Job, Problems) {
	return ParseJob("jobs/frontend.yaml", []byte(jobYAML(siteGroup, steps)))
}

func helmStepOf(t *testing.T, use string, fields ...string) Step {
	t.Helper()
	job, problems := parseHelmJob(helmCheckout + helmStepLine(use, fields...))
	if len(problems) > 0 {
		t.Fatalf("parse: %v", problems)
	}
	for _, step := range job.Steps {
		if step.Name == "hm" {
			return step
		}
	}
	t.Fatal("no step hm")
	return Step{}
}

func TestHelmStepsAreValid(t *testing.T) {
	cases := []struct {
		name, use string
		fields    []string
	}{
		{"diff with an oci chart", ActionHelmDiff, nil},
		{"diff expecting no changes", ActionHelmDiff, []string{"expect: no-changes", "timeout: 10m"}},
		{"upgrade with a repo chart, values, set and approve", ActionHelmUpgrade, []string{
			"chart: web", "repo: https://charts.example.org/stable", `version: "v2.0.1-rc.1+build.5"`,
			"from: infra", "values: [deploy/base.yaml, deploy/prod.yaml]",
			`set: {"image.tag": "{version}", replicas: "3", "ingress.hosts[0]": "a.example.org"}`,
			"approve: {groups: [platform], users: [a@example.org]}", "timeout: 6h",
		}},
		{"upgrade without approve", ActionHelmUpgrade, nil},
		{"local chart with from", ActionHelmUpgrade, []string{"chart: charts/web", "from: infra", "!version"}},
		{"local chart whose folder is the root", ActionHelmDiff, []string{`chart: "."`, "from: infra", "!version"}},
		{"values on an oci chart", ActionHelmDiff, []string{"from: infra", "values: [v.yaml]"}},
		{"rollback without a revision", ActionHelmRollback, nil},
		{"rollback with a revision", ActionHelmRollback, []string{"revision: 7", "approve: {groups: [platform]}"}},
		{"uninstall with approve", ActionHelmUninstall, nil},
		{"namespace and release with placeholders", ActionHelmUpgrade, []string{`namespace: "{env}"`, `release: "web-{label}"`}},
		{"namespace is a placeholder only", ActionHelmUninstall, []string{`namespace: "{env}"`}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			helmStepOf(t, tc.use, tc.fields...)
		})
	}
}

func TestHelmStepFields(t *testing.T) {
	step := helmStepOf(t, ActionHelmUpgrade, "chart: web", "repo: https://charts.example.org/stable/", "from: infra",
		"values: [a.yaml, b/c.yaml]", `set: {"image.tag": "{version}"}`, "timeout: 20m")
	h := step.Helm
	if h == nil {
		t.Fatal("no Helm block")
	}
	if step.RunIn != "ai-use1" || step.From != "infra" || step.Timeout != 20*time.Minute {
		t.Errorf("step = %+v", step)
	}
	if h.Cluster != "prod-eks" || h.Namespace != "web" || h.Release != "web" || h.Chart != "web" || h.Version != "1.4.2" ||
		h.Repo != "https://charts.example.org/stable/" || !slices.Equal(h.Values, []string{"a.yaml", "b/c.yaml"}) ||
		h.Set["image.tag"] != "{version}" || h.ChartKind() != HelmChartRepo {
		t.Errorf("helm = %+v", h)
	}
	if got := helmStepOf(t, ActionHelmDiff).Helm.ChartKind(); got != HelmChartOCI {
		t.Errorf("oci chart kind = %q", got)
	}
	local := helmStepOf(t, ActionHelmDiff, "chart: charts/web", "from: infra", "!version")
	if local.Helm.ChartKind() != HelmChartLocal || local.Helm.Version != "" {
		t.Errorf("local helm = %+v", local.Helm)
	}
	if got := helmStepOf(t, ActionHelmRollback, "revision: 3").Helm.Revision; got != 3 {
		t.Errorf("revision = %d", got)
	}
	if got := helmStepOf(t, ActionHelmRollback).Helm.Revision; got != 0 {
		t.Errorf("omitted revision = %d, want 0", got)
	}
	approve := helmStepOf(t, ActionHelmUpgrade, "approve: {groups: [SRE], users: [Alice@Example.org]}")
	if approve.Approvers == nil || !slices.Equal(approve.Approvers.Groups, []string{"SRE"}) || !slices.Equal(approve.Approvers.Users, []string{"alice@example.org"}) {
		t.Errorf("approvers = %+v", approve.Approvers)
	}
	if got := helmStepOf(t, ActionHelmUpgrade).Approvers; got != nil {
		t.Errorf("approvers without approve = %+v", got)
	}
}

func TestHelmRefusals(t *testing.T) {
	diff, upgrade, rollback, uninstall := ActionHelmDiff, ActionHelmUpgrade, ActionHelmRollback, ActionHelmUninstall
	cases := []struct {
		name, step, fragment string
	}{
		{"uninstall without approve", helmStepLine(uninstall, "!approve"), `step "hm" uses helm-uninstall, which needs approve: name the groups or users who approve its change`},
		{"namespace default", helmStepLine(upgrade, "namespace: default"), "namespace default is refused: name the namespace the release belongs to"},
		{"namespace missing", helmStepLine(upgrade, "!namespace"), `missing required field "namespace"`},
		{"namespace upper case", helmStepLine(upgrade, "namespace: Web"), `namespace "Web" is invalid`},
		{"namespace with an underscore", helmStepLine(upgrade, "namespace: web_app"), `namespace "web_app" is invalid`},
		{"namespace too long", helmStepLine(upgrade, "namespace: "+strings.Repeat("a", 64)), "is invalid"},
		{"release missing", helmStepLine(upgrade, "!release"), `missing required field "release"`},
		{"release too long", helmStepLine(upgrade, "release: "+strings.Repeat("a", 54)), "is invalid"},
		{"release upper case", helmStepLine(diff, "release: Web"), `release "Web" is invalid`},
		{"cluster missing", helmStepLine(diff, "!cluster"), `missing required field "cluster"`},
		{"cluster placeholder", helmStepLine(diff, `cluster: "{env}"`), "cluster"},
		{"cluster with a slash", helmStepLine(diff, "cluster: a/b"), `cluster "a/b" is invalid`},
		{"run_in missing", helmStepLine(diff, "!run_in"), `missing required field "run_in"`},
		{"run_in placeholder", helmStepLine(diff, `run_in: "{env}"`), "run_in is written out"},
		{"chart missing on diff", helmStepLine(diff, "!chart", "!version"), `missing required field "chart"`},
		{"chart missing on upgrade", helmStepLine(upgrade, "!chart", "!version"), `missing required field "chart"`},
		{"missing version on oci", helmStepLine(diff, "!version"), `missing required field "version"`},
		{"missing version on repo", helmStepLine(upgrade, "chart: web", "repo: https://charts.example.org", "!version"), `missing required field "version"`},
		{"version caret range", helmStepLine(upgrade, `version: "^1.2.0"`), `version "^1.2.0" is not an exact chart version: pin one (for example 1.4.2); ranges and latest are refused`},
		{"version wildcard", helmStepLine(upgrade, `version: "1.x"`), `version "1.x" is not an exact chart version`},
		{"version latest", helmStepLine(upgrade, `version: latest`), `version "latest" is not an exact chart version`},
		{"version at least", helmStepLine(upgrade, `version: ">=1"`), `version ">=1" is not an exact chart version`},
		{"version two parts", helmStepLine(upgrade, `version: "1.2"`), `version "1.2" is not an exact chart version`},
		{"version placeholder", helmStepLine(upgrade, `version: "{version}"`), "is not an exact chart version"},
		{"version on a local chart", helmStepLine(upgrade, "chart: charts/web", "from: infra", `version: "1.0.0"`), "version is refused on a local chart"},
		{"repo with an oci chart", helmStepLine(upgrade, "repo: https://charts.example.org"), "repo is not allowed with an oci:// chart"},
		{"repo without a chart name", helmStepLine(upgrade, "chart: charts/web", "from: infra", "!version", "repo: http://charts.example.org"), "repo"},
		{"repo over http", helmStepLine(upgrade, "chart: web", "repo: http://charts.example.org"), `repo "http://charts.example.org" is invalid`},
		{"repo with user info", helmStepLine(upgrade, "chart: web", "repo: https://u:p@charts.example.org"), "repo"},
		{"repo with a query", helmStepLine(upgrade, "chart: web", `repo: "https://charts.example.org/?a=b"`), "repo"},
		{"repo with a fragment", helmStepLine(upgrade, "chart: web", `repo: "https://charts.example.org/#x"`), "repo"},
		{"repo too long", helmStepLine(upgrade, "chart: web", "repo: https://charts.example.org/"+strings.Repeat("a", 512)), "repo"},
		{"oci chart with a tag", helmStepLine(upgrade, "chart: oci://example.com/charts/web:1.0.0"), "tag or digest"},
		{"oci chart with a digest", helmStepLine(upgrade, "chart: oci://example.com/charts/web@sha256:abc"), "tag or digest"},
		{"oci chart without a path", helmStepLine(upgrade, "chart: oci://example.com"), "chart"},
		{"chart name with upper case", helmStepLine(upgrade, "chart: Web", "repo: https://charts.example.org"), `chart "Web" is invalid`},
		{"chart on rollback", helmStepLine(rollback, "chart: web"), `chart is only allowed on helm-diff and helm-upgrade steps, but step "hm" uses "helm-rollback"`},
		{"chart on uninstall", helmStepLine(uninstall, "chart: web"), "chart is only allowed on helm-diff and helm-upgrade steps"},
		{"values without from", helmStepLine(diff, "values: [v.yaml]"), "from is required"},
		{"local chart without from", helmStepLine(diff, "chart: charts/web", "!version"), "from is required"},
		{"from without chart folder or values", helmStepLine(diff, "from: infra"), "from is only allowed"},
		{"from on rollback", helmStepLine(rollback, "from: infra"), `from is only allowed on`},
		{"values path with dot dot", helmStepLine(diff, "from: infra", `values: ["../x.yaml"]`), "values"},
		{"values path absolute", helmStepLine(diff, "from: infra", `values: ["/x.yaml"]`), "values"},
		{"values path with a placeholder", helmStepLine(diff, "from: infra", `values: ["{env}.yaml"]`), "values"},
		{"too many values", helmStepLine(diff, "from: infra", "values: ["+strings.TrimSuffix(strings.Repeat("a.yaml, ", 21), ", ")+"]"), "values has 21 entries, at most 20"},
		{"local chart path with dot dot", helmStepLine(diff, "chart: ../x", "from: infra", "!version"), "chart"},
		{"expect on upgrade", helmStepLine(upgrade, "expect: no-changes"), `expect is only allowed on`},
		{"expect value", helmStepLine(diff, "expect: changes"), `expect "changes" is invalid`},
		{"image on a helm step", helmStepLine(diff, `image: "alpine:3.20"`), `image is only allowed on`},
		{"cpu on a helm step", helmStepLine(diff, "cpu: 256"), "cpu is only allowed on"},
		{"memory on a helm step", helmStepLine(upgrade, "memory: 512"), "memory is only allowed on"},
		{"path on a helm step", helmStepLine(diff, "path: x"), "path is only allowed on"},
		{"outputs on a helm step", helmStepLine(upgrade, "outputs: [a]"), "outputs is only allowed on"},
		{"all on a helm step", helmStepLine(diff, "all: true"), "all is only allowed on"},
		{"set key with a space", helmStepLine(upgrade, `set: {"a b": "1"}`), `set key "a b" is invalid`},
		{"set key with a placeholder", helmStepLine(upgrade, `set: {"a.{env}": "1"}`), "set key"},
		{"set key empty", helmStepLine(upgrade, `set: {"": "1"}`), "set"},
		{"set key starting with a dot", helmStepLine(upgrade, `set: {".a": "1"}`), `set key ".a" is invalid`},
		{"too many set entries", helmStepLine(upgrade, "set: {"+setEntries(51)+"}"), "set has 51 entries, at most 50"},
		{"set on rollback", helmStepLine(rollback, `set: {a: "1"}`), "set is only allowed on"},
		{"set value not text", helmStepLine(upgrade, `set: {a: [1]}`), "set a"},
		{"revision zero", helmStepLine(rollback, "revision: 0"), "revision is 0, must be between 1 and 2147483647"},
		{"revision negative", helmStepLine(rollback, "revision: -1"), "revision is -1, must be between 1 and 2147483647"},
		{"revision too large", helmStepLine(rollback, "revision: 2147483648"), "revision is 2147483648"},
		{"revision on upgrade", helmStepLine(upgrade, "revision: 2"), "revision is only allowed on helm-rollback steps"},
		{"timeout over 6h on diff", helmStepLine(diff, "timeout: 7h"), "timeout 7h is more than 6h on a helm-diff step"},
		{"timeout over 6h on upgrade", helmStepLine(upgrade, "timeout: 7h"), "timeout 7h is more than 6h on a helm-upgrade step"},
		{"allow_failure on upgrade", helmStepLine(upgrade, "allow_failure: true"), "allow_failure is not allowed on helm-upgrade steps"},
		{"allow_failure on rollback", helmStepLine(rollback, "allow_failure: true"), "allow_failure is not allowed on helm-rollback steps"},
		{"allow_failure on uninstall", helmStepLine(uninstall, "allow_failure: true"), "allow_failure is not allowed on helm-uninstall steps"},
		{"approve on diff", helmStepLine(diff, "approve: {groups: [platform]}"), "approve is only allowed on"},
		{"approve names nobody", helmStepLine(upgrade, "approve: {}"), "approve must name groups or users"},
		{"unknown field", helmStepLine(diff, "colour: red"), `unknown field "colour"`},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			_, problems := parseHelmJob(helmCheckout + tc.step)
			expectProblem(t, problems, tc.fragment)
		})
	}
}

func setEntries(n int) string {
	var entries []string
	for i := 0; i < n; i++ {
		entries = append(entries, "k"+strings.Repeat("a", i)+`: "v"`)
	}
	return strings.Join(entries, ", ")
}

func TestHelmFieldsOnOtherStepsAreRefused(t *testing.T) {
	cases := []struct{ name, field, fragment string }{
		{"cluster", "cluster: x", "cluster is only allowed on helm-diff"},
		{"namespace", "namespace: x", "namespace is only allowed on helm-diff"},
		{"release", "release: x", "release is only allowed on helm-diff"},
		{"values", "values: [a.yaml]", "values is only allowed on helm-diff and helm-upgrade"},
		{"set", `set: {a: "1"}`, "set is only allowed on helm-diff and helm-upgrade"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			step := `  - {name: x, use: slack-message, group: site, channel: "#x", text: t, ` + tc.field + "}\n"
			_, problems := parseHelmJob(step)
			expectProblem(t, problems, tc.fragment)
		})
	}
}

func TestHelmStepsAlwaysUseTheWorkspaceButReadOnlyFrom(t *testing.T) {
	for _, use := range HelmActions {
		if !ActionUsesWorkspace(use) {
			t.Errorf("ActionUsesWorkspace(%s) = false: every helm step keeps files in the workspace", use)
		}
		if step := helmStepOf(t, use); !step.UsesWorkspace() || len(step.WorkspaceReads()) != 0 {
			t.Errorf("%s without from: uses %v reads %v", use, step.UsesWorkspace(), step.WorkspaceReads())
		}
	}
	local := helmStepOf(t, ActionHelmUpgrade, "chart: charts/web", "from: infra", "!version")
	if !local.UsesWorkspace() || !slices.Equal(local.WorkspaceReads(), []string{"infra"}) || len(local.WorkspaceWrites()) != 0 {
		t.Errorf("local chart: uses %v reads %v writes %v", local.UsesWorkspace(), local.WorkspaceReads(), local.WorkspaceWrites())
	}
	for _, use := range HelmActions {
		step := helmStepOf(t, use)
		if ActionNeedsVersion(use) || step.NeedsVersion() {
			t.Errorf("%s needs a version", use)
		}
		if class, err := step.ChangeClass(); err != nil || class != ChangesNoAccount {
			t.Errorf("%s class = %q, %v", use, class, err)
		}
		if !slices.Contains(Actions, use) {
			t.Errorf("%s is not in Actions", use)
		}
	}
}

func TestHelmFromMustBeWrittenByANeededStep(t *testing.T) {
	inv := runInInventory(t, "  e1:\n    vars: {a: b}\n")
	local := []string{"chart: charts/web", "from: infra", "!version"}
	cases := []struct {
		name, steps, want string
	}{
		{"written by a checkout it needs", helmCheckout + helmStepLine(ActionHelmUpgrade, local...), ""},
		{"nobody writes it", helmCheckout + helmStepLine(ActionHelmUpgrade, "chart: charts/web", "from: elsewhere", "!version"), `step "hm" reads "elsewhere" from the workspace`},
		{"oci chart needs no checkout", helmCheckout + helmStepLine(ActionHelmDiff), ""},
		{"run location missing", helmCheckout + helmStepLine(ActionHelmDiff, "run_in: nowhere"), `has no run location "nowhere"`},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			job, problems := parseHelmJob(tc.steps)
			if len(problems) > 0 {
				t.Fatalf("parse: %v", problems)
			}
			problems = ValidateJob(job, inv)
			if tc.want == "" {
				if len(problems) > 0 {
					t.Fatalf("want valid, got %v", problems)
				}
				return
			}
			expectProblem(t, problems, tc.want)
		})
	}
}

// The script's chart check and the API's repository check use this rule, so a
// job the plan accepts never fails in the leg on the shape of the URL.
func TestHelmRepoURLProblemIsTheSharedRule(t *testing.T) {
	good := []string{"https://charts.example.org", "https://charts.example.org/stable/", "https://charts.example.org:8443/a/b~c%20d_e"}
	for _, raw := range good {
		if got := HelmRepoURLProblem(raw); got != "" {
			t.Errorf("HelmRepoURLProblem(%q) = %q, want none", raw, got)
		}
	}
	bad := []string{"http://charts.example.org", "https://", "https://u:p@charts.example.org", "https://exa_mple.org",
		"https://charts.example.org/a+b", "https://charts.example.org/?a=b", "https://charts.example.org/#x",
		"https://charts.example.org/a b", "https://charts.example.org/" + strings.Repeat("a", 512), "https://[::1]/x"}
	for _, raw := range bad {
		if got := HelmRepoURLProblem(raw); got == "" {
			t.Errorf("HelmRepoURLProblem(%q) = none, want a problem", raw)
		}
	}
}

func TestHelmLock(t *testing.T) {
	for _, use := range []string{ActionHelmUpgrade, ActionHelmRollback, ActionHelmUninstall} {
		step := helmStepOf(t, use)
		if got, want := step.HelmLock("111111111111"), "helm:111111111111:prod-eks:web/web"; got != want {
			t.Errorf("%s lock = %q, want %q", use, got, want)
		}
	}
	if got := helmStepOf(t, ActionHelmDiff).HelmLock("111111111111"); got != "" {
		t.Errorf("diff lock = %q, want none", got)
	}
}

func TestHelmFixedOutputs(t *testing.T) {
	want := map[string][]string{
		ActionHelmDiff:      {"add", "change", "remove"},
		ActionHelmUpgrade:   {"revision", "changed"},
		ActionHelmRollback:  {"revision"},
		ActionHelmUninstall: nil,
	}
	for use, names := range want {
		if got := FixedOutputs(use, ""); !slices.Equal(got, names) {
			t.Errorf("FixedOutputs(%s) = %v, want %v", use, got, names)
		}
		step := helmStepOf(t, use)
		if got := step.OutputNames(); !slices.Equal(got, names) {
			t.Errorf("OutputNames(%s) = %v, want %v", use, got, names)
		}
		if field := OutputReadableField(use); field != "" {
			t.Errorf("%s reads an output in %q", use, field)
		}
	}
}

func TestHelmOutputsCanBeReadByALaterStep(t *testing.T) {
	steps := helmCheckout + helmStepLine(ActionHelmUpgrade) +
		"  - {name: tell, use: slack-message, group: site, needs: [hm], channel: \"#ops\", text: \"revision {steps.hm.revision}\"}\n"
	inv := runInInventory(t, "  e1:\n    vars: {a: b}\n")
	job, problems := parseHelmJob(steps)
	if len(problems) > 0 {
		t.Fatalf("parse: %v", problems)
	}
	if problems := ValidateJob(job, inv); len(problems) > 0 {
		t.Fatalf("validate: %v", problems)
	}
	job, problems = parseHelmJob(strings.Replace(steps, "steps.hm.revision", "steps.hm.nope", 1))
	if len(problems) > 0 {
		t.Fatalf("parse: %v", problems)
	}
	expectProblem(t, ValidateJob(job, inv), "nope")
}

func TestHelmFieldsAreFilledInAndCheckedAgain(t *testing.T) {
	step := helmStepOf(t, ActionHelmUpgrade, `namespace: "{env}"`, `release: "web-{label}"`, `set: {"image.tag": "{version}", "a": "{env}"}`)
	if got := step.Placeholders(); !slices.Contains(got, "env") || !slices.Contains(got, "label") || !slices.Contains(got, "version") {
		t.Errorf("placeholders = %v", got)
	}
	if !step.NeedsVersion() {
		t.Error("a set value that writes {version} makes the step need one")
	}
	filled, err := step.Expand(map[string]string{"env": "staging", "label": "dev", "version": "1.2.3"})
	if err != nil {
		t.Fatalf("expand: %v", err)
	}
	if h := filled.Helm; h.Namespace != "staging" || h.Release != "web-dev" || h.Set["image.tag"] != "1.2.3" || h.Set["a"] != "staging" {
		t.Errorf("filled helm = %+v", h)
	}
	if step.Helm.Namespace != "{env}" || step.Helm.Set["image.tag"] != "{version}" {
		t.Errorf("Expand changed the original: %+v", step.Helm)
	}
	if problems := filled.CheckExpanded(); len(problems) > 0 {
		t.Errorf("problems for good values: %v", problems)
	}
	if got, want := filled.HelmLock("1"), "helm:1:prod-eks:staging/web-dev"; got != want {
		t.Errorf("lock = %q, want %q", got, want)
	}
	bad := []struct {
		name, namespace, release, fragment string
	}{
		{"default", "default", "web", "namespace default is refused: name the namespace the release belongs to"},
		{"upper case namespace", "Staging", "web", `namespace "Staging" is invalid once the placeholders are filled in`},
		{"long namespace", strings.Repeat("a", 64), "web", "namespace"},
		{"upper case release", "staging", "Web-Dev", `release "Web-Dev" is invalid once the placeholders are filled in`},
		{"long release", "staging", strings.Repeat("a", 54), "release"},
		{"empty release", "staging", "", "release"},
	}
	for _, tc := range bad {
		t.Run(tc.name, func(t *testing.T) {
			values := map[string]string{"env": tc.namespace, "label": tc.release, "version": "1.2.3"}
			second := helmStepOf(t, ActionHelmUpgrade, `namespace: "{env}"`, `release: "{label}"`)
			filled, err := second.Expand(values)
			if err != nil {
				t.Fatalf("expand: %v", err)
			}
			problems := strings.Join(filled.CheckExpanded(), "\n")
			if !strings.Contains(problems, tc.fragment) {
				t.Errorf("problems = %q, want %q", problems, tc.fragment)
			}
		})
	}
}

func TestHelmSetValuesAreCheckedAfterExpansion(t *testing.T) {
	step := helmStepOf(t, ActionHelmUpgrade, `set: {a: "{env}"}`)
	filled, err := step.Expand(map[string]string{"env": strings.Repeat("x", MaxHelmSetValueChars+1)})
	if err != nil {
		t.Fatalf("expand: %v", err)
	}
	if problems := strings.Join(filled.CheckExpanded(), "\n"); !strings.Contains(problems, "set a") {
		t.Errorf("problems = %q, want one about set a", problems)
	}
	filled, _ = step.Expand(map[string]string{"env": "bad\nvalue"})
	if problems := strings.Join(filled.CheckExpanded(), "\n"); !strings.Contains(problems, "control character") {
		t.Errorf("problems = %q, want one about a control character", problems)
	}
}

func TestHelmKnownFields(t *testing.T) {
	paths := KnownFields("Job")
	for _, want := range []string{"steps[].cluster", "steps[].namespace", "steps[].release", "steps[].chart", "steps[].version",
		"steps[].values", "steps[].set", "steps[].set.*", "steps[].revision", "steps[].approve.groups", "steps[].approve.users",
		"on_failure.steps[].set.*", "always.steps[].set.*"} {
		if !slices.Contains(paths, want) {
			t.Errorf("KnownFields(Job) lacks %q", want)
		}
	}
	if !slices.Contains(KnownFields("Steps"), "steps[].set.*") {
		t.Error(`KnownFields("Steps") lacks steps[].set.*`)
	}
}
