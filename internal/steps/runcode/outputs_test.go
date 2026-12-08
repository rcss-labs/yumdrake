package runcode

import (
	"encoding/base64"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	ecstypes "github.com/aws/aws-sdk-go-v2/service/ecs/types"

	"github.com/rcss-labs/yumdrake/internal/queue"
)

// ---- the start-up script ----

func outputsScript(t *testing.T, serverURL, code string) string {
	t.Helper()
	return mustBootstrap(t, BootstrapInput{Code: code, Outputs: &OutputsUpload{URL: serverURL + "/put/outputs"}})
}

func TestTheScriptGivesTheCodeAnEmptyOutputsFileAndUploadsWhatItWrote(t *testing.T) {
	store, server := newFakeStore(nil)
	defer server.Close()
	code := `[ -n "$YUMDRAKE_OUTPUTS" ] || exit 11
[ -f "$YUMDRAKE_OUTPUTS" ] || exit 12
[ ! -s "$YUMDRAKE_OUTPUTS" ] || exit 13
case "$YUMDRAKE_OUTPUTS" in /*) ;; *) exit 14;; esac
echo "bundle=3fa9c1" >> "$YUMDRAKE_OUTPUTS"
echo "number=it's \"quoted\" {x}" >> "$YUMDRAKE_OUTPUTS"
printf '%s\n' "$YUMDRAKE_OUTPUTS" > where.txt
`
	status, output, work := runScript(t, outputsScript(t, server.URL, code))
	if status != 0 {
		t.Fatalf("status %d\n%s", status, output)
	}
	got, ok := store.put("/put/outputs")
	if !ok || string(got) != "bundle=3fa9c1\nnumber=it's \"quoted\" {x}\n" {
		t.Errorf("uploaded %q, %v", got, ok)
	}
	where, _ := filepath.Glob(filepath.Join(work, "*", "ws", "where.txt"))
	if len(where) != 1 {
		t.Fatalf("where.txt = %v", where)
	}
	path, _ := os.ReadFile(where[0]) //nolint:gosec // a file of this test's temp dir
	if strings.Contains(strings.TrimSpace(string(path)), "/ws/") {
		t.Errorf("the outputs file %q lies in the workspace folder, where a kept path or an input could meet it", path)
	}
}

func TestAStepWithoutOutputsGetsNoOutputsFileAndTheScriptIsAsBefore(t *testing.T) {
	script := mustBootstrap(t, BootstrapInput{Code: "true\n"})
	if strings.Contains(script, "YUMDRAKE_OUTPUTS") || strings.Contains(script, "yd_outputs") {
		t.Error("a step with no outputs must not change")
	}
	status, _, _ := runScript(t, mustBootstrap(t, BootstrapInput{Code: `[ -z "${YUMDRAKE_OUTPUTS:-}" ] || exit 5` + "\n"}))
	if status != 0 {
		t.Errorf("status %d: the variable is set for a step without outputs", status)
	}
}

func TestTheOutputsFileIsUploadedOnlyAfterTheCodeSucceeded(t *testing.T) {
	store, server := newFakeStore(nil)
	defer server.Close()
	status, _, _ := runScript(t, outputsScript(t, server.URL, `echo bundle=1 >> "$YUMDRAKE_OUTPUTS"`+"\nexit 7\n"))
	if status != 7 {
		t.Errorf("status = %d, want 7", status)
	}
	if len(store.puts) != 0 {
		t.Errorf("uploaded %v after a failure", store.puts)
	}
}

