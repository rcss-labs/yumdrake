package main

import (
	"encoding/json"
	"errors"
	"os"
	"reflect"
	"strings"
	"testing"

	"github.com/rcss-labs/yumdrake/cli/internal/apispec"
	"github.com/rcss-labs/yumdrake/cli/internal/cli"
)

func selectionJob() apispec.Job {
	return apispec.Job{ID: "roll", Groups: []apispec.Group{
		{ID: "backends", Services: []string{"billing", "orders"}, NeedsVersion: true},
		{ID: "workers", Services: []string{"mailer", "billing"}, NeedsVersion: true},
	}, Steps: []apispec.Step{
		{Name: "roll-backends", Use: "ecs-deploy", Group: "backends"},
		{Name: "roll-workers", Use: "ecs-deploy", Group: "workers"},
	}}
}

// mixedSelectionJob adds "ops", a group that only restarts and verifies, so it takes no version.
func mixedSelectionJob() apispec.Job {
	job := selectionJob()
	job.Groups = append(job.Groups, apispec.Group{ID: "ops", Services: []string{"cache", "billing"}})
	job.Steps = append(job.Steps,
		apispec.Step{Name: "restart-ops", Use: "ecs-restart", Group: "ops"},
		apispec.Step{Name: "check-ops", Use: "verify", Group: "ops"})
	return job
}

func TestBuildSelectionVersionlessGroup(t *testing.T) {
	latest := func(group string) (string, error) { return "", errors.New("--latest must skip " + group) }
	t.Run("is selected without --set", func(t *testing.T) {
		got, err := buildSelection(mixedSelectionJob(), nil, []string{"ops"}, false, latest)
		if err != nil {
			t.Fatal(err)
		}
		want := map[string]selectionGroup{"ops": {Version: "", Services: map[string]string{"cache": "", "billing": ""}}}
		if !reflect.DeepEqual(got, want) {
			t.Errorf("selection = %+v, want %+v", got, want)
		}
	})
	t.Run("--latest skips it and still picks the other group", func(t *testing.T) {
		got, err := buildSelection(mixedSelectionJob(), []string{"backends=1.0.0", "workers=1.0.0"}, nil, true,
			func(g string) (string, error) {
				if g == "ops" {
					return "", errors.New("--latest must skip ops")
				}
				return "9", nil
			})
		if err != nil {
			t.Fatal(err)
		}
		if got["ops"].Version != "" || len(got["ops"].Services) != 2 {
			t.Errorf("ops = %+v", got["ops"])
		}
	})
	t.Run("a version for it is an error", func(t *testing.T) {
		for _, set := range []string{"ops=1.0.0", "ops.cache=1.0.0"} {
			_, err := buildSelection(mixedSelectionJob(), []string{set}, []string{"ops"}, false, latest)
			if err == nil || !strings.Contains(err.Error(), `group "ops" takes no version: none of its steps deploys a version`) {
				t.Errorf("--set %s: err = %v", set, err)
			}
			if cli.ExitCodeFor(err) != 2 {
				t.Errorf("exit code = %d, want 2", cli.ExitCodeFor(err))
			}
		}
	})
	t.Run("a group the server says needs a version still needs one beside a restart", func(t *testing.T) {
		job := mixedSelectionJob()
		job.Groups[2].NeedsVersion = true
		_, err := buildSelection(job, nil, []string{"ops"}, false, latest)
		if err == nil || !strings.Contains(err.Error(), "--set ops=VERSION") {
			t.Errorf("err = %v", err)
		}
	})
}

