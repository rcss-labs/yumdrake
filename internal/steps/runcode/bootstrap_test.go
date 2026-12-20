package runcode

import (
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"testing"
)

func mustBootstrap(t *testing.T, in BootstrapInput) string {
	t.Helper()
	script, err := Bootstrap(in)
	if err != nil {
		t.Fatalf("Bootstrap: %v", err)
	}
	return script
}

func TestBootstrapTextCoversInputsEnvironmentAndKeeps(t *testing.T) {
	script := mustBootstrap(t, BootstrapInput{
		Downloads: []Download{
			{Path: "in/app.json", URL: "http://store/files/app.json?sig=1"},
			{Path: "in/src", Folder: true, URL: "http://store/dirs/src.tgz?sig=2"},
		},
		Dir:  "in/src",
		Vars: []Var{{"YD_ENV", "prod"}, {"YD_VAR_API_URL", "https://api"}},
		Code: "npm ci\nnpm run build\n",
		Uploads: []Upload{
			{Path: "in/src/dist", FileURL: "http://store/put/f?sig=3", FolderURL: "http://store/put/d?sig=4"},
		},
	})
	for _, want := range []string{
		"set -eu",
		"yd_curl -o",
		"tar -xzf",
		"'http://store/files/app.json?sig=1'",
		"'http://store/dirs/src.tgz?sig=2'",
		"YD_ENV='prod'",
		"export YD_ENV",
		"YD_VAR_API_URL='https://api'",
		"sh -e",
		"yd_curl -o /dev/null -T",
		"'http://store/put/f?sig=3'",
		"'http://store/put/d?sig=4'",
		"-czhf",
	} {
		if !strings.Contains(script, want) {
			t.Errorf("script lacks %q", want)
		}
	}
	if strings.Index(script, "npm ci") > strings.Index(script, "http://store/put/d") {
		t.Error("the keep uploads must come after the code")
	}
	if strings.HasSuffix(strings.TrimSpace(script), "yd_main") == false {
		t.Error("the last line must be the call of the main function, so a truncated download runs nothing")
	}
}