func TestAnOutputsFileThatIsNotTheOneTheScriptMadeIsNotUploaded(t *testing.T) {
	cases := map[string]string{ //nolint:gosec // scripts of a test
		"replaced by a link to another file":  "echo 'bundle=stolen' > ../other\nrm \"$YUMDRAKE_OUTPUTS\"\nln -s \"$PWD/../other\" \"$YUMDRAKE_OUTPUTS\"\n",
		"replaced by a link to a secret file": "rm \"$YUMDRAKE_OUTPUTS\"\nln -s /etc/passwd \"$YUMDRAKE_OUTPUTS\"\n",
		"a link to a missing file":            "rm \"$YUMDRAKE_OUTPUTS\"\nln -s /nonexistent \"$YUMDRAKE_OUTPUTS\"\n",
		"removed":                             "rm \"$YUMDRAKE_OUTPUTS\"\n",
		"replaced by a folder":                "rm \"$YUMDRAKE_OUTPUTS\"\nmkdir \"$YUMDRAKE_OUTPUTS\"\n",
		"over 16 KiB":                         "head -c 16385 /dev/zero | tr '\\0' 'a' >> \"$YUMDRAKE_OUTPUTS\"\n",
		"over 16 KiB, one line break":         "{ printf 'bundle='; head -c 20000 /dev/zero | tr '\\0' 'a'; echo; } >> \"$YUMDRAKE_OUTPUTS\"\n",
	}
	for name, code := range cases {
		t.Run(name, func(t *testing.T) {
			store, server := newFakeStore(nil)
			defer server.Close()
			status, output, _ := runScript(t, outputsScript(t, server.URL, code))
			if status != StatusKeep {
				t.Errorf("status = %d, want %d\n%s", status, StatusKeep, output)
			}
			if !strings.Contains(output, "outputs file") {
				t.Errorf("the message does not name the outputs file:\n%s", output)
			}
			if len(store.puts) != 0 {
				t.Errorf("uploaded %v", store.puts)
			}
			if strings.Contains(output, "stolen") || strings.Contains(output, "root:") {
				t.Errorf("the output holds the content of another file:\n%s", output)
			}
		})
	}
}

func TestTheCodeCannotPointTheOutputsFileElsewhere(t *testing.T) {
	store, server := newFakeStore(nil)
	defer server.Close()
	code := `echo 'bundle=real' >> "$YUMDRAKE_OUTPUTS"
echo 'bundle=other' > "$PWD/elsewhere"
export YUMDRAKE_OUTPUTS="$PWD/elsewhere"
`
	status, output, _ := runScript(t, outputsScript(t, server.URL, code))
	if status != 0 {
		t.Fatalf("status %d\n%s", status, output)
	}
	if got, _ := store.put("/put/outputs"); string(got) != "bundle=real\n" {
		t.Errorf("uploaded %q", got)
	}
}

// ---- the leg ----

func TestAStepWithOutputsStoresTheValuesAndLogsThem(t *testing.T) {
	h := newHarness(t, withOutputs("bundle=3fa9c1\nnumber=42\n", "bundle", "number"))
	out := h.execute()
	wantState(t, out, "succeeded")
	if want := map[string]string{"bundle": "3fa9c1", "number": "42"}; len(out.Outputs) != 2 || out.Outputs["bundle"] != want["bundle"] || out.Outputs["number"] != want["number"] {
		t.Errorf("outputs = %v", out.Outputs)
	}
	if !strings.Contains(h.lines(), "Outputs: bundle=3fa9c1, number=42") {
		t.Errorf("the log lacks the outputs line:\n%s", h.lines())
	}
	if !slices.Contains(h.presign.puts, h.outputsKeyOf(0)) {
		t.Errorf("no upload link was signed for the outputs file: %v", h.presign.puts)
	}
	var result Result
	if err := json.Unmarshal(out.Result, &result); err != nil || strings.Contains(string(out.Result), "3fa9c1") {
		t.Errorf("the result must not carry the values: %s (%v)", out.Result, err)
	}
}

func TestAStepWithoutOutputsHasNoneAndSignsNoLink(t *testing.T) {
	h := newHarness(t)
	out := h.execute()
	wantState(t, out, "succeeded")
	if out.Outputs != nil {
		t.Errorf("outputs = %v", out.Outputs)
	}
	if strings.Contains(h.lines(), "Outputs:") {
		t.Errorf("an outputs line for a step with none:\n%s", h.lines())
	}
	for _, key := range h.presign.puts {
		if strings.Contains(key, "outputs") {
			t.Errorf("a link for %s", key)
		}
	}
}