func TestBuildSelection(t *testing.T) {
	latest := func(group string) (string, error) { return "9." + group, nil }
	tests := []struct {
		name   string
		sets   []string
		only   []string
		latest bool
		want   map[string]selectionGroup
	}{
		{
			name: "a whole group at one version",
			sets: []string{"backends=1.4.2", "workers=2.0.0"},
			want: map[string]selectionGroup{
				"backends": {Version: "1.4.2", Services: map[string]string{"billing": "", "orders": ""}},
				"workers":  {Version: "2.0.0", Services: map[string]string{"mailer": "", "billing": ""}},
			},
		},
		{
			name: "one service overrides the group version",
			sets: []string{"backends=1.4.2", "backends.orders=1.3.9", "workers=2.0.0"},
			want: map[string]selectionGroup{
				"backends": {Version: "1.4.2", Services: map[string]string{"billing": "", "orders": "1.3.9"}},
				"workers":  {Version: "2.0.0", Services: map[string]string{"mailer": "", "billing": ""}},
			},
		},
		{
			name: "only a group narrows to that group",
			sets: []string{"backends=1.4.2"},
			only: []string{"backends"},
			want: map[string]selectionGroup{"backends": {Version: "1.4.2", Services: map[string]string{"billing": "", "orders": ""}}},
		},
		{
			name: "only a service narrows to it in every group that has it",
			sets: []string{"backends=1.4.2", "workers=2.0.0"},
			only: []string{"billing"},
			want: map[string]selectionGroup{
				"backends": {Version: "1.4.2", Services: map[string]string{"billing": ""}},
				"workers":  {Version: "2.0.0", Services: map[string]string{"billing": ""}},
			},
		},
		{
			name: "only takes comma separated and repeated names",
			sets: []string{"backends=1.4.2", "workers=2.0.0"},
			only: []string{"orders,mailer", "billing"},
			want: map[string]selectionGroup{
				"backends": {Version: "1.4.2", Services: map[string]string{"billing": "", "orders": ""}},
				"workers":  {Version: "2.0.0", Services: map[string]string{"mailer": "", "billing": ""}},
			},
		},
		{
			name: "a group left out by only needs no version",
			sets: []string{"backends=1.4.2"},
			only: []string{"orders"},
			want: map[string]selectionGroup{"backends": {Version: "1.4.2", Services: map[string]string{"orders": ""}}},
		},
		{
			name:   "latest fills the groups without a set",
			sets:   []string{"backends=1.4.2"},
			latest: true,
			want: map[string]selectionGroup{
				"backends": {Version: "1.4.2", Services: map[string]string{"billing": "", "orders": ""}},
				"workers":  {Version: "9.workers", Services: map[string]string{"mailer": "", "billing": ""}},
			},
		},
		{
			name: "overrides on every selected service need no group version",
			sets: []string{"backends.billing=1.0.0", "backends.orders=1.1.0"},
			only: []string{"backends"},
			want: map[string]selectionGroup{"backends": {Version: "", Services: map[string]string{"billing": "1.0.0", "orders": "1.1.0"}}},
		},
		{
			name: "a version may contain an equals sign",
			sets: []string{"backends=a=b"},
			only: []string{"backends"},
			want: map[string]selectionGroup{"backends": {Version: "a=b", Services: map[string]string{"billing": "", "orders": ""}}},
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got, err := buildSelection(selectionJob(), tt.sets, tt.only, tt.latest, latest)
			if err != nil {
				t.Fatal(err)
			}
			if !reflect.DeepEqual(got, tt.want) {
				t.Errorf("selection = %+v\nwant        %+v", got, tt.want)
			}
		})
	}
}

// Every mistake names what was wrong and lists the valid names (Review Focus 5).
func TestBuildSelectionErrors(t *testing.T) {
	noLatest := func(string) (string, error) { return "", errors.New("must not be called") }
	tests := []struct {
		name   string
		sets   []string
		only   []string
		latest bool
		wants  []string
	}{
		{"unknown group in set", []string{"backend=1.0.0"}, nil, false, []string{`"backend"`, "backends", "workers"}},
		{"unknown service in set", []string{"backends=1.0.0", "workers=1.0.0", "backends.biling=1.0.0"}, nil, false, []string{`"biling"`, "billing", "orders"}},
		{"service of another group in set", []string{"backends=1.0.0", "workers=1.0.0", "backends.mailer=1.0.0"}, nil, false, []string{`"mailer"`, "backends", "billing", "orders"}},
		{"unknown name in only", []string{"backends=1.0.0"}, []string{"ordres"}, false, []string{`"ordres"`, "backends", "workers", "billing", "mailer", "orders"}},
		{"a group without a version", []string{"backends=1.0.0"}, nil, false, []string{`"workers"`, "--set workers=VERSION", "--latest"}},
		{"a group with only some versions", []string{"backends.billing=1.0.0"}, []string{"backends"}, false, []string{`"backends"`, "orders"}},
		{"a missing version", []string{"backends="}, nil, false, []string{"backends", "version"}},
		{"no equals sign", []string{"backends"}, nil, false, []string{`"backends"`, "GROUP=VERSION"}},
		{"no versions at all", nil, []string{}, false, []string{"backends"}}, // no sets, no latest: first group lacks a version
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			_, err := buildSelection(selectionJob(), tt.sets, tt.only, tt.latest, noLatest)
			if err == nil {
				t.Fatal("no error")
			}
			if cli.ExitCodeFor(err) != 2 {
				t.Errorf("exit code = %d, want 2", cli.ExitCodeFor(err))
			}
			for _, want := range tt.wants {
				if !strings.Contains(err.Error(), want) {
					t.Errorf("error %q does not contain %q", err, want)
				}
			}
		})
	}
}

