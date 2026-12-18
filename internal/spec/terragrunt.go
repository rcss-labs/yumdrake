package spec

// Actions that run Terragrunt in a one-off task of a run location.
const (
	ActionTerragruntPlan  = "terragrunt-plan"
	ActionTerragruntApply = "terragrunt-apply"
)

// ExpectNoChanges is the one value of expect: the leg fails on any change.
const ExpectNoChanges = "no-changes"

// IsTerragrunt says whether use is one of the Terragrunt actions.
func IsTerragrunt(use string) bool {
	return use == ActionTerragruntPlan || use == ActionTerragruntApply
}

// TerragruntAll is all, or false.
func (s Step) TerragruntAll() bool { return s.All != nil && *s.All }

// TerragruntAllowsDestroy is allow_destroy, or false.
func (s Step) TerragruntAllowsDestroy() bool { return s.AllowDestroy != nil && *s.AllowDestroy }

// TerragruntPath is path, or "." (the root of from) when it is not set.
func (s Step) TerragruntPath() string {
	if s.Path == "" {
		return "."
	}
	return s.Path
}
