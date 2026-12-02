package runcode

import (
	"bytes"
	"encoding/base64"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

const testMaskedValue = "Zq7!pass-w0rd.XYZ"

// runSecretScript runs a generated script with sh, the secret in the
// environment, and returns the two output streams separately.
func runSecretScript(t *testing.T, script string, env []string, path string) (status int, stdout, stderr string, work string) {
	t.Helper()
	work = t.TempDir()
	file := filepath.Join(work, "bootstrap.sh")
	if err := os.WriteFile(file, []byte(script), 0o600); err != nil {
		t.Fatal(err)
	}
	cmd := exec.Command("sh", file) //nolint:gosec // the script under test, in a temp dir
	cmd.Env = append([]string{"TMPDIR=" + work, "PATH=" + path, "HOME=" + work}, env...)
	var out, errOut bytes.Buffer
	cmd.Stdout, cmd.Stderr = &out, &errOut
	if err := cmd.Run(); err != nil {
		var exit *exec.ExitError
		if !errors.As(err, &exit) {
			t.Fatal(err)
		}
		return exit.ExitCode(), out.String(), errOut.String(), work
	}
	return 0, out.String(), errOut.String(), work
}

func needAwk(t *testing.T) {
	t.Helper()
	if _, err := exec.LookPath("awk"); err != nil {
		t.Skip("awk is not installed here")
	}
}

func TestTheScriptMasksTheSecretInStdoutAndStderrAndKeepsTheExitStatus(t *testing.T) {
	needAwk(t)
	std := base64.StdEncoding.EncodeToString([]byte(testMaskedValue))
	header := base64.StdEncoding.EncodeToString([]byte("user:" + testMaskedValue))
	code := strings.Join([]string{
		`echo "plain: $NPM_TOKEN"`,
		`echo "base64: ` + std + `"`,
		`echo "header: Authorization: Basic ` + header + `"`,
		`echo "to stderr: $NPM_TOKEN" >&2`,
		`echo "harmless line"`,
		`exit 3`,
	}, "\n") + "\n"
	script := mustBootstrap(t, BootstrapInput{Code: code, SecretNames: []string{"NPM_TOKEN"}})
	if strings.Contains(script, testMaskedValue) {
		t.Fatal("the script holds the value")
	}
	status, stdout, stderr, _ := runSecretScript(t, script, []string{"NPM_TOKEN=" + testMaskedValue}, os.Getenv("PATH"))
	if status != 3 {
		t.Errorf("exit status = %d, want the code's 3\nstderr: %s", status, stderr)
	}
	for _, text := range []string{stdout, stderr} {
		for _, leak := range []string{testMaskedValue, std[:10], header[8:20]} {
			if strings.Contains(text, leak) {
				t.Errorf("%q leaked in:\n%s", leak, text)
			}
		}
	}
	for _, want := range []string{"plain: ***", "base64: ***", "harmless line"} {
		if !strings.Contains(stdout, want) {
			t.Errorf("stdout lacks %q:\n%s", want, stdout)
		}
	}
	if !strings.Contains(stdout, "header: Authorization: Basic ") || !strings.Contains(stdout, "***") {
		t.Errorf("the header line was not masked:\n%s", stdout)
	}
	if !strings.Contains(stderr, "to stderr: ***") {
		t.Errorf("stderr was not masked or not kept apart:\n%s", stderr)
	}
	if strings.Contains(stdout, "to stderr") {
		t.Error("stderr ended up on stdout")
	}
}

func TestTheScriptMaskingAgreesWithTheRunnersMasker(t *testing.T) {
	needAwk(t)
	value := "kJ9#vLm-2Qz+Ab/CdEf"
	var lines []string
	for _, prefix := range []string{"", "u", "us", "use", "user:"} {
		lines = append(lines, "x "+base64.StdEncoding.EncodeToString([]byte(prefix+value))+" y")
		lines = append(lines, "z "+base64.RawStdEncoding.EncodeToString([]byte(prefix+value))+" w")
	}
	lines = append(lines, "plain "+value+" end", "nothing here")
	var code strings.Builder
	for _, line := range lines {
		code.WriteString("echo '" + line + "'\n")
	}
	script := mustBootstrap(t, BootstrapInput{Code: code.String(), SecretNames: []string{"MY_SECRET"}})
	status, stdout, stderr, _ := runSecretScript(t, script, []string{"MY_SECRET=" + value}, os.Getenv("PATH"))
	if status != 0 {
		t.Fatalf("status %d: %s", status, stderr)
	}
	masker := newMasker([]string{value})
	got := strings.Split(strings.TrimRight(stdout, "\n"), "\n")
	for i, line := range lines {
		if want := masker.apply(line); got[i] != want {
			t.Errorf("line %d: the task printed %q, the runner masks it as %q", i, got[i], want)
		}
		if got[i] == line && line != "nothing here" {
			t.Errorf("line %d was not masked: %q", i, line)
		}
	}
}

func TestTheScriptMasksEachLineOfAMultiLineSecret(t *testing.T) {
	needAwk(t)
	value := "-----BEGIN KEY-----\nabcdefghijklmnop\nqrstuvwxyz012345\n-----END KEY-----"
	code := "printf '%s\\n' \"$KEY\"\necho \"mid: abcdefghijklmnop.\"\n"
	script := mustBootstrap(t, BootstrapInput{Code: code, SecretNames: []string{"KEY"}})
	status, stdout, stderr, _ := runSecretScript(t, script, []string{"KEY=" + value}, os.Getenv("PATH"))
	if status != 0 {
		t.Fatalf("status %d: %s", status, stderr)
	}
	for _, leak := range []string{"abcdefghijklmnop", "qrstuvwxyz012345", "BEGIN KEY"} {
		if strings.Contains(stdout, leak) {
			t.Errorf("%q leaked:\n%s", leak, stdout)
		}
	}
}

func TestTheScriptRefusesToRunTheCodeWithoutAwkOrWithAShortSecret(t *testing.T) {
	needAwk(t)
	t.Run("no awk in the image", func(t *testing.T) {
		bin := t.TempDir()
		for _, tool := range []string{"sh", "curl", "tar", "mktemp", "mkdir", "cat", "mkfifo", "rm", "sleep", "env"} {
			if found, err := exec.LookPath(tool); err == nil {
				if err := os.Symlink(found, filepath.Join(bin, tool)); err != nil {
					t.Fatal(err)
				}
			}
		}
		script := mustBootstrap(t, BootstrapInput{Code: "touch ran\n", SecretNames: []string{"NPM_TOKEN"}})
		status, _, stderr, work := runSecretScript(t, script, []string{"NPM_TOKEN=" + testMaskedValue}, bin)
		if status != StatusDownload || !strings.Contains(stderr, "no awk") {
			t.Errorf("status %d, stderr %q", status, stderr)
		}
		if _, err := os.Stat(filepath.Join(work, "ran")); err == nil {
			t.Error("the code ran without a filter")
		}
	})
	t.Run("a secret shorter than four characters", func(t *testing.T) {
		script := mustBootstrap(t, BootstrapInput{Code: "echo ran\n", SecretNames: []string{"NPM_TOKEN"}})
		status, stdout, stderr, _ := runSecretScript(t, script, []string{"NPM_TOKEN=abc"}, os.Getenv("PATH"))
		if status != StatusDownload || !strings.Contains(stderr, "NPM_TOKEN") || strings.Contains(stdout, "ran") {
			t.Errorf("status %d, stdout %q, stderr %q", status, stdout, stderr)
		}
		if strings.Contains(stderr, "abc") && !strings.Contains(stderr, "NPM_TOKEN") {
			t.Error("unexpected")
		}
	})
}

func TestTheScriptHasNoFilterWithoutSecrets(t *testing.T) {
	script := mustBootstrap(t, BootstrapInput{Code: "echo hi\n"})
	for _, absent := range []string{"awk", "mkfifo"} {
		if strings.Contains(script, absent) {
			t.Errorf("a step without secrets needs no %s", absent)
		}
	}
}

func TestBootstrapRefusesBadSecretNames(t *testing.T) {
	if _, err := Bootstrap(BootstrapInput{Code: "x\n", SecretNames: []string{"bad name;rm"}}); err == nil {
		t.Error("a secret name that is not a variable name was accepted")
	}
}
