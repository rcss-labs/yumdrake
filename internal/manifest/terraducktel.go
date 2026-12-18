package manifest

import "time"

// TerraDuckTelPlan is what the plan resolved for a terraducktel-* step. The run
// uses WorkspaceID: a workspace renamed or retagged after the plan changes
// nothing. Variables hold placeholders filled in; SecretVariables are pinned
// like run-code's secrets (Env is the TerraDuckTel variable name).
//
// What the plan saw of TerraDuckTel (DriftStatus, LockHeld, LockRunID) is for
// the approver to read; it is not part of the plan's identity.
type TerraDuckTelPlan struct {
	Connection      string            `json:"connection"`
	ConnectionURL   string            `json:"connection_url"`
	WorkspaceID     string            `json:"workspace_id"`
	WorkspaceName   string            `json:"workspace_name"`
	Branch          string            `json:"branch,omitempty"`
	Variables       map[string]string `json:"variables,omitempty"`
	SecretVariables []PlannedSecret   `json:"secret_variables,omitempty"`
	AllowDestroy    bool              `json:"allow_destroy,omitempty"`
	// Approvers is who may approve (apply only), as the job file names them.
	ApproverGroups []string      `json:"approver_groups,omitempty"`
	ApproverUsers  []string      `json:"approver_users,omitempty"`
	Expect         string        `json:"expect,omitempty"`
	FailOn         string        `json:"fail_on,omitempty"`
	MaxAge         time.Duration `json:"max_age,omitempty"`
	// The connection's waits, pinned so the approver's numbers are the run's.
	PlanTimeout     time.Duration `json:"plan_timeout,omitempty"`
	ApprovalTimeout time.Duration `json:"approval_timeout,omitempty"`
	ApplyTimeout    time.Duration `json:"apply_timeout,omitempty"`

	DriftStatus string `json:"drift_status,omitempty"`
	LockHeld    bool   `json:"lock_held,omitempty"`
	LockRunID   string `json:"lock_run_id,omitempty"`
}
