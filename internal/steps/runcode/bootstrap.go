package runcode

import (
	"crypto/rand"
	"encoding/hex"
	"errors"
	"fmt"
	"regexp"
	"sort"
	"strings"

	"github.com/rcss-labs/yumdrake/internal/spec"
)

// Exit statuses the script itself uses. A status of the user's code that would
// collide with one of them is reported as StatusCodeCollides, so the runner can
// always tell "the bootstrap failed" from "the code failed".
const (
	StatusFetch        = 96 // the script could not be fetched (set by the task's own command)
	StatusDownload     = 97 // an input could not be downloaded, or the image lacks curl or tar
	StatusKeep         = 98 // a kept path is missing, holds a link, or could not be packed or uploaded
	StatusCodeCollides = 99 // the code itself exited with 96, 97, 98 or 99
)

// Download is one workspace entry the task fetches before the code runs.
type Download struct {
	Path   string // the workspace path, which is also where it is put
	Folder bool   // a folder entry is a tar.gz that is unpacked into Path
	URL    string // a presigned GET link
	// Headers are sent with the request: the link is signed for them (If-Match
	// pins the ETag). A refusal of the condition (412) is reported as "changed".
	Headers map[string]string
}

// Upload is one path the step keeps. The code may have produced a file or a
// folder there, so both links are given; the script uses the one that fits.
type Upload struct {
	Path      string
	FileURL   string // a presigned PUT link for the file entry's key
	FolderURL string // a presigned PUT link for the folder entry's key
}

// OutputsUpload is where the file the code writes its outputs to is put.
type OutputsUpload struct {
	URL string // a presigned PUT link
}

// Var is one environment variable the code receives.
type Var struct{ Name, Value string }

// BootstrapInput is everything the script is made from.
type BootstrapInput struct {
	Downloads []Download
	Dir       string // workspace path the code runs in; "" is the workspace root
	Vars      []Var
	Code      string
	Uploads   []Upload
	// SecretNames are the names of the environment variables that hold secrets
	// (ECS sets them; the script never holds a value). When there are any, the
	// code's stdout and stderr go through a filter that replaces the values with
	// ***, and the task fails before the code runs if it cannot do that.
	SecretNames []string
	// Outputs, when set, gives the code the file YUMDRAKE_OUTPUTS and uploads it
	// once the code has succeeded.
	Outputs *OutputsUpload
	// Delimiter is the here-document delimiter; tests set it, otherwise a random
	// one is chosen. One that occurs in the code is never used.
	Delimiter string
}

var variableName = regexp.MustCompile(`^[A-Z_][A-Z0-9_]*$`)

// quote returns s as one single-quoted shell word: nothing in it is expanded
// or interpreted, whatever it holds.
func quote(s string) string { return "'" + strings.ReplaceAll(s, "'", `'\''`) + "'" }

// rel returns the workspace path as one quoted word that starts with "./", so
// a path that begins with a dash is never read as an option by mkdir, cd, tar
// or curl (BusyBox tools included).
func rel(p string) string { return quote("./" + p) }

