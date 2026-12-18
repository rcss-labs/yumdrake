package k8s

import (
	"reflect"
	"strconv"
	"strings"
	"testing"
)

func intPtr(n int) *int { return &n }

func boolPtr(b bool) *bool { return &b }

func requireErrorMentions(t *testing.T, err error, wants ...string) {
	t.Helper()
	if err == nil {
		t.Fatalf("want an error mentioning %q, got nil", wants)
	}
	for _, want := range wants {
		if !strings.Contains(err.Error(), want) {
			t.Errorf("error %q does not mention %q", err, want)
		}
	}
}

func TestParseReportReadsKeyValueLines(t *testing.T) {
	report, err := ParseReport([]byte("changes=3\nrender=abc123\n"))
	if err != nil {
		t.Fatalf("ParseReport: %v", err)
	}
	want := map[string]string{"changes": "3", "render": "abc123"}
	if !reflect.DeepEqual(report, want) {
		t.Errorf("report = %v, want %v", report, want)
	}
}

func TestParseReportAcceptsMissingTrailingNewlineEmptyInputAndEmptyValue(t *testing.T) {
	report, err := ParseReport([]byte("changes=0\nnote="))
	if err != nil {
		t.Fatalf("ParseReport: %v", err)
	}
	if report["changes"] != "0" || report["note"] != "" {
		t.Errorf("report = %v", report)
	}

	empty, err := ParseReport(nil)
	if err != nil || len(empty) != 0 {
		t.Errorf("empty input: report = %v, err = %v; want an empty map and no error", empty, err)
	}
}

func TestParseReportSplitsAtTheFirstEquals(t *testing.T) {
	report, err := ParseReport([]byte("render=a=b\n"))
	if err != nil {
		t.Fatalf("ParseReport: %v", err)
	}
	if report["render"] != "a=b" {
		t.Errorf("render = %q, want %q", report["render"], "a=b")
	}
}

func TestParseReportTrimsCRLF(t *testing.T) {
	report, err := ParseReport([]byte("changes=2\r\nrender=ff\r\n"))
	if err != nil {
		t.Fatalf("ParseReport: %v", err)
	}
	if report["changes"] != "2" || report["render"] != "ff" {
		t.Errorf("report = %v", report)
	}
}

func TestParseReportRefusesBadLinesWithoutEchoingValues(t *testing.T) {
	tests := map[string]struct {
		data  string
		wants []string
		hides string
	}{
		"repeated key": {
			data:  "changes=1\nrender=x\nchanges=2\n",
			wants: []string{"line 3"},
		},
		"bad key": {
			data:  "ok=1\nChanges=secretvalue\n",
			wants: []string{"line 2"},
			hides: "secretvalue",
		},
		"value with a space": {
			data:  "render=secret value\n",
			wants: []string{"line 1"},
			hides: "secret",
		},
		"line without equals": {
			data:  "changes=1\njust-a-word\n",
			wants: []string{"line 2"},
			hides: "just-a-word",
		},
		"empty line in the middle": {
			data:  "changes=1\n\nrender=x\n",
			wants: []string{"line 2"},
		},
	}
	for name, tc := range tests {
		t.Run(name, func(t *testing.T) {
			_, err := ParseReport([]byte(tc.data))
			requireErrorMentions(t, err, tc.wants...)
			if tc.hides != "" && strings.Contains(err.Error(), tc.hides) {
				t.Errorf("error %q echoes the value %q", err, tc.hides)
			}
		})
	}
}

func TestParseReportAllowsSixtyFourLinesAndRefusesSixtyFive(t *testing.T) {
	var b strings.Builder
	for i := 0; i < 64; i++ {
		b.WriteString("key" + strconv.Itoa(i) + "=1\n")
	}
	if _, err := ParseReport([]byte(b.String())); err != nil {
		t.Fatalf("64 lines: %v", err)
	}

	b.WriteString("last=1\n")
	if _, err := ParseReport([]byte(b.String())); err == nil {
		t.Fatal("65 lines: want an error")
	}
}

func TestParseObjectsReadsAFullLine(t *testing.T) {
	data := []byte("Deployment\tweb\tchange\t3\t2\t3\t1\t5\ttrue\tready\n")
	objects, truncated, err := ParseObjects(data)
	if err != nil {
		t.Fatalf("ParseObjects: %v", err)
	}
	if truncated {
		t.Error("truncated = true, want false")
	}
	want := []Object{{
		Kind:     "Deployment",
		Name:     "web",
		Change:   "change",
		Replicas: intPtr(3),
		Previous: intPtr(2),
		Ready:    intPtr(3),
		Min:      intPtr(1),
		Max:      intPtr(5),
		Suspend:  boolPtr(true),
		Status:   "ready",
	}}
	if !reflect.DeepEqual(objects, want) {
		t.Errorf("objects = %+v, want %+v", objects, want)
	}
}

