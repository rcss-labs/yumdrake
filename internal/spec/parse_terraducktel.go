package spec

import (
	"fmt"
	"regexp"
	"strings"
	"unicode"
	"unicode/utf8"

	"go.yaml.in/yaml/v3"
)

// Limits of the terraducktel-* steps.
const (
	MaxTerraDuckTelVariables     = 50
	MaxTerraDuckTelVariableChars = 4096
	MaxTerraDuckTelTags          = 32
	MaxTerraDuckTelTagKeyChars   = 64
	MaxTerraDuckTelTagValueChars = 255
)

var (
	terraDuckTelConnectionPattern = regexp.MustCompile(`^[a-z0-9][a-z0-9-]{0,62}$`)
	terraDuckTelTagKeyPattern     = regexp.MustCompile(`^[a-z0-9][a-z0-9._-]*[a-z0-9]$`)
	terraDuckTelVariablePattern   = regexp.MustCompile(`^[A-Za-z_][A-Za-z0-9_]{0,127}$`)
)

// terraDuckTelWaitsFromConnection is why timeout is refused on these steps.
const terraDuckTelWaitsFromConnection = "the waits come from the TerraDuckTel connection in Admin"

// refuseTerraDuckTelTimeout reports a timeout on a terraducktel-* step: its
// waits (plan, approval, apply) are set on the connection and pinned in the plan.
func (p *parser) refuseTerraDuckTelTimeout(node *yaml.Node, use string) {
	if node != nil && IsTerraDuckTel(use) {
		p.add(node.Line, "timeout is not allowed on %s steps: %s", use, terraDuckTelWaitsFromConnection)
	}
}

// terraDuckTelStep reads the fields of a terraducktel-* step into
// step.TerraDuckTel. The fields each use does not take were refused before.
func (p *parser) terraDuckTelStep(n *yaml.Node, fields map[string]*yaml.Node, step *Step) {
	t := &TerraDuckTelStep{}
	step.TerraDuckTel = t
	if node := p.require(fields, n, "connection"); node != nil {
		t.Connection = p.matching(node, "connection", terraDuckTelConnectionPattern, "lower-case letters, digits and '-', starting with a letter or digit (at most 63 characters), written out")
	}
	if node := p.require(fields, n, "workspace"); node != nil {
		t.Workspace = p.terraDuckTelWorkspace(node)
	}
	if node := fields["branch"]; node != nil {
		t.Branch = p.template(node, "branch")
		if problem := terraDuckTelBranchProblem(t.Branch); t.Branch != "" && problem != "" && !strings.Contains(t.Branch, "{") {
			p.add(node.Line, "branch %q %s", t.Branch, problem)
		}
	}
	if node := fields["variables"]; node != nil {
		t.Variables = p.terraDuckTelVariables(node)
	}
	if node := fields["secret_variables"]; node != nil {
		t.SecretVariables = p.terraDuckTelSecretVariables(node, fields["variables"], t.Variables)
	}
	if node := fields["allow_destroy"]; node != nil {
		if value := p.boolean(node, "allow_destroy"); value != nil {
			t.AllowDestroy = *value
		}
	}
	if step.Use == UseTerraDuckTelApply {
		t.Approve = parseTerraDuckTelApprove(p, n, fields["approve"])
	}
	if node := fields["expect"]; node != nil {
		t.Expect = p.oneOf(node, "expect", []string{TerraDuckTelExpectNoChanges})
	}
	if node := fields["fail_on"]; node != nil {
		t.FailOn = p.oneOf(node, "fail_on", []string{TerraDuckTelFailOnDrifted})
	}
	if node := fields["max_age"]; node != nil {
		t.MaxAge = p.duration(node, "max_age")
	}
}

