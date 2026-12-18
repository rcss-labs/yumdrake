package spec

import (
	"fmt"
	"regexp"
	"strconv"
	"strings"

	"go.yaml.in/yaml/v3"
)

// Limits of the eks-* steps.
const (
	maxEKSAddonVersionChars = 128
	// maxEKSTimeout bounds the wait for one update.
	maxEKSTimeout = maxRunCodeTimeout
)

var (
	eksNodegroupPattern         = regexp.MustCompile(`^[0-9A-Za-z][A-Za-z0-9_-]{0,62}$`)
	eksKubernetesVersionPattern = regexp.MustCompile(`^1\.[0-9]{1,3}$`)
	eksReleaseVersionPattern    = regexp.MustCompile(`^[0-9]+\.[0-9]+\.[0-9]+-[0-9A-Za-z]{1,40}$`)
	eksAddonPattern             = regexp.MustCompile(`^[a-z0-9][a-z0-9_.-]{0,99}$`)
	// eksAddonVersionPattern is an exact add-on version: no range and no "latest".
	eksAddonVersionPattern = regexp.MustCompile(`^v?[0-9]+\.[0-9]+\.[0-9]+(-[0-9A-Za-z.-]+)?(\+[0-9A-Za-z.-]+)?$`)
)

const (
	eksNodegroupRule         = "letters, digits, '-' and '_', starting with a letter or digit (at most 63 characters)"
	eksKubernetesVersionRule = `a Kubernetes minor version such as "1.30"`
	eksReleaseVersionRule    = "an AMI release version such as 1.30.4-20241109"
	eksAddonRule             = "lower-case letters, digits, '.', '_' and '-', starting with a letter or digit (at most 100 characters)"
	eksAddonVersionRule      = "an exact add-on version such as v1.18.3-eksbuild.1; ranges and latest are refused"

	eksFilledIn       = " once the placeholders are filled in"
	eksMaxAtLeastOne  = "a node group's max must be at least 1"
	eksSizeOrderRule  = "min must not be above desired, nor desired above max"
	eksOverwriteFlag  = "allow_overwrite"
	eksResolveConflct = "resolve_conflicts"
)

// eksStep reads the fields of an eks-* step into step.EKS. The fields each
// use does not take were refused before (see stepFieldUses), so a field that
// is not in fields here is simply not given.
func (p *parser) eksStep(n *yaml.Node, fields map[string]*yaml.Node, step *Step) {
	e := &EKSStep{}
	step.EKS = e
	if node := p.require(fields, n, "run_in"); node != nil {
		step.RunIn = p.runIn(node, step)
	}
	if node := p.require(fields, n, "cluster"); node != nil {
		e.Cluster = p.matching(node, "cluster", helmClusterPattern, "an EKS cluster name: letters, digits, '-' and '_', starting with a letter or digit (at most 100 characters), written out")
	}
	switch step.Use {
	case ActionEKSNodegroup:
		p.eksNodegroupStep(n, fields, step, e)
	case ActionEKSAddon:
		p.eksAddonStep(n, fields, step, e)
	}
}

func (p *parser) eksNodegroupStep(n *yaml.Node, fields map[string]*yaml.Node, step *Step, e *EKSStep) {
	if node := p.require(fields, n, "nodegroup"); node != nil {
		e.Nodegroup = p.eksText(node, "nodegroup", eksNodegroupPattern, eksNodegroupRule, 0, "")
	}
	step.Do = p.oneOf(p.require(fields, n, "do"), "do", actionDo[step.Use])
	p.refuseFieldsOfOtherDo(fields, step)
	switch step.Do {
	case EKSUpdateVersion:
		if node := fields["kubernetes_version"]; node != nil {
			e.KubernetesVersion = p.eksText(node, "kubernetes_version", eksKubernetesVersionPattern, eksKubernetesVersionRule, 0, `"1.30"`)
		}
		if node := fields["release_version"]; node != nil {
			e.ReleaseVersion = p.eksText(node, "release_version", eksReleaseVersionPattern, eksReleaseVersionRule, 0, "")
		}
		if fields["kubernetes_version"] == nil && fields["release_version"] == nil {
			p.add(n.Line, "step %q has do: update-version but needs kubernetes_version or release_version", step.Name)
		}
	case EKSScale:
		step.Min = p.groupSize(fields["min"], "min")
		step.Max = p.groupSize(fields["max"], "max")
		step.Desired = p.groupSize(fields["desired"], "desired")
		if fields["min"] == nil && fields["max"] == nil && fields["desired"] == nil {
			p.add(n.Line, "step %q has do: scale but none of min, max, desired", step.Name)
			return
		}
		for _, problem := range eksSizeProblems(step.Min, step.Max, step.Desired, "") {
			p.add(n.Line, "step %q: %s", step.Name, problem)
		}
	}
}

