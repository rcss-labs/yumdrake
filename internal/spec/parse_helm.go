package spec

import (
	"fmt"
	"math"
	"regexp"
	"strings"
	"unicode"
	"unicode/utf8"

	"go.yaml.in/yaml/v3"
)

// Limits of the helm-* steps.
const (
	MaxHelmValues        = 20
	MaxHelmSet           = 50
	MaxHelmSetValueChars = 4096
	maxHelmRepoChars     = 512
	maxHelmChartChars    = 512
	maxHelmVersionChars  = 128
)

var (
	helmClusterPattern   = regexp.MustCompile(`^[0-9A-Za-z][A-Za-z0-9_-]{0,99}$`)
	helmNamespacePattern = regexp.MustCompile(`^[a-z0-9]([-a-z0-9]{0,61}[a-z0-9])?$`)
	helmReleasePattern   = regexp.MustCompile(`^[a-z0-9]([-a-z0-9]{0,51}[a-z0-9])?$`)
	helmChartNamePattern = regexp.MustCompile(`^[a-z0-9][a-z0-9._-]{0,99}$`)
	helmSetKeyPattern    = regexp.MustCompile(`^[A-Za-z0-9_][A-Za-z0-9_.\-\[\]]{0,252}$`)
	helmOCIHostPattern   = regexp.MustCompile(`^[A-Za-z0-9]([A-Za-z0-9.-]*[A-Za-z0-9])?(:[0-9]{1,5})?$`)
	helmOCIPathPattern   = regexp.MustCompile(`^[a-z0-9]([a-z0-9._/-]*[a-z0-9])?$`)
	// helmVersionPattern is exact SemVer: no range, wildcard or "latest".
	helmVersionPattern = regexp.MustCompile(`^v?(0|[1-9]\d*)\.(0|[1-9]\d*)\.(0|[1-9]\d*)(-[0-9A-Za-z.-]+)?(\+[0-9A-Za-z.-]+)?$`)
)

const (
	helmNamespaceRule = "use lower-case letters, digits and '-', starting and ending with a letter or digit (at most 63 characters)"
	helmReleaseRule   = "use lower-case letters, digits and '-', starting and ending with a letter or digit (at most 53 characters)"
	helmDefaultRefuse = "namespace default is refused: name the namespace the release belongs to"
	helmSetField      = "set "
)

// IsHelmWithChart says whether the helm-* step takes a chart (helm-diff and helm-upgrade).
func IsHelmWithChart(use string) bool { return use == ActionHelmDiff || use == ActionHelmUpgrade }

// helmStep reads the fields of a helm-* step into step.Helm. The fields each
// use does not take were refused before (see stepFieldUses), so a field that
// is not in fields here is simply not given.
func (p *parser) helmStep(n *yaml.Node, fields map[string]*yaml.Node, step *Step) {
	h := &HelmStep{}
	step.Helm = h
	if node := p.require(fields, n, "run_in"); node != nil {
		step.RunIn = p.runIn(node, step)
	}
	if node := p.require(fields, n, "cluster"); node != nil {
		h.Cluster = p.matching(node, "cluster", helmClusterPattern, "an EKS cluster name: letters, digits, '-' and '_', starting with a letter or digit (at most 100 characters), written out")
	}
	if node := p.require(fields, n, "namespace"); node != nil {
		h.Namespace = p.template(node, "namespace")
		if h.Namespace != "" && !strings.Contains(h.Namespace, "{") {
			if problem := helmNamespaceProblem(h.Namespace); problem != "" {
				p.add(node.Line, "%s", problem)
			}
		}
	}
	if node := p.require(fields, n, "release"); node != nil {
		h.Release = p.template(node, "release")
		if h.Release != "" && !strings.Contains(h.Release, "{") && !helmReleasePattern.MatchString(h.Release) {
			p.add(node.Line, "release %q is invalid: %s", h.Release, helmReleaseRule)
		}
	}
	if IsHelmWithChart(step.Use) {
		p.helmChart(n, fields, step, h)
	}
	if node := fields["revision"]; node != nil {
		h.Revision = p.integer(node, "revision", 1, math.MaxInt32)
	}
	if node := fields["expect"]; node != nil {
		step.Expect = p.text(node, "expect")
		if step.Expect != "" && step.Expect != ExpectNoChanges {
			p.add(node.Line, "expect %q is invalid: the only value is %s", step.Expect, ExpectNoChanges)
		}
	}
}

