package terragrunt

import (
	"errors"
	"fmt"
	"path"
	"strings"
	"unicode"

	"github.com/rcss-labs/yumdrake/internal/spec"
)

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
// Plans. It never prints the key, a `show -json` or a plan file; what
// Terraform prints of its own plan has sensitive values redacted by Terraform.
func PlanScript(in ScriptInput) (string, error) {
	c, err := in.check(false)
	if err != nil {
		return "", err
	}
	b := newScriptBuilder(c)
	if c.all {
		b.line(`yd_found=$(find %s -name terragrunt.hcl -type f ! -path '*/.terragrunt-cache/*' | sed -n 1p)`, c.unitDir)
		b.line(`[ -n "$yd_found" ] || yd_fail %d 'the path holds no terragrunt unit'`, ExitNoUnit)
		b.line(`mkdir -p "$yd_tmp/plans" "$yd_tmp/json" || yd_fail %d 'could not make a temporary folder'`, ExitSeal)
		b.line(`TF_CLI_ARGS_plan=-no-color; export TF_CLI_ARGS_plan`)
		b.line(`yd_plan_all() { ( cd %s && terragrunt run --all --non-interactive --parallelism %d plan --out-dir "$yd_tmp/plans" --json-out-dir "$yd_tmp/json" ); }`, c.unitDir, in.Parallelism)
		b.line(`yd_plan_all || yd_fail %d 'terragrunt plan failed'`, ExitPlanFailed)
		b.line(`find "$yd_tmp/plans" -name tfplan.tfplan -type f > "$yd_tmp/list" || yd_fail %d 'could not list the plans'`, ExitPlanFailed)
		b.line(`[ -s "$yd_tmp/list" ] || yd_fail %d 'terragrunt made no plan: the path holds no unit'`, ExitNoUnit)
		b.line(`rm -rf %s; mkdir -p %s || yd_fail %d 'could not make the plans folder'`, c.plans, c.plans, ExitSeal)
		b.line(`: > %s/index`, c.plans)
		b.line(`while IFS= read -r yd_f; do`)
		b.line(`  yd_r=${yd_f#"$yd_tmp/plans/"}; yd_r=${yd_r%%tfplan.tfplan}; yd_r=${yd_r%%/}; [ -n "$yd_r" ] || yd_r=.`)
		b.line(`  yd_u=$(yd_join %s "$yd_r")`, c.path)
		b.line(`  yd_j=$(yd_join "$yd_tmp/json" "$yd_r")/tfplan.json`)
		b.line(`  [ -f "$yd_j" ] || yd_fail %d "terragrunt wrote no show json for the unit $yd_u"`, ExitPlanFailed)
		b.line(`  yd_d=$(yd_join %s "$yd_u")`, c.plans)
		b.line(`  mkdir -p "$yd_d" || yd_fail %d 'could not make the plans folder'`, ExitSeal)
		b.line(`  yd_seal "$yd_f" "$yd_d/tfplan.enc" || yd_fail %d "could not encrypt the plan of the unit $yd_u"`, ExitSeal)
		b.line(`  yd_seal "$yd_j" "$yd_d/tfplan.json.enc" || yd_fail %d "could not encrypt the show json of the unit $yd_u"`, ExitSeal)
		b.line(`  printf '%%s\n' "$yd_u" >> %s/index`, c.plans)
		b.line(`done < "$yd_tmp/list"`)
	} else {
		b.line(`[ -f %s/terragrunt.hcl ] || yd_fail %d 'the path is not a unit: it holds no terragrunt.hcl'`, c.unitDir, ExitNoUnit)
		b.line(`rm -rf %s; mkdir -p %s || yd_fail %d 'could not make the plans folder'`, c.plans, c.dest, ExitSeal)
		b.line(`( cd %s && terragrunt run -- plan -input=false -no-color -out="$yd_tmp/tfplan.tfplan" ) || yd_fail %d 'terragrunt plan failed'`, c.unitDir, ExitPlanFailed)
		b.line(`( cd %s && terragrunt run -- show -json "$yd_tmp/tfplan.tfplan" ) > "$yd_tmp/tfplan.json" || yd_fail %d 'terragrunt show failed'`, c.unitDir, ExitPlanFailed)
		b.line(`yd_seal "$yd_tmp/tfplan.tfplan" %s/tfplan.enc || yd_fail %d 'could not encrypt the plan file'`, c.dest, ExitSeal)
		b.line(`yd_seal "$yd_tmp/tfplan.json" %s/tfplan.json.enc || yd_fail %d 'could not encrypt the show json'`, c.dest, ExitSeal)
		b.line(`printf '%%s\n' %s > %s/index`, c.path, c.plans)
	}
	return b.String(), nil
}