func (p *parser) eksAddonStep(n *yaml.Node, fields map[string]*yaml.Node, step *Step, e *EKSStep) {
	if node := p.require(fields, n, "addon"); node != nil {
		e.Addon = p.eksText(node, "addon", eksAddonPattern, eksAddonRule, 0, "")
	}
	if node := p.require(fields, n, "version"); node != nil {
		e.Version = p.eksText(node, "version", eksAddonVersionPattern, eksAddonVersionRule, maxEKSAddonVersionChars, `"1.2.3"`)
	}
	if node := fields[eksResolveConflct]; node != nil {
		e.ResolveConflicts = p.oneOf(node, eksResolveConflct, []string{EKSConflictsNone, EKSConflictsPreserve, EKSConflictsOverwrite})
	}
	overwrite := e.ResolveConflicts == EKSConflictsOverwrite
	node := fields[eksOverwriteFlag]
	if node != nil {
		value := p.boolean(node, eksOverwriteFlag)
		switch {
		case !overwrite:
			p.add(node.Line, "%s is only allowed with %s: overwrite, but step %q has %s: %s", eksOverwriteFlag, eksResolveConflct, step.Name, eksResolveConflct, e.EffectiveResolveConflicts())
		case value != nil && !*value:
			p.add(node.Line, "%s: overwrite needs allow_overwrite: true: it replaces settings of the add-on that were changed outside Yumdrake", eksResolveConflct)
		case value != nil:
			e.AllowOverwrite = true
		}
	} else if overwrite {
		p.add(n.Line, "step %q has %s: overwrite but not allow_overwrite: true: overwrite replaces settings of the add-on that were changed outside Yumdrake", step.Name, eksResolveConflct)
	}
}

// eksText reads a field that takes placeholders and is one of the eks
// patterns once written out. quoteExample, when set, says the field is text
// that YAML would read as a number if left unquoted (a version).
func (p *parser) eksText(n *yaml.Node, context string, pattern *regexp.Regexp, rule string, maxChars int, quoteExample string) string {
	if quoteExample != "" && n.Kind == yaml.ScalarNode && n.ShortTag() != "!!str" && n.ShortTag() != "!!null" {
		p.add(n.Line, "%s %s is a number, not text: write it in quotes, for example %s", context, n.Value, quoteExample)
		return ""
	}
	value := p.template(n, context)
	if value != "" && !strings.Contains(value, "{") {
		if problem := eksFieldProblem(context, value, pattern, rule, maxChars, ""); problem != "" {
			p.add(n.Line, "%s", problem)
		}
	}
	return value
}

// eksFieldProblem is "" for a value that matches the pattern, else what is
// wrong with it; suffix goes after "is invalid".
func eksFieldProblem(context, value string, pattern *regexp.Regexp, rule string, maxChars int, suffix string) string {
	if (maxChars == 0 || len(value) <= maxChars) && pattern.MatchString(value) {
		return ""
	}
	return fmt.Sprintf("%s %q is invalid%s: expected %s", context, value, suffix, rule)
}