func TestParseObjectsReadsDashesAsNotGiven(t *testing.T) {
	objects, _, err := ParseObjects([]byte("CronJob\tnightly\t-\t-\t-\t-\t-\t-\t-\t-\n"))
	if err != nil {
		t.Fatalf("ParseObjects: %v", err)
	}
	want := []Object{{Kind: "CronJob", Name: "nightly"}}
	if !reflect.DeepEqual(objects, want) {
		t.Errorf("objects = %+v, want %+v", objects, want)
	}
}

func TestParseObjectsRefusesAnInvalidColumn(t *testing.T) {
	valid := []string{"Deployment", "web", "-", "-", "-", "-", "-", "-", "-", "-"}
	tests := map[string]struct {
		column int
		value  string
	}{
		"kind lower case":        {0, "deployment"},
		"kind empty":             {0, ""},
		"name with underscore":   {1, "bad_name"},
		"name 254 characters":    {1, strings.Repeat("a", 254)},
		"change unknown word":    {2, "delete"},
		"replicas negative":      {3, "-1"},
		"replicas a million":     {3, "1000000"},
		"replicas not a number":  {3, "x"},
		"previous with a sign":   {4, "+2"},
		"ready with a leading 0": {5, "02"},
		"min not a number":       {6, "one"},
		"max a million":          {7, "1000000"},
		"suspend yes":            {8, "yes"},
		"status starts digit":    {9, "1bad"},
		"status empty":           {9, ""},
	}
	for name, tc := range tests {
		t.Run(name, func(t *testing.T) {
			columns := append([]string(nil), valid...)
			columns[tc.column] = tc.value
			_, _, err := ParseObjects([]byte(strings.Join(columns, "\t") + "\n"))
			requireErrorMentions(t, err, "line 1")
		})
	}
}

func TestParseObjectsRefusesAWrongColumnCount(t *testing.T) {
	nine := strings.Repeat("-\t", 8) + "-"
	eleven := strings.Repeat("-\t", 10) + "-"
	for name, line := range map[string]string{"nine": nine, "eleven": eleven} {
		t.Run(name, func(t *testing.T) {
			_, _, err := ParseObjects([]byte("Pod\tp\t" + line + "\n"))
			requireErrorMentions(t, err, "line 1")
		})
	}
}

func TestParseObjectsTrimsCRLFAndSkipsEmptyLines(t *testing.T) {
	data := []byte("Pod\tone\t-\t-\t-\t-\t-\t-\t-\t-\r\n\r\nPod\ttwo\t-\t-\t-\t-\t-\t-\t-\t-\r\n")
	objects, _, err := ParseObjects(data)
	if err != nil {
		t.Fatalf("ParseObjects: %v", err)
	}
	if len(objects) != 2 || objects[0].Name != "one" || objects[1].Name != "two" {
		t.Errorf("objects = %+v", objects)
	}
}

func TestParseObjectsNamesTheLineNotTheValue(t *testing.T) {
	data := []byte("Pod\tone\t-\t-\t-\t-\t-\t-\t-\t-\nPod\ttwo\tsecretchange\t-\t-\t-\t-\t-\t-\t-\n")
	_, _, err := ParseObjects(data)
	requireErrorMentions(t, err, "line 2")
	if strings.Contains(err.Error(), "secretchange") {
		t.Errorf("error %q echoes the value", err)
	}
}

func TestParseObjectsKeepsTheFirstMaxObjectsAndReportsTruncation(t *testing.T) {
	var b strings.Builder
	for i := 0; i < MaxObjects+1; i++ {
		b.WriteString("Pod\tpod-" + strconv.Itoa(i) + "\t-\t-\t-\t-\t-\t-\t-\t-\n")
	}
	objects, truncated, err := ParseObjects([]byte(b.String()))
	if err != nil {
		t.Fatalf("ParseObjects: %v", err)
	}
	if !truncated {
		t.Error("truncated = false, want true")
	}
	if len(objects) != MaxObjects {
		t.Fatalf("len(objects) = %d, want %d", len(objects), MaxObjects)
	}
	if objects[0].Name != "pod-0" || objects[MaxObjects-1].Name != "pod-499" {
		t.Errorf("kept %q..%q, want the first MaxObjects", objects[0].Name, objects[MaxObjects-1].Name)
	}
}

func TestParseObjectsExactlyMaxObjectsIsNotTruncated(t *testing.T) {
	var b strings.Builder
	for i := 0; i < MaxObjects; i++ {
		b.WriteString("Pod\tpod-" + strconv.Itoa(i) + "\t-\t-\t-\t-\t-\t-\t-\t-\n")
	}
	objects, truncated, err := ParseObjects([]byte(b.String()))
	if err != nil || truncated || len(objects) != MaxObjects {
		t.Errorf("len = %d, truncated = %v, err = %v", len(objects), truncated, err)
	}
}