// ApplyScript returns the apply task's code. It decrypts the saved plan files
// from Plans and applies exactly them (`terragrunt run -- apply <plan file>`
// for one unit, `terragrunt run --all --non-interactive --parallelism N
// --no-auto-approve apply --out-dir ...` with All; without the flag `run --all` adds
// -auto-approve and a unit with no saved plan would be applied unreviewed,
// where with TF_INPUT=0 it now fails). It never plans: a stale plan exits ExitStalePlan.
// With Outputs (not with All) it then runs `output -json` and keeps it
// encrypted.
func ApplyScript(in ScriptInput) (string, error) {
	c, err := in.check(true)
	if err != nil {
		return "", err
	}
	b := newScriptBuilder(c)
	b.line(`[ -f %s/index ] || yd_fail %d 'the saved plans are missing'`, c.plans, ExitSeal)
	if c.all {
		b.line(`yd_rel() { YD_U="$1" YD_P=%s awk 'BEGIN { u = ENVIRON["YD_U"]; p = ENVIRON["YD_P"]; if (p == ".") { print u; exit 0 }; if (u == p) { print "."; exit 0 }; n = length(p) + 1; if (substr(u, 1, n) == p "/") { print substr(u, n + 1); exit 0 }; exit 1 }'; }`, c.path)
		b.line(`yd_n=0`)
		b.line(`while IFS= read -r yd_u; do`)
		b.line(`  [ -n "$yd_u" ] || continue`)
		b.line(`  yd_safe "$yd_u" || yd_fail %d 'the saved plans name a unit outside the plans folder'`, ExitSeal)
		b.line(`  yd_r=$(yd_rel "$yd_u") || yd_fail %d 'the saved plans name a unit outside the path'`, ExitSeal)
		b.line(`  yd_d=$(yd_join "$yd_tmp/plans" "$yd_r")`)
		b.line(`  mkdir -p "$yd_d" || yd_fail %d 'could not make a temporary folder'`, ExitSeal)
		b.line(`  yd_open "$(yd_join %s "$yd_u")/tfplan.enc" "$yd_d/tfplan.tfplan" || yd_fail %d "could not decrypt the plan of the unit $yd_u"`, c.plans, ExitSeal)
		b.line(`  yd_n=$((yd_n + 1))`)
		b.line(`done < %s/index`, c.plans)
		b.line(`[ "$yd_n" -gt 0 ] || yd_fail %d 'the saved plans hold no unit'`, ExitNoUnit)
		b.line(`TF_CLI_ARGS_apply=-no-color; export TF_CLI_ARGS_apply`)
		b.line(`yd_apply() { ( cd %s && terragrunt run --all --non-interactive --parallelism %d --no-auto-approve apply --out-dir "$yd_tmp/plans" ); }`, c.unitDir, in.Parallelism)
	} else {
		b.line(`yd_open %s/tfplan.enc "$yd_tmp/tfplan.tfplan" || yd_fail %d 'could not decrypt the plan file'`, c.dest, ExitSeal)
		b.line(`yd_apply() { ( cd %s && terragrunt run -- apply -input=false -no-color "$yd_tmp/tfplan.tfplan" ); }`, c.unitDir)
	}
	// The apply output is streamed to the log and also kept, to tell a stale plan from another failure.
	b.line(`{ yd_apply 2>&1 && echo 0 > "$yd_tmp/rc" || echo $? > "$yd_tmp/rc"; } | YD_OUT="$yd_tmp/apply.out" awk '{ print; print >> ENVIRON["YD_OUT"]; fflush() }'`)
	b.line(`yd_rc=$(cat "$yd_tmp/rc") || yd_rc=1`)
	b.line(`if [ "$yd_rc" != 0 ]; then`)
	b.line(`  if grep -qF 'Saved plan is stale' "$yd_tmp/apply.out"; then yd_fail %d 'Terraform refused the saved plan as stale: plan again'; fi`, ExitStalePlan)
	b.line(`  yd_fail %d 'terragrunt apply failed'`, ExitApplyFailed)
	b.line(`fi`)
	if c.outputs != "" {
		b.sealOutputs(c)
	}
	return b.String(), nil
}

