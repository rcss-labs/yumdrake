package terragrunt

import (
	"bytes"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

// scriptEnv is a temp workspace the scripts run in, with a tool folder as the
// only PATH so a missing tool really is missing.
type scriptEnv struct {
	t       *testing.T
	root    string // the workspace root: the scripts' working directory
	tools   string
	tmp     string // TMPDIR of the scripts
	log     string // the fake terragrunt's call log
	applied string // the fake terragrunt's applied plans
	key     PlanKey
}

var coreTools = []string{"openssl", "find", "sed", "awk", "mktemp", "grep", "cat", "rm", "mkdir"}

func newScriptEnv(t *testing.T) *scriptEnv {
	t.Helper()
	requireOpenSSL(t)
	dir := t.TempDir()
	e := &scriptEnv{t: t, root: filepath.Join(dir, "ws"), tools: filepath.Join(dir, "bin"), tmp: filepath.Join(dir, "tmp"),
		log: filepath.Join(dir, "tg.log"), applied: filepath.Join(dir, "applied.log")}
	for _, d := range []string{e.root, e.tools, e.tmp} {
		if err := os.MkdirAll(d, 0o750); err != nil {
			t.Fatal(err)
		}
	}
	for _, tool := range coreTools {
		path, err := exec.LookPath(tool)
		if err != nil {
			t.Skipf("%s is not installed", tool)
		}
		if err := os.Symlink(path, filepath.Join(e.tools, tool)); err != nil {
			t.Fatal(err)
		}
	}
	fake, err := os.ReadFile("testdata/fake-terragrunt.sh")
	if err != nil {
		t.Fatal(err)
	}
	e.write(filepath.Join(e.tools, "terragrunt"), string(fake), 0o755)
	e.write(filepath.Join(e.tools, "terraform"), "#!/bin/sh\nexit 0\n", 0o755)
	if e.key, err = NewPlanKey(); err != nil {
		t.Fatal(err)
	}
	return e
}

func (e *scriptEnv) write(path, content string, mode os.FileMode) {
	e.t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0o750); err != nil {
		e.t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(content), mode); err != nil { //nolint:gosec // a path in this test's temp dir
		e.t.Fatal(err)
	}
}

func (e *scriptEnv) unit(dir string) {
	e.write(filepath.Join(e.root, dir, "terragrunt.hcl"), "", 0o644)
}

func (e *scriptEnv) remove(tool string) {
	e.t.Helper()
	if err := os.Remove(filepath.Join(e.tools, tool)); err != nil {
		e.t.Fatal(err)
	}
}

// run runs the script under /bin/sh -e, as run-code's bootstrap does, and
// returns its exit status and combined output.
func (e *scriptEnv) run(script string, env ...string) (int, string) {
	e.t.Helper()
	cmd := exec.Command("/bin/sh", "-e", "-c", script) //nolint:gosec // the script under test
	cmd.Dir = e.root
	cmd.Env = append([]string{"PATH=" + e.tools, "TMPDIR=" + e.tmp, "HOME=" + e.tmp,
		"FAKE_TG_LOG=" + e.log, "FAKE_TG_APPLIED=" + e.applied, KeyVar + "=" + e.key.Hex()}, env...)
	var out bytes.Buffer
	cmd.Stdout, cmd.Stderr = &out, &out
	err := cmd.Run()
	if strings.Contains(out.String(), e.key.Hex()) {
		e.t.Errorf("the script printed the key:\n%s", out.String())
	}
	var exit *exec.ExitError
	switch {
	case err == nil:
		return 0, out.String()
	case errors.As(err, &exit):
		return exit.ExitCode(), out.String()
	}
	e.t.Fatalf("running the script: %v", err)
	return -1, ""
}

func (e *scriptEnv) read(path string) string {
	e.t.Helper()
	data, err := os.ReadFile(filepath.Join(e.root, path))
	if err != nil {
		e.t.Fatalf("reading %s: %v", path, err)
	}
	return string(data)
}

func (e *scriptEnv) open(path string) string {
	e.t.Helper()
	plain, err := Open(e.key, []byte(e.read(path)))
	if err != nil {
		e.t.Fatalf("Open(%s): %v", path, err)
	}
	return string(plain)
}

func (e *scriptEnv) readAbs(path string) string {
	data, _ := os.ReadFile(path)
	return string(data)
}