// Bootstrap returns the script the task runs. It is a pure function of its
// input. Every value (paths, links, variable values) goes in as one
// single-quoted word and the user's code goes in through a quoted
// here-document, so nothing a job file, a var or a version holds can run as
// shell in the script itself. The whole script is one function that is called
// on the last line: a download cut short is a syntax error and runs nothing.
func Bootstrap(in BootstrapInput) (string, error) {
	for _, v := range in.Vars {
		if !variableName.MatchString(v.Name) {
			return "", fmt.Errorf("%q is not a usable environment variable name", v.Name)
		}
		if strings.ContainsRune(v.Value, 0) {
			return "", fmt.Errorf("the value of %s holds a NUL byte", v.Name)
		}
	}
	for _, name := range in.SecretNames {
		if !variableName.MatchString(name) {
			return "", fmt.Errorf("%q is not a usable environment variable name", name)
		}
	}
	delimiter, err := pickDelimiter(in.Code, in.Delimiter)
	if err != nil {
		return "", err
	}
	for _, u := range in.Uploads {
		if strings.ContainsAny(u.FileURL+u.FolderURL, "\n\r") {
			return "", errors.New("a link holds a line break")
		}
	}
	if in.Outputs != nil && strings.ContainsAny(in.Outputs.URL, "\n\r") {
		return "", errors.New("a link holds a line break")
	}

	var b strings.Builder
	line := func(format string, args ...any) { fmt.Fprintf(&b, format+"\n", args...) }
	line("#!/bin/sh")
	line("# Made by Yumdrake for one run-code step. It holds links that stop working when the step is over.")
	line("set -eu")
	line("yd_fail() { yd_status=$1; shift; echo \"yumdrake: $*\" >&2; exit \"$yd_status\"; }")
	// yd_curl succeeds only on a 2xx answer. It reads the status instead of using -f, because some curl builds
	// exit 0 after an HTTP error when --retry is set (macOS curl 8.14.1 does), which would let a failed transfer pass.
	line("yd_curl() { yd_hc=$(curl -sS --retry 3 -w '%%{http_code}' \"$@\") || return 1; case $yd_hc in (2??) return 0;; esac; echo \"curl: the server answered HTTP $yd_hc\" >&2; return 1; }")
	line("yd_firstlink() { while IFS= read -r yd_line; do case $yd_line in (l*|h*) printf '%%s' \"$yd_line\"; break;; esac; done; }")
	// yd_checklinks reads the links found in the kept folder $2 (one path per line) and prints the first
	// that may not be packed as a copy: only a link whose final target is a regular file under the real
	// folder $1 may. The target is never printed, so a refusal does not reveal where a link points.
	line("yd_checklinks() {")
	line("while IFS= read -r yd_l; do")
	line("yd_name=${yd_l#\"$2\"/}")
	line("[ -e \"$yd_l\" ] || { printf '%%s' \"$yd_name (it points at nothing)\"; return 0; }")
	line("yd_t=$(readlink -f -- \"$yd_l\" 2>/dev/null) || yd_t=")
	line("case $yd_t in (\"$1\"/*) ;; (*) printf '%%s' \"$yd_name (it leaves the kept folder or points at nothing)\"; return 0;; esac")
	line("if [ -d \"$yd_t\" ]; then printf '%%s' \"$yd_name (it points at a folder)\"; return 0; fi")
	line("[ -f \"$yd_t\" ] || { printf '%%s' \"$yd_name (it points at nothing)\"; return 0; }")
	line("done")
	line("}")
	line("yd_main() {")
	line("command -v curl >/dev/null 2>&1 || yd_fail %d 'the image has no curl'", StatusDownload)
	line("command -v tar >/dev/null 2>&1 || yd_fail %d 'the image has no tar'", StatusDownload)
	line("yd_root=$(mktemp -d \"${TMPDIR:-/tmp}/yd.XXXXXX\") || yd_fail %d 'could not create a working folder'", StatusDownload)
	line("mkdir -p \"$yd_root/ws\" \"$yd_root/tmp\" || yd_fail %d 'could not create a working folder'", StatusDownload)
	line("cd \"$yd_root/ws\" || yd_fail %d 'could not enter the working folder'", StatusDownload)
	for i, d := range in.Downloads {
		if strings.ContainsAny(d.URL, "\n\r") {
			return "", errors.New("a link holds a line break")
		}
		failure := quote("could not download the workspace entry " + d.Path)
		target := rel(d.Path)
		if d.Folder {
			target = fmt.Sprintf(`"$yd_root/tmp/in-%d.tgz"`, i)
		}
		fetch, err := downloadCommand(i, d, target)
		if err != nil {
			return "", err
		}
		if d.Folder {
			line("mkdir -p %s && %s && tar -xzf %s -C %s && rm -f %s || yd_fail %d %s",
				rel(d.Path), fetch, target, rel(d.Path), target, StatusDownload, failure)
		} else {
			line("mkdir -p %s && %s || yd_fail %d %s", rel(parentOf(d.Path)), fetch, StatusDownload, failure)
		}
	}
	dir := "."
	if in.Dir != "" {
		dir = in.Dir
	}
	line("mkdir -p %s && cd %s || yd_fail %d %s", rel(dir), rel(dir), StatusDownload, quote("could not enter "+dir))
	for _, v := range in.Vars {
		line("%s=%s", v.Name, quote(v.Value))
		line("export %s", v.Name)
	}
	if len(in.SecretNames) > 0 {
		writeMaskSetup(&b, in.SecretNames)
	}
	if in.Outputs != nil {
		// The file lies outside the workspace folder, so it is never an input or
		// a kept path. Where it is stays in a variable of this script, which the
		// code, a child process, cannot change.
		line("yd_outputs=\"$yd_root/outputs\"")
		line(": > \"$yd_outputs\" || yd_fail %d 'could not create the outputs file'", StatusDownload)
		line("YUMDRAKE_OUTPUTS=\"$yd_outputs\"")
		line("export YUMDRAKE_OUTPUTS")
	}
	line("cat > \"$yd_root/code.sh\" <<'%s'", delimiter)
	b.WriteString(in.Code)
	if !strings.HasSuffix(in.Code, "\n") {
		b.WriteString("\n")
	}
	line("%s", delimiter)
	line("yd_code=0")
	if len(in.SecretNames) > 0 {
		// The code writes into the pipes the filters read; its own exit status is
		// kept, and the filters are waited for so the last lines are not lost.
		line("sh -e \"$yd_root/code.sh\" </dev/null >\"$yd_root/out\" 2>\"$yd_root/err\" || yd_code=$?")
		line("wait \"$yd_p1\" || true")
		line("wait \"$yd_p2\" || true")
	} else {
		line("sh -e \"$yd_root/code.sh\" </dev/null || yd_code=$?")
	}
	line("if [ \"$yd_code\" -ne 0 ]; then")
	line("echo \"yumdrake: the code exited with status $yd_code\" >&2")
	line("case $yd_code in (%d|%d|%d|%d) yd_code=%d;; esac", StatusFetch, StatusDownload, StatusKeep, StatusCodeCollides, StatusCodeCollides)
	line("exit \"$yd_code\"")
	line("fi")
	if in.Outputs != nil {
		writeOutputsUpload(&b, in.Outputs)
	}
	if len(in.Uploads) > 0 {
		line("cd \"$yd_root/ws\"")
	}
	for i, u := range in.Uploads {
		writeKeep(&b, i, u)
	}
	line("exit 0")
	line("}")
	line("yd_main")
	return b.String(), nil
}

