package spec

import (
	"fmt"
	"regexp"
	"strings"

	"go.yaml.in/yaml/v3"
)

// Limits of the k8s-* steps.
const (
	MaxK8sReplicas  = 1000
	MaxK8sWorkloads = 20
	MaxK8sSelector  = 10
	maxK8sNameChars = 253
)

var (
	// k8sNamePattern is a DNS-1123 subdomain, the shape of most Kubernetes object names.
	k8sNamePattern      = regexp.MustCompile(`^[a-z0-9]([-a-z0-9]*[a-z0-9])?(\.[a-z0-9]([-a-z0-9]*[a-z0-9])?)*$`)
	k8sConditionPattern = regexp.MustCompile(`^[A-Z][A-Za-z0-9]{0,62}$`)
	k8sLabelPattern     = regexp.MustCompile(`^[A-Za-z0-9]([-A-Za-z0-9_.]{0,61}[A-Za-z0-9])?$`)
)

const (
	k8sNameRule      = "use lower-case letters, digits, '-' and '.', starting and ending with a letter or digit (at most 253 characters)"
	k8sDefaultRefuse = "namespace default is refused: name the namespace the step works in"
)

// k8sWorkloadKinds are the kinds k8s-wait takes without a condition; job and
// pod need one.
var (
	k8sRolloutKinds = []string{K8sDeployment, K8sStatefulSet, K8sDaemonSet}
	k8sWaitKinds    = []string{K8sDeployment, K8sStatefulSet, K8sDaemonSet, K8sJobKind, K8sPod}
	k8sScaleKinds   = []string{K8sDeployment, K8sStatefulSet, K8sHPA}
)

// k8sNameProblem is "" for an object name, else what is wrong with it.
func k8sNameProblem(context, name string) string {
	if len(name) > maxK8sNameChars || !k8sNamePattern.MatchString(name) {
		return fmt.Sprintf("%s %q is invalid: %s", context, name, k8sNameRule)
	}
	return ""
}

// k8sStep reads the fields of a k8s-* step into step.K8s. The fields each use
// does not take were refused before (see stepFieldUses), so a field that is not
// in fields here is simply not given.
func (p *parser) k8sStep(n *yaml.Node, fields map[string]*yaml.Node, step *Step) {
	k := &K8sStep{}
	step.K8s = k
	if node := p.require(fields, n, "run_in"); node != nil {
		step.RunIn = p.runIn(node, step)
	}
	if node := p.require(fields, n, "cluster"); node != nil {
		k.Cluster = p.matching(node, "cluster", helmClusterPattern, "an EKS cluster name: letters, digits, '-' and '_', starting with a letter or digit (at most 100 characters), written out")
	}
	if node := p.require(fields, n, "namespace"); node != nil {
		k.Namespace = p.template(node, "namespace")
		if k.Namespace != "" && !strings.Contains(k.Namespace, "{") {
			if problem := namespaceProblem(k.Namespace, k8sDefaultRefuse); problem != "" {
				p.add(node.Line, "%s", problem)
			}
		}
	}
	switch step.Use {
	case ActionK8sJob:
		p.k8sJob(n, fields, step, k)
	case ActionK8sRestart:
		if node := p.require(fields, n, "workload"); node != nil {
			k.Workload, _ = p.k8sWorkload(node, "workload", k8sRolloutKinds)
		}
	case ActionK8sScale:
		p.k8sScale(n, fields, k)
	case ActionK8sWait:
		p.k8sWait(n, fields, k)
	case ActionK8sShutdown, ActionK8sResume:
		if node := fields["selector"]; node != nil {
			k.Selector = p.k8sSelector(node)
		}
	case ActionK8sApply:
		p.k8sApply(n, fields, step, k)
	case ActionK8sCronJob:
		p.k8sCronJob(n, fields, k)
	}
}

// namespaceProblem is "" for a namespace a step may work in, else what is
// wrong. "default" is refused with the message defaultRefuse.
func namespaceProblem(namespace, defaultRefuse string) string {
	switch {
	case namespace == "default":
		return defaultRefuse
	case !helmNamespacePattern.MatchString(namespace):
		return fmt.Sprintf("namespace %q is invalid: %s", namespace, helmNamespaceRule)
	}
	return ""
}

