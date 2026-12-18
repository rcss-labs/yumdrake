package spec

import "time"

// The terraducktel-* steps run Terraform through a TerraDuckTel server.
const (
	UseTerraDuckTelApply = "terraducktel-apply"
	UseTerraDuckTelPlan  = "terraducktel-plan"
	UseTerraDuckTelDrift = "terraducktel-drift"
)

// IsTerraDuckTel says whether use is one of the terraducktel-* steps.
func IsTerraDuckTel(use string) bool {
	return use == UseTerraDuckTelApply || use == UseTerraDuckTelPlan || use == UseTerraDuckTelDrift
}

// TerraDuckTelWorkspace names one TerraDuckTel workspace: by Name, or by Tags
// (key → value, AND-ed; every match through GET /workspaces?tag=k=v). Exactly
// one of them is set. Names and tag values may hold placeholders.
type TerraDuckTelWorkspace struct {
	Name string            `json:"name,omitempty"`
	Tags map[string]string `json:"tags,omitempty"`
}

// TerraDuckTelApprove is who may approve a terraducktel-apply between its plan
// and its apply. It has the shape of the approval engine's from: field.
//
// TODO(approvals): replace with the approval engine's type once its contract
// is on main; the YAML shape (groups, users) stays the same.
type TerraDuckTelApprove struct {
	Groups []string `json:"groups,omitempty"`
	Users  []string `json:"users,omitempty"`
}

// Expect values of terraducktel-plan.
const TerraDuckTelExpectNoChanges = "no-changes"

// FailOn values of terraducktel-drift.
const TerraDuckTelFailOnDrifted = "drifted"

// TerraDuckTelStep holds the fields of the terraducktel-* steps; Step.TerraDuckTel
// is nil for every other step.
//
//   - all three: Connection (written out, no placeholders) and Workspace.
//   - apply and plan: Branch (placeholders), Variables (non-secret; values
//     take placeholders) and SecretVariables (a TerraDuckTel variable name →
//     the name of a Yumdrake secret).
//   - apply: AllowDestroy and Approve (required).
//   - plan: Expect ("" or TerraDuckTelExpectNoChanges).
//   - drift: FailOn ("" or TerraDuckTelFailOnDrifted) and MaxAge (0 means any
//     age).
type TerraDuckTelStep struct {
	Connection      string                `json:"connection"`
	Workspace       TerraDuckTelWorkspace `json:"workspace"`
	Branch          string                `json:"branch,omitempty"`
	Variables       map[string]string     `json:"variables,omitempty"`
	SecretVariables map[string]string     `json:"secret_variables,omitempty"`
	AllowDestroy    bool                  `json:"allow_destroy,omitempty"`
	Approve         *TerraDuckTelApprove  `json:"approve,omitempty"`
	Expect          string                `json:"expect,omitempty"`
	FailOn          string                `json:"fail_on,omitempty"`
	MaxAge          time.Duration         `json:"max_age,omitempty"`
}