// downloadCommand is the curl command that fetches one input to target. An
// input with headers (a pinned ETag) is fetched without -f so the status can be
// read: 412 means the entry changed after the step that made it finished.
func downloadCommand(i int, d Download, target string) (string, error) {
	if len(d.Headers) == 0 {
		return fmt.Sprintf("yd_curl -o %s %s", target, quote(d.URL)), nil
	}
	names := make([]string, 0, len(d.Headers))
	for name := range d.Headers {
		names = append(names, name)
	}
	sort.Strings(names)
	var flags strings.Builder
	for _, name := range names {
		value := d.Headers[name]
		if strings.ContainsAny(name+value, "\n\r") {
			return "", errors.New("a header holds a line break")
		}
		flags.WriteString(" -H " + quote(name+": "+value))
	}
	status := fmt.Sprintf("yd_http_%d", i)
	changed := quote("the workspace entry " + d.Path + " changed after the step that made it finished")
	return fmt.Sprintf(`%[1]s=$(curl -sS --retry 3%[2]s -o %[3]s -w '%%{http_code}' %[4]s) && { [ "$%[1]s" = 200 ] || { [ "$%[1]s" = 412 ] && yd_fail %[5]d %[6]s; false; }; }`,
		status, flags.String(), target, quote(d.URL), StatusDownload, changed), nil
}

// MaxOutputsFileBytes is the most the outputs file may hold (spec.MaxOutputsFileBytes).
const maxOutputsFileBytes = spec.MaxOutputsFileBytes

// writeOutputsUpload checks the file the code wrote its outputs to and uploads
// it: it must still be the plain file the script made (a link would send
// another file of the task), and no larger than the limit.
func writeOutputsUpload(b *strings.Builder, o *OutputsUpload) {
	fail := func(message string) string {
		return fmt.Sprintf("yd_fail %d %s", StatusKeep, quote(message))
	}
	fmt.Fprintf(b, "if [ -L \"$yd_outputs\" ] || [ ! -f \"$yd_outputs\" ]; then %s; fi\n", fail("the outputs file was removed or replaced by something that is not a plain file"))
	fmt.Fprintf(b, "yd_size=$(wc -c < \"$yd_outputs\") || %s\n", fail("could not read the outputs file"))
	fmt.Fprintf(b, "yd_size=$((yd_size + 0))\n")
	fmt.Fprintf(b, "[ \"$yd_size\" -le %d ] || %s\n", maxOutputsFileBytes, fail(fmt.Sprintf("the outputs file is larger than %d KiB", maxOutputsFileBytes/1024)))
	fmt.Fprintf(b, "yd_curl -o /dev/null -T \"$yd_outputs\" %s || %s\n", quote(o.URL), fail("could not upload the outputs file"))
}