// noPlainLeft checks that no plain plan or JSON file is in the workspace and
// that the scripts' temp folder was emptied.
func (e *scriptEnv) noPlainLeft() {
	e.t.Helper()
	_ = filepath.Walk(e.root, func(path string, info os.FileInfo, err error) error {
		if err == nil && !info.IsDir() {
			if base := filepath.Base(path); base == "tfplan.tfplan" || base == "tfplan.json" || base == "out.json" {
				e.t.Errorf("a plain file is left: %s", path)
			}
		}
		return nil
	})
	if left, _ := os.ReadDir(e.tmp); len(left) != 0 {
		e.t.Errorf("the temp folder was not cleaned: %d entries", len(left))
	}
}

const plansDir = ".yumdrake/terragrunt/s/t1/plans"

func planInput(path string) ScriptInput {
	return ScriptInput{From: "repo", Path: path, Plans: plansDir}
}

func mustScript(t *testing.T, f func(ScriptInput) (string, error), in ScriptInput) string {
	t.Helper()
	script, err := f(in)
	if err != nil {
		t.Fatalf("script: %v", err)
	}
	return script
}

func TestPlanScriptSingleUnit(t *testing.T) {
	e := newScriptEnv(t)
	e.unit("repo/live/vpc")
	code, out := e.run(mustScript(t, PlanScript, planInput("live/vpc")))
	if code != 0 {
		t.Fatalf("exit %d:\n%s", code, out)
	}
	if got := e.read(plansDir + "/index"); got != "live/vpc\n" {
		t.Errorf("index = %q", got)
	}
	if plan := e.open(plansDir + "/live/vpc/tfplan.enc"); plan != "PLAN vpc SECRETVALUE\n" {
		t.Errorf("sealed plan file = %q", plan)
	}
	if js := e.open(plansDir + "/live/vpc/tfplan.json.enc"); js != "{\"plan\":\"PLAN vpc SECRETVALUE\"}\n" {
		t.Errorf("sealed show json = %q", js)
	}
	for _, name := range []string{"tfplan.enc", "tfplan.json.enc"} {
		if strings.Contains(e.read(plansDir+"/live/vpc/"+name), "SECRETVALUE") {
			t.Errorf("%s holds the plan in the clear", name)
		}
	}
	if strings.Contains(out, "SECRETVALUE") {
		t.Errorf("the output prints plan content:\n%s", out)
	}
	log := e.readAbs(e.log)
	for _, want := range []string{
		"run -- plan -input=false -no-color -out=" + e.tmp,
		"run -- show -json " + e.tmp,
		"/repo/live/vpc\n",
	} {
		if !strings.Contains(log, want) {
			t.Errorf("terragrunt calls lack %q:\n%s", want, log)
		}
	}
	// Two files of one run get different IVs.
	if iv(e.read(plansDir+"/live/vpc/tfplan.enc")) == iv(e.read(plansDir+"/live/vpc/tfplan.json.enc")) {
		t.Error("two files share an IV")
	}
	e.noPlainLeft()
}

func iv(sealed string) string { first, _, _ := strings.Cut(sealed, "\n"); return first }

func TestPlanScriptAll(t *testing.T) {
	e := newScriptEnv(t)
	e.unit("repo/live/a")
	e.unit("repo/live/deep/b")
	e.write(filepath.Join(e.root, "repo/live/a/.terragrunt-cache/x/terragrunt.hcl"), "", 0o644)
	in := planInput("live")
	in.All, in.Parallelism = true, 3
	code, out := e.run(mustScript(t, PlanScript, in))
	if code != 0 {
		t.Fatalf("exit %d:\n%s", code, out)
	}
	index := e.read(plansDir + "/index")
	if lines := strings.Split(strings.TrimSpace(index), "\n"); len(lines) != 2 || !strings.Contains(index, "live/a\n") || !strings.Contains(index, "live/deep/b\n") {
		t.Errorf("index = %q", index)
	}
	if js := e.open(plansDir + "/live/a/tfplan.json.enc"); js != "{\"unit\":\"a\"}\n" {
		t.Errorf("show json of live/a = %q", js)
	}
	if plan := e.open(plansDir + "/live/deep/b/tfplan.enc"); plan != "PLAN deep/b SECRETVALUE\n" {
		t.Errorf("plan file of live/deep/b = %q", plan)
	}
	log := e.readAbs(e.log)
	if !strings.Contains(log, "run --all --non-interactive --parallelism 3 plan --out-dir "+e.tmp) || !strings.Contains(log, "--json-out-dir "+e.tmp) {
		t.Errorf("terragrunt calls:\n%s", log)
	}
	e.noPlainLeft()
}