// eksSizeProblems checks the min, max and desired of a scale step that are
// whole numbers (the others are placeholders or not given): max is at least 1
// and min <= desired <= max. suffix goes at the end of each problem.
func eksSizeProblems(minimum, maximum, desired, suffix string) []string {
	numbers := map[string]int{}
	for name, text := range map[string]string{"min": minimum, "max": maximum, "desired": desired} {
		if number, err := strconv.Atoi(text); err == nil && number >= 0 && number <= MaxGroupSize {
			numbers[name] = number
		}
	}
	var problems []string
	if number, ok := numbers["max"]; ok && number == 0 {
		problems = append(problems, eksMaxAtLeastOne+suffix)
	}
	for _, pair := range [][2]string{{"min", "desired"}, {"desired", "max"}, {"min", "max"}} {
		low, haveLow := numbers[pair[0]]
		high, haveHigh := numbers[pair[1]]
		if haveLow && haveHigh && low > high {
			problems = append(problems, fmt.Sprintf("%s %d is above %s %d%s: %s", pair[0], low, pair[1], high, suffix, eksSizeOrderRule))
		}
	}
	return problems
}

// eksTemplateFields lists the fields of an eks-* step that take placeholders.
// They point into the step's EKS block and its sizes.
func (s *Step) eksTemplateFields() []templateField {
	e := s.EKS
	if e == nil {
		return nil
	}
	switch s.Use {
	case ActionEKSNodegroup:
		fields := []templateField{{name: "nodegroup", value: &e.Nodegroup}}
		if s.Do == EKSScale {
			return append(fields,
				templateField{name: "min", value: &s.Min}, templateField{name: "max", value: &s.Max}, templateField{name: "desired", value: &s.Desired})
		}
		return append(fields,
			templateField{name: "kubernetes_version", value: &e.KubernetesVersion}, templateField{name: "release_version", value: &e.ReleaseVersion})
	case ActionEKSAddon:
		return []templateField{{name: "addon", value: &e.Addon}, {name: "version", value: &e.Version}}
	}
	return nil
}

// checkEKSExpanded checks a filled-in eks-* step: what the text of the job
// could only check once the values were known.
func (s Step) checkEKSExpanded() []string {
	e := s.EKS
	if e == nil {
		return nil
	}
	var problems []string
	add := func(problem string) {
		if problem != "" {
			problems = append(problems, problem)
		}
	}
	switch s.Use {
	case ActionEKSNodegroup:
		add(eksFieldProblem("nodegroup", e.Nodegroup, eksNodegroupPattern, eksNodegroupRule, 0, eksFilledIn))
		switch s.Do {
		case EKSUpdateVersion:
			if e.KubernetesVersion == "" && e.ReleaseVersion == "" {
				problems = append(problems, "update-version needs kubernetes_version or release_version, but both are empty"+eksFilledIn)
			}
			if e.KubernetesVersion != "" {
				add(eksFieldProblem("kubernetes_version", e.KubernetesVersion, eksKubernetesVersionPattern, eksKubernetesVersionRule, 0, eksFilledIn))
			}
			if e.ReleaseVersion != "" {
				add(eksFieldProblem("release_version", e.ReleaseVersion, eksReleaseVersionPattern, eksReleaseVersionRule, 0, eksFilledIn))
			}
		case EKSScale:
			if s.Min == "" && s.Max == "" && s.Desired == "" {
				problems = append(problems, "scale needs at least one of min, max, desired, but all are empty"+eksFilledIn)
			}
			problems = append(problems, s.checkGroupSizes()...)
			if s.Max == "0" {
				problems = append(problems, eksMaxAtLeastOne+eksFilledIn)
			}
		}
	case ActionEKSAddon:
		add(eksFieldProblem("addon", e.Addon, eksAddonPattern, eksAddonRule, 0, eksFilledIn))
		add(eksFieldProblem("version", e.Version, eksAddonVersionPattern, eksAddonVersionRule, maxEKSAddonVersionChars, eksFilledIn))
	}
	return problems
}
