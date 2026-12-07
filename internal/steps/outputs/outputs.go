// Package outputs fills the outputs of earlier steps into the plan of a step
// that reads them. The plan keeps such a placeholder, {steps.<step>.<name>},
// unfilled and marks the field (manifest.StepPlan.FillIn), because the value
// exists only once the producing step's leg has succeeded. When the reader's
// leg starts, Fill puts in the values the producing legs of the same service
// stored. A value is data: it is never read for placeholders, it is
// JSON-escaped inside a payload, and it is one item of a command whatever it
// holds.
package outputs

import (
	"context"
	"encoding/json"
	"fmt"
	"sort"
	"strings"

	"github.com/rcss-labs/yumdrake/internal/manifest"
	"github.com/rcss-labs/yumdrake/internal/queue"
	"github.com/rcss-labs/yumdrake/internal/spec"
)

// Source returns the outputs the succeeded leg of the named step wrote for the
// service being run; found is false when there is no such leg or it wrote none.
type Source func(ctx context.Context, step string) (values map[string]string, found bool, err error)

// shownValueLimit is how much of a value a log line shows.
const shownValueLimit = 200

// Fill returns the plan with the outputs filled into the fields it marks, and
// one line per filled field for the leg's log. escape, when set, is applied to
// each value first (the message of a slack-message step escapes it as the other
// values are). An error never holds a value; it names the step and the output.
func Fill(ctx context.Context, plan manifest.StepPlan, source Source, escape func(string) string) (manifest.StepPlan, []string, error) {
	if len(plan.FillIn) == 0 {
		return plan, nil, nil
	}
	fetched := map[string]map[string]string{}
	need := func(refs []spec.OutputRef) error {
		for _, ref := range refs {
			if _, done := fetched[ref.Step]; !done {
				values, found, err := source(ctx, ref.Step)
				if err != nil {
					return fmt.Errorf("read the outputs of step %q: %w", ref.Step, err)
				}
				if !found {
					values = nil
				}
				fetched[ref.Step] = escaped(values, escape)
			}
			if _, ok := fetched[ref.Step][ref.Name]; !ok {
				return fmt.Errorf("step %q wrote no value for output %q for this service", ref.Step, ref.Name)
			}
		}
		return nil
	}
	filled := plan
	var lines []string
	marked := map[string]bool{}
	for _, field := range plan.FillIn {
		marked[field] = true
	}
	fill := func(field, text string, mode spec.FillMode) (string, error) {
		if !marked[field] {
			return text, nil
		}
		if err := need(spec.OutputRefsIn(text, mode)); err != nil {
			return "", err
		}
		out, err := spec.FillOutputs(text, fetched, mode)
		if err != nil {
			return "", fmt.Errorf("fill in %s: %w", field, err)
		}
		lines = append(lines, "Filled in "+field+": "+shortened(out))
		return out, nil
	}
	var err error
	if len(plan.Env) > 0 {
		filled.Env = make(map[string]string, len(plan.Env))
		for _, name := range sortedKeys(plan.Env) {
			if filled.Env[name], err = fill("env "+name, plan.Env[name], spec.FillPlain); err != nil {
				return plan, nil, err
			}
		}
	}
	if len(plan.Command) > 0 {
		filled.Command = make([]string, len(plan.Command))
		for i, item := range plan.Command {
			if filled.Command[i], err = fill(fmt.Sprintf("command[%d]", i), item, spec.FillPlain); err != nil {
				return plan, nil, err
			}
		}
	}
	if filled.Text, err = fill("text", plan.Text, spec.FillPlain); err != nil {
		return plan, nil, err
	}
	if filled.Payload, err = fill("payload", plan.Payload, spec.FillJSON); err != nil {
		return plan, nil, err
	}
	if filled.Body, err = fill("body", plan.Body, spec.FillJSON); err != nil {
		return plan, nil, err
	}
	filled.FillIn = nil
	// The checks the plan could not make with the value unknown.
	check := spec.Step{Use: plan.Use, Env: filled.Env, Command: filled.Command, Text: filled.Text, Payload: filled.Payload,
		URL: filled.URL, Headers: filled.Headers, Body: filled.Body, Secrets: plannedSecretNames(filled.Secrets)}
	if problems := check.CheckExpanded(); len(problems) > 0 {
		return plan, nil, fmt.Errorf("%s", strings.Join(problems, "; "))
	}
	return filled, lines, nil
}

func escaped(values map[string]string, escape func(string) string) map[string]string {
	if escape == nil {
		return values
	}
	out := make(map[string]string, len(values))
	for name, value := range values {
		out[name] = escape(value)
	}
	return out
}

func shortened(text string) string {
	runes := []rune(text)
	if len(runes) <= shownValueLimit {
		return text
	}
	return string(runes[:shownValueLimit]) + "..."
}

func sortedKeys(m map[string]string) []string {
	keys := make([]string, 0, len(m))
	for k := range m {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	return keys
}

// Reader reads the outputs a leg of the run stored.
type Reader interface {
	// LegOutputs returns the outputs of the succeeded leg of the run's step for
	// the service; found is false when there is none.
	LegOutputs(ctx context.Context, stepName, service string) (map[string]string, bool, error)
}

// ForLeg returns the claimed leg with the plan of its step filled in: the
// values come from the legs of the same service that the step reads. Anything
// the leg does not read is returned as it is, byte for byte. The lines are for
// the leg's log.
func ForLeg(ctx context.Context, r Reader, claimed queue.Claimed, escape func(string) string) (queue.Claimed, []string, error) {
	if claimed.Step == nil || len(claimed.Run.Manifest) == 0 {
		return claimed, nil, nil
	}
	var m manifest.Manifest
	if err := json.Unmarshal(claimed.Run.Manifest, &m); err != nil {
		return claimed, nil, nil // the executor reports a manifest it cannot read
	}
	for i := range m.Services {
		if m.Services[i].Name != claimed.Leg.Service {
			continue
		}
		for j, plan := range m.Services[i].Steps {
			if plan.Name != claimed.Step.Name || len(plan.FillIn) == 0 {
				continue
			}
			source := func(ctx context.Context, step string) (map[string]string, bool, error) {
				return r.LegOutputs(ctx, step, claimed.Leg.Service)
			}
			filled, lines, err := Fill(ctx, plan, source, escape)
			if err != nil {
				return claimed, nil, err
			}
			m.Services[i].Steps[j] = filled
			data, err := json.Marshal(m)
			if err != nil {
				return claimed, nil, fmt.Errorf("encode the filled-in plan: %w", err)
			}
			claimed.Run.Manifest = data
			return claimed, lines, nil
		}
	}
	return claimed, nil, nil
}

// plannedSecretNames gives the secrets of a plan as a step writes them (header
// or variable name to secret name), so the checks of the filled-in step see
// whether it sends secrets.
func plannedSecretNames(secrets []manifest.PlannedSecret) map[string]string {
	if len(secrets) == 0 {
		return nil
	}
	names := make(map[string]string, len(secrets))
	for _, secret := range secrets {
		names[secret.Env] = secret.Name
	}
	return names
}