func TestPlanScriptAllFromTheRepositoryRoot(t *testing.T) {
	e := newScriptEnv(t)
	e.unit("repo/a")
	e.unit("repo")
	in := planInput(".")
	in.All, in.Parallelism = true, 1
	if code, out := e.run(mustScript(t, PlanScript, in)); code != 0 {
		t.Fatalf("exit %d:\n%s", code, out)
	}
	index := "\n" + e.read(plansDir+"/index")
	if !strings.Contains(index, "\n.\n") || !strings.Contains(index, "\na\n") {
		t.Errorf("index = %q", index)
	}
	if got := e.open(plansDir + "/tfplan.json.enc"); got != "{\"unit\":\"root\"}\n" {
		t.Errorf("show json of the root unit = %q", got)
	}
}

func TestPlanScriptNoUnit(t *testing.T) {
	e := newScriptEnv(t)
	e.write(filepath.Join(e.root, "repo/live/empty/readme.md"), "", 0o644)
	if code, out := e.run(mustScript(t, PlanScript, planInput("live/empty"))); code != ExitNoUnit {
		t.Errorf("single: exit %d, want %d:\n%s", code, ExitNoUnit, out)
	}
	in := planInput("live")
	in.All, in.Parallelism = true, 2
	if code, out := e.run(mustScript(t, PlanScript, in)); code != ExitNoUnit {
		t.Errorf("all: exit %d, want %d:\n%s", code, ExitNoUnit, out)
	}
	e.noPlainLeft()
}

func TestPlanScriptPlanFailure(t *testing.T) {
	e := newScriptEnv(t)
	e.unit("repo/live/vpc")
	if code, out := e.run(mustScript(t, PlanScript, planInput("live/vpc")), "FAKE_TG_FAIL=plan"); code != ExitPlanFailed {
		t.Errorf("exit %d, want %d:\n%s", code, ExitPlanFailed, out)
	}
	e.noPlainLeft()
}

func TestPlanScriptTooOld(t *testing.T) {
	cases := map[string]int{"v0.99.9": ExitTooOld, "0.68.2": ExitTooOld, "v1.0.0": 0, "1.0.0": 0, "v1.10.3": 0, "v1.0.0-rc1": 0, "v2.0.0": 0}
	for version, want := range cases {
		e := newScriptEnv(t)
		e.unit("repo/live/vpc")
		if code, out := e.run(mustScript(t, PlanScript, planInput("live/vpc")), "FAKE_TG_VERSION="+version); code != want {
			t.Errorf("version %s: exit %d, want %d:\n%s", version, code, want, out)
		}
	}
}

func TestPlanScriptMissingTool(t *testing.T) {
	for _, missing := range []string{"terragrunt", "terraform", "openssl", "find", "awk"} {
		e := newScriptEnv(t)
		e.unit("repo/live/vpc")
		e.remove(missing)
		if code, out := e.run(mustScript(t, PlanScript, planInput("live/vpc"))); code != ExitMissingTool {
			t.Errorf("without %s: exit %d, want %d:\n%s", missing, code, ExitMissingTool, out)
		}
	}
	// tofu stands in for terraform.
	e := newScriptEnv(t)
	e.unit("repo/live/vpc")
	e.remove("terraform")
	e.write(filepath.Join(e.tools, "tofu"), "#!/bin/sh\nexit 0\n", 0o755)
	if code, out := e.run(mustScript(t, PlanScript, planInput("live/vpc"))); code != 0 {
		t.Errorf("with tofu: exit %d:\n%s", code, out)
	}
}

func TestScriptsRefuseABadKey(t *testing.T) {
	e := newScriptEnv(t)
	e.unit("repo/live/vpc")
	for _, key := range []string{"", "abc", strings.Repeat("g", 64)} {
		e.key = PlanKey{}
		script := mustScript(t, PlanScript, planInput("live/vpc"))
		cmd := exec.Command("/bin/sh", "-e", "-c", script) //nolint:gosec // the script under test
		cmd.Dir = e.root
		cmd.Env = []string{"PATH=" + e.tools, "TMPDIR=" + e.tmp, "FAKE_TG_LOG=" + e.log, KeyVar + "=" + key}
		err := cmd.Run()
		var exit *exec.ExitError
		if !errors.As(err, &exit) || exit.ExitCode() != ExitSeal {
			t.Errorf("key %q: %v, want exit %d", key, err, ExitSeal)
		}
	}
}

