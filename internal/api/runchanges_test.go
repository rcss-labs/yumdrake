package api

import (
	"encoding/json"
	"reflect"
	"strings"
	"testing"

	"github.com/rcss-labs/yumdrake/internal/manifest"
)

func TestDiffDocumentsListsEveryChangedPathAndNothingElse(t *testing.T) {
	from := []byte(`{"id":"deploy","steps":[{"name":"a","use":"ecs-deploy"},{"name":"b"}],"labels":["prod"],"gone":1}`)
	to := []byte(`{"id":"deploy","steps":[{"name":"a","use":"ecs-restart"},{"name":"b"}],"labels":["prod","dev"],"new":true}`)
	got, omitted := diffDocuments(from, to)
	want := []changedField{
		{Path: "gone", From: "1", To: ""},
		{Path: "labels[1]", From: "", To: "dev"},
		{Path: "new", From: "", To: "true"},
		{Path: "steps[0].use", From: "ecs-deploy", To: "ecs-restart"},
	}
	if !reflect.DeepEqual(got, want) || omitted != 0 {
		t.Fatalf("diffDocuments = %+v (omitted %d), want %+v", got, omitted, want)
	}
	if same, _ := diffDocuments(from, from); len(same) != 0 {
		t.Fatalf("equal documents differ: %+v", same)
	}
}

func TestDiffDocumentsBoundsFieldsAndValues(t *testing.T) {
	from, to := map[string]string{}, map[string]string{}
	for i := 0; i < 130; i++ {
		to[strings.Repeat("k", 3)+string(rune('a'+i/26))+string(rune('a'+i%26))] = "v"
	}
	to["long"] = strings.Repeat("x", 500)
	fromJSON, _ := json.Marshal(from)
	toJSON, _ := json.Marshal(to)
	got, omitted := diffDocuments(fromJSON, toJSON)
	if len(got) != runChangesMaxFields || omitted != 131-runChangesMaxFields {
		t.Fatalf("got %d fields, omitted %d; want %d and %d", len(got), omitted, runChangesMaxFields, 131-runChangesMaxFields)
	}
	for _, f := range got {
		if f.Path == "long" && len([]rune(f.To)) > runChangesValueChars+1 {
			t.Errorf("value kept %d characters", len([]rune(f.To)))
		}
	}
}

func manifestJSON(t *testing.T, services ...manifest.Service) []byte {
	t.Helper()
	raw, err := json.Marshal(manifest.Manifest{Services: services})
	if err != nil {
		t.Fatal(err)
	}
	return raw
}

func TestDiffManifestsReportsChangedVersionsDigestsAndConfigFiles(t *testing.T) {
	env := func(sha, branch, commit string) manifest.ConfigItem {
		return manifest.ConfigItem{Kind: "env", Name: "env", SHA256: sha, Branch: branch, Commit: commit}
	}
	base := manifestJSON(t,
		manifest.Service{Name: "api", Version: "1.0", ImageDigest: "sha256:aaa", Config: []manifest.ConfigItem{env("s1", "main", "c1")}},
		manifest.Service{Name: "web", Version: "2.0", ImageDigest: "sha256:www", Config: []manifest.ConfigItem{env("w1", "main", "c1")}},
		manifest.Service{Name: "old", Version: "1"})
	run := manifestJSON(t,
		manifest.Service{Name: "api", Version: "1.1", ImageDigest: "sha256:bbb", Config: []manifest.ConfigItem{env("s2", "hotfix", "c2")}},
		manifest.Service{Name: "web", Version: "2.0", ImageDigest: "sha256:www", Config: []manifest.ConfigItem{env("w1", "main", "c1")}},
		manifest.Service{Name: "fresh", Version: "3"})
	services, config := diffManifests(base, run)
	wantServices := []serviceChange{
		{Service: "api", VersionFrom: "1.0", VersionTo: "1.1", ImageDigestFrom: "sha256:aaa", ImageDigestTo: "sha256:bbb"},
		{Service: "fresh", VersionTo: "3"},
		{Service: "old", VersionFrom: "1"},
	}
	if !reflect.DeepEqual(services, wantServices) {
		t.Errorf("services = %+v, want %+v", services, wantServices)
	}
	wantConfig := []configChange{{Service: "api", Kind: "env", Name: "env", SHAFrom: "s1", SHATo: "s2", BranchFrom: "main", BranchTo: "hotfix", CommitFrom: "c1", CommitTo: "c2"}}
	if !reflect.DeepEqual(config, wantConfig) {
		t.Errorf("config = %+v, want %+v", config, wantConfig)
	}
}

func TestDiffManifestsToleratesAMissingManifest(t *testing.T) {
	services, config := diffManifests(nil, manifestJSON(t, manifest.Service{Name: "api", Version: "1"}))
	if len(services) != 1 || len(config) != 0 {
		t.Fatalf("services %+v, config %+v", services, config)
	}
}

func TestDiffInputsFollowsTheJobsOwnInputsAndSkipsEqualAnswers(t *testing.T) {
	job := []byte(`{"inputs":[{"name":"region","title":"Region","type":"string"},{"name":"dry","title":"Dry","type":"boolean"},{"name":"note","title":"Note","type":"string"}]}`)
	base := []byte(`{"region":"eu","dry":"true"}`)
	run := []byte(`{"region":"us","dry":"true","note":"x"}`)
	got := diffInputs(job, base, job, run)
	want := []inputChange{{Name: "note", From: "", To: "x"}, {Name: "region", From: "eu", To: "us"}}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("diffInputs = %+v, want %+v", got, want)
	}
}
