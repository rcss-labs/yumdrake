package engine

import (
	"encoding/json"
	"os"
	"testing"
)

// The CLI keeps its own copy of CheckBranchName (it is a separate module) and
// tests it against this same table.
func TestCheckBranchNameFollowsTheTableSharedWithTheCLI(t *testing.T) {
	raw, err := os.ReadFile("../../cli/cmd/yumdrake/testdata/branch-names.json")
	if err != nil {
		t.Fatal(err)
	}
	var table struct{ Valid, Invalid []string }
	if err := json.Unmarshal(raw, &table); err != nil {
		t.Fatal(err)
	}
	for _, name := range table.Valid {
		if err := CheckBranchName(name); err != nil {
			t.Errorf("%q: %v, want it valid", name, err)
		}
	}
	for _, name := range table.Invalid {
		if err := CheckBranchName(name); err == nil {
			t.Errorf("%q: want it invalid", name)
		}
	}
}