// k8sName reads an object name that takes placeholders; one without them is
// checked now, the others once filled in.
func (p *parser) k8sName(n *yaml.Node, context string) string {
	value := p.template(n, context)
	if value != "" && !strings.Contains(value, "{") {
		if problem := k8sNameProblem(context, value); problem != "" {
			p.add(n.Line, "%s", problem)
		}
	}
	return value
}

// k8sWorkload reads "<kind>/<name>": the kind (written out, lower case) must
// be one of kinds. It returns the text and the kind ("" when it is wrong).
func (p *parser) k8sWorkload(n *yaml.Node, context string, kinds []string) (string, string) {
	value := p.template(n, context)
	if value == "" {
		return "", ""
	}
	kind, name, found := strings.Cut(value, "/")
	if !found {
		p.add(n.Line, "%s %q is invalid: expected kind/name, such as deployment/api", context, value)
		return value, ""
	}
	if !contains(kinds, kind) {
		p.add(n.Line, "%s kind %q is invalid: must be one of %s (lower case, written out)", context, kind, strings.Join(kinds, ", "))
		return value, ""
	}
	if name == "" {
		p.add(n.Line, "%s %q is invalid: expected kind/name, such as deployment/api", context, value)
	} else if !strings.Contains(name, "{") {
		if problem := k8sNameProblem(context+" name", name); problem != "" {
			p.add(n.Line, "%s", problem)
		}
	}
	return value, kind
}

func (p *parser) k8sJob(n *yaml.Node, fields map[string]*yaml.Node, step *Step, k *K8sStep) {
	manifestNode, cronNode, fromNode := fields["manifest"], fields["from_cronjob"], fields["from"]
	switch {
	case manifestNode != nil && cronNode != nil, manifestNode == nil && cronNode == nil:
		p.add(n.Line, "step %q needs exactly one of manifest and from_cronjob", step.Name)
		return
	case cronNode != nil:
		k.FromCronJob = p.k8sName(cronNode, "from_cronjob")
		if fromNode != nil {
			p.add(fromNode.Line, "from is only allowed with a manifest: step %q starts a Job from a CronJob and reads nothing from the workspace", step.Name)
		}
		return
	}
	k.Manifest = p.helmWrittenOut(manifestNode, "manifest")
	if k.Manifest != "" {
		problem := helmWorkspacePathProblem(k.Manifest)
		if problem == "" && !strings.HasSuffix(k.Manifest, ".yaml") && !strings.HasSuffix(k.Manifest, ".yml") {
			problem = "must be a .yaml or .yml file"
		}
		if problem != "" {
			p.add(manifestNode.Line, "manifest %q is invalid: it %s", k.Manifest, problem)
		}
	}
	p.k8sFrom(n, fromNode, step, "reads the Job manifest from the workspace")
}

// k8sFrom reads the required from: of a step that reads files from the workspace.
func (p *parser) k8sFrom(n, fromNode *yaml.Node, step *Step, why string) {
	if fromNode == nil {
		p.add(n.Line, "from is required: step %q %s", step.Name, why)
		return
	}
	step.From = p.workspacePath(fromNode, "from")
}

func (p *parser) k8sScale(n *yaml.Node, fields map[string]*yaml.Node, k *K8sStep) {
	node := p.require(fields, n, "workload")
	if node == nil {
		return
	}
	var kind string
	k.Workload, kind = p.k8sWorkload(node, "workload", k8sScaleKinds)
	if kind == "" {
		return
	}
	intField := func(key string, minimum int) *int {
		if fields[key] == nil {
			return nil
		}
		value := p.integer(fields[key], key, minimum, MaxK8sReplicas)
		return &value
	}
	if kind != K8sHPA {
		for _, key := range []string{"min", "max"} {
			if fields[key] != nil {
				p.add(fields[key].Line, "%s is only allowed with an hpa workload: %s sets replicas", key, kind)
			}
		}
		if p.require(fields, n, "replicas") != nil {
			k.Replicas = intField("replicas", 0)
		}
		return
	}
	if fields["replicas"] != nil {
		p.add(fields["replicas"].Line, "replicas is not allowed with an hpa workload: give min, max or both")
	}
	k.Min, k.Max = intField("min", 1), intField("max", 1)
	switch {
	case k.Min == nil && k.Max == nil:
		p.add(n.Line, "an hpa workload needs min or max")
	case k.Min != nil && k.Max != nil && *k.Min > *k.Max:
		p.add(fields["min"].Line, "min %d is above max %d", *k.Min, *k.Max)
	}
}

