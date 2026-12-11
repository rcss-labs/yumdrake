package assistant_test

import (
	"go/parser"
	"go/token"
	"io/fs"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
)

const (
	serverModule    = "github.com/rcss-labs/yumdrake"
	assistantModule = serverModule + "/assistant"
)

// TestAssistantImportsNothingFromTheServerModule keeps the assistant releasable on its own:
// a file that imports the server's code would pull the server into the assistant's
// builds, and make every server change an assistant change.
func TestAssistantImportsNothingFromTheServerModule(t *testing.T) {
	fset := token.NewFileSet()
	err := filepath.WalkDir(".", func(path string, entry fs.DirEntry, walkErr error) error {
		if walkErr != nil || entry.IsDir() || !strings.HasSuffix(path, ".go") {
			return walkErr
		}
		file, err := parser.ParseFile(fset, path, nil, parser.ImportsOnly)
		if err != nil {
			return err
		}
		for _, spec := range file.Imports {
			imported, err := strconv.Unquote(spec.Path.Value)
			if err != nil {
				return err
			}
			if (imported == serverModule || strings.HasPrefix(imported, serverModule+"/")) && imported != assistantModule && !strings.HasPrefix(imported, assistantModule+"/") {
				t.Errorf("%s imports %s: the assistant must not import the server module", path, imported)
			}
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
}

func TestAssistantModuleDoesNotRequireTheServerModule(t *testing.T) {
	data, err := os.ReadFile("go.mod")
	if err != nil {
		t.Fatal(err)
	}
	for number, line := range strings.Split(string(data), "\n") {
		line = strings.TrimSpace(line)
		if strings.HasPrefix(line, "module ") || strings.HasPrefix(line, "//") {
			continue
		}
		if strings.Contains(line, serverModule) {
			t.Errorf("go.mod line %d mentions the server module: %q", number+1, line)
		}
	}
}
