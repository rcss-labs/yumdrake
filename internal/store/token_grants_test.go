package store

import (
	"errors"
	"strings"
	"testing"
)

func TestValidateTokenGrants(t *testing.T) {
	t.Parallel()
	known := func(name string) bool {
		return name == "run" || name == "cancel" || name == "manage_jobs" || name == "freeze" || name == "view"
	}
	run := Grant{Action: "run", Label: "dev"}

	got, err := ValidateTokenGrants([]Grant{run, {ID: 7, GroupID: 3, Action: "run", Label: "dev"}, {Action: "cancel"}}, known)
	if err != nil || len(got) != 2 || got[0] != run || got[1].Action != "cancel" {
		t.Errorf("duplicates must collapse and ids be dropped: %v, %v", got, err)
	}
	if got, err := ValidateTokenGrants(nil, known); err != nil || got == nil || len(got) != 0 {
		t.Errorf("no grants = %#v, %v; want an empty list", got, err)
	}

	many := make([]Grant, 0, 101)
	for i := range 101 {
		many = append(many, Grant{Action: "run", FolderID: int64(i + 1)})
	}
	for name, grants := range map[string][]Grant{
		"view":                   {{Action: "view"}},
		"unknown to the caller":  {{Action: "restore"}},
		"unknown to everyone":    {{Action: "nope"}},
		"label and environment":  {{Action: "run", Label: "dev", Environment: "staging"}},
		"a bad label":            {{Action: "run", Label: "NOT VALID"}},
		"a global action scoped": {{Action: "manage_jobs", Environment: "staging"}},
		"freeze in a folder":     {{Action: "freeze", FolderID: 2}},
		"a negative folder":      {{Action: "run", FolderID: -1}},
		"more than 100":          many,
	} {
		if _, err := ValidateTokenGrants(grants, known); !errors.Is(err, ErrInvalid) {
			t.Errorf("%s: err = %v, want ErrInvalid", name, err)
		}
	}
	if _, err := ValidateTokenGrants(many[:100], known); err != nil {
		t.Errorf("exactly 100 grants: %v", err)
	}
	if _, err := ValidateTokenGrants([]Grant{{Action: "view"}}, known); err == nil || !strings.Contains(err.Error(), "view") {
		t.Errorf("the refusal of view should say why: %v", err)
	}
}