func (p *parser) k8sWait(n *yaml.Node, fields map[string]*yaml.Node, k *K8sStep) {
	if node := fields["condition"]; node != nil {
		k.Condition = p.matching(node, "condition", k8sConditionPattern, "a condition name such as Available, Ready or Complete")
	}
	node := p.require(fields, n, "workloads")
	if node == nil {
		return
	}
	items := p.sequence(node, "workloads")
	p.limitEntries(node, len(items), "workloads", MaxK8sWorkloads)
	for _, item := range items {
		value, kind := p.k8sWorkload(item, "workloads item", k8sWaitKinds)
		if (kind == K8sJobKind || kind == K8sPod) && k.Condition == "" {
			p.add(item.Line, "workloads item %q needs condition: a %s has no rollout to wait for", value, kind)
		}
		k.Workloads = append(k.Workloads, value)
	}
}

func (p *parser) k8sApply(n *yaml.Node, fields map[string]*yaml.Node, step *Step, k *K8sStep) {
	p.k8sFrom(n, fields["from"], step, "reads the manifests from the workspace")
	if node := fields["manifests"]; node != nil {
		k.Manifests = p.helmWrittenOut(node, "manifests")
		if problem := helmWorkspacePathProblem(k.Manifests); k.Manifests != "" && problem != "" {
			p.add(node.Line, "manifests %q is invalid: it %s", k.Manifests, problem)
		}
	}
	if node := fields["kustomize"]; node != nil {
		if value := p.boolean(node, "kustomize"); value != nil {
			k.Kustomize = *value
		}
	}
	if node := fields["allow_prune"]; node != nil {
		if value := p.boolean(node, "allow_prune"); value != nil {
			k.AllowPrune = *value
		}
	}
	if node := fields["expect"]; node != nil {
		step.Expect = p.text(node, "expect")
		if step.Expect != "" && step.Expect != ExpectNoChanges {
			p.add(node.Line, "expect %q is invalid: the only value is %s", step.Expect, ExpectNoChanges)
		}
	}
}

func (p *parser) k8sCronJob(n *yaml.Node, fields map[string]*yaml.Node, k *K8sStep) {
	if node := p.require(fields, n, "cronjob"); node != nil {
		k.CronJob = p.k8sName(node, "cronjob")
	}
	if node := p.require(fields, n, "do"); node != nil {
		k.Do = p.oneOf(node, "do", []string{K8sCronJobSuspend, K8sCronJobResume, K8sCronJobTrigger})
	}
	if node := fields["wait"]; node != nil {
		if value := p.boolean(node, "wait"); value != nil {
			k.Wait = *value
			if k.Do != "" && k.Do != K8sCronJobTrigger {
				p.add(node.Line, "wait is only allowed with do: %s", K8sCronJobTrigger)
			}
		}
	}
}

// k8sSelector reads selector: 1 to 10 equality-based requirements, written out.
func (p *parser) k8sSelector(n *yaml.Node) string {
	value := p.singleLine(n, "selector")
	if value == "" {
		return ""
	}
	if problem := K8sSelectorProblem(value); problem != "" {
		p.add(n.Line, "selector is invalid: %s", problem)
	}
	return value
}