func (e *scriptEnv) planThen(in ScriptInput) {
	e.t.Helper()
	if code, out := e.run(mustScript(e.t, PlanScript, in)); code != 0 {
		e.t.Fatalf("plan: exit %d:\n%s", code, out)
	}
	_ = os.Remove(e.log)
}

func TestApplyScriptAppliesSavedPlan(t *testing.T) {
	e := newScriptEnv(t)
	e.unit("repo/live/vpc")
	e.planThen(planInput("live/vpc"))
	code, out := e.run(mustScript(t, ApplyScript, planInput("live/vpc")))
	if code != 0 {
		t.Fatalf("exit %d:\n%s", code, out)
	}
	if got := e.readAbs(e.applied); got != "APPLIED vpc: PLAN vpc SECRETVALUE\n" {
		t.Errorf("applied = %q", got)
	}
	log := e.readAbs(e.log)
	if !strings.Contains(log, "run -- apply -input=false -no-color "+e.tmp) || strings.Contains(log, "run -- plan") || strings.Contains(log, " plan ") {
		t.Errorf("terragrunt calls (apply must not plan):\n%s", log)
	}
	if strings.Contains(out, "SECRETVALUE") {
		t.Errorf("the output prints plan content:\n%s", out)
	}
	e.noPlainLeft()
}

func TestApplyScriptAll(t *testing.T) {
	e := newScriptEnv(t)
	e.unit("repo/live/a")
	e.unit("repo/live/deep/b")
	in := planInput("live")
	in.All, in.Parallelism = true, 2
	e.planThen(in)
	if code, out := e.run(mustScript(t, ApplyScript, in)); code != 0 {
		t.Fatalf("exit %d:\n%s", code, out)
	}
	applied := e.readAbs(e.applied)
	for _, want := range []string{"APPLIED a/: PLAN a SECRETVALUE\n", "APPLIED deep/b/: PLAN deep/b SECRETVALUE\n"} {
		if !strings.Contains(applied, want) {
			t.Errorf("applied lacks %q:\n%s", want, applied)
		}
	}
	if log := e.readAbs(e.log); !strings.Contains(log, "run --all --non-interactive --parallelism 2 --no-auto-approve apply --out-dir "+e.tmp) {
		t.Errorf("terragrunt calls:\n%s", log)
	}
	e.noPlainLeft()
}

func TestApplyScriptStalePlan(t *testing.T) {
	e := newScriptEnv(t)
	e.unit("repo/live/vpc")
	e.planThen(planInput("live/vpc"))
	code, out := e.run(mustScript(t, ApplyScript, planInput("live/vpc")), "FAKE_TG_STALE=1")
	if code != ExitStalePlan {
		t.Errorf("stale: exit %d, want %d:\n%s", code, ExitStalePlan, out)
	}
	if !strings.Contains(out, "Saved plan is stale") {
		t.Errorf("the apply output was not streamed:\n%s", out)
	}
	if code, out := e.run(mustScript(t, ApplyScript, planInput("live/vpc")), "FAKE_TG_FAIL=apply"); code != ExitApplyFailed {
		t.Errorf("failed apply: exit %d, want %d:\n%s", code, ExitApplyFailed, out)
	}
	e.noPlainLeft()
}

func TestApplyScriptOutputs(t *testing.T) {
	e := newScriptEnv(t)
	e.unit("repo/live/vpc")
	e.planThen(planInput("live/vpc"))
	in := planInput("live/vpc")
	in.Outputs = ".yumdrake/terragrunt/s/t1/outputs.json.enc"
	script := mustScript(t, ApplyScript, in)
	code, out := e.run(script)
	if code != 0 {
		t.Fatalf("exit %d:\n%s", code, out)
	}
	if got := e.open(in.Outputs); got != "{\"vpc_id\":{\"sensitive\":false,\"type\":\"string\",\"value\":\"vpc-123\"}}\n" {
		t.Errorf("outputs = %q", got)
	}
	if strings.Contains(out, "vpc-123") || strings.Contains(e.read(in.Outputs), "vpc-123") {
		t.Error("the outputs are printed or kept in the clear")
	}
	if code, out := e.run(script, "FAKE_TG_FAIL=output"); code != ExitOutput {
		t.Errorf("failed output: exit %d, want %d:\n%s", code, ExitOutput, out)
	}
	e.noPlainLeft()

	all := planInput("live")
	all.All, all.Parallelism, all.Outputs = true, 1, in.Outputs
	if _, err := ApplyScript(all); err == nil {
		t.Error("ApplyScript accepted Outputs with All")
	}
}