func writeKeep(b *strings.Builder, i int, u Upload) {
	p := rel(u.Path)
	archive := fmt.Sprintf(`"$yd_root/tmp/out-%d.tgz"`, i)
	fail := func(message string) string {
		return fmt.Sprintf("yd_fail %d %s", StatusKeep, message)
	}
	fmt.Fprintf(b, "if [ -L %s ]; then %s\n", p, fail(quote("the kept path "+u.Path+" is a link; links cannot be kept in the workspace")))
	fmt.Fprintf(b, "elif [ -d %s ]; then\n", p)
	fmt.Fprintf(b, "yd_tarh=\n")
	fmt.Fprintf(b, "yd_found=$(find %s -type l | head -n 1)\n", p)
	fmt.Fprintf(b, "if [ -n \"$yd_found\" ]; then\n")
	fmt.Fprintf(b, "command -v readlink >/dev/null 2>&1 || %s\n", fail(quote("the kept folder "+u.Path+" holds a link and the image has no readlink to check it")))
	fmt.Fprintf(b, "yd_real=$(cd %s && pwd -P) || %s\n", p, fail(quote("could not enter the kept folder "+u.Path)))
	fmt.Fprintf(b, "yd_nl='\n'\n")
	fmt.Fprintf(b, "yd_odd=$(find %s -path \"*$yd_nl*\" | head -n 1)\n", p)
	fmt.Fprintf(b, "[ -z \"$yd_odd\" ] || %s\n", fail(quote("the kept folder "+u.Path+" holds a link and a name with a line break, which cannot be checked")))
	// The check and the pack (tar -h) are separate steps, so a process the code left running could swap a link in between; this is not a boundary, because the code runs as the same user in the same container and could copy any file into the folder itself.
	fmt.Fprintf(b, "yd_bad=$(find %s -type l | yd_checklinks \"$yd_real\" %s)\n", p, p)
	fmt.Fprintf(b, "[ -z \"$yd_bad\" ] || yd_fail %d %s \"$yd_bad\"\n", StatusKeep, quote("the kept folder "+u.Path+" holds a link that cannot be kept in the workspace:"))
	// GNU tar stores names that dereference to the same file as hard links; --hard-dereference packs each as a copy.
	// That would also turn a real hard link (possibly to a file outside the folder) into a copy, so those are refused first.
	fmt.Fprintf(b, "yd_hard=$(find %s -type f -links +1 | head -n 1)\n", p)
	fmt.Fprintf(b, "[ -z \"$yd_hard\" ] || yd_fail %d %s \"$yd_hard\"\n", StatusKeep, quote("the kept folder "+u.Path+" holds a hard link, which cannot be kept in the workspace:"))
	fmt.Fprintf(b, "tar --hard-dereference -cf /dev/null -T /dev/null >/dev/null 2>&1 && yd_tarh=--hard-dereference\n")
	fmt.Fprintf(b, "fi\n")
	fmt.Fprintf(b, "tar $yd_tarh -czhf %s -C %s . || %s\n", archive, p, fail(quote("could not pack the kept folder "+u.Path)))
	fmt.Fprintf(b, "yd_link=$(tar -tvzf %s | yd_firstlink)\n", archive)
	fmt.Fprintf(b, "[ -z \"$yd_link\" ] || yd_fail %d %s \"$yd_link\"\n", StatusKeep, quote("the kept folder "+u.Path+" holds a link, which cannot be kept in the workspace:"))
	fmt.Fprintf(b, "yd_curl -o /dev/null -T %s %s || %s\n", archive, quote(u.FolderURL), fail(quote("could not upload the kept folder "+u.Path)))
	fmt.Fprintf(b, "elif [ -f %s ]; then\n", p)
	fmt.Fprintf(b, "yd_curl -o /dev/null -T %s %s || %s\n", p, quote(u.FileURL), fail(quote("could not upload the kept file "+u.Path)))
	fmt.Fprintf(b, "else %s\n", fail(quote("the code did not produce the kept path "+u.Path)))
	fmt.Fprintf(b, "fi\n")
}

func parentOf(p string) string {
	if i := strings.LastIndex(p, "/"); i > 0 {
		return p[:i]
	}
	return "."
}

// pickDelimiter returns the here-document delimiter: wanted when it does not
// occur in the code, otherwise a random one that does not.
func pickDelimiter(code, wanted string) (string, error) {
	if wanted != "" && !strings.Contains(code, wanted) {
		return wanted, nil
	}
	for range 20 {
		raw := make([]byte, 12)
		if _, err := rand.Read(raw); err != nil {
			return "", fmt.Errorf("no random delimiter: %w", err)
		}
		candidate := "YD_CODE_" + strings.ToUpper(hex.EncodeToString(raw))
		if !strings.Contains(code, candidate) {
			return candidate, nil
		}
	}
	return "", errors.New("no delimiter that is absent from the code could be found")
}
