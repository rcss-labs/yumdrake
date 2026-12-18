package terragrunt

// MinVersion is the oldest Terragrunt the scripts accept: the first release
// with the 1.0 CLI guarantee, where `run --all`, --out-dir and --json-out-dir
// are stable and the old `run-all` is only a deprecated alias.
const MinVersion = "1.0.0"

// Exit statuses of the task scripts. They stay below run-code's own (96 to 99),
// so the leg can word each failure.
const (
	ExitMissingTool = 10 // the image lacks terragrunt, terraform or tofu, or openssl
	ExitTooOld      = 11 // terragrunt --version is older than MinVersion
	ExitNoUnit      = 12 // the path is not a unit (no terragrunt.hcl), or with all: true holds none
	ExitPlanFailed  = 13 // a plan failed
	ExitStalePlan   = 14 // Terraform refused a saved plan as stale
	ExitApplyFailed = 15 // the apply failed for another reason
	ExitOutput      = 16 // output -json failed
	ExitSeal        = 17 // a file could not be encrypted or decrypted
)

// KeyVar is the environment variable that carries the leg's plan key (64 hex
// characters) into the task. Its value is masked in the copied log.
const KeyVar = "YD_TG_PLAN_KEY"

// ScriptInput is what both task scripts are made from. Every value goes into
// the script as one single-quoted shell word.
type ScriptInput struct {
	// From is the workspace folder that holds the checked-out repository; the
	// task finds it at ./<From> of the workspace root, where the code starts.
	From string
	// Path is the unit, or with All the folder of units, inside From ("." for From itself).
	Path string
	All  bool
	// Parallelism is passed as --parallelism with All.
	Parallelism int
	// Plans is the workspace path of the folder the plan script keeps and the
	// apply script reads: per unit, the encrypted plan file and its encrypted
	// `show -json`, and an index of the units.
	Plans string
	// Outputs, for the apply script, is the workspace path of the file it keeps
	// with the encrypted `output -json`; "" means no outputs are read.
	Outputs string
}

// PlanScript returns the plan task's code. It checks the tools and the
// version, plans each unit into a saved plan file (`terragrunt run -- plan
// -out=...` for one unit, `terragrunt run --all --non-interactive
// --parallelism N plan --out-dir ... --json-out-dir ...` with All), runs `show
// -json` for each, encrypts both with the key in KeyVar and leaves them in
// Plans. Nothing it prints holds a plan's values.
func PlanScript(in ScriptInput) (string, error) {
	panic("terragrunt.PlanScript: not implemented yet")
}

// ApplyScript returns the apply task's code. It decrypts the saved plan files
// from Plans and applies exactly them (`terragrunt run -- apply <plan file>`
// for one unit, `terragrunt run --all --non-interactive --parallelism N apply
// --out-dir ...` with All). It never plans: a stale plan exits ExitStalePlan.
// With Outputs it then runs `output -json` and keeps it encrypted.
func ApplyScript(in ScriptInput) (string, error) {
	panic("terragrunt.ApplyScript: not implemented yet")
}