// OutputScript returns the code of the output task: it runs `terragrunt run --
// output -json` in the unit and keeps it encrypted in Outputs, as ApplyScript
// does after an apply. The leg runs it when a plan changes nothing, so the
// outputs of a step that applies nothing are still there. Plans is not used.
func OutputScript(in ScriptInput) (string, error) {
	if in.Outputs == "" {
		return "", errors.New("terragrunt: Outputs is empty")
	}
	c, err := in.checkFor(true, false)
	if err != nil {
		return "", err
	}
	b := newScriptBuilder(c)
	b.sealOutputs(c)
	return b.String(), nil
}

// sealOutputs runs `output -json` in the unit and keeps it encrypted.
func (b *scriptBuilder) sealOutputs(c checked) {
	b.line(`( cd %s && terragrunt run -- output -json ) > "$yd_tmp/out.json" || yd_fail %d 'terragrunt output failed'`, c.unitDir, ExitOutput)
	if c.outputsDir != "" {
		b.line(`mkdir -p %s || yd_fail %d 'could not make the outputs folder'`, c.outputsDir, ExitSeal)
	}
	b.line(`yd_seal "$yd_tmp/out.json" %s || yd_fail %d 'could not encrypt the outputs'`, c.outputs, ExitSeal)
}

// checked is a ScriptInput after validation, with each path already quoted.
type checked struct {
	all        bool
	path       string // the unit name, quoted
	pathRaw    string
	unitDir    string // ./From/Path
	plans      string // ./Plans
	dest       string // the folder of the single unit inside plans
	outputs    string // ./Outputs, or ""
	outputsDir string // its folder, or "" when it is the workspace root
}

// check validates the input. needApply says the input is for ApplyScript.
func (in ScriptInput) check(apply bool) (checked, error) { return in.checkFor(apply, true) }

// checkFor is check; needPlans false skips the Plans folder (OutputScript).
func (in ScriptInput) checkFor(apply, needPlans bool) (checked, error) {
	if err := spec.ValidWorkspacePath(in.From); err != nil {
		return checked{}, fmt.Errorf("terragrunt: From %q: %w", in.From, err)
	}
	if needPlans {
		if err := spec.ValidWorkspacePath(in.Plans); err != nil {
			return checked{}, fmt.Errorf("terragrunt: Plans %q: %w", in.Plans, err)
		}
	}
	p := in.Path
	if p == "" {
		p = "."
	}
	if strings.IndexFunc(p, unicode.IsControl) >= 0 {
		return checked{}, errors.New("terragrunt: Path holds a control character")
	}
	p = path.Clean(p)
	if p == ".." || strings.HasPrefix(p, "/") || strings.HasPrefix(p, "../") {
		return checked{}, fmt.Errorf("terragrunt: Path %q must stay inside From", in.Path)
	}
	if in.All && in.Parallelism < 1 {
		return checked{}, errors.New("terragrunt: Parallelism must be at least 1 with All")
	}
	c := checked{all: in.All, path: quote(p), pathRaw: p, unitDir: rel(path.Join(in.From, p))}
	if needPlans {
		c.plans = rel(in.Plans)
		c.dest = c.plans
		if p != "." {
			c.dest = rel(path.Join(in.Plans, p))
		}
	}
	if apply && in.Outputs != "" {
		if in.All {
			return checked{}, errors.New("terragrunt: outputs cannot be read with All")
		}
		if err := spec.ValidWorkspacePath(in.Outputs); err != nil {
			return checked{}, fmt.Errorf("terragrunt: Outputs %q: %w", in.Outputs, err)
		}
		c.outputs = rel(in.Outputs)
		if dir := path.Dir(in.Outputs); dir != "." {
			c.outputsDir = rel(dir)
		}
	}
	return c, nil
}

// quote returns s as one single-quoted shell word.
func quote(s string) string { return "'" + strings.ReplaceAll(s, "'", `'\''`) + "'" }

// rel returns the workspace path as one quoted word that starts with "./", so
// a path that begins with a dash is never read as an option.
func rel(p string) string { return quote("./" + p) }

type scriptBuilder struct{ strings.Builder }

func (b *scriptBuilder) line(format string, args ...any) {
	_, _ = fmt.Fprintf(b, format, args...)
	_ = b.WriteByte('\n')
}

