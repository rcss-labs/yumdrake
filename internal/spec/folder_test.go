package spec

import (
	"strings"
	"testing"
)

func TestJobFolderIsRequiredAndRejectsBadPaths(t *testing.T) {
	tests := []struct {
		name, fixture, fragment string
	}{
		{"missing", "job-folder-missing", "folder is required, for example folder: Backend"},
		{"empty segment", "job-folder-empty-segment", "must not have an empty part"},
		{"nine levels", "job-folder-too-deep", "at most 8"},
		{"a segment of 65 characters", "job-folder-segment-too-long", "at most 64 characters"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			problems := parseJobProblems(tt.fixture+".yaml", readFixture(t, "invalid/"+tt.fixture+".yaml"))
			if len(problems) != 1 || !strings.Contains(problems[0].Message, tt.fragment) {
				t.Fatalf("problems = %v, want exactly one mentioning %q", problems, tt.fragment)
			}
		})
	}
}

func TestJobFolderAcceptsNestedPathsAndTrimsSegments(t *testing.T) {
	job, problems := ParseJob("job.yaml", readFixture(t, "valid/job-folder-nested.yaml"))
	if len(problems) != 0 || job.Folder != "Backend/Payments" {
		t.Fatalf("folder = %q, problems = %v, want Backend/Payments", job.Folder, problems)
	}
	base := string(readFixture(t, "valid/job-folder-nested.yaml"))
	for given, want := range map[string]string{
		`" Backend / Payments "`: "Backend/Payments",
		"a/b/c/d/e/f/g/h":        "a/b/c/d/e/f/g/h",
		`"Platform team"`:        "Platform team",
	} {
		job, problems := ParseJob("job.yaml", []byte(strings.Replace(base, "folder: Backend/Payments", "folder: "+given, 1)))
		if len(problems) != 0 || job.Folder != want {
			t.Errorf("folder %s = %q (problems %v), want %q", given, job.Folder, problems, want)
		}
	}
	for _, given := range []string{`""`, `"   "`, `"/Backend"`, `"Backend/"`, `"a\tb"`, "[Backend]"} {
		problems := parseJobProblems("job.yaml", []byte(strings.Replace(base, "folder: Backend/Payments", "folder: "+given, 1)))
		if len(problems) == 0 {
			t.Errorf("folder %s was accepted", given)
		}
	}
}