func TestAMalformedOutputsFileFailsTheLegWithTheLineAndStoresNothing(t *testing.T) {
	long := strings.Repeat("x", 1025)
	cases := []struct{ name, file, fragment string }{
		{"an undeclared name", "bundle=1\nextra=2\n", `line 2: "extra" is not a declared output`},
		{"a missing name", "bundle=MARKER-1\n", `output "number" was not written`},
		{"a repeated name", "bundle=MARKER-1\nnumber=2\nbundle=MARKER-3\n", `line 3: output "bundle" is written twice (first on line 1)`},
		{"a line without =", "bundle=MARKER-1\nMARKER-2\nnumber=2\n", "line 2: expected name=value"},
		{"a value that is too long", "bundle=" + long + "\nnumber=2\n", `line 1: the value of "bundle" is 1025 characters`},
		{"a control character", "bundle=MARKER\x1b[31m\nnumber=2\n", `line 1: the value of "bundle" holds a control character`},
		{"a file over 16 KiB", "bundle=1\nnumber=" + strings.Repeat("y", 17*1024) + "\n", "the outputs file is larger than 16 KiB"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			h := newHarness(t, withOutputs(tc.file, "bundle", "number"))
			out := h.execute()
			wantState(t, out, "failed")
			text := out.FailureShort + "\n" + out.FailureDetail + "\n" + h.lines()
			if !strings.Contains(text, tc.fragment) {
				t.Errorf("want %q in:\n%s", tc.fragment, text)
			}
			if out.Outputs != nil {
				t.Errorf("a malformed file stored %v", out.Outputs)
			}
			if strings.Contains(text, "MARKER") {
				t.Errorf("a value or a line of the file reached the failure or the log:\n%s", text)
			}
		})
	}
}

func TestAnOutputsFileThatIsNotThereFailsTheLeg(t *testing.T) {
	h := newHarness(t, func(h *harness) { h.step.Outputs = []string{"bundle"} }) // the task uploaded nothing
	out := h.execute()
	wantState(t, out, "failed")
	if !strings.Contains(out.FailureShort, "outputs file") || out.Outputs != nil {
		t.Errorf("failure = %q, outputs = %v", out.FailureShort, out.Outputs)
	}
}

func TestAFailedCodeStoresNoOutputsAndItsFileIsNotRead(t *testing.T) {
	h := newHarness(t, withOutputs("bundle=1\n", "bundle"))
	h.ecs.scripts = []script{exited(3)}
	out := h.execute()
	wantState(t, out, "failed")
	if out.Outputs != nil {
		t.Errorf("outputs = %v", out.Outputs)
	}
	if strings.Contains(h.lines(), "Outputs:") {
		t.Errorf("the log shows outputs of a failed step:\n%s", h.lines())
	}
}

func TestOutputsAreThoseOfTheAttemptThatSucceeded(t *testing.T) {
	h := newHarness(t, withOutputs("bundle=stale-from-the-interrupted-task\n", "bundle"))
	h.outputsBySpot = map[int]string{0: "bundle=stale-from-the-interrupted-task\n", 1: "bundle=fresh\n"}
	// The first task is reclaimed after it had already uploaded a file.
	h.ecs.scripts = []script{spotInterrupted(), exited(0)}
	h.store.set(h.outputsKeyOf(0), []byte("bundle=stale-from-the-interrupted-task\n"))
	out := h.execute()
	wantState(t, out, "succeeded")
	if out.Outputs["bundle"] != "fresh" {
		t.Errorf("outputs = %v", out.Outputs)
	}
	if _, left := h.store.get(h.outputsKeyOf(0)); left {
		t.Error("what the interrupted attempt uploaded was left in the workspace")
	}
}