func TestScriptsQuoteValues(t *testing.T) {
	e := newScriptEnv(t)
	from, path, plans := "re'po", "li$(touch pwned)ve", "pl'ans$(touch pwned2)"
	e.unit(from + "/" + path)
	in := ScriptInput{From: from, Path: path, Plans: plans, Outputs: "o'ut/$(touch pwned3).enc"}
	if code, out := e.run(mustScript(t, PlanScript, in)); code != 0 {
		t.Fatalf("plan: exit %d:\n%s", code, out)
	}
	if code, out := e.run(mustScript(t, ApplyScript, in)); code != 0 {
		t.Fatalf("apply: exit %d:\n%s", code, out)
	}
	for _, name := range []string{"pwned", "pwned2", "pwned3"} {
		if _, err := os.Stat(filepath.Join(e.root, name)); err == nil {
			t.Errorf("%s was created: a value ran as shell", name)
		}
	}
	if got := e.read(plans + "/index"); got != path+"\n" {
		t.Errorf("index = %q", got)
	}
	e.open("o'ut/$(touch pwned3).enc")
}

func TestScriptsRefuseUnusableInput(t *testing.T) {
	for name, in := range map[string]ScriptInput{
		"empty from":       {Path: ".", Plans: "p"},
		"empty plans":      {From: "r", Path: "."},
		"absolute path":    {From: "r", Path: "/etc", Plans: "p"},
		"parent in path":   {From: "r", Path: "a/../../b", Plans: "p"},
		"newline in path":  {From: "r", Path: "a\nb", Plans: "p"},
		"NUL in plans":     {From: "r", Path: ".", Plans: "p\x00q"},
		"all, no parallel": {From: "r", Path: ".", Plans: "p", All: true},
		"parent in plans":  {From: "r", Path: ".", Plans: "../p"},
	} {
		if _, err := PlanScript(in); err == nil {
			t.Errorf("%s: PlanScript accepted the input", name)
		}
		if _, err := ApplyScript(in); err == nil {
			t.Errorf("%s: ApplyScript accepted the input", name)
		}
	}
}

func TestOutputScript(t *testing.T) {
	e := newScriptEnv(t)
	e.unit("repo/live/vpc")
	in := ScriptInput{From: "repo", Path: "live/vpc", Outputs: ".yumdrake/terragrunt/s/t1/outputs.json.enc"}
	script := mustScript(t, OutputScript, in)
	code, out := e.run(script)
	if code != 0 {
		t.Fatalf("exit %d:\n%s", code, out)
	}
	if got := e.open(in.Outputs); got != "{\"vpc_id\":{\"sensitive\":false,\"type\":\"string\",\"value\":\"vpc-123\"}}\n" {
		t.Errorf("outputs = %q", got)
	}
	if strings.Contains(out, "vpc-123") || strings.Contains(e.read(in.Outputs), "vpc-123") {
		t.Error("the outputs are printed or kept in the clear")
	}
	if log := e.readAbs(e.log); strings.Contains(log, "plan") || strings.Contains(log, "apply") {
		t.Errorf("the output task must only read outputs:\n%s", log)
	}
	if code, out := e.run(script, "FAKE_TG_FAIL=output"); code != ExitOutput {
		t.Errorf("failed output: exit %d, want %d:\n%s", code, ExitOutput, out)
	}
	e.noPlainLeft()
	if _, err := OutputScript(ScriptInput{From: "repo", Path: "."}); err == nil {
		t.Error("OutputScript accepted no Outputs")
	}
	all := in
	all.All, all.Parallelism = true, 1
	if _, err := OutputScript(all); err == nil {
		t.Error("OutputScript accepted All")
	}
}
