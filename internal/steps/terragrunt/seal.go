package terragrunt

import (
	"context"

	"github.com/rcss-labs/yumdrake/internal/secrets"
	"github.com/rcss-labs/yumdrake/internal/steps/runcode"
	"github.com/rcss-labs/yumdrake/internal/workspace"
)

// KeyPurpose is the cipher purpose the leg's plan key is wrapped for.
const KeyPurpose = "terragrunt-plan-key"

// PlanKey is the random key one leg encrypts its plan files with. It is never
// logged and never stored in the clear: the leg's checkpoint holds it wrapped.
type PlanKey [32]byte

// NewPlanKey returns a random key.
func NewPlanKey() (PlanKey, error) {
	panic("terragrunt.NewPlanKey: not implemented yet")
}

// Hex is the key as KeyVar carries it.
func (k PlanKey) Hex() string {
	panic("terragrunt.PlanKey.Hex: not implemented yet")
}

// WrapKey encrypts the key with the runner's cipher for KeyPurpose.
func WrapKey(ctx context.Context, c secrets.Cipher, k PlanKey) ([]byte, error) {
	panic("terragrunt.WrapKey: not implemented yet")
}

// UnwrapKey reverses WrapKey.
func UnwrapKey(ctx context.Context, c secrets.Cipher, wrapped []byte) (PlanKey, error) {
	panic("terragrunt.UnwrapKey: not implemented yet")
}

// Open decrypts one file as the task scripts encrypt it. Its errors never
// quote the content.
func Open(k PlanKey, sealed []byte) ([]byte, error) {
	panic("terragrunt.Open: not implemented yet")
}

// UnitPlan is one unit's decrypted `show -json`.
type UnitPlan struct {
	Unit     string
	ShowJSON []byte
}

// ReadPlans reads the Plans folder the plan task kept, pinned to what the task
// confirmed, and returns each unit's decrypted `show -json`, sorted by unit.
// The plan files themselves are not read.
func ReadPlans(ctx context.Context, ws *workspace.Workspace, kept runcode.KeptOutput, k PlanKey) ([]UnitPlan, error) {
	panic("terragrunt.ReadPlans: not implemented yet")
}

// ReadOutputs reads the Outputs file the apply task kept and returns the
// decrypted `output -json`.
func ReadOutputs(ctx context.Context, ws *workspace.Workspace, kept runcode.KeptOutput, k PlanKey) ([]byte, error) {
	panic("terragrunt.ReadOutputs: not implemented yet")
}