func TestBootstrapEnvironmentValuesCannotBreakOut(t *testing.T) {
	_ = os.Remove("/tmp/pwned")
	hostile := map[string]string{
		"quote":     "a'b",
		"quote end": "'; touch /tmp/pwned; '",
		"newline":   "a\nb\nexport EVIL=1",
		"dollar":    "$(touch /tmp/pwned)${HOME}$X",
		"backtick":  "`touch /tmp/pwned`",
		"backslash": `a\' b\`,
		"hash":      "# x",
	}
	for name, value := range hostile {
		t.Run(name, func(t *testing.T) {
			script := mustBootstrap(t, BootstrapInput{Vars: []Var{{"HOSTILE", value}}, Code: "printf '%s' \"$HOSTILE\" > out.txt\n"})
			dir := t.TempDir()
			path := filepath.Join(dir, "script.sh")
			if err := os.WriteFile(path, []byte(script), 0o600); err != nil {
				t.Fatal(err)
			}
			cmd := exec.Command("sh", path) //nolint:gosec // the script under test, in a temp dir
			cmd.Env = append(os.Environ(), "TMPDIR="+dir)
			if out, err := cmd.CombinedOutput(); err != nil {
				t.Fatalf("script failed: %v\n%s", err, out)
			}
			files, _ := filepath.Glob(filepath.Join(dir, "*", "ws", "out.txt"))
			if len(files) != 1 {
				t.Fatalf("expected one out.txt under the working folder, found %v", files)
			}
			got, _ := os.ReadFile(files[0])
			if string(got) != value {
				t.Errorf("the code saw %q, want %q", got, value)
			}
			if _, err := os.Stat("/tmp/pwned"); err == nil {
				t.Fatal("a value ran as a command")
			}
		})
	}
}

func TestBootstrapRefusesBadVariableNames(t *testing.T) {
	cases := []struct {
		name string
		in   BootstrapInput
	}{
		{name: "empty name", in: BootstrapInput{Vars: []Var{{"", "x"}}, Code: "true"}},
		{name: "lower case name", in: BootstrapInput{Vars: []Var{{"lower", "x"}}, Code: "true"}},
		{name: "name with a space", in: BootstrapInput{Vars: []Var{{"A B", "x"}}, Code: "true"}},
		{name: "name with a semicolon", in: BootstrapInput{Vars: []Var{{"A;B", "x"}}, Code: "true"}},
		{name: "name starting with a digit", in: BootstrapInput{Vars: []Var{{"1A", "x"}}, Code: "true"}},
		{name: "name with an equals sign", in: BootstrapInput{Vars: []Var{{"A=B", "x"}}, Code: "true"}},
		{name: "name with a hyphen", in: BootstrapInput{Vars: []Var{{"YD-VAR", "x"}}, Code: "true"}},
		{name: "value with a NUL byte", in: BootstrapInput{Vars: []Var{{"A", "x\x00y"}}, Code: "true"}},
		{name: "secret name that is not a variable name", in: BootstrapInput{Code: "x\n", SecretNames: []string{"bad name;rm"}}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if _, err := Bootstrap(tc.in); err == nil {
				t.Error("accepted, want a refusal")
			}
		})
	}
}

func TestBootstrapPassesCodeThatLooksLikeADelimiterIntact(t *testing.T) {
	code := "cat <<'EOF'\nhello\nEOF\necho YD_CODE_END\n# 'EOF'\necho done > out.txt\n"
	script := mustBootstrap(t, BootstrapInput{Code: code, Delimiter: "EOF"})
	if strings.Count(script, "\nEOF\n") > 1 && !strings.Contains(script, "<<'") {
		t.Fatal("unexpected script")
	}
	// A delimiter that occurs in the code must be replaced by one that does not.
	if strings.Contains(script, "<<'EOF'\n"+code+"EOF") {
		t.Error("the delimiter occurs in the code and was used anyway")
	}
	dir := t.TempDir()
	path := filepath.Join(dir, "script.sh")
	_ = os.WriteFile(path, []byte(script), 0o600)
	cmd := exec.Command("sh", path) //nolint:gosec // the script under test, in a temp dir
	cmd.Env = append(os.Environ(), "TMPDIR="+dir)
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("script failed: %v\n%s", err, out)
	}
	files, _ := filepath.Glob(filepath.Join(dir, "*", "ws", "out.txt"))
	if len(files) != 1 {
		t.Fatalf("the code did not run through to its last line: %v", files)
	}
}

// ---- the script run for real, against a local server that stands for S3 ----

type fakeStore struct {
	mu      sync.Mutex
	objects map[string][]byte
	puts    map[string][]byte
	// ifMatch makes a GET of the path answer 412 unless it sends this If-Match, as S3 does for a signed header.
	ifMatch map[string]string
	// putStatus, when set, makes every PUT answer this status and store nothing.
	putStatus int
}

func newFakeStore(objects map[string][]byte) (*fakeStore, *httptest.Server) {
	s := &fakeStore{objects: objects, puts: map[string][]byte{}}
	return s, httptest.NewServer(s)
}

func (s *fakeStore) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	s.mu.Lock()
	defer s.mu.Unlock()
	switch r.Method {
	case http.MethodGet:
		data, ok := s.objects[r.URL.Path]
		if !ok {
			http.NotFound(w, r)
			return
		}
		if want, pinned := s.ifMatch[r.URL.Path]; pinned && r.Header.Get("If-Match") != want {
			http.Error(w, "precondition failed", http.StatusPreconditionFailed)
			return
		}
		_, _ = w.Write(data)
	case http.MethodPut:
		if s.putStatus != 0 {
			http.Error(w, "refused", s.putStatus)
			return
		}
		if r.ContentLength < 0 {
			http.Error(w, "chunked uploads are refused, as S3 does", http.StatusNotImplemented)
			return
		}
		data, _ := io.ReadAll(r.Body)
		s.puts[r.URL.Path] = data
	}
}

func (s *fakeStore) put(path string) ([]byte, bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	data, ok := s.puts[path]
	return data, ok
}

func tarGz(t *testing.T, files map[string]string, links map[string]string) []byte {
	t.Helper()
	dir := t.TempDir()
	for name, content := range files {
		full := filepath.Join(dir, name)
		_ = os.MkdirAll(filepath.Dir(full), 0o750)
		if err := os.WriteFile(full, []byte(content), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	for name, target := range links {
		if err := os.Symlink(target, filepath.Join(dir, name)); err != nil {
			t.Fatal(err)
		}
	}
	out, err := exec.Command("tar", "-czf", "-", "-C", dir, ".").Output() //nolint:gosec // dir is a temp dir of this test
	if err != nil {
		t.Fatal(err)
	}
	return out
}

func runScript(t *testing.T, script string) (status int, output string, work string) {
	t.Helper()
	return runScriptEnv(t, script)
}

func runScriptEnv(t *testing.T, script string, env ...string) (status int, output string, work string) {
	t.Helper()
	work = t.TempDir()
	path := filepath.Join(work, "bootstrap.sh")
	if err := os.WriteFile(path, []byte(script), 0o600); err != nil {
		t.Fatal(err)
	}
	cmd := exec.Command("sh", path) //nolint:gosec // the script under test, in a temp dir
	cmd.Env = append(append(os.Environ(), "TMPDIR="+work), env...)
	out, err := cmd.CombinedOutput()
	if err != nil {
		var exit *exec.ExitError
		if errors.As(err, &exit) {
			return exit.ExitCode(), string(out), work
		}
		t.Fatal(err)
	}
	return 0, string(out), work
}

func readKept(t *testing.T, data []byte) map[string]string {
	t.Helper()
	dir := t.TempDir()
	cmd := exec.Command("tar", "-xzf", "-", "-C", dir) //nolint:gosec // dir is a temp dir of this test
	cmd.Stdin = strings.NewReader(string(data))
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("the kept archive is not readable: %v\n%s", err, out)
	}
	got := map[string]string{}
	_ = filepath.Walk(dir, func(p string, info os.FileInfo, err error) error {
		if err == nil && info.Mode().IsRegular() {
			b, _ := os.ReadFile(p) //nolint:gosec // a file of the archive this test just unpacked
			rel, _ := filepath.Rel(dir, p)
			got[rel] = string(b)
		}
		return nil
	})
	return got
}

func TestBootstrapRunsForReal(t *testing.T) {
	t.Run("inputs arrive, the code runs in path, a kept folder and file come back", func(t *testing.T) {
		store, server := newFakeStore(map[string][]byte{
			"/files/app.json": []byte(`{"name":"app"}`),
			"/dirs/src.tgz":   tarGz(t, map[string]string{"main.txt": "hello", "sub/deep.txt": "deep"}, nil),
		})
		defer server.Close()
		script := mustBootstrap(t, BootstrapInput{
			Downloads: []Download{
				{Path: "app.json", URL: server.URL + "/files/app.json"},
				{Path: "src", Folder: true, URL: server.URL + "/dirs/src.tgz"},
			},
			Dir:  "src",
			Vars: []Var{{"GREETING", "hi there"}},
			Code: "pwd > where.txt\ncat main.txt > copy.txt\ncat ../app.json > ../json-copy.txt\nmkdir -p out\necho \"$GREETING\" > out/g.txt\necho built > ../report.txt\n",
			Uploads: []Upload{
				{Path: "src/out", FileURL: server.URL + "/put/out-file", FolderURL: server.URL + "/put/out-dir"},
				{Path: "report.txt", FileURL: server.URL + "/put/report", FolderURL: server.URL + "/put/report-dir"},
			},
		})
		status, output, work := runScript(t, script)
		if status != 0 {
			t.Fatalf("status %d\n%s", status, output)
		}
		where, _ := filepath.Glob(filepath.Join(work, "*", "ws", "src", "where.txt"))
		if len(where) != 1 {
			t.Fatalf("the code did not run in src: %v", where)
		}
		kept, ok := store.put("/put/out-dir")
		if !ok {
			t.Fatalf("the kept folder was not uploaded\n%s", output)
		}
		if got := readKept(t, kept); len(got) != 1 || got["out/g.txt"] != "hi there\n" && got["g.txt"] != "hi there\n" {
			t.Errorf("kept folder holds %v", got)
		}
		if _, wrong := store.put("/put/out-file"); wrong {
			t.Error("a folder was uploaded as a file")
		}
		if report, _ := store.put("/put/report"); string(report) != "built\n" {
			t.Errorf("kept file = %q", report)
		}
	})

	t.Run("a failing code uploads nothing and its status is the task's", func(t *testing.T) {
		store, server := newFakeStore(nil)
		defer server.Close()
		script := mustBootstrap(t, BootstrapInput{
			Code:    "mkdir out\necho x > out/a\nexit 7\n",
			Uploads: []Upload{{Path: "out", FileURL: server.URL + "/put/f", FolderURL: server.URL + "/put/d"}},
		})
		status, _, _ := runScript(t, script)
		if status != 7 {
			t.Errorf("status = %d, want 7", status)
		}
		if len(store.puts) != 0 {
			t.Errorf("uploaded %v after a failure", store.puts)
		}
	})

	t.Run("the code stops at its first failing command", func(t *testing.T) {
		_, server := newFakeStore(nil)
		defer server.Close()
		status, _, _ := runScript(t, mustBootstrap(t, BootstrapInput{Code: "false\necho never > reached.txt\n"}))
		if status != 1 {
			t.Errorf("status = %d, want 1 (sh -e)", status)
		}
	})

	t.Run("a code exit status that collides with the bootstrap's is reported as 99", func(t *testing.T) {
		for _, code := range []int{StatusFetch, StatusDownload, StatusKeep, 99} {
			status, _, _ := runScript(t, mustBootstrap(t, BootstrapInput{Code: "exit " + strconv.Itoa(code)}))
			if status != StatusCodeCollides {
				t.Errorf("code exit %d gave status %d, want %d", code, status, StatusCodeCollides)
			}
		}
	})

	t.Run("a missing keep path fails with the distinct status and says which", func(t *testing.T) {
		store, server := newFakeStore(nil)
		defer server.Close()
		script := mustBootstrap(t, BootstrapInput{
			Code:    "true\n",
			Uploads: []Upload{{Path: "dist", FileURL: server.URL + "/put/f", FolderURL: server.URL + "/put/d"}},
		})
		status, output, _ := runScript(t, script)
		if status != StatusKeep {
			t.Errorf("status = %d, want %d\n%s", status, StatusKeep, output)
		}
		if !strings.Contains(output, "dist") || len(store.puts) != 0 {
			t.Errorf("output %q, uploads %v", output, store.puts)
		}
	})

	t.Run("a download that fails gives the download status and the code never runs", func(t *testing.T) {
		_, server := newFakeStore(nil)
		defer server.Close()
		script := mustBootstrap(t, BootstrapInput{
			Downloads: []Download{{Path: "gone.txt", URL: server.URL + "/files/gone.txt"}},
			Code:      "echo ran > ran.txt\n",
		})
		status, output, work := runScript(t, script)
		if status != StatusDownload {
			t.Errorf("status = %d, want %d\n%s", status, StatusDownload, output)
		}
		if ran, _ := filepath.Glob(filepath.Join(work, "*", "ws", "ran.txt")); len(ran) != 0 {
			t.Error("the code ran after a failed download")
		}
		if strings.Contains(output, server.URL) {
			t.Errorf("the output carries the link: %s", output)
		}
	})

	t.Run("a kept folder with a link fails, naming the link, and uploads nothing", func(t *testing.T) {
		store, server := newFakeStore(nil)
		defer server.Close()
		script := mustBootstrap(t, BootstrapInput{
			Code:    "mkdir dist\necho a > dist/a.txt\necho b > outside.txt\nln -s ../outside.txt dist/alias\n",
			Uploads: []Upload{{Path: "dist", FileURL: server.URL + "/put/f", FolderURL: server.URL + "/put/d"}},
		})
		status, output, _ := runScript(t, script)
		if status != StatusKeep {
			t.Errorf("status = %d, want %d\n%s", status, StatusKeep, output)
		}
		if !strings.Contains(output, "alias") || !strings.Contains(output, "link") {
			t.Errorf("the message does not name the link: %s", output)
		}
		if len(store.puts) != 0 {
			t.Errorf("uploaded %v", store.puts)
		}
	})

	t.Run("paths that start with a dash are paths, never options", func(t *testing.T) {
		for _, dir := range []string{"-dash", "--help", "-x"} {
			t.Run(dir, func(t *testing.T) {
				store, server := newFakeStore(map[string][]byte{
					"/files/f": []byte("file"),
					"/dirs/d":  tarGz(t, map[string]string{"in.txt": "inside"}, nil),
				})
				defer server.Close()
				script := mustBootstrap(t, BootstrapInput{
					Downloads: []Download{
						{Path: dir + "/f", URL: server.URL + "/files/f"},
						{Path: dir + "/d", Folder: true, URL: server.URL + "/dirs/d"},
					},
					Dir:  dir + "/d",
					Code: "cat in.txt > copy.txt\nmkdir -p out\necho built > out/b.txt\necho top > ../../" + dir + "-top\n",
					Uploads: []Upload{
						{Path: dir + "/d/out", FileURL: server.URL + "/put/out-file", FolderURL: server.URL + "/put/out-dir"},
						{Path: dir + "/d/copy.txt", FileURL: server.URL + "/put/copy", FolderURL: server.URL + "/put/copy-dir"},
						{Path: dir + "-top", FileURL: server.URL + "/put/top", FolderURL: server.URL + "/put/top-dir"},
					},
				})
				status, output, _ := runScript(t, script)
				if status != 0 {
					t.Fatalf("status %d\n%s", status, output)
				}
				if _, ok := store.put("/put/out-dir"); !ok {
					t.Errorf("the kept folder %s/d/out was not uploaded\n%s", dir, output)
				}
				if got, _ := store.put("/put/copy"); string(got) != "inside" {
					t.Errorf("the kept file under %s = %q\n%s", dir, got, output)
				}
				if got, _ := store.put("/put/top"); string(got) != "top\n" {
					t.Errorf("the kept top-level file %s-top = %q\n%s", dir, got, output)
				}
			})
		}
	})

	t.Run("a step whose path itself starts with a dash runs there", func(t *testing.T) {
		store, server := newFakeStore(nil)
		defer server.Close()
		script := mustBootstrap(t, BootstrapInput{
			Dir:     "-x",
			Code:    "echo here > r.txt\n",
			Uploads: []Upload{{Path: "-x/r.txt", FileURL: server.URL + "/put/r", FolderURL: server.URL + "/put/r-dir"}},
		})
		if status, output, _ := runScript(t, script); status != 0 {
			t.Fatalf("status %d\n%s", status, output)
		}
		if got, _ := store.put("/put/r"); string(got) != "here\n" {
			t.Errorf("kept = %q", got)
		}
	})

	t.Run("a kept file that is a link fails too", func(t *testing.T) {
		store, server := newFakeStore(nil)
		defer server.Close()
		script := mustBootstrap(t, BootstrapInput{
			Code:    "echo a > a.txt\nln -s a.txt kept\n",
			Uploads: []Upload{{Path: "kept", FileURL: server.URL + "/put/f", FolderURL: server.URL + "/put/d"}},
		})
		if status, output, _ := runScript(t, script); status != StatusKeep || len(store.puts) != 0 {
			t.Errorf("status %d, uploads %v\n%s", status, store.puts, output)
		}
	})
}

func TestAPinnedInputIsFetchedWithItsETagAndAChangedOneIsReportedAsChanged(t *testing.T) {
	const etag = `"abc123"`
	store, server := newFakeStore(map[string][]byte{"/files/app.json": []byte("pinned bytes")})
	defer server.Close()
	store.ifMatch = map[string]string{"/files/app.json": etag}
	download := func(headers map[string]string) BootstrapInput {
		return BootstrapInput{
			Downloads: []Download{{Path: "app.json", URL: server.URL + "/files/app.json", Headers: headers}},
			Code:      "cp app.json copy.txt\n",
		}
	}

	status, output, work := runScript(t, mustBootstrap(t, download(map[string]string{"If-Match": etag})))
	if status != 0 {
		t.Fatalf("a pinned download with the right ETag: status %d\n%s", status, output)
	}
	if got, _ := filepath.Glob(filepath.Join(work, "*", "ws", "copy.txt")); len(got) != 1 {
		t.Errorf("the code did not see the input: %v", got)
	}

	status, output, _ = runScript(t, mustBootstrap(t, download(map[string]string{"If-Match": `"swapped"`})))
	if status != StatusDownload || !strings.Contains(output, "the workspace entry app.json changed after the step that made it finished") {
		t.Errorf("a changed input: status %d, output %q, want %d and the changed text", status, output, StatusDownload)
	}

	status, output, _ = runScript(t, mustBootstrap(t, BootstrapInput{Downloads: []Download{{Path: "gone.json", URL: server.URL + "/files/gone.json", Headers: map[string]string{"If-Match": etag}}}}))
	if status != StatusDownload || !strings.Contains(output, "could not download the workspace entry gone.json") {
		t.Errorf("a missing input: status %d, output %q", status, output)
	}
}

func TestAHeaderValueCannotBreakOutOfItsShellWord(t *testing.T) {
	store, server := newFakeStore(map[string][]byte{"/files/a": []byte("x")})
	defer server.Close()
	evil := `"x'; touch pwned; echo '"`
	store.ifMatch = map[string]string{"/files/a": evil}
	status, output, work := runScript(t, mustBootstrap(t, BootstrapInput{Downloads: []Download{{Path: "a", URL: server.URL + "/files/a", Headers: map[string]string{"If-Match": evil}}}}))
	if status != 0 {
		t.Fatalf("status %d\n%s", status, output)
	}
	if got, _ := filepath.Glob(filepath.Join(work, "*", "ws", "pwned")); len(got) != 0 {
		t.Error("a header value ran as shell")
	}
	if _, err := Bootstrap(BootstrapInput{Downloads: []Download{{Path: "a", URL: "https://x", Headers: map[string]string{"If-Match": "a\nb"}}}}); err == nil {
		t.Error("a header with a line break was accepted")
	}
}

// curlThatAlwaysSucceeds puts a curl on PATH that runs the real one and exits 0
// whatever happened, as some curl builds do for an HTTP error when --retry is set
// (seen with macOS curl 8.14.1). The script must not trust curl's exit status.
func curlThatAlwaysSucceeds(t *testing.T) string {
	t.Helper()
	real, err := exec.LookPath("curl")
	if err != nil {
		t.Skip("no curl on PATH")
	}
	dir := t.TempDir()
	shim := "#!/bin/sh\n" + strconv.Quote(real) + " \"$@\"\nexit 0\n"
	if err := os.WriteFile(filepath.Join(dir, "curl"), []byte(shim), 0o700); err != nil { //nolint:gosec // a test shim in a temp dir
		t.Fatal(err)
	}
	return "PATH=" + dir + string(os.PathListSeparator) + os.Getenv("PATH")
}

func TestBootstrapChecksTheHTTPStatusNotCurlsExitStatus(t *testing.T) {
	path := curlThatAlwaysSucceeds(t)

	t.Run("a download that answers 404 fails with the download status and the code never runs", func(t *testing.T) {
		_, server := newFakeStore(nil)
		defer server.Close()
		script := mustBootstrap(t, BootstrapInput{
			Downloads: []Download{{Path: "gone.txt", URL: server.URL + "/files/gone.txt"}},
			Code:      "echo ran > ran.txt\n",
		})
		status, output, work := runScriptEnv(t, script, path)
		if status != StatusDownload {
			t.Errorf("status = %d, want %d\n%s", status, StatusDownload, output)
		}
		if ran, _ := filepath.Glob(filepath.Join(work, "*", "ws", "ran.txt")); len(ran) != 0 {
			t.Error("the code ran after a failed download")
		}
	})

	t.Run("a kept file whose upload is refused fails with the keep status", func(t *testing.T) {
		store, server := newFakeStore(nil)
		store.putStatus = http.StatusForbidden
		defer server.Close()
		script := mustBootstrap(t, BootstrapInput{
			Code:    "echo hi > out.txt\n",
			Uploads: []Upload{{Path: "out.txt", FileURL: server.URL + "/put/f", FolderURL: server.URL + "/put/d"}},
		})
		status, output, _ := runScriptEnv(t, script, path)
		if status != StatusKeep {
			t.Errorf("status = %d, want %d\n%s", status, StatusKeep, output)
		}
	})

	t.Run("an outputs file whose upload is refused fails with the keep status", func(t *testing.T) {
		store, server := newFakeStore(nil)
		store.putStatus = http.StatusForbidden
		defer server.Close()
		script := mustBootstrap(t, BootstrapInput{Code: "true\n", Outputs: &OutputsUpload{URL: server.URL + "/put/outputs"}})
		status, output, _ := runScriptEnv(t, script, path)
		if status != StatusKeep {
			t.Errorf("status = %d, want %d\n%s", status, StatusKeep, output)
		}
	})

	t.Run("a start command whose script download answers 404 fails with the fetch status and runs nothing", func(t *testing.T) {
		_, server := newFakeStore(map[string][]byte{})
		defer server.Close()
		work := t.TempDir()
		cmd := exec.Command("sh", "-c", startCommand(server.URL+"/scripts/gone.sh")) //nolint:gosec // the command under test
		cmd.Env = append(os.Environ(), "TMPDIR="+work, path)
		out, err := cmd.CombinedOutput()
		var exit *exec.ExitError
		if !errors.As(err, &exit) || exit.ExitCode() != StatusFetch {
			t.Errorf("err = %v, want exit %d\n%s", err, StatusFetch, out)
		}
	})

	t.Run("a kept folder whose upload is refused fails with the keep status", func(t *testing.T) {
		store, server := newFakeStore(nil)
		store.putStatus = http.StatusForbidden
		defer server.Close()
		script := mustBootstrap(t, BootstrapInput{
			Code:    "mkdir dist && echo hi > dist/a.txt\n",
			Uploads: []Upload{{Path: "dist", FileURL: server.URL + "/put/f", FolderURL: server.URL + "/put/d"}},
		})
		status, output, _ := runScriptEnv(t, script, path)
		if status != StatusKeep {
			t.Errorf("status = %d, want %d\n%s", status, StatusKeep, output)
		}
	})
}