// newScriptBuilder starts a script with the parts both scripts share: the
// tool and version checks, the key check, a private temporary folder that is
// removed on every exit, and the helpers that encrypt and decrypt a file.
func newScriptBuilder(c checked) *scriptBuilder {
	b := &scriptBuilder{}
	b.line("# Generated by Yumdrake. Runs under sh -e in the workspace root; transfers are done by the caller.")
	b.line("umask 077")
	b.line(`yd_fail() { printf '%%s\n' "$2" >&2; exit "$1"; }`)
	b.line(`for yd_tool in openssl find sed awk mktemp grep cat rm mkdir; do`)
	b.line(`  command -v "$yd_tool" >/dev/null 2>&1 || yd_fail %d "the image has no $yd_tool"`, ExitMissingTool)
	b.line(`done`)
	b.line(`command -v terragrunt >/dev/null 2>&1 || yd_fail %d 'the image has no terragrunt'`, ExitMissingTool)
	b.line(`command -v terraform >/dev/null 2>&1 || command -v tofu >/dev/null 2>&1 || yd_fail %d 'the image has neither terraform nor tofu'`, ExitMissingTool)
	b.line(`yd_version=$(terragrunt --version 2>&1 | sed -n 's/^[^0-9]*\([0-9][0-9]*\.[0-9][0-9]*\.[0-9][0-9]*\).*$/\1/p' | sed -n 1p)`)
	b.line(`[ -n "$yd_version" ] || yd_fail %d 'could not read the Terragrunt version'`, ExitTooOld)
	b.line(`YD_V="$yd_version" YD_MIN=%s awk 'BEGIN { split(ENVIRON["YD_V"], a, "."); split(ENVIRON["YD_MIN"], b, "."); for (i = 1; i <= 3; i++) { if (a[i] + 0 > b[i] + 0) exit 0; if (a[i] + 0 < b[i] + 0) exit 1 } exit 0 }' || yd_fail %d "Terragrunt $yd_version is older than %s"`, quote(MinVersion), ExitTooOld, MinVersion)
	b.line(`case ${%s:-} in *[!0-9a-fA-F]*) yd_fail %d 'the plan key is not usable' ;; esac`, KeyVar, ExitSeal)
	b.line(`[ "${#%s}" -eq 64 ] || yd_fail %d 'the plan key is not usable'`, KeyVar, ExitSeal)
	// The key leaves the environment, so terragrunt and terraform never see it.
	b.line(`yd_key=$%s; unset %s`, KeyVar, KeyVar)
	b.line(`TG_NON_INTERACTIVE=true; TF_INPUT=0; TF_IN_AUTOMATION=true; export TG_NON_INTERACTIVE TF_INPUT TF_IN_AUTOMATION`)
	b.line(`yd_base=${TMPDIR:-/tmp}; case $yd_base in /*) ;; *) yd_base=/tmp ;; esac`)
	b.line(`yd_tmp=$(mktemp -d "$yd_base/yd-tg.XXXXXX") || yd_fail %d 'could not make a temporary folder'`, ExitSeal)
	b.line(`trap 'rm -rf "$yd_tmp"' EXIT`)
	b.line(`trap 'exit 1' HUP INT TERM`)
	b.line(`yd_join() { if [ "$2" = . ]; then printf '%%s' "$1"; elif [ "$1" = . ]; then printf '%%s' "$2"; else printf '%%s/%%s' "$1" "$2"; fi; }`)
	b.line(`yd_safe() { case "$1" in ''|/*|..|../*|*/..|*/../*) return 1 ;; esac; return 0; }`)
	// A sealed file is the IV (32 hex characters) on the first line, then the base64 of the AES-256-CBC ciphertext.
	b.line(`yd_seal() {`)
	b.line(`  yd_iv=$(openssl rand -hex 16) || return 1`)
	b.line(`  [ "${#yd_iv}" -eq 32 ] || return 1`)
	b.line(`  printf '%%s\n' "$yd_iv" > "$2" || return 1`)
	b.line(`  openssl enc -aes-256-cbc -K "$yd_key" -iv "$yd_iv" -a -in "$1" >> "$2" || return 1`)
	b.line(`}`)
	b.line(`yd_open() {`)
	b.line(`  yd_iv=$(sed -n 1p "$1") || return 1`)
	b.line(`  [ "${#yd_iv}" -eq 32 ] || return 1`)
	b.line(`  case $yd_iv in *[!0-9a-f]*) return 1 ;; esac`)
	b.line(`  sed 1d "$1" | openssl enc -d -aes-256-cbc -K "$yd_key" -iv "$yd_iv" -a -out "$2"`)
	b.line(`}`)
	return b
}