// helmNamespaceProblem is "" for a namespace a release may be installed into,
// else what is wrong. "default" is refused.
func helmNamespaceProblem(namespace string) string {
	switch {
	case namespace == "default":
		return helmDefaultRefuse
	case !helmNamespacePattern.MatchString(namespace):
		return fmt.Sprintf("namespace %q is invalid: %s", namespace, helmNamespaceRule)
	}
	return ""
}

// helmChart reads chart, repo, version, values, from and set.
func (p *parser) helmChart(n *yaml.Node, fields map[string]*yaml.Node, step *Step, h *HelmStep) {
	chartNode := p.require(fields, n, "chart")
	if chartNode != nil {
		h.Chart = p.helmWrittenOut(chartNode, "chart")
	}
	if node := fields["repo"]; node != nil {
		h.Repo = p.helmRepo(node)
		if chartNode == nil {
			p.add(node.Line, "repo needs a chart name in chart")
		}
	}
	if chartNode != nil && h.Chart != "" {
		p.helmChartForm(chartNode, h)
	}
	kind := h.ChartKind()

	switch kind {
	case HelmChartOCI, HelmChartRepo:
		if node := p.require(fields, n, "version"); node != nil {
			h.Version = p.helmVersion(node)
		}
	case HelmChartLocal:
		if node := fields["version"]; node != nil {
			p.add(node.Line, "version is refused on a local chart: it is pinned by the commit that from was checked out at")
		}
	}

	if node := fields["values"]; node != nil {
		h.Values = p.helmValues(node)
	}

	needsFrom := kind == HelmChartLocal || fields["values"] != nil
	switch fromNode := fields["from"]; {
	case fromNode != nil:
		step.From = p.workspacePath(fromNode, "from")
		if kind != "" && !needsFrom {
			p.add(fromNode.Line, "from is only allowed with a local chart or values: step %q reads nothing from the workspace", step.Name)
		}
	case needsFrom && kind != "":
		p.add(n.Line, "from is required: step %q reads a local chart or values files from the workspace", step.Name)
	}

	if node := fields["set"]; node != nil {
		h.Set = p.helmSet(node)
	}
}

// helmWrittenOut reads one line of text that takes no placeholders.
func (p *parser) helmWrittenOut(n *yaml.Node, context string) string {
	value := p.singleLine(n, context)
	if strings.ContainsAny(value, "{}") {
		p.add(n.Line, "%s is written out: it takes no placeholders", context)
		return ""
	}
	return value
}

// helmChartForm checks the chart text against its three forms.
func (p *parser) helmChartForm(n *yaml.Node, h *HelmStep) {
	chart := h.Chart
	if len(chart) > maxHelmChartChars {
		p.add(n.Line, "chart is longer than %d characters", maxHelmChartChars)
		return
	}
	switch h.ChartKind() {
	case HelmChartOCI:
		if h.Repo != "" {
			p.add(n.Line, "repo is not allowed with an oci:// chart: the registry is in the chart")
			return
		}
		host, path, _ := strings.Cut(strings.TrimPrefix(chart, "oci://"), "/")
		switch {
		case strings.Contains(chart, "@") || strings.Contains(path, ":"):
			p.add(n.Line, "chart %q must not carry a tag or digest: give the exact chart version in version", chart)
		case !helmOCIHostPattern.MatchString(host) || !helmOCIPathPattern.MatchString(path) || strings.Contains(path, "//"):
			p.add(n.Line, "chart %q is invalid: expected oci://host/path/name, in lower case", chart)
		}
	case HelmChartRepo:
		if !helmChartNamePattern.MatchString(chart) {
			p.add(n.Line, "chart %q is invalid: with repo it is a chart name: lower-case letters, digits, '.', '_' and '-' (at most 100 characters)", chart)
		}
	default:
		if problem := helmWorkspacePathProblem(chart); problem != "" {
			p.add(n.Line, "chart %q is invalid: it %s", chart, problem)
		}
	}
}