// parseTerraDuckTelApprove reads approve: of a terraducktel-apply step (stepNode
// is the step, node its approve value or nil): required, groups and users each
// a list of names, at least one entry in all. Both the parse and the "approve
// required" rule live here, so wiring in the approval engine deletes this one
// function.
//
// TODO(approvals): temporary. The approval engine will own this parse; when
// its contract is on main, replace this function with the engine's parser and
// TerraDuckTelApprove with its type. The YAML shape stays.
func parseTerraDuckTelApprove(p *parser, stepNode, n *yaml.Node) *TerraDuckTelApprove {
	if n == nil {
		p.add(stepNode.Line, "terraducktel-apply needs approve: (groups and/or users) — a person approves between the plan and the apply")
		return nil
	}
	fields := p.fields(n, "approve", "groups", "users")
	if fields == nil {
		return nil
	}
	approve := &TerraDuckTelApprove{}
	read := func(key string) []string {
		node := fields[key]
		if node == nil {
			return nil
		}
		if node.Kind != yaml.SequenceNode {
			p.add(node.Line, "approve.%s must be a list, found %s", key, describe(node))
			return nil
		}
		var names []string
		for _, item := range node.Content {
			p.noteTemplate(item)
			if name := p.text(item, "approve."+key+" entry"); name != "" {
				if strings.IndexFunc(name, unicode.IsControl) >= 0 {
					p.add(item.Line, "approve.%s entry must not contain control characters", key)
				}
				names = append(names, name)
			}
		}
		return names
	}
	approve.Groups = read("groups")
	approve.Users = read("users")
	if len(approve.Groups)+len(approve.Users) == 0 {
		p.add(n.Line, "approve needs at least one group or user")
	}
	return approve
}

// terraDuckTelWorkspace reads workspace: a name (placeholders allowed), or a
// mapping with only tags.
func (p *parser) terraDuckTelWorkspace(n *yaml.Node) TerraDuckTelWorkspace {
	if n.Kind != yaml.MappingNode {
		name := p.template(n, "workspace")
		if strings.IndexFunc(name, unicode.IsControl) >= 0 {
			p.add(n.Line, "workspace must not contain control characters")
		}
		return TerraDuckTelWorkspace{Name: name}
	}
	fields := p.fields(n, "workspace", "tags")
	if fields == nil {
		return TerraDuckTelWorkspace{}
	}
	tagsNode := p.require(fields, n, "tags")
	if tagsNode == nil {
		return TerraDuckTelWorkspace{}
	}
	return TerraDuckTelWorkspace{Tags: p.terraDuckTelTags(tagsNode)}
}

// terraDuckTelTags reads the tags of a workspace selector: at most 32; keys are
// lower-cased (TerraDuckTel does the same, so Team and team are one tag); a
// value may be "" (any value) and may use placeholders.
func (p *parser) terraDuckTelTags(n *yaml.Node) map[string]string {
	fields := p.fields(n, "workspace.tags")
	if fields == nil {
		return nil
	}
	switch {
	case len(fields) < 1:
		p.add(n.Line, "workspace.tags has no entries, at least 1 is required")
	case len(fields) > MaxTerraDuckTelTags:
		p.add(n.Line, "workspace.tags has %d entries, at most %d are allowed", len(fields), MaxTerraDuckTelTags)
	}
	tags := make(map[string]string, len(fields))
	written := map[string]string{} // lower-cased key -> as written
	for _, key := range p.orderedKeys(n) {
		name := key.Value
		lower := strings.ToLower(name)
		switch {
		case utf8.RuneCountInString(lower) > MaxTerraDuckTelTagKeyChars || !terraDuckTelTagKeyPattern.MatchString(lower):
			p.add(key.Line, "workspace tag key %s is invalid: use letters, digits, '.', '_' and '-', starting and ending with a letter or digit (at most %d characters)", excerpt(name), MaxTerraDuckTelTagKeyChars)
			continue
		case written[lower] != "":
			p.add(key.Line, "workspace tag %q repeats tag %q: tag keys are not case sensitive", name, written[lower])
			continue
		}
		written[lower] = name
		node := fields[name]
		if node == nil {
			continue
		}
		value := p.plainTemplateText(node, "workspace tag "+lower)
		if length := utf8.RuneCountInString(value); length > MaxTerraDuckTelTagValueChars {
			p.add(node.Line, "workspace tag %s is %d characters, at most %d are allowed", lower, length, MaxTerraDuckTelTagValueChars)
		}
		if strings.IndexFunc(value, unicode.IsControl) >= 0 {
			p.add(node.Line, "workspace tag %s must not contain control characters", lower)
		}
		tags[lower] = value
	}
	return tags
}

