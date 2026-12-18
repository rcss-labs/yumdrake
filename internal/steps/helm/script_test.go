package helm

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/rcss-labs/yumdrake/internal/spec"
)

const testPassword = "s3cret-pass-word"

var coreTools = []string{"openssl", "sed", "awk", "mktemp", "grep", "cat", "rm", "mkdir", "tr"}

// scriptEnv is a temp workspace the scripts run in, with a tool folder as the
// only PATH so a missing tool really is missing.
type scriptEnv struct {
	t     *testing.T
	root  string // the workspace root: the scripts' working directory
	tools string
	tmp   string // TMPDIR of the scripts
	state string // the fake helm's state folder
}

func newScriptEnv(t *testing.T) *scriptEnv {
	t.Helper()
	dir := t.TempDir()
	e := &scriptEnv{t: t, root: filepath.Join(dir, "ws"), tools: filepath.Join(dir, "bin"),
		tmp: filepath.Join(dir, "tmp"), state: filepath.Join(dir, "state")}
	for _, d := range []string{e.root, e.tools, e.tmp, e.state} {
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
	fake, err := os.ReadFile("testdata/fake-helm.sh")
	if err != nil {
		t.Fatal(err)
	}
	e.write(filepath.Join(e.tools, "helm"), string(fake), 0o755)
	// sha256sum prints "<hex>  <file>"; openssl's -r format is "<hex> *<file>", which awk reads the same.
	e.write(filepath.Join(e.tools, "sha256sum"), "#!/bin/sh\nexec openssl dgst -sha256 -r \"$@\"\n", 0o755)
	e.write(filepath.Join(e.tools, "aws"), `#!/bin/sh
printf '%s\n' "$*" >> "${FAKE_HELM_DIR:?}/aws.log"
case "$1 $2" in
"eks update-kubeconfig")
	case " ${FAKE_AWS_FAIL:-} " in *" eks "*) echo "An error occurred (AccessDenied)" >&2; exit 254 ;; esac
	while [ $# -gt 0 ]; do case $1 in --kubeconfig) echo "kubeconfig" > "$2"; shift 2 ;; *) shift ;; esac; done
	echo "Added new context arn:aws:eks:eu-west-1:111111111111:cluster/prod to kubeconfig" ;;
"ecr get-login-password")
	case " ${FAKE_AWS_FAIL:-} " in *" ecr "*) echo "An error occurred" >&2; exit 254 ;; esac
	echo "ecr-token-secret" ;;
*) echo "fake aws: unexpected: $*" >&2; exit 64 ;;
esac
`, 0o755)
	e.setRevision(0)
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

func (e *scriptEnv) setRevision(n int) {
	e.t.Helper()
	e.write(filepath.Join(e.state, "revision"), itoa(n)+"\n", 0o644)
}

func itoa(n int) string {
	if n == 0 {
		return "0"
	}
	var b []byte
	for ; n > 0; n /= 10 {
		b = append([]byte{byte('0' + n%10)}, b...)
	}
	return string(b)
}

func (e *scriptEnv) remove(tool string) {
	e.t.Helper()
	if err := os.Remove(filepath.Join(e.tools, tool)); err != nil {
		e.t.Fatal(err)
	}
}

// run runs the script under /bin/sh -e, as run-code's bootstrap does, and
// returns its exit status and combined output. The output never holds a
// secret of the tests.
func (e *scriptEnv) run(script string, env ...string) (int, string) {
	e.t.Helper()
	cmd := exec.Command("/bin/sh", "-e", "-c", script) //nolint:gosec // the script under test
	cmd.Dir = e.root
	cmd.Env = append([]string{"PATH=" + e.tools, "TMPDIR=" + e.tmp, "HOME=" + e.tmp, "FAKE_HELM_DIR=" + e.state}, env...)
	var out bytes.Buffer
	cmd.Stdout, cmd.Stderr = &out, &out
	err := cmd.Run()
	for _, leak := range []string{testPassword, "SECRET-STDOUT", "SECRET-RENDER-VALUE", "ecr-token-secret", "hunter2"} {
		if strings.Contains(out.String(), leak) {
			e.t.Errorf("the script printed %q:\n%s", leak, out.String())
		}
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

// mustRun runs the script and expects exit status 0.
func (e *scriptEnv) mustRun(script string, env ...string) string {
	e.t.Helper()
	code, out := e.run(script, env...)
	if code != 0 {
		e.t.Fatalf("exit %d:\n%s", code, out)
	}
	return out
}

func (e *scriptEnv) read(path string) string {
	e.t.Helper()
	data, err := os.ReadFile(filepath.Join(e.root, path))
	if err != nil {
		e.t.Fatalf("reading %s: %v", path, err)
	}
	return string(data)
}

func (e *scriptEnv) helmLog() string {
	data, _ := os.ReadFile(filepath.Join(e.state, "log"))
	return string(data)
}

func (e *scriptEnv) awsLog() string {
	data, _ := os.ReadFile(filepath.Join(e.state, "aws.log"))
	return string(data)
}

func (e *scriptEnv) revision() string {
	data, _ := os.ReadFile(filepath.Join(e.state, "revision"))
	return strings.TrimSpace(string(data))
}

// noTempLeft checks that the scripts' temp folder was emptied.
func (e *scriptEnv) noTempLeft() {
	e.t.Helper()
	if left, _ := os.ReadDir(e.tmp); len(left) != 0 {
		e.t.Errorf("the temporary folder was not removed: %v", left)
	}
}

func sum(s string) string {
	h := sha256.Sum256([]byte(s))
	return hex.EncodeToString(h[:])
}

func ociInput() ScriptInput {
	return ScriptInput{
		Cluster: "prod", Region: "eu-west-1", Namespace: "web", Release: "web",
		HelmVersion: "3.16.2", DiffVersion: "3.9.11",
		ChartKind: spec.HelmChartOCI, Chart: "oci://registry.example.com/charts/web", Version: "1.2.3",
		HelmTimeout: 10 * time.Minute, Out: "out/inspect",
	}
}

func repoInput() ScriptInput {
	in := ociInput()
	in.ChartKind, in.Chart, in.Repo = spec.HelmChartRepo, "web", "https://charts.example.com"
	return in
}

func localInput() ScriptInput {
	in := ociInput()
	in.ChartKind, in.Chart, in.Version, in.From = spec.HelmChartLocal, "charts/web", "", "repo"
	return in
}

func mustScript(t *testing.T, script string, err error) string {
	t.Helper()
	if err != nil {
		t.Fatal(err)
	}
	return script
}

// inspect runs DiffScript for in and returns what it kept.
func (e *scriptEnv) inspect(in ScriptInput, env ...string) Meta {
	e.t.Helper()
	script, err := DiffScript(in)
	e.mustRun(mustScript(e.t, script, err), env...)
	meta, err := ParseMeta([]byte(e.read(in.Out + "/" + MetaFile)))
	if err != nil {
		e.t.Fatal(err)
	}
	return meta
}

func TestDiffScriptKeepsChangesAndMeta(t *testing.T) {
	e := newScriptEnv(t)
	in := ociInput()
	in.Values = []string{"values/prod.yaml"}
	in.Set = map[string]string{"image.tag": "v2"}
	in.From = "repo"
	e.write(filepath.Join(e.root, "repo/values/prod.yaml"), "a: 1\n", 0o644)
	e.setRevision(3)
	meta := e.inspect(in)
	want := Meta{Revision: 3, ChartDigest: "sha256:" + sum("chart-bytes"), Render: sum("SECRET-RENDER-VALUE\n")}
	if meta != want {
		t.Fatalf("meta %+v, want %+v", meta, want)
	}
	changes, err := ParseChanges([]byte(e.read("out/inspect/" + ChangesFile)))
	if err != nil || changes.Change != 1 || changes.Resources[0].Name != "web" {
		t.Fatalf("changes %+v, %v", changes, err)
	}
	log := e.helmLog()
	for _, want := range []string{
		"pull oci://registry.example.com/charts/web --version 1.2.3",
		"diff upgrade web", "-n web", "--allow-unreleased", "--output json", "--output diff --show-secrets --no-color",
		"-f ./repo/values/prod.yaml", "--set image.tag=v2",
	} {
		if !strings.Contains(log, want) {
			t.Errorf("the helm log lacks %q:\n%s", want, log)
		}
	}
	if !strings.Contains(e.awsLog(), "eks update-kubeconfig --name prod --region eu-west-1 --kubeconfig") {
		t.Errorf("aws log: %s", e.awsLog())
	}
	e.noTempLeft()
}

func TestDiffScriptNotInstalledAndEmptyDiff(t *testing.T) {
	e := newScriptEnv(t)
	meta := e.inspect(ociInput(), "FAKE_HELM_DIFF_JSON=")
	if meta.Revision != 0 {
		t.Fatalf("revision %d for a release that is not installed", meta.Revision)
	}
	changes, err := ParseChanges([]byte(e.read("out/inspect/" + ChangesFile)))
	if err != nil || !changes.NoChanges() {
		t.Fatalf("changes %+v, %v", changes, err)
	}
}

func TestDiffScriptRepoAndLocalCharts(t *testing.T) {
	e := newScriptEnv(t)
	meta := e.inspect(repoInput())
	if meta.ChartDigest == "" || !strings.Contains(e.helmLog(), "pull web --repo https://charts.example.com --version 1.2.3") {
		t.Fatalf("repo chart: %+v\n%s", meta, e.helmLog())
	}
	e = newScriptEnv(t)
	e.write(filepath.Join(e.root, "repo/charts/web/Chart.yaml"), "name: web\n", 0o644)
	meta = e.inspect(localInput())
	if meta.ChartDigest != "" {
		t.Fatalf("a local chart has no digest: %+v", meta)
	}
	if log := e.helmLog(); !strings.Contains(log, "package ./repo/charts/web -d") || strings.Contains(log, "dependency") {
		t.Fatalf("local chart:\n%s", log)
	}
}

func TestScriptsFailWithTheirExitStatus(t *testing.T) {
	tests := []struct {
		name  string
		setup func(e *scriptEnv)
		env   []string
		in    func() ScriptInput
		want  int
		say   string
	}{
		{"missing helm", func(e *scriptEnv) { e.remove("helm") }, nil, ociInput, ExitMissingTool, "helm"},
		{"missing aws", func(e *scriptEnv) { e.remove("aws") }, nil, ociInput, ExitMissingTool, "aws"},
		{"missing sha256sum", func(e *scriptEnv) { e.remove("sha256sum") }, nil, ociInput, ExitMissingTool, "sha256sum"},
		{"wrong helm version", nil, []string{"FAKE_HELM_VERSION=v3.15.0"}, ociInput, ExitVersion, "helm"},
		{"wrong helm-diff version", nil, []string{"FAKE_HELM_DIFF_PLUGIN=3.8.0"}, ociInput, ExitVersion, "helm-diff"},
		{"no helm-diff plugin", nil, []string{"FAKE_HELM_DIFF_PLUGIN=-"}, ociInput, ExitVersion, "helm-diff"},
		{"cluster refused", nil, []string{"FAKE_AWS_FAIL=eks"}, ociInput, ExitCluster, "prod"},
		{"history fails for another reason", nil, []string{"FAKE_HELM_FAIL=history"}, ociInput, ExitCluster, "unreachable"},
		{"chart cannot be pulled", nil, []string{"FAKE_HELM_FAIL=pull"}, ociInput, ExitChart, "chart"},
		{"diff fails", nil, []string{"FAKE_HELM_FAIL=diff"}, ociInput, ExitDiff, "Error: helm diff failed"},
		{"local chart missing", nil, nil, localInput, ExitChart, "not found"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			e := newScriptEnv(t)
			if tt.setup != nil {
				tt.setup(e)
			}
			script, err := DiffScript(tt.in())
			code, out := e.run(mustScript(t, script, err), tt.env...)
			if code != tt.want || !strings.Contains(out, tt.say) {
				t.Fatalf("exit %d, want %d containing %q:\n%s", code, tt.want, tt.say, out)
			}
			e.noTempLeft()
		})
	}
}

func TestLogins(t *testing.T) {
	login := func(in ScriptInput) ScriptInput {
		in.Login, in.RepositoryURL = true, "https://charts.example.com"
		return in
	}
	t.Run("https repository", func(t *testing.T) {
		e := newScriptEnv(t)
		e.inspect(login(repoInput()), "YD_HELM_REPO_USERNAME=bot", "YD_HELM_REPO_PASSWORD="+testPassword)
		log := e.helmLog()
		if !strings.Contains(log, "repo add yd-repo https://charts.example.com --username bot --password-stdin") ||
			!strings.Contains(log, "stdin="+testPassword) || !strings.Contains(log, "pull yd-repo/web --version 1.2.3") {
			t.Fatalf("log:\n%s", log)
		}
		if strings.Contains(log, "--repo") {
			t.Fatalf("a logged-in chart is pulled from the added repository:\n%s", log)
		}
		assertPasswordGone(t, log)
	})
	t.Run("oci registry", func(t *testing.T) {
		e := newScriptEnv(t)
		in := login(ociInput())
		in.RepositoryURL = "oci://registry.example.com/charts"
		e.inspect(in, "YD_HELM_REPO_USERNAME=bot", "YD_HELM_REPO_PASSWORD="+testPassword)
		log := e.helmLog()
		if !strings.Contains(log, "registry login registry.example.com --username bot --password-stdin") || !strings.Contains(log, "stdin="+testPassword) {
			t.Fatalf("log:\n%s", log)
		}
		assertPasswordGone(t, log)
	})
	t.Run("ecr without credentials", func(t *testing.T) {
		e := newScriptEnv(t)
		in := ociInput()
		in.Chart = "oci://111111111111.dkr.ecr.eu-central-1.amazonaws.com/charts/web"
		e.inspect(in)
		if !strings.Contains(e.awsLog(), "ecr get-login-password --region eu-central-1") {
			t.Fatalf("aws log: %s", e.awsLog())
		}
		log := e.helmLog()
		if !strings.Contains(log, "registry login 111111111111.dkr.ecr.eu-central-1.amazonaws.com --username AWS --password-stdin") || !strings.Contains(log, "stdin=ecr-token-secret") {
			t.Fatalf("log:\n%s", log)
		}
	})
	t.Run("no login for a public registry", func(t *testing.T) {
		e := newScriptEnv(t)
		e.inspect(ociInput())
		if strings.Contains(e.helmLog(), "registry login") || strings.Contains(e.awsLog(), "ecr get-login") {
			t.Fatalf("log:\n%s\n%s", e.helmLog(), e.awsLog())
		}
	})
	t.Run("login failures", func(t *testing.T) {
		for name, tc := range map[string]struct {
			in  ScriptInput
			env []string
		}{
			"repo add": {login(repoInput()), []string{"FAKE_HELM_FAIL=repo-add"}},
			"oci login": {func() ScriptInput {
				in := login(ociInput())
				in.RepositoryURL = "oci://registry.example.com"
				return in
			}(), []string{"FAKE_HELM_FAIL=registry-login"}},
			"ecr": {func() ScriptInput {
				in := ociInput()
				in.Chart = "oci://1.dkr.ecr.us-east-1.amazonaws.com/w"
				return in
			}(), []string{"FAKE_AWS_FAIL=ecr"}},
		} {
			t.Run(name, func(t *testing.T) {
				e := newScriptEnv(t)
				script, err := DiffScript(tc.in)
				code, out := e.run(mustScript(t, script, err), append(tc.env, "YD_HELM_REPO_USERNAME=bot", "YD_HELM_REPO_PASSWORD="+testPassword)...)
				if code != ExitLogin {
					t.Fatalf("exit %d, want %d:\n%s", code, ExitLogin, out)
				}
			})
		}
	})
}

// assertPasswordGone checks that no helm call after the login saw the password in its environment.
func assertPasswordGone(t *testing.T, log string) {
	t.Helper()
	for _, line := range strings.Split(log, "\n") {
		if strings.HasPrefix(line, "pull ") || strings.HasPrefix(line, "diff ") || strings.HasPrefix(line, "history ") {
			if !strings.HasSuffix(line, "pw=unset") {
				t.Errorf("the password stayed in the environment: %s", line)
			}
		}
	}
}

func TestSetValuesAreEscapedAndQuoted(t *testing.T) {
	e := newScriptEnv(t)
	in := ociInput()
	in.Set = map[string]string{"a": `x,y\z`, "b": `it's "q" $(touch pwned) ; rm -rf /`}
	e.inspect(in)
	log := e.helmLog()
	if !strings.Contains(log, `--set a=x\,y\\z`) || !strings.Contains(log, `--set b=it's "q" $(touch pwned) ; rm -rf /`) {
		t.Fatalf("log:\n%s", log)
	}
	if _, err := os.Stat(filepath.Join(e.root, "pwned")); err == nil {
		t.Fatal("a set value was run as shell")
	}
}

func TestInputsAreChecked(t *testing.T) {
	mut := func(f func(*ScriptInput)) ScriptInput { in := ociInput(); f(&in); return in }
	for name, in := range map[string]ScriptInput{
		"release quote":       mut(func(in *ScriptInput) { in.Release = "web'; touch x; '" }),
		"namespace":           mut(func(in *ScriptInput) { in.Namespace = "Web" }),
		"cluster":             mut(func(in *ScriptInput) { in.Cluster = "a b" }),
		"region":              mut(func(in *ScriptInput) { in.Region = "eu west" }),
		"helm version":        mut(func(in *ScriptInput) { in.HelmVersion = "v3" }),
		"diff version":        mut(func(in *ScriptInput) { in.DiffVersion = "" }),
		"chart kind":          mut(func(in *ScriptInput) { in.ChartKind = "" }),
		"oci without version": mut(func(in *ScriptInput) { in.Version = "" }),
		"repo without url":    func() ScriptInput { in := repoInput(); in.Repo = ""; return in }(),
		"local without from":  func() ScriptInput { in := localInput(); in.From = ""; return in }(),
		"values without from": mut(func(in *ScriptInput) { in.Values = []string{"v.yaml"} }),
		"value path escapes":  mut(func(in *ScriptInput) { in.From = "repo"; in.Values = []string{"../x"} }),
		"out":                 mut(func(in *ScriptInput) { in.Out = "/abs" }),
		"set key":             mut(func(in *ScriptInput) { in.Set = map[string]string{"a=b": "c"} }),
		"login without url":   mut(func(in *ScriptInput) { in.Login = true }),
	} {
		t.Run(name, func(t *testing.T) {
			if script, err := DiffScript(in); err == nil {
				t.Fatalf("want an error, got a script:\n%s", script)
			}
		})
	}
	if _, err := UpgradeScript(ociInput(), Meta{Revision: 1, Render: sum("x")}); err == nil {
		t.Fatal("an upgrade of an oci chart without the inspected digest must be refused")
	}
	if _, err := UpgradeScript(mut(func(in *ScriptInput) { in.HelmTimeout = 0 }), Meta{Revision: 1, ChartDigest: "sha256:" + sum("x"), Render: sum("x")}); err == nil {
		t.Fatal("a zero timeout must be refused")
	}
	if _, err := RollbackScript(ociInput(), Meta{Revision: 3}); err == nil {
		t.Fatal("a rollback without a target must be refused")
	}
}

func (e *scriptEnv) upgrade(in ScriptInput, m Meta, env ...string) (int, string) {
	e.t.Helper()
	in.Out = "out/result"
	script, err := UpgradeScript(in, m)
	return e.run(mustScript(e.t, script, err), env...)
}

func TestUpgradeScript(t *testing.T) {
	e := newScriptEnv(t)
	e.setRevision(3)
	m := e.inspect(ociInput())
	if code, out := e.upgrade(ociInput(), m); code != 0 || strings.TrimSpace(out) != "" {
		t.Fatalf("exit %d, output must be empty:\n%s", code, out)
	}
	if got := e.read("out/result"); got != "revision=4\n" {
		t.Fatalf("result %q", got)
	}
	if res, err := ParseResult([]byte(e.read("out/result"))); err != nil || res != 4 {
		t.Fatalf("%d, %v", res, err)
	}
	log := e.helmLog()
	if !strings.Contains(log, "upgrade --install web ") || !strings.Contains(log, "-n web --wait --atomic --timeout 600s") ||
		strings.Contains(log, "--create-namespace") || strings.Contains(log, "--rollback-on-failure") {
		t.Fatalf("helm v3 log:\n%s", log)
	}
	e.noTempLeft()
}

func TestUpgradeScriptHelm4Flag(t *testing.T) {
	e := newScriptEnv(t)
	in := ociInput()
	in.HelmVersion = "4.0.1"
	m := e.inspect(in, "FAKE_HELM_VERSION=v4.0.1")
	if code, out := e.upgrade(in, m, "FAKE_HELM_VERSION=v4.0.1"); code != 0 {
		t.Fatalf("exit %d:\n%s", code, out)
	}
	if log := e.helmLog(); !strings.Contains(log, "--rollback-on-failure") || strings.Contains(log, "--atomic") {
		t.Fatalf("helm v4 log:\n%s", log)
	}
}

func TestUpgradePassesValuesAndSet(t *testing.T) {
	e := newScriptEnv(t)
	in := ociInput()
	in.From, in.Values, in.Set = "repo", []string{"v/a.yaml", "v/b.yaml"}, map[string]string{"k": "v,1"}
	m := e.inspect(in)
	if code, out := e.upgrade(in, m); code != 0 {
		t.Fatalf("exit %d:\n%s", code, out)
	}
	if log := e.helmLog(); !strings.Contains(log, "-f ./repo/v/a.yaml -f ./repo/v/b.yaml") || !strings.Contains(log, `--set k=v\,1`) || strings.Count(log, `--set k=v\,1`) < 3 {
		t.Fatalf("log:\n%s", log)
	}
}

func TestUpgradeRefusesStaleInspection(t *testing.T) {
	tests := []struct {
		name string
		env  []string
		move func(e *scriptEnv)
		say  string
	}{
		{"chart digest", []string{"FAKE_HELM_CHART=other-chart"}, nil, "chart"},
		{"revision", nil, func(e *scriptEnv) { e.setRevision(9) }, "revision"},
		{"render", []string{"FAKE_HELM_DIFF_TEXT=another render"}, nil, "render"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			e := newScriptEnv(t)
			e.setRevision(3)
			m := e.inspect(ociInput())
			if tt.move != nil {
				tt.move(e)
			}
			code, out := e.upgrade(ociInput(), m, tt.env...)
			if code != ExitStale || !strings.Contains(out, tt.say) {
				t.Fatalf("exit %d, want %d naming %q:\n%s", code, ExitStale, tt.say, out)
			}
			if strings.Contains(e.helmLog(), "upgrade --install") || e.revision() == "4" {
				t.Fatalf("a stale upgrade changed the release:\n%s", e.helmLog())
			}
			if _, err := os.Stat(filepath.Join(e.root, "out/result")); err == nil {
				t.Fatal("a stale upgrade left a result")
			}
		})
	}
}

func TestUpgradeFailurePrintsOnlyTheErrorLine(t *testing.T) {
	e := newScriptEnv(t)
	m := e.inspect(ociInput())
	code, out := e.upgrade(ociInput(), m, "FAKE_HELM_FAIL=upgrade")
	if code != ExitHelmFailed {
		t.Fatalf("exit %d:\n%s", code, out)
	}
	if !strings.Contains(out, "Error: UPGRADE FAILED: context deadline exceeded") {
		t.Fatalf("the error line is missing:\n%s", out)
	}
	// run() already fails the test when "hunter2" or SECRET-STDOUT appear.
}

func TestHelmErrorLinesDoNotEchoValues(t *testing.T) {
	e := newScriptEnv(t)
	m := e.inspect(ociInput())
	const line = `Error: UPGRADE FAILED: Deployment.apps "web" is invalid: spec.template.env: Invalid value: "TOPSECRETVAL": must not be set`
	code, out := e.upgrade(ociInput(), m, "FAKE_HELM_FAIL=upgrade", "FAKE_HELM_ERROR="+line)
	if code != ExitHelmFailed {
		t.Fatalf("exit %d:\n%s", code, out)
	}
	for _, leaked := range []string{"TOPSECRETVAL", `"web"`, "must not be set"} {
		if strings.Contains(out, leaked) {
			t.Errorf("the log echoes %q:\n%s", leaked, out)
		}
	}
	if !strings.Contains(out, `Error: UPGRADE FAILED: Deployment.apps "***" is invalid: spec.template.env: Invalid value: ***`) {
		t.Errorf("the redacted error line is missing:\n%s", out)
	}
	if code, out := e.upgrade(ociInput(), m, "FAKE_HELM_FAIL=upgrade", `FAKE_HELM_ERROR=Error: bad "unterminated TOPSECRETVAL`); code != ExitHelmFailed || strings.Contains(out, "TOPSECRETVAL") {
		t.Errorf("an unpaired quote leaks: exit %d\n%s", code, out)
	}
}

func TestRevisionUnreadAfterAChangeExits19(t *testing.T) {
	if ExitRevisionUnread != 19 {
		t.Fatalf("ExitRevisionUnread = %d", ExitRevisionUnread)
	}
	t.Run("upgrade", func(t *testing.T) {
		e := newScriptEnv(t)
		m := e.inspect(ociInput())
		code, out := e.upgrade(ociInput(), m, "FAKE_HELM_FAIL=history-after")
		if code != ExitRevisionUnread || !strings.Contains(out, "the change was made") || !strings.Contains(e.helmLog(), "upgrade --install") {
			t.Fatalf("exit %d:\n%s", code, out)
		}
	})
	t.Run("rollback", func(t *testing.T) {
		e := newScriptEnv(t)
		e.setRevision(4)
		in := ociInput()
		in.Out = "out/result"
		script, err := RollbackScript(in, Meta{Revision: 4, Target: 3})
		code, out := e.run(mustScript(t, script, err), "FAKE_HELM_FAIL=history-after")
		if code != ExitRevisionUnread || !strings.Contains(e.helmLog(), "rollback web 3") {
			t.Fatalf("exit %d:\n%s", code, out)
		}
	})
	t.Run("a failure before the change keeps its own status", func(t *testing.T) {
		e := newScriptEnv(t)
		e.setRevision(4)
		in := ociInput()
		in.Out = "out/result"
		script, err := RollbackScript(in, Meta{Revision: 4, Target: 3})
		if code, _ := e.run(mustScript(t, script, err), "FAKE_HELM_FAIL=history"); code != ExitCluster {
			t.Fatalf("exit %d, want %d", code, ExitCluster)
		}
	})
}

func TestUpgradeOfLocalChartSkipsTheDigest(t *testing.T) {
	e := newScriptEnv(t)
	e.write(filepath.Join(e.root, "repo/charts/web/Chart.yaml"), "name: web\n", 0o644)
	m := e.inspect(localInput())
	if code, out := e.upgrade(localInput(), m); code != 0 {
		t.Fatalf("exit %d:\n%s", code, out)
	}
}

func TestRollbackScripts(t *testing.T) {
	in := ociInput()
	in.ChartKind, in.Chart, in.Version = "", "", ""
	t.Run("previous revision", func(t *testing.T) {
		e := newScriptEnv(t)
		e.setRevision(4)
		script, err := RollbackInspectScript(in)
		e.mustRun(mustScript(t, script, err))
		m, err := ParseMeta([]byte(e.read("out/inspect/" + MetaFile)))
		if err != nil || m.Revision != 4 || m.Target != 3 {
			t.Fatalf("%+v, %v", m, err)
		}
		if log := e.helmLog(); !strings.Contains(log, "diff rollback web 3") || !strings.Contains(log, "--output json") {
			t.Fatalf("log:\n%s", log)
		}
		in := in
		in.Out = "out/result"
		act, err := RollbackScript(in, m)
		e.mustRun(mustScript(t, act, err))
		if got := e.read("out/result"); got != "revision=5\n" {
			t.Fatalf("result %q", got)
		}
		if log := e.helmLog(); !strings.Contains(log, "rollback web 3 -n web --wait --timeout 600s") {
			t.Fatalf("log:\n%s", log)
		}
	})
	t.Run("a revision", func(t *testing.T) {
		e := newScriptEnv(t)
		e.setRevision(4)
		in := in
		in.Revision = 2
		script, err := RollbackInspectScript(in)
		e.mustRun(mustScript(t, script, err))
		m, _ := ParseMeta([]byte(e.read("out/inspect/" + MetaFile)))
		if m.Target != 2 {
			t.Fatalf("%+v", m)
		}
	})
	t.Run("revision not in history", func(t *testing.T) {
		e := newScriptEnv(t)
		e.setRevision(4)
		in := in
		in.Revision = 9
		script, err := RollbackInspectScript(in)
		if code, out := e.run(mustScript(t, script, err)); code != ExitNotFound || !strings.Contains(out, "9") {
			t.Fatalf("exit %d:\n%s", code, out)
		}
	})
	t.Run("no previous revision", func(t *testing.T) {
		e := newScriptEnv(t)
		e.setRevision(1)
		script, err := RollbackInspectScript(in)
		if code, out := e.run(mustScript(t, script, err)); code != ExitNotFound {
			t.Fatalf("exit %d:\n%s", code, out)
		}
	})
	t.Run("release not found", func(t *testing.T) {
		e := newScriptEnv(t)
		script, err := RollbackInspectScript(in)
		if code, out := e.run(mustScript(t, script, err)); code != ExitNotFound {
			t.Fatalf("exit %d:\n%s", code, out)
		}
	})
	t.Run("stale", func(t *testing.T) {
		e := newScriptEnv(t)
		e.setRevision(5)
		in := in
		in.Out = "out/result"
		script, err := RollbackScript(in, Meta{Revision: 4, Target: 3})
		code, _ := e.run(mustScript(t, script, err))
		if code != ExitStale || strings.Contains(e.helmLog(), "rollback web") {
			t.Fatalf("exit %d, log:\n%s", code, e.helmLog())
		}
	})
	t.Run("failure", func(t *testing.T) {
		e := newScriptEnv(t)
		e.setRevision(4)
		in := in
		in.Out = "out/result"
		script, err := RollbackScript(in, Meta{Revision: 4, Target: 3})
		code, out := e.run(mustScript(t, script, err), "FAKE_HELM_FAIL=rollback")
		if code != ExitHelmFailed || !strings.Contains(out, "Error: rollback failed") {
			t.Fatalf("exit %d:\n%s", code, out)
		}
	})
}

const releaseManifest = `---
# Source: web/templates/service.yaml
apiVersion: v1
kind: Service
metadata:
  name: web
  labels:
    name: not-this
spec:
  ports:
    - name: http
---
# Source: web/templates/deployment.yaml
apiVersion: apps/v1
kind: Deployment
metadata:
  name: "web"
  namespace: other
spec:
  template:
    metadata:
      name: inner
---
apiVersion: v1
kind: Secret
metadata:
  name: bad name with spaces
data:
  password: aHVudGVyMg==
---
apiVersion: v1
kind: ConfigMap
metadata:
  name: cfg
`

func TestUninstallScripts(t *testing.T) {
	in := ociInput()
	in.ChartKind, in.Chart, in.Version = "", "", ""
	t.Run("lists kinds and names, never saves the manifest", func(t *testing.T) {
		e := newScriptEnv(t)
		e.setRevision(2)
		path := filepath.Join(e.state, "manifest.yaml")
		e.write(path, releaseManifest, 0o644)
		script, err := UninstallInspectScript(in)
		e.mustRun(mustScript(t, script, err), "FAKE_HELM_MANIFEST="+path)
		m, err := ParseMeta([]byte(e.read("out/inspect/" + MetaFile)))
		if err != nil || m.Revision != 2 {
			t.Fatalf("%+v, %v", m, err)
		}
		got, err := ParseChanges([]byte(e.read("out/inspect/" + ChangesFile)))
		if err != nil {
			t.Fatal(err)
		}
		want := []Resource{
			{Change: "remove", API: "v1", Kind: "ConfigMap", Namespace: "web", Name: "cfg"},
			{Change: "remove", API: "apps/v1", Kind: "Deployment", Namespace: "other", Name: "web"},
			{Change: "remove", API: "v1", Kind: "Service", Namespace: "web", Name: "web"},
		}
		if got.Remove != 3 || len(got.Resources) != 3 {
			t.Fatalf("%+v (the Secret with an unusable name must be dropped)", got)
		}
		for i := range want {
			if got.Resources[i] != want[i] {
				t.Errorf("resource %d: %+v, want %+v", i, got.Resources[i], want[i])
			}
		}
		for _, f := range []string{"out/inspect/" + ChangesFile, "out/inspect/" + MetaFile} {
			if strings.Contains(e.read(f), "aHVudGVyMg") || strings.Contains(e.read(f), "hunter2") {
				t.Fatalf("%s holds a value", f)
			}
		}
		e.noTempLeft()
	})
	t.Run("release not installed", func(t *testing.T) {
		e := newScriptEnv(t)
		script, err := UninstallInspectScript(in)
		e.mustRun(mustScript(t, script, err))
		m, err := ParseMeta([]byte(e.read("out/inspect/" + MetaFile)))
		if err != nil || m.Revision != 0 {
			t.Fatalf("%+v, %v", m, err)
		}
		if got := strings.TrimSpace(e.read("out/inspect/" + ChangesFile)); got != "[]" {
			t.Fatalf("changes %q", got)
		}
		if strings.Contains(e.helmLog(), "get manifest") {
			t.Fatal("the manifest of a missing release was asked for")
		}
	})
	t.Run("uninstall", func(t *testing.T) {
		e := newScriptEnv(t)
		e.setRevision(2)
		in := in
		in.Out = "out/result"
		script, err := UninstallScript(in, Meta{Revision: 2})
		e.mustRun(mustScript(t, script, err))
		if got := e.read("out/result"); got != "revision=0\n" {
			t.Fatalf("result %q", got)
		}
		if log := e.helmLog(); !strings.Contains(log, "uninstall web -n web --wait --timeout 600s") {
			t.Fatalf("log:\n%s", log)
		}
	})
	t.Run("stale", func(t *testing.T) {
		e := newScriptEnv(t)
		e.setRevision(3)
		in := in
		in.Out = "out/result"
		script, err := UninstallScript(in, Meta{Revision: 2})
		if code, _ := e.run(mustScript(t, script, err)); code != ExitStale || strings.Contains(e.helmLog(), "uninstall web") {
			t.Fatalf("exit %d, log:\n%s", code, e.helmLog())
		}
	})
	t.Run("failure", func(t *testing.T) {
		e := newScriptEnv(t)
		e.setRevision(2)
		in := in
		in.Out = "out/result"
		script, err := UninstallScript(in, Meta{Revision: 2})
		if code, out := e.run(mustScript(t, script, err), "FAKE_HELM_FAIL=uninstall"); code != ExitHelmFailed || !strings.Contains(out, "Error: uninstall failed") {
			t.Fatalf("exit %d:\n%s", code, out)
		}
	})
}
