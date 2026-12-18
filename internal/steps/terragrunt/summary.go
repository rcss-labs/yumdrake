package terragrunt

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"sort"
	"strings"
	"unicode/utf8"

	"github.com/rcss-labs/yumdrake/internal/spec"
)

// MaxChangesPerUnit bounds the addresses a unit's summary lists; the counts
// stay exact.
const MaxChangesPerUnit = 200

// Change is one resource the plan changes.
type Change struct {
	Address string `json:"address"`
	// Actions are Terraform's actions for it: ["create"], ["update"],
	// ["delete"], ["delete","create"] or ["create","delete"] (a replace).
	Actions []string `json:"actions"`
}

// Unit is the summary of one unit's plan. A replace counts as one add and one
// destroy, as Terraform's own "Plan: X to add, Y to change, Z to destroy".
type Unit struct {
	// Unit is the unit's folder relative to the step's from ("." for from itself).
	Unit    string   `json:"unit"`
	Add     int      `json:"add"`
	Change  int      `json:"change"`
	Destroy int      `json:"destroy"`
	Changes []Change `json:"changes,omitempty"`
	// Truncated says Changes was cut at MaxChangesPerUnit.
	Truncated bool `json:"truncated,omitempty"`
}

// Summary is the plan of every unit of a leg, sorted by unit.
type Summary struct {
	Units   []Unit `json:"units"`
	Add     int    `json:"add"`
	Change  int    `json:"change"`
	Destroy int    `json:"destroy"`
}

// ParsePlan reads one unit's `show -json` plan. It keeps only addresses and
// actions: no attribute value of the plan is kept, so nothing sensitive leaves
// this function. Resources whose actions are ["no-op"] or ["read"] are not
// changes.
func ParsePlan(unit string, showJSON []byte) (Unit, error) {
	notPlan := fmt.Errorf("the plan of unit %s is not valid JSON", unit)
	var plan struct {
		ResourceChanges json.RawMessage `json:"resource_changes"`
	}
	if err := json.Unmarshal(showJSON, &plan); err != nil {
		return Unit{}, notPlan
	}
	result := Unit{Unit: unit}
	if plan.ResourceChanges == nil {
		return result, nil
	}
	if raw := bytes.TrimSpace(plan.ResourceChanges); len(raw) == 0 || raw[0] != '[' {
		return Unit{}, notPlan
	}
	var entries []struct {
		Address string `json:"address"`
		Change  struct {
			Actions []string `json:"actions"`
		} `json:"change"`
	}
	if err := json.Unmarshal(plan.ResourceChanges, &entries); err != nil {
		return Unit{}, notPlan
	}
	for _, entry := range entries {
		add, change, destroy, listed := classifyActions(entry.Change.Actions)
		if !listed {
			continue
		}
		result.Add += add
		result.Change += change
		result.Destroy += destroy
		result.Changes = append(result.Changes, Change{Address: entry.Address, Actions: entry.Change.Actions})
	}
	sort.SliceStable(result.Changes, func(i, j int) bool {
		return result.Changes[i].Address < result.Changes[j].Address
	})
	if len(result.Changes) > MaxChangesPerUnit {
		result.Changes = result.Changes[:MaxChangesPerUnit]
		result.Truncated = true
	}
	return result, nil
}

// classifyActions counts one resource's actions. listed is false for no-op and
// read, which are not changes; any other list is listed, and counted only when
// it is a create, update, delete or replace.
func classifyActions(actions []string) (add, change, destroy int, listed bool) {
	switch strings.Join(actions, ",") {
	case "no-op", "read":
		return 0, 0, 0, false
	case "create":
		return 1, 0, 0, true
	case "update":
		return 0, 1, 0, true
	case "delete":
		return 0, 0, 1, true
	case "delete,create", "create,delete":
		return 1, 0, 1, true
	}
	return 0, 0, 0, true
}

// Summarize sorts the units by Unit and adds up their counts.
func Summarize(units []Unit) Summary {
	sorted := make([]Unit, len(units))
	copy(sorted, units)
	sort.SliceStable(sorted, func(i, j int) bool { return sorted[i].Unit < sorted[j].Unit })
	summary := Summary{Units: sorted}
	for _, unit := range sorted {
		summary.Add += unit.Add
		summary.Change += unit.Change
		summary.Destroy += unit.Destroy
	}
	return summary
}

// NoChanges says whether no unit changes anything.
func (s Summary) NoChanges() bool { return s.Add == 0 && s.Change == 0 && s.Destroy == 0 }

// Destroys says whether some unit deletes something (a replace included).
func (s Summary) Destroys() bool { return s.Destroy > 0 }

// SensitiveOutputs returns, of names, the root outputs the plan marks
// sensitive (planned_values.outputs.<name>.sensitive), sorted.
func SensitiveOutputs(showJSON []byte, names []string) ([]string, error) {
	var plan struct {
		PlannedValues struct {
			Outputs map[string]struct {
				Sensitive bool `json:"sensitive"`
			} `json:"outputs"`
		} `json:"planned_values"`
	}
	if err := json.Unmarshal(showJSON, &plan); err != nil {
		return nil, errors.New("the plan is not valid JSON")
	}
	var sensitive []string
	for _, name := range names {
		if output, ok := plan.PlannedValues.Outputs[name]; ok && output.Sensitive {
			sensitive = append(sensitive, name)
		}
	}
	sort.Strings(sensitive)
	return sensitive, nil
}

// ParseOutputs reads `output -json` and returns the value of each of names: a
// string as it is, any other value as compact JSON. A missing name, a
// sensitive output, or a value longer than spec.MaxOutputValueLength
// characters is an error that names the output and never quotes its value.
func ParseOutputs(outputJSON []byte, names []string) (map[string]string, error) {
	var outputs map[string]struct {
		Sensitive bool            `json:"sensitive"`
		Value     json.RawMessage `json:"value"`
	}
	if err := json.Unmarshal(outputJSON, &outputs); err != nil {
		return nil, errors.New("the outputs are not valid output -json")
	}
	values := make(map[string]string, len(names))
	for _, name := range names {
		output, ok := outputs[name]
		if !ok {
			return nil, fmt.Errorf("output %q is not among the unit's outputs", name)
		}
		if output.Sensitive {
			return nil, fmt.Errorf("output %q is sensitive; Yumdrake never gives a sensitive output", name)
		}
		value, err := outputText(output.Value)
		if err != nil {
			return nil, fmt.Errorf("output %q has no readable value", name)
		}
		if utf8.RuneCountInString(value) > spec.MaxOutputValueLength {
			return nil, fmt.Errorf("output %q is longer than %d characters", name, spec.MaxOutputValueLength)
		}
		values[name] = value
	}
	return values, nil
}

// outputText returns a JSON string as its text and any other value as compact JSON.
func outputText(raw json.RawMessage) (string, error) {
	raw = bytes.TrimSpace(raw)
	if len(raw) > 0 && raw[0] == '"' {
		var text string
		if err := json.Unmarshal(raw, &text); err != nil {
			return "", err
		}
		return text, nil
	}
	var compact bytes.Buffer
	if err := json.Compact(&compact, raw); err != nil {
		return "", err
	}
	return compact.String(), nil
}