// plainTemplateText reads a value that may be empty and may use placeholders.
func (p *parser) plainTemplateText(n *yaml.Node, context string) string {
	p.noteTemplate(n)
	value := p.plainString(n, context)
	if _, err := ParseTemplate(value); err != nil {
		p.add(n.Line, "%s %q is invalid: %v", context, value, err)
	}
	return value
}

// terraDuckTelVariables reads variables: at most 50 names to text of at most
// 4096 characters (checked again once the placeholders are filled in).
func (p *parser) terraDuckTelVariables(n *yaml.Node) map[string]string {
	fields := p.fields(n, "variables")
	if fields == nil {
		return nil
	}
	p.limitEntries(n, len(fields), "variables", MaxTerraDuckTelVariables)
	variables := make(map[string]string, len(fields))
	for _, key := range p.orderedKeys(n) {
		name := key.Value
		if !terraDuckTelVariablePattern.MatchString(name) {
			p.add(key.Line, "variable name %s is invalid: use letters, digits and '_', starting with a letter or '_' (at most 128 characters)", excerpt(name))
		}
		node := fields[name]
		if node == nil {
			continue
		}
		value := p.plainTemplateText(node, "variable "+name)
		if names, err := TemplateNames(value); err == nil && len(names) == 0 {
			if length := utf8.RuneCountInString(value); length > MaxTerraDuckTelVariableChars {
				p.add(node.Line, "variable %s is %d characters, at most %d are allowed", name, length, MaxTerraDuckTelVariableChars)
			}
		}
		variables[name] = value
	}
	return variables
}

// terraDuckTelSecretVariables reads secret_variables: a variable name to the
// name of a Yumdrake secret (no placeholders). A name may not also be in
// variables.
func (p *parser) terraDuckTelSecretVariables(n, variablesNode *yaml.Node, variables map[string]string) map[string]string {
	fields := p.fields(n, "secret_variables")
	if fields == nil {
		return nil
	}
	p.limitEntries(n, len(fields), "secret_variables", MaxTerraDuckTelVariables)
	secrets := make(map[string]string, len(fields))
	for _, key := range p.orderedKeys(n) {
		name := key.Value
		if !terraDuckTelVariablePattern.MatchString(name) {
			p.add(key.Line, "variable name %s is invalid: use letters, digits and '_', starting with a letter or '_' (at most 128 characters)", excerpt(name))
		}
		if _, clash := variables[name]; clash && variablesNode != nil {
			p.add(key.Line, "%q is set by both variables and secret_variables", name)
		}
		node := fields[name]
		if node == nil {
			continue
		}
		value := p.plainString(node, "secret name for "+name)
		if !secretNamePattern.MatchString(value) {
			p.add(node.Line, "secret name %s is invalid: use lower-case letters, digits and underscores, starting with a letter (placeholders are not filled in here)", excerpt(value))
			continue
		}
		secrets[name] = value
	}
	return secrets
}

// terraDuckTelBranchProblem is "" for a branch or tag name, else what is wrong.
func terraDuckTelBranchProblem(branch string) string { return RefProblem(branch) }

// clone copies the step's maps, so filling in a copy leaves the original.
func (t *TerraDuckTelStep) clone() *TerraDuckTelStep {
	if t == nil {
		return nil
	}
	out := *t
	out.Workspace.Tags = copyStringMap(t.Workspace.Tags)
	out.Variables = copyStringMap(t.Variables)
	out.SecretVariables = copyStringMap(t.SecretVariables)
	if t.Approve != nil {
		approve := TerraDuckTelApprove{Groups: append([]string(nil), t.Approve.Groups...), Users: append([]string(nil), t.Approve.Users...)}
		out.Approve = &approve
	}
	return &out
}

func copyStringMap(in map[string]string) map[string]string {
	if in == nil {
		return nil
	}
	out := make(map[string]string, len(in))
	for key, value := range in {
		out[key] = value
	}
	return out
}

const (
	terraDuckTelTagField      = "workspace tag "
	terraDuckTelVariableField = "variable "
)