// A runner that dies after the outputs were read and before the leg was
// completed is followed by one that adopts the same finished attempt.
func TestATakeOverOfAFinishedAttemptReadsTheSameOutputs(t *testing.T) {
	h := newHarness(t, withOutputs("bundle=3fa9c1\nnumber=42\n", "bundle", "number"))
	first := h.execute()
	wantState(t, first, "succeeded")
	second := h.execute()
	wantState(t, second, "succeeded")
	if len(first.Outputs) != 2 || second.Outputs["bundle"] != "3fa9c1" || second.Outputs["number"] != "42" {
		t.Errorf("first = %v, after a take-over = %v", first.Outputs, second.Outputs)
	}
}

func TestOutputsOfARetriedTryAreThoseOfTheTrySpotAttempt(t *testing.T) {
	h := newHarness(t, withOutputs("bundle=try-two\n", "bundle"))
	h.leg.Try = 2
	h.outputsBySpot = nil
	h.ecs.scripts = []script{{exit: exitOf(0), stopCode: ecstypes.TaskStopCodeEssentialContainerExited, produce: true}}
	// What try 1 left under its own name is never read by try 2.
	h.store.set(h.outputsKeyOf(0), []byte("bundle=try-one\n"))
	h.store.set(fmt.Sprintf("%ssteps/%d-outputs-0-t2", h.ws().Prefix(), h.leg.ID), []byte("bundle=try-two\n"))
	out := h.execute()
	wantState(t, out, "succeeded")
	if out.Outputs["bundle"] != "try-two" {
		t.Errorf("outputs = %v", out.Outputs)
	}
}

// ---- secrets ----

const hostileSecret = //nolint:gosec // a made-up value for a test
"Zq7!pass-w0rd.XYZ"

func TestAnOutputThatHoldsASecretFailsTheLegAndIsNeverStoredOrLogged(t *testing.T) {
	multi := "-----BEGIN KEY-----\nabcdefghijklmnop\nqrstuvwxyz012345\n-----END KEY-----\n"
	cases := []struct {
		name, secret, value string
	}{
		{"equal", hostileSecret, hostileSecret},
		{"inside a longer value", hostileSecret, "https://user:" + hostileSecret + "@host/path"},
		{"at the start", hostileSecret, hostileSecret + "-suffix"},
		{"at the end", hostileSecret, "prefix-" + hostileSecret},
		{"base64 of it", hostileSecret, base64.StdEncoding.EncodeToString([]byte(hostileSecret))},
		{"base64 inside a header", hostileSecret, "Basic " + base64.StdEncoding.EncodeToString([]byte("user:"+hostileSecret))},
		{"one line of a multi-line secret", multi, "got qrstuvwxyz012345 here"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			h := newHarness(t, withSecret("NPM_TOKEN", "npm_token", npmARN, tc.secret), withOutputs("bundle=fine\nnumber="+tc.value+"\n", "bundle", "number"))
			out := h.execute()
			wantState(t, out, "failed")
			text := out.FailureShort + "\n" + out.FailureDetail + "\n" + h.lines()
			if !strings.Contains(text, `output "number" holds the value of a secret`) {
				t.Errorf("failure = %q\n%s", out.FailureShort, text)
			}
			if out.Outputs != nil {
				t.Errorf("stored %v", out.Outputs)
			}
			for _, leak := range []string{tc.value, "bundle=fine"} {
				if strings.Contains(text, leak) {
					t.Errorf("%q reached the failure or the log:\n%s", leak, text)
				}
			}
			if _, left := h.store.get(h.outputsKeyOf(0)); left {
				t.Error("the outputs file of a refused value was left in the workspace")
			}
		})
	}
}

func TestAnOutputThatIsNotASecretPassesAStepThatHasSecrets(t *testing.T) {
	h := newHarness(t, withSecret("NPM_TOKEN", "npm_token", npmARN, hostileSecret), withOutputs("bundle=3fa9c1\nnumber="+hostileSecret[:3]+"\n", "bundle", "number"))
	out := h.execute()
	wantState(t, out, "succeeded") // three characters of a secret are not the secret
	if out.Outputs["bundle"] != "3fa9c1" {
		t.Errorf("outputs = %v", out.Outputs)
	}
	text := h.lines()
	if strings.Contains(text, hostileSecret) {
		t.Errorf("the secret reached the log:\n%s", text)
	}
}

