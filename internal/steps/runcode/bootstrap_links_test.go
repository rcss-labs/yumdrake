package runcode

import (
	"bytes"
	"os/exec"
	"strings"
	"testing"
)

// keepDist runs code in the bootstrap and keeps the folder dist.
func keepDist(t *testing.T, code string) (status int, output string, store *fakeStore) {
	t.Helper()
	store, server := newFakeStore(nil)
	t.Cleanup(server.Close)
	script := mustBootstrap(t, BootstrapInput{
		Code:    code,
		Uploads: []Upload{{Path: "dist", FileURL: server.URL + "/put/f", FolderURL: server.URL + "/put/d"}},
	})
	status, output, _ = runScript(t, script)
	return status, output, store
}

func requireRefusedLink(t *testing.T, code, linkName string) {
	t.Helper()
	status, output, store := keepDist(t, code)
	if status != StatusKeep {
		t.Fatalf("status = %d, want %d\n%s", status, StatusKeep, output)
	}
	if !strings.Contains(output, linkName) || !strings.Contains(output, "link") {
		t.Errorf("the message does not name the link %q: %s", linkName, output)
	}
	if len(store.puts) != 0 {
		t.Errorf("uploaded %v", store.puts)
	}
}

func requireRefusedLinkWithReason(t *testing.T, code, reason string) {
	t.Helper()
	status, output, store := keepDist(t, code)
	if status != StatusKeep {
		t.Fatalf("status = %d, want %d\n%s", status, StatusKeep, output)
	}
	if !strings.Contains(output, reason) {
		t.Errorf("the message does not say %q: %s", reason, output)
	}
	if len(store.puts) != 0 {
		t.Errorf("uploaded %v", store.puts)
	}
}

func TestAKeptFolderFollowsALinkToAFileInsideIt(t *testing.T) {
	status, output, store := keepDist(t, "mkdir -p dist/sub\necho page > dist/index.html\nln -s index.html dist/latest.html\nln -s ../index.html dist/sub/up.html\n")
	if status != 0 {
		t.Fatalf("status %d\n%s", status, output)
	}
	kept, ok := store.put("/put/d")
	if !ok {
		t.Fatalf("the kept folder was not uploaded\n%s", output)
	}
	got := readKept(t, kept)
	for _, name := range []string{"index.html", "latest.html", "sub/up.html"} {
		if got[name] != "page\n" {
			t.Errorf("%s = %q, want the target's bytes (all: %v)", name, got[name], got)
		}
	}
	listing, err := tarListing(kept)
	if err != nil {
		t.Fatal(err)
	}
	for _, entry := range strings.Split(listing, "\n") {
		if strings.HasPrefix(entry, "l") || strings.HasPrefix(entry, "h") {
			t.Errorf("the archive holds a link entry: %s", entry)
		}
	}
}

func TestAKeptFolderRefusesALinkThatLeavesIt(t *testing.T) {
	t.Run("relative", func(t *testing.T) {
		requireRefusedLink(t, "mkdir dist\necho secret > outside.txt\nln -s ../outside.txt dist/escape.txt\n", "escape.txt")
	})
	t.Run("absolute", func(t *testing.T) {
		requireRefusedLink(t, "mkdir dist\nln -s /etc/hostname dist/host.txt\n", "host.txt")
	})
}

func TestAKeptFolderRefusesADanglingLink(t *testing.T) {
	requireRefusedLinkWithReason(t, "mkdir dist\nln -s missing.txt dist/gone.txt\n", "gone.txt (it points at nothing)")
}

func TestAKeptFolderRefusesALinkToAFolder(t *testing.T) {
	requireRefusedLinkWithReason(t, "mkdir -p dist/sub\necho a > dist/sub/a.txt\nln -s sub dist/subalias\n", "subalias (it points at a folder)")
}

func TestAKeptFolderRefusesALinkWhoseTargetOnlySharesThePrefix(t *testing.T) {
	status, output, store := keepDist(t, "mkdir dist dist2\necho x > dist2/f\nln -s ../dist2/f dist/f\n")
	if status != StatusKeep {
		t.Fatalf("status = %d, want %d\n%s", status, StatusKeep, output)
	}
	if len(store.puts) != 0 {
		t.Errorf("uploaded %v", store.puts)
	}
}

func TestAKeptFolderRefusesALinkWhoseNameHoldsALineBreak(t *testing.T) {
	status, output, store := keepDist(t, "mkdir dist\necho a > dist/a\nln -s a \"dist/b\nc\"\n")
	if status != StatusKeep || len(store.puts) != 0 {
		t.Errorf("status %d, uploads %v\n%s", status, store.puts, output)
	}
}

// The link's own path holds a line break, so its two fragments are the regular
// files dist/q and dist/index.html, both inside dist: only the line-break check
// refuses the link, which points at outside.txt.
func TestAKeptFolderRefusesALinkWhoseFolderNameHoldsALineBreak(t *testing.T) {
	code := "mkdir -p \"dist/q\ndist\"\n" +
		"echo kept > dist/q\n" +
		"echo page > dist/index.html\n" +
		"echo secret > outside.txt\n" +
		"ln -s ../../outside.txt \"dist/q\ndist/index.html\"\n"
	status, output, store := keepDist(t, code)
	if status != StatusKeep {
		t.Fatalf("status = %d, want %d\n%s", status, StatusKeep, output)
	}
	if !strings.Contains(output, "line break") {
		t.Errorf("the message does not mention a line break: %s", output)
	}
	if len(store.puts) != 0 {
		t.Errorf("uploaded %v", store.puts)
	}
}

func TestAKeptFolderStillRefusesAHardLink(t *testing.T) {
	status, output, store := keepDist(t, "mkdir dist\necho a > dist/a\nln dist/a dist/b\n")
	if status != StatusKeep || len(store.puts) != 0 {
		t.Errorf("status %d, uploads %v\n%s", status, store.puts, output)
	}
}

// With a symbolic link in the folder, GNU tar packs with --hard-dereference, which
// would turn a hard link to a file outside the folder into a copy.
func TestAKeptFolderWithALinkStillRefusesAHardLinkToAFileOutsideIt(t *testing.T) {
	status, output, store := keepDist(t, "mkdir dist\necho secret > outside.txt\nln outside.txt dist/copy\necho a > dist/a\nln -s a dist/alias\n")
	if status != StatusKeep || len(store.puts) != 0 {
		t.Fatalf("status %d, uploads %v\n%s", status, store.puts, output)
	}
	if !strings.Contains(output, "hard link") {
		t.Errorf("the message does not say hard link: %s", output)
	}
}

func tarListing(archive []byte) (string, error) {
	cmd := exec.Command("tar", "-tvzf", "-")
	cmd.Stdin = bytes.NewReader(archive)
	out, err := cmd.Output()
	return string(out), err
}