// terraDuckTelTemplateFields lists the fields of a terraducktel-* step that
// take placeholders: the workspace name and tag values, the branch and the
// values of variables. Map values are copies (see templateField.copied); the
// expansion writes them back by name.
func (s *Step) terraDuckTelTemplateFields() []templateField {
	t := s.TerraDuckTel
	if t == nil {
		return nil
	}
	var fields []templateField
	if t.Workspace.Name != "" {
		fields = append(fields, templateField{name: "workspace", value: &t.Workspace.Name})
	}
	for _, key := range sortedStringKeys(t.Workspace.Tags) {
		value := t.Workspace.Tags[key]
		fields = append(fields, templateField{name: terraDuckTelTagField + key, value: &value, copied: true})
	}
	if t.Branch != "" {
		fields = append(fields, templateField{name: "branch", value: &t.Branch})
	}
	for _, name := range sortedStringKeys(t.Variables) {
		value := t.Variables[name]
		fields = append(fields, templateField{name: terraDuckTelVariableField + name, value: &value, copied: true})
	}
	return fields
}

// expandTerraDuckTel fills in the placeholders of a copy of the step (see
// expandWith) and reports what could not be filled in.
func (s *Step) expandTerraDuckTel(cache *templateCache, values map[string]string) []string {
	s.TerraDuckTel = s.TerraDuckTel.clone()
	var problems []string
	for _, field := range s.terraDuckTelTemplateFields() {
		filled, err := field.fill(cache, values)
		if err != nil {
			problems = append(problems, fmt.Sprintf("%s: %v", field.name, err))
			continue
		}
		switch {
		case !field.copied:
			*field.value = filled
		case strings.HasPrefix(field.name, terraDuckTelTagField):
			s.TerraDuckTel.Workspace.Tags[strings.TrimPrefix(field.name, terraDuckTelTagField)] = filled
		default:
			s.TerraDuckTel.Variables[strings.TrimPrefix(field.name, terraDuckTelVariableField)] = filled
		}
	}
	return problems
}

// checkTerraDuckTelExpanded checks a filled-in terraducktel-* step: what the
// text of the job could only check once the values were known.
func (s Step) checkTerraDuckTelExpanded() []string {
	t := s.TerraDuckTel
	if t == nil {
		return nil
	}
	var problems []string
	if t.Workspace.Tags == nil {
		switch {
		case t.Workspace.Name == "":
			problems = append(problems, "workspace is empty once the placeholders are filled in")
		case strings.IndexFunc(t.Workspace.Name, unicode.IsControl) >= 0:
			problems = append(problems, "workspace has a control character once the placeholders are filled in")
		}
	}
	for _, key := range sortedStringKeys(t.Workspace.Tags) {
		value := t.Workspace.Tags[key]
		if length := utf8.RuneCountInString(value); length > MaxTerraDuckTelTagValueChars {
			problems = append(problems, fmt.Sprintf("workspace tag %s is %d characters once the placeholders are filled in, at most %d are allowed", key, length, MaxTerraDuckTelTagValueChars))
		}
		if strings.IndexFunc(value, unicode.IsControl) >= 0 {
			problems = append(problems, fmt.Sprintf("workspace tag %s has a control character once the placeholders are filled in", key))
		}
	}
	if t.Branch != "" {
		if problem := RefProblem(t.Branch); problem != "" {
			problems = append(problems, fmt.Sprintf("branch %q %s once the placeholders are filled in", t.Branch, problem))
		}
	}
	for _, name := range sortedStringKeys(t.Variables) {
		if length := utf8.RuneCountInString(t.Variables[name]); length > MaxTerraDuckTelVariableChars {
			problems = append(problems, fmt.Sprintf("variable %s is %d characters once the placeholders are filled in, at most %d are allowed", name, length, MaxTerraDuckTelVariableChars))
		}
	}
	return problems
}

// terraDuckTelFieldPaths lists the nested keys of the terraducktel-* fields,
// for KnownFields, under prefix ("steps[]." and so on).
func terraDuckTelFieldPaths(prefix string) []string {
	return []string{
		prefix + "variables.*", prefix + "secret_variables.*",
		prefix + "workspace.tags", prefix + "workspace.tags.*",
		prefix + "approve.groups", prefix + "approve.users",
	}
}