func TestEveryOutputIsCheckedAgainstEverySecretOfTheStep(t *testing.T) {
	h := newHarness(t,
		withSecret("NPM_TOKEN", "npm_token", npmARN, "value-one-1234"),
		withSecret("DB_PASSWORD", "db_password", dbARN, "value-two-5678"),
		withOutputs("bundle=ok\nnumber=x-value-two-5678-y\n", "bundle", "number"))
	out := h.execute()
	wantState(t, out, "failed")
	if !strings.Contains(out.FailureShort+h.lines(), `output "number" holds the value of a secret`) {
		t.Errorf("failure = %q", out.FailureShort)
	}
}

func TestAStepWithOutputsIsNeverServedFromTheCache(t *testing.T) {
	h := newHarness(t, cacheOn(), withOutputs("bundle=1\n", "bundle"))
	wantState(t, h.execute(), "succeeded")
	h.leg.ID = 78
	h.outputsBySpot = map[int]string{0: "bundle=2\n"}
	out := h.execute()
	wantState(t, out, "succeeded")
	if len(h.ecs.runCalls) != 2 || out.Outputs["bundle"] != "2" {
		t.Errorf("task runs = %d, outputs = %v: an identical build must run again to make its outputs", len(h.ecs.runCalls), out.Outputs)
	}
}

func TestAnOutputIsStoredOnlyWhenItHoldsNoSignedLink(t *testing.T) {
	link := "https://bucket.s3.example.com/key?X-Amz-Algorithm=AWS4-HMAC-SHA256&X-Amz-Signature=abc123"
	cases := []struct {
		name      string
		content   string
		keys      []string
		wantState string
		check     func(t *testing.T, out queue.Outcome, h *harness)
	}{
		{
			name:      "signed link fails the leg and stores nothing",
			content:   "bundle=ok\nnumber=see " + link + "\n",
			keys:      []string{"bundle", "number"},
			wantState: "failed",
			check: func(t *testing.T, out queue.Outcome, h *harness) {
				text := out.FailureShort + "\n" + out.FailureDetail + "\n" + h.lines()
				if !strings.Contains(text, `output "number" holds a signed link`) || out.Outputs != nil {
					t.Errorf("failure = %q, outputs = %v", out.FailureShort, out.Outputs)
				}
				if strings.Contains(text, "X-Amz-Signature") || strings.Contains(text, "abc123") {
					t.Errorf("the link reached the failure or the log:\n%s", text)
				}
			},
		},
		{
			name:      "plain address is a good output",
			content:   "url=https://site.example.com/v/3fa9c1?x=1\n",
			keys:      []string{"url"},
			wantState: "succeeded",
			check: func(t *testing.T, out queue.Outcome, h *harness) {
				if out.Outputs["url"] != "https://site.example.com/v/3fa9c1?x=1" {
					t.Errorf("outputs = %v", out.Outputs)
				}
			},
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			h := newHarness(t, withOutputs(tc.content, tc.keys...))
			out := h.execute()
			wantState(t, out, tc.wantState)
			tc.check(t, out, h)
		})
	}
}

func TestALogLineAboutAnInvalidOutputsFileIsMaskedAsOthersAre(t *testing.T) {
	h := newHarness(t, withSecret("NPM_TOKEN", "npm_token", npmARN, hostileSecret), withOutputs("bundle=ok\n"+hostileSecret+"\n", "bundle"))
	out := h.execute()
	wantState(t, out, "failed")
	if text := out.FailureShort + out.FailureDetail + h.lines(); strings.Contains(text, hostileSecret) {
		t.Errorf("a line the script wrote reached the log or the failure:\n%s", text)
	}
}