// helmWorkspacePathProblem is "" for a path inside from that Yumdrake does
// not keep for itself, else the reason, finishing "path ... it".
func helmWorkspacePathProblem(path string) string {
	if problem := TerragruntPathProblem(path); problem != "" {
		return problem
	}
	if path == reservedWorkspaceFolder || strings.HasPrefix(path, reservedWorkspaceFolder+"/") {
		return "is reserved: paths under " + reservedWorkspaceFolder + "/ are Yumdrake's own"
	}
	return ""
}

// helmRepo reads repo: an https URL without user info, query or fragment. The
// value is not quoted in a message when it may hold user info.
func (p *parser) helmRepo(n *yaml.Node) string {
	value := p.helmWrittenOut(n, "repo")
	if value == "" {
		return ""
	}
	if problem := HelmRepoURLProblem(value); problem != "" {
		if strings.Contains(value, "@") {
			p.add(n.Line, "repo is invalid: %s", problem)
		} else {
			p.add(n.Line, "repo %q is invalid: %s", value, problem)
		}
	}
	return value
}

// helmRepoURLPattern is the one shape of an https chart repository URL:
// https://host[:port][/path], with no user info, query or fragment. The task
// script and the repository API check the same pattern.
var helmRepoURLPattern = regexp.MustCompile(`^https://[A-Za-z0-9.-]+(:[0-9]+)?(/[A-Za-z0-9._~%/-]*)?$`)

// HelmRepoURLProblem says why value is not an acceptable https repository
// URL, or "" when it is. The text never repeats the value.
func HelmRepoURLProblem(value string) string {
	rest, ok := strings.CutPrefix(value, "https://")
	switch {
	case !ok:
		return "expected an https:// URL"
	case len(value) > maxHelmRepoChars:
		return fmt.Sprintf("it is longer than %d characters", maxHelmRepoChars)
	case strings.ContainsAny(value, "?#") || strings.ContainsFunc(value, func(r rune) bool { return unicode.IsSpace(r) || unicode.IsControl(r) }):
		return "it must not have a query, a fragment, spaces or control characters"
	}
	host, _, _ := strings.Cut(rest, "/")
	switch {
	case strings.Contains(host, "@"):
		return "it must not have user info"
	case host == "":
		return "it needs a host"
	case !helmRepoURLPattern.MatchString(value):
		return "it must be https://host[:port][/path], with letters, digits and . _ ~ % - in the host and path"
	}
	return ""
}

// helmVersion reads version: an exact chart version, never a range.
func (p *parser) helmVersion(n *yaml.Node) string {
	value := p.singleLine(n, "version")
	if value != "" && (len(value) > maxHelmVersionChars || !helmVersionPattern.MatchString(value)) {
		p.add(n.Line, "version %q is not an exact chart version: pin one (for example 1.4.2); ranges and latest are refused", value)
	}
	return value
}

// helmValues reads values: at most 20 files inside from, written out.
func (p *parser) helmValues(n *yaml.Node) []string {
	items := p.sequence(n, "values")
	p.limitEntries(n, len(items), "values", MaxHelmValues)
	var values []string
	for _, item := range items {
		path := p.helmWrittenOut(item, "values")
		if path == "" {
			continue
		}
		problem := helmWorkspacePathProblem(path)
		if problem == "" && path == "." {
			problem = "must name a file"
		}
		if problem != "" {
			p.add(item.Line, "values path %q is invalid: it %s", path, problem)
		}
		values = append(values, path)
	}
	return values
}

