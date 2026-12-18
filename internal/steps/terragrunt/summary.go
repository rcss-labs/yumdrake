package terragrunt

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
	panic("terragrunt.ParsePlan: not implemented yet")
}

// Summarize sorts the units by Unit and adds up their counts.
func Summarize(units []Unit) Summary {
	panic("terragrunt.Summarize: not implemented yet")
}

// NoChanges says whether no unit changes anything.
func (s Summary) NoChanges() bool { return s.Add == 0 && s.Change == 0 && s.Destroy == 0 }

// Destroys says whether some unit deletes something (a replace included).
func (s Summary) Destroys() bool { return s.Destroy > 0 }

// SensitiveOutputs returns, of names, the root outputs the plan marks
// sensitive (planned_values.outputs.<name>.sensitive), sorted.
func SensitiveOutputs(showJSON []byte, names []string) ([]string, error) {
	panic("terragrunt.SensitiveOutputs: not implemented yet")
}

// ParseOutputs reads `output -json` and returns the value of each of names: a
// string as it is, any other value as compact JSON. A missing name, a
// sensitive output, or a value longer than spec.MaxOutputValueLength
// characters is an error that names the output and never quotes its value.
func ParseOutputs(outputJSON []byte, names []string) (map[string]string, error) {
	panic("terragrunt.ParseOutputs: not implemented yet")
}