// K8sSelectorProblem is "" for an equality-based label selector of 1 to 10
// comma-separated key=value, key==value or key!=value requirements (a value
// may be empty), else what is wrong. Set-based forms and bare keys are refused.
// The text never repeats the selector.
func K8sSelectorProblem(selector string) string {
	if strings.ContainsAny(selector, "{}") {
		return "it is written out: it takes no placeholders"
	}
	parts := strings.Split(selector, ",")
	if len(parts) > MaxK8sSelector {
		return fmt.Sprintf("it has %d requirements, at most %d are allowed", len(parts), MaxK8sSelector)
	}
	for i, part := range parts {
		key, value, ok := splitK8sRequirement(part)
		if !ok {
			return fmt.Sprintf("requirement %d must be key=value, key==value or key!=value (set-based forms are not supported)", i+1)
		}
		if !k8sLabelKeyValid(key) {
			return fmt.Sprintf("requirement %d has an invalid label key: an optional DNS-subdomain prefix and '/', then a name of letters, digits, '-', '_' and '.' (at most 63 characters)", i+1)
		}
		if value != "" && !k8sLabelPattern.MatchString(value) {
			return fmt.Sprintf("requirement %d has an invalid value: empty, or letters, digits, '-', '_' and '.' (at most 63 characters)", i+1)
		}
	}
	return ""
}

// splitK8sRequirement splits key=value, key==value or key!=value.
func splitK8sRequirement(part string) (key, value string, ok bool) {
	if key, value, ok = strings.Cut(part, "!="); ok {
		return key, value, true
	}
	if key, value, ok = strings.Cut(part, "=="); ok {
		return key, value, true
	}
	return strings.Cut(part, "=")
}

func k8sLabelKeyValid(key string) bool {
	prefix, name, hasPrefix := strings.Cut(key, "/")
	if !hasPrefix {
		name = key
	} else if len(prefix) > maxK8sNameChars || !k8sNamePattern.MatchString(prefix) {
		return false
	}
	return k8sLabelPattern.MatchString(name)
}

// clone copies the step's slices, so filling in a copy leaves the original.
func (k *K8sStep) clone() *K8sStep {
	if k == nil {
		return nil
	}
	out := *k
	out.Workloads = append([]string(nil), k.Workloads...)
	return &out
}

// k8sTemplateFields lists the fields of a k8s-* step that take placeholders.
func (s *Step) k8sTemplateFields() []templateField {
	k := s.K8s
	if k == nil {
		return nil
	}
	fields := []templateField{{name: "namespace", value: &k.Namespace}}
	if k.FromCronJob != "" {
		fields = append(fields, templateField{name: "from_cronjob", value: &k.FromCronJob})
	}
	if k.Workload != "" {
		fields = append(fields, templateField{name: "workload", value: &k.Workload})
	}
	for i := range k.Workloads {
		fields = append(fields, templateField{name: fmt.Sprintf("workloads[%d]", i), value: &k.Workloads[i]})
	}
	if k.CronJob != "" {
		fields = append(fields, templateField{name: "cronjob", value: &k.CronJob})
	}
	return fields
}

// expandK8s fills in the placeholders of a copy of the step (see expandWith)
// and reports what could not be filled in.
func (s *Step) expandK8s(cache *templateCache, values map[string]string) []string {
	s.K8s = s.K8s.clone()
	var problems []string
	for _, field := range s.k8sTemplateFields() {
		filled, err := field.fill(cache, values)
		if err != nil {
			problems = append(problems, fmt.Sprintf("%s: %v", field.name, err))
			continue
		}
		*field.value = filled
	}
	return problems
}

// checkK8sExpanded checks a filled-in k8s-* step: what the text of the job
// could only check once the values were known.
func (s Step) checkK8sExpanded() []string {
	k := s.K8s
	if k == nil {
		return nil
	}
	var problems []string
	if problem := namespaceProblem(k.Namespace, k8sDefaultRefuse); problem == k8sDefaultRefuse {
		problems = append(problems, problem)
	} else if problem != "" {
		problems = append(problems, strings.Replace(problem, " is invalid:", " is invalid once the placeholders are filled in:", 1))
	}
	name := func(context, value string) {
		if problem := k8sNameProblem(context, value); problem != "" {
			problems = append(problems, strings.Replace(problem, " is invalid:", " is invalid once the placeholders are filled in:", 1))
		}
	}
	workload := func(context, value string) {
		_, objectName, _ := strings.Cut(value, "/")
		name(context+" name", objectName)
	}
	if k.FromCronJob != "" {
		name("from_cronjob", k.FromCronJob)
	}
	if k.Workload != "" {
		workload("workload", k.Workload)
	}
	for _, item := range k.Workloads {
		workload("workloads item", item)
	}
	if k.CronJob != "" {
		name("cronjob", k.CronJob)
	}
	return problems
}
