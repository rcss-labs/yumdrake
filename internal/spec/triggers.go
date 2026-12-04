package spec

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"regexp"
	"sort"

	"go.yaml.in/yaml/v3"
)

// Kinds of trigger.
const (
	TriggerNewVersion = "new-version"
	TriggerWebhook    = "webhook"
)

// MaxTriggersPerJob is how many triggers one job may declare.
const MaxTriggersPerJob = 5

var (
	triggerKinds  = []string{TriggerNewVersion, TriggerWebhook}
	triggerFields = []string{"name", "on", "group", "match", "environment", "secret", "allow_approval", "inputs"}
)

// Trigger starts a run of the job without a person pressing Run. It does
// nothing until a person who may run the job in its environment switches it on.
type Trigger struct {
	Name string `json:"name"`
	On   string `json:"on"`
	// Group and Match belong to new-version: the group whose services are
	// watched, and the regular expression the whole version must match ("" means
	// the service's own versions.pattern).
	Group string `json:"group,omitempty"`
	Match string `json:"match,omitempty"`
	// Environment is the one environment the trigger starts runs in.
	Environment string `json:"environment"`
	// Secret, for webhook, is the name of the stored secret that signs requests.
	Secret string `json:"secret,omitempty"`
	// AllowApproval lets the trigger start runs that then wait for approval.
	AllowApproval bool `json:"allow_approval,omitempty"`
	// Inputs are the values of the job's inputs, as text.
	Inputs map[string]string `json:"inputs,omitempty"`
	Line   int               `json:"line,omitempty"`
}

// Trigger looks a trigger up by name.
func (j Job) Trigger(name string) (Trigger, bool) {
	for _, trigger := range j.Triggers {
		if trigger.Name == name {
			return trigger, true
		}
	}
	return Trigger{}, false
}

// Definition is a fingerprint of everything that decides what the trigger
// does: all its fields but the name and the line, and, for a new-version
// trigger, the services of the group it watches. A person switches a trigger
// on knowing this; when it changes, they must switch it on again.
func (t Trigger) Definition(job Job) string {
	shape := struct {
		On, Group, Match, Environment, KeyName string
		AllowApproval                          bool
		Inputs                                 map[string]string
		Services                               []string
	}{On: t.On, Group: t.Group, Match: t.Match, Environment: t.Environment, KeyName: t.Secret, AllowApproval: t.AllowApproval, Inputs: t.Inputs}
	if t.On == TriggerNewVersion {
		if group, ok := job.Group(t.Group); ok {
			shape.Services = append([]string(nil), group.Services...)
			sort.Strings(shape.Services)
		}
	}
	encoded, err := json.Marshal(shape) // maps are written in key order, so this is stable
	if err != nil {
		return ""
	}
	sum := sha256.Sum256(encoded)
	return hex.EncodeToString(sum[:])
}

// MatchPattern compiles Match so that it must match the whole version.
func (t Trigger) MatchPattern() (*regexp.Regexp, error) {
	return regexp.Compile(`^(?:` + t.Match + `)$`)
}

// triggers reads the triggers list of a job.
func (p *parser) triggers(n *yaml.Node) []Trigger {
	items := p.sequence(n, "triggers")
	p.limitEntries(n, len(items), "triggers", MaxTriggersPerJob)
	triggers := []Trigger{}
	seen := map[string]bool{}
	for _, item := range items {
		trigger := p.trigger(item)
		if trigger.Name != "" {
			if seen[trigger.Name] {
				p.add(item.Line, "trigger name %q is used twice", trigger.Name)
			}
			seen[trigger.Name] = true
		}
		triggers = append(triggers, trigger)
	}
	return triggers
}