// helmSet reads set: at most 50 keys written out, each with text that takes
// placeholders (checked again once they are filled in).
func (p *parser) helmSet(n *yaml.Node) map[string]string {
	fields := p.fields(n, "set")
	if fields == nil {
		return nil
	}
	p.limitEntries(n, len(fields), "set", MaxHelmSet)
	set := make(map[string]string, len(fields))
	for _, key := range p.orderedKeys(n) {
		name := key.Value
		if !helmSetKeyPattern.MatchString(name) {
			p.add(key.Line, "set key %s is invalid: use letters, digits and '_', '.', '-', '[', ']', starting with a letter, digit or '_' (at most 253 characters), written out", excerpt(name))
		}
		node := fields[name]
		if node == nil {
			continue
		}
		value := p.plainTemplateText(node, helmSetField+name)
		if names, err := TemplateNames(value); err == nil && len(names) == 0 {
			if problem := helmSetValueProblem(value); problem != "" {
				p.add(node.Line, "%s%s %s", helmSetField, name, problem)
			}
		}
		set[name] = value
	}
	return set
}

// helmSetValueProblem is "" for a value Helm may be given with --set, else
// what is wrong with it (never the value itself).
func helmSetValueProblem(value string) string {
	switch {
	case utf8.RuneCountInString(value) > MaxHelmSetValueChars:
		return fmt.Sprintf("is longer than %d characters", MaxHelmSetValueChars)
	case strings.IndexFunc(value, unicode.IsControl) >= 0:
		return "has a control character"
	}
	return ""
}

// clone copies the step's slices and maps, so filling in a copy leaves the original.
func (h *HelmStep) clone() *HelmStep {
	if h == nil {
		return nil
	}
	out := *h
	out.Values = append([]string(nil), h.Values...)
	out.Set = copyStringMap(h.Set)
	return &out
}

// helmTemplateFields lists the fields of a helm-* step that take placeholders:
// the namespace, the release and the values of set. Map values are copies (see
// templateField.copied); the expansion writes them back by name.
func (s *Step) helmTemplateFields() []templateField {
	h := s.Helm
	if h == nil {
		return nil
	}
	fields := []templateField{{name: "namespace", value: &h.Namespace}, {name: "release", value: &h.Release}}
	for _, key := range sortedStringKeys(h.Set) {
		value := h.Set[key]
		fields = append(fields, templateField{name: helmSetField + key, value: &value, copied: true})
	}
	return fields
}

// expandHelm fills in the placeholders of a copy of the step (see expandWith)
// and reports what could not be filled in.
func (s *Step) expandHelm(cache *templateCache, values map[string]string) []string {
	s.Helm = s.Helm.clone()
	var problems []string
	for _, field := range s.helmTemplateFields() {
		filled, err := field.fill(cache, values)
		if err != nil {
			problems = append(problems, fmt.Sprintf("%s: %v", field.name, err))
			continue
		}
		if field.copied {
			s.Helm.Set[strings.TrimPrefix(field.name, helmSetField)] = filled
		} else {
			*field.value = filled
		}
	}
	return problems
}

// checkHelmExpanded checks a filled-in helm-* step: what the text of the job
// could only check once the values were known.
func (s Step) checkHelmExpanded() []string {
	h := s.Helm
	if h == nil {
		return nil
	}
	var problems []string
	if problem := helmNamespaceProblem(h.Namespace); problem == helmDefaultRefuse {
		problems = append(problems, problem)
	} else if problem != "" {
		problems = append(problems, strings.Replace(problem, " is invalid:", " is invalid once the placeholders are filled in:", 1))
	}
	if !helmReleasePattern.MatchString(h.Release) {
		problems = append(problems, fmt.Sprintf("release %q is invalid once the placeholders are filled in: %s", h.Release, helmReleaseRule))
	}
	for _, key := range sortedStringKeys(h.Set) {
		if problem := helmSetValueProblem(h.Set[key]); problem != "" {
			problems = append(problems, fmt.Sprintf("%s%s %s once the placeholders are filled in", helmSetField, key, problem))
		}
	}
	return problems
}
