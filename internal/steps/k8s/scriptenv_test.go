package k8s

import (
	"bytes"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/rcss-labs/yumdrake/internal/manifest"
)

// leakMarkers are values the tests put where a script must never print or
// keep them (Secret data, env values, manifest bodies). run fails the test
// when one shows up in the output or in a kept file.
var leakMarkers = []string{"SECRET-VALUE", "hunter2", "CONFIGMAP-VALUE", "MANIFEST-BODY"}

var coreTools = []string{"openssl", "sed", "awk", "mktemp", "grep", "cat", "rm", "mkdir", "tr", "sort", "head", "tail", "touch", "printf", "wc", "date", "sleep", "cut", "diff"}

// scriptEnv is a temp workspace the scripts run in, with a tool folder as the
// only PATH, so a missing tool really is missing. kubectl is
// testdata/fake-kubectl.sh; the test programs it with handle.
type scriptEnv struct {
	t     *testing.T
	root  string // the workspace root: the scripts' working directory
	tools string
	tmp   string
	state string // FAKE_K8S_DIR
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
		p, err := exec.LookPath(tool)
		if err != nil {
			t.Skipf("%s is not installed", tool)
		}
		if err := os.Symlink(p, filepath.Join(e.tools, tool)); err != nil {
			t.Fatal(err)
		}
	}
	fake, err := os.ReadFile("testdata/fake-kubectl.sh")
	if err != nil {
		t.Fatal(err)
	}
	e.write(filepath.Join(e.tools, "kubectl"), string(fake), 0o755)
	e.write(filepath.Join(e.tools, "sha256sum"), "#!/bin/sh\nexec openssl dgst -sha256 -r \"$@\"\n", 0o755)
	e.write(filepath.Join(e.tools, "aws"), `#!/bin/sh
case "$1 $2" in
"eks update-kubeconfig")
	[ -f "${FAKE_K8S_DIR:?}/eks-fails" ] && { echo "An error occurred (AccessDenied)" >&2; exit 254; }
	while [ $# -gt 0 ]; do case $1 in --kubeconfig) echo "kubeconfig" > "$2"; shift 2 ;; *) shift ;; esac; done ;;
*) echo "fake aws: unexpected: $*" >&2; exit 64 ;;
esac
`, 0o755)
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

// handle sets the fake kubectl's handler: sh code sourced with kubectl's
// arguments ("$@", also "$yd_args" as one string) for every call but
// `version --client` and `get namespace`. State between calls goes in
// "$d" (FAKE_K8S_DIR).
func (e *scriptEnv) handle(sh string) { e.write(filepath.Join(e.state, "handler"), sh, 0o644) }

// file writes a file of the fake's state folder (for example "version" or "no-namespace").
func (e *scriptEnv) file(name, content string) { e.write(filepath.Join(e.state, name), content, 0o644) }

// workspace writes a file in the workspace, as a git-checkout would.
func (e *scriptEnv) workspace(rel, content string) {
	e.write(filepath.Join(e.root, rel), content, 0o644)
}

// calls returns the fake kubectl's calls, one per line.
func (e *scriptEnv) calls() []string {
	data, err := os.ReadFile(filepath.Join(e.state, "kubectl.log"))
	if err != nil {
		return nil
	}
	return strings.Split(strings.TrimRight(string(data), "\n"), "\n")
}

// remove takes a tool off the PATH.
func (e *scriptEnv) remove(tool string) {
	e.t.Helper()
	if err := os.Remove(filepath.Join(e.tools, tool)); err != nil {
		e.t.Fatal(err)
	}
}

// run runs the script under /bin/sh -e, as run-code's bootstrap does, and
// returns its exit status and combined output; out is the Out folder whose
// kept files are checked for leaks too.
func (e *scriptEnv) run(script, out string, env ...string) (int, string) {
	e.t.Helper()
	cmd := exec.Command("/bin/sh", "-e", "-c", script) //nolint:gosec // the script under test
	cmd.Dir = e.root
	cmd.Env = append([]string{"PATH=" + e.tools, "TMPDIR=" + e.tmp, "HOME=" + e.tmp, "FAKE_K8S_DIR=" + e.state}, env...)
	var buf bytes.Buffer
	cmd.Stdout, cmd.Stderr = &buf, &buf
	err := cmd.Run()
	kept := ""
	if out != "" {
		_ = filepath.WalkDir(filepath.Join(e.root, out), func(p string, d os.DirEntry, err error) error {
			if err == nil && !d.IsDir() {
				data, _ := os.ReadFile(p) //nolint:gosec // a path in this test's temp dir
				kept += string(data)
			}
			return nil
		})
	}
	for _, leak := range leakMarkers {
		if strings.Contains(buf.String(), leak) || strings.Contains(kept, leak) {
			e.t.Errorf("the script printed or kept %q:\n%s", leak, buf.String())
		}
	}
	var exit *exec.ExitError
	switch {
	case err == nil:
		return 0, buf.String()
	case errors.As(err, &exit):
		return exit.ExitCode(), buf.String()
	}
	e.t.Fatalf("running the script: %v", err)
	return -1, ""
}

// kept reads a file of the Out folder ("" when it is missing).
func (e *scriptEnv) kept(out, name string) string {
	data, err := os.ReadFile(filepath.Join(e.root, out, name)) //nolint:gosec // a path in this test's temp dir
	if err != nil {
		return ""
	}
	return string(data)
}

// testPlan is a valid plan of use; tests change what they need.
func testPlan(use string) manifest.PlannedK8s {
	return manifest.PlannedK8s{
		Use: use, RunIn: "eu-tasks", Region: "eu-west-1", Cluster: "prod", Namespace: "shop",
		Image:          "123456789012.dkr.ecr.eu-west-1.amazonaws.com/tools@sha256:" + strings.Repeat("a", 64),
		KubectlVersion: "1.31.2", CPU: 256, Memory: 512,
		InspectTimeout: 15 * time.Minute, Timeout: 5 * time.Minute,
	}
}

// testOut is the Out folder tests use.
const testOut = ".yumdrake/k8s/step/t1/act"