func TestBuildSelectionReportsEveryMistakeAtOnce(t *testing.T) {
	_, err := buildSelection(selectionJob(), []string{"bakends=1", "workers.maler=2"}, nil, false,
		func(string) (string, error) { return "", nil })
	if err == nil || !strings.Contains(err.Error(), `"bakends"`) || !strings.Contains(err.Error(), `"maler"`) {
		t.Errorf("err = %v", err)
	}
}

func TestBuildSelectionLatestWithoutTagsNamesTheGroup(t *testing.T) {
	_, err := buildSelection(selectionJob(), []string{"backends=1.0.0"}, nil, true,
		func(g string) (string, error) { return "", errors.New("group " + g + " has no tag every service has") })
	if err == nil || !strings.Contains(err.Error(), "workers") {
		t.Errorf("err = %v", err)
	}
}

func TestApplyConfigBranches(t *testing.T) {
	both := func() map[string]selectionGroup {
		return map[string]selectionGroup{
			"backends": {Version: "1.0.0", Services: map[string]string{"billing": ""}},
			"workers":  {Version: "1.0.0", Services: map[string]string{"mailer": ""}},
		}
	}
	t.Run("a bare branch applies to every selected group", func(t *testing.T) {
		selection := both()
		if err := applyConfigBranches(selectionJob(), selection, []string{"hotfix"}); err != nil {
			t.Fatal(err)
		}
		if selection["backends"].ConfigBranch != "hotfix" || selection["workers"].ConfigBranch != "hotfix" {
			t.Errorf("selection = %+v, want hotfix in both groups", selection)
		}
	})
	t.Run("GROUP=BRANCH applies to one group and wins over a bare branch", func(t *testing.T) {
		selection := both()
		if err := applyConfigBranches(selectionJob(), selection, []string{"hotfix", "workers=release/2.1"}); err != nil {
			t.Fatal(err)
		}
		if selection["backends"].ConfigBranch != "hotfix" || selection["workers"].ConfigBranch != "release/2.1" {
			t.Errorf("selection = %+v", selection)
		}
	})
	t.Run("a value with an equals sign names a group, and an unknown group is refused with the known ones", func(t *testing.T) {
		for _, value := range []string{"backnd=hotfix", "fix=env"} {
			selection := both()
			err := applyConfigBranches(selectionJob(), selection, []string{value})
			if err == nil || !strings.Contains(err.Error(), "unknown group") || !strings.Contains(err.Error(), "backends, workers") {
				t.Errorf("--config-branch %q: err = %v, want a refusal naming the known groups", value, err)
			}
			if !reflect.DeepEqual(selection, both()) {
				t.Errorf("--config-branch %q changed the selection: %+v", value, selection)
			}
		}
	})
	t.Run("an equals sign after the group stays in the branch", func(t *testing.T) {
		selection := both()
		if err := applyConfigBranches(selectionJob(), selection, []string{"workers=fix=env"}); err != nil {
			t.Fatal(err)
		}
		if selection["workers"].ConfigBranch != "fix=env" {
			t.Errorf("selection = %+v", selection)
		}
	})
	t.Run("two different bare branches are refused, the same one twice is fine", func(t *testing.T) {
		err := applyConfigBranches(selectionJob(), both(), []string{"a", "b"})
		if err == nil || !strings.Contains(err.Error(), "--config-branch given twice: a and b") {
			t.Errorf("err = %v", err)
		}
		if err := applyConfigBranches(selectionJob(), both(), []string{"a", "a"}); err != nil {
			t.Errorf("same value twice: %v", err)
		}
	})
	t.Run("a branch git would refuse is refused, naming the value and the group", func(t *testing.T) {
		err := applyConfigBranches(selectionJob(), both(), []string{"workers=bad..name"})
		if err == nil || !strings.Contains(err.Error(), `--config-branch workers=bad..name: "bad..name" is not a valid branch name`) {
			t.Errorf("err = %v", err)
		}
		err = applyConfigBranches(selectionJob(), both(), []string{"bad..name"})
		if err == nil || !strings.Contains(err.Error(), `--config-branch bad..name: "bad..name" is not a valid branch name`) {
			t.Errorf("bare: err = %v", err)
		}
	})
	t.Run("a group that takes no version is skipped by a bare branch and refused by name", func(t *testing.T) {
		selection := map[string]selectionGroup{
			"backends": {Version: "1.0.0", Services: map[string]string{"billing": ""}},
			"ops":      {Services: map[string]string{"cache": ""}},
		}
		if err := applyConfigBranches(mixedSelectionJob(), selection, []string{"hotfix"}); err != nil {
			t.Fatal(err)
		}
		if selection["ops"].ConfigBranch != "" || selection["backends"].ConfigBranch != "hotfix" {
			t.Errorf("selection = %+v", selection)
		}
		err := applyConfigBranches(mixedSelectionJob(), selection, []string{"ops=hotfix"})
		if err == nil || !strings.Contains(err.Error(), `group "ops" takes no version`) {
			t.Errorf("err = %v, want a refusal naming ops", err)
		}
	})
	t.Run("a group that is not selected is refused", func(t *testing.T) {
		selection := map[string]selectionGroup{"backends": {Version: "1.0.0", Services: map[string]string{"billing": ""}}}
		err := applyConfigBranches(selectionJob(), selection, []string{"workers=hotfix"})
		if err == nil || !strings.Contains(err.Error(), `group "workers" is not selected`) {
			t.Errorf("err = %v", err)
		}
	})
	t.Run("a bare branch with no group that takes a version is refused", func(t *testing.T) {
		selection := map[string]selectionGroup{"ops": {Services: map[string]string{"cache": ""}}}
		err := applyConfigBranches(mixedSelectionJob(), selection, []string{"hotfix"})
		if err == nil || !strings.Contains(err.Error(), "--config-branch") {
			t.Errorf("err = %v", err)
		}
	})
	t.Run("an empty branch is refused", func(t *testing.T) {
		for _, value := range []string{"", "workers="} {
			if err := applyConfigBranches(selectionJob(), both(), []string{value}); err == nil {
				t.Errorf("--config-branch %q: want an error", value)
			}
		}
	})
	t.Run("no flag changes nothing", func(t *testing.T) {
		selection := both()
		if err := applyConfigBranches(selectionJob(), selection, nil); err != nil || !reflect.DeepEqual(selection, both()) {
			t.Errorf("selection = %+v, err = %v", selection, err)
		}
	})
}