func (p *parser) trigger(n *yaml.Node) Trigger {
	fields := p.fields(n, "trigger", triggerFields...)
	trigger := Trigger{Line: n.Line}
	if node := p.require(fields, n, "name"); node != nil {
		trigger.Name = p.name(node, "trigger name")
	}
	if node := p.require(fields, n, "on"); node != nil {
		trigger.On = p.oneOf(node, fmt.Sprintf("trigger %q: on", trigger.Name), triggerKinds)
	}
	if node := p.require(fields, n, "environment"); node != nil {
		trigger.Environment = p.name(node, "trigger environment")
	}
	say := func(node *yaml.Node, format string, args ...any) {
		p.add(node.Line, "trigger %q: %s", trigger.Name, fmt.Sprintf(format, args...))
	}
	for field, kind := range map[string]string{"group": TriggerNewVersion, "match": TriggerNewVersion, "secret": TriggerWebhook} {
		if node := fields[field]; node != nil && contains(triggerKinds, trigger.On) && trigger.On != kind {
			say(node, "%s takes a %s trigger", field, kind)
			delete(fields, field)
		}
	}
	switch trigger.On {
	case TriggerNewVersion:
		if node := fields["group"]; node != nil {
			trigger.Group = p.name(node, "trigger group")
		} else {
			say(n, "a new-version trigger needs a group")
		}
		if node := fields["match"]; node != nil {
			trigger.Match = p.singleLine(node, "trigger match")
			if _, err := trigger.MatchPattern(); err != nil {
				say(node, "match is not a valid regular expression")
			}
		}
	case TriggerWebhook:
		if node := fields["secret"]; node != nil {
			trigger.Secret = p.singleLine(node, "trigger secret")
			if trigger.Secret != "" && !secretNamePattern.MatchString(trigger.Secret) {
				say(node, "secret %s is not a secret name: lower-case letters, digits and _, starting with a letter", excerpt(trigger.Secret))
			}
		} else {
			say(n, "a webhook trigger needs a secret")
		}
	}
	if node := fields["allow_approval"]; node != nil {
		if allowed := p.boolean(node, "allow_approval"); allowed != nil {
			trigger.AllowApproval = *allowed
		}
	}
	if node := fields["inputs"]; node != nil {
		trigger.Inputs = p.triggerInputs(trigger.Name, node)
	}
	return trigger
}

// triggerInputs reads the values of a trigger's inputs: single values, kept as
// text. Whether they suit the job's inputs is checked with the job.
func (p *parser) triggerInputs(trigger string, n *yaml.Node) map[string]string {
	if n.Kind != yaml.MappingNode {
		p.add(n.Line, "trigger %q inputs must be a mapping, found %s", trigger, describe(n))
		return nil
	}
	values := map[string]string{}
	p.limitEntries(n, len(n.Content)/2, "trigger inputs", MaxInputsPerJob)
	for _, key := range p.orderedKeys(n) {
		var value *yaml.Node
		for i := 0; i+1 < len(n.Content); i += 2 {
			if n.Content[i].Value == key.Value {
				value = n.Content[i+1]
				break
			}
		}
		if value == nil || value.Kind != yaml.ScalarNode || value.ShortTag() == "!!null" {
			p.add(key.Line, "trigger %q: input %s must be a single value", trigger, excerpt(key.Value))
			continue
		}
		values[key.Value] = value.Value
	}
	return values
}

// validateTriggers checks the triggers against the job and the inventory.
func validateTriggers(job Job, inv Inventory, add addProblem) {
	for _, trigger := range job.Triggers {
		say := func(format string, args ...any) {
			add(trigger.Line, "trigger %q: %s", trigger.Name, fmt.Sprintf(format, args...))
		}
		offered := false
		label := ""
		for _, environment := range inv.Environments {
			if environment.Name == trigger.Environment && contains(job.Labels, environment.Label) {
				offered, label = true, environment.Label
			}
		}
		switch {
		case trigger.Environment == "":
		case !offered:
			say("environment %q is not an environment of this job", trigger.Environment)
		case job.Approval != nil && contains(job.Approval.Labels, label) && !trigger.AllowApproval:
			say("%s needs approval, so a trigger there would create approval requests; write allow_approval: true if that is meant", trigger.Environment)
		}
		if trigger.On == TriggerNewVersion && trigger.Group != "" {
			if _, ok := job.Group(trigger.Group); !ok {
				say("group %q is not a group of this job", trigger.Group)
			} else if !job.GroupNeedsVersion(trigger.Group) {
				say("group %q needs no version, so there is nothing to watch", trigger.Group)
			}
		}
		if _, problems := job.CheckInputs(trigger.Inputs); len(problems) > 0 {
			for _, problem := range problems {
				say("%s", problem)
			}
		}
	}
}