func TestSelectionGroupLeavesOutAnEmptyConfigBranch(t *testing.T) {
	plain, _ := json.Marshal(selectionGroup{Version: "1", Services: map[string]string{"a": ""}})
	chosen, _ := json.Marshal(selectionGroup{Version: "1", ConfigBranch: "hotfix", Services: map[string]string{"a": ""}})
	if strings.Contains(string(plain), "config_branch") || !strings.Contains(string(chosen), `"config_branch":"hotfix"`) {
		t.Errorf("plain = %s, chosen = %s", plain, chosen)
	}
}

// The same table is read by the engine's test of CheckBranchName, so the CLI's
// copy of the rules cannot drift from the server's.
func TestCheckBranchNameFollowsTheSharedTable(t *testing.T) {
	raw, err := os.ReadFile("testdata/branch-names.json")
	if err != nil {
		t.Fatal(err)
	}
	var table struct{ Valid, Invalid []string }
	if err := json.Unmarshal(raw, &table); err != nil {
		t.Fatal(err)
	}
	for _, name := range table.Valid {
		if err := checkBranchName(name); err != nil {
			t.Errorf("%q: %v, want it valid", name, err)
		}
	}
	for _, name := range table.Invalid {
		if err := checkBranchName(name); err == nil {
			t.Errorf("%q: want it invalid", name)
		}
	}
}
