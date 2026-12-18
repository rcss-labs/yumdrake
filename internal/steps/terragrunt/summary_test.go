package terragrunt

import (
	"fmt"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"

	"github.com/rcss-labs/yumdrake/internal/spec"
)

func readPlan(t *testing.T, name string) []byte {
	t.Helper()
	data, err := os.ReadFile(filepath.Join("testdata", "plans", name))
	if err != nil {
		t.Fatalf("read testdata plan %s: %v", name, err)
	}
	return data
}

func TestParsePlanCounts(t *testing.T) {
	unit, err := ParsePlan("network", readPlan(t, "counts.json"))
	if err != nil {
		t.Fatalf("ParsePlan: %v", err)
	}
	if unit.Unit != "network" || unit.Add != 2 || unit.Change != 1 || unit.Destroy != 1 {
		t.Fatalf("counts = %+v, want add 2, change 1, destroy 1", unit)
	}
	want := []Change{
		{Address: "aws_iam_role.deploy", Actions: []string{"update"}},
		{Address: "aws_s3_bucket.archive", Actions: []string{"create"}},
		{Address: "aws_s3_bucket.logs", Actions: []string{"create"}},
		{Address: "aws_sqs_queue.old", Actions: []string{"delete"}},
	}
	if !reflect.DeepEqual(unit.Changes, want) {
		t.Fatalf("Changes = %+v, want %+v", unit.Changes, want)
	}
	if unit.Truncated {
		t.Fatal("Truncated = true for a short plan")
	}
}

func TestParsePlanReplace(t *testing.T) {
	unit, err := ParsePlan("app", readPlan(t, "replace.json"))
	if err != nil {
		t.Fatalf("ParsePlan: %v", err)
	}
	if unit.Add != 2 || unit.Change != 0 || unit.Destroy != 2 {
		t.Fatalf("counts = add %d, change %d, destroy %d; want 2, 0, 2", unit.Add, unit.Change, unit.Destroy)
	}
	want := []Change{
		{Address: "aws_instance.app", Actions: []string{"delete", "create"}},
		{Address: "aws_instance.db", Actions: []string{"create", "delete"}},
	}
	if !reflect.DeepEqual(unit.Changes, want) {
		t.Fatalf("Changes = %+v, want %+v", unit.Changes, want)
	}
}

func TestParsePlanIgnoresNoopAndRead(t *testing.T) {
	unit, err := ParsePlan("app", readPlan(t, "noop_read.json"))
	if err != nil {
		t.Fatalf("ParsePlan: %v", err)
	}
	if unit.Add != 0 || unit.Change != 0 || unit.Destroy != 0 {
		t.Fatalf("counts = %+v, want all zero", unit)
	}
	if len(unit.Changes) != 0 {
		t.Fatalf("Changes = %+v, want none", unit.Changes)
	}
}

func TestParsePlanListsOtherActions(t *testing.T) {
	unit, err := ParsePlan("app", readPlan(t, "forget.json"))
	if err != nil {
		t.Fatalf("ParsePlan: %v", err)
	}
	if unit.Add != 1 || unit.Change != 0 || unit.Destroy != 0 {
		t.Fatalf("counts = add %d, change %d, destroy %d; want 1, 0, 0", unit.Add, unit.Change, unit.Destroy)
	}
	want := []Change{
		{Address: "aws_s3_bucket.kept", Actions: []string{"forget"}},
		{Address: "aws_s3_bucket.new", Actions: []string{"create"}},
	}
	if !reflect.DeepEqual(unit.Changes, want) {
		t.Fatalf("Changes = %+v, want %+v", unit.Changes, want)
	}
}

func TestParsePlanTruncates(t *testing.T) {
	unit, err := ParsePlan("buckets", readPlan(t, "truncate.json"))
	if err != nil {
		t.Fatalf("ParsePlan: %v", err)
	}
	if unit.Add != 205 || unit.Change != 0 || unit.Destroy != 0 {
		t.Fatalf("counts = add %d, change %d, destroy %d; want 205, 0, 0", unit.Add, unit.Change, unit.Destroy)
	}
	if !unit.Truncated {
		t.Fatal("Truncated = false for 205 changes")
	}
	if len(unit.Changes) != MaxChangesPerUnit {
		t.Fatalf("listed %d changes, want %d", len(unit.Changes), MaxChangesPerUnit)
	}
	if first := unit.Changes[0].Address; first != "aws_s3_bucket.b001" {
		t.Fatalf("first listed = %q, want aws_s3_bucket.b001", first)
	}
	if last := unit.Changes[len(unit.Changes)-1].Address; last != "aws_s3_bucket.b200" {
		t.Fatalf("last listed = %q, want aws_s3_bucket.b200", last)
	}
}

func TestParsePlanBadJSON(t *testing.T) {
	cases := map[string]string{
		"not json":                `not json at all`,
		"truncated document":      `{"resource_changes": [`,
		"resource_changes string": `{"resource_changes": "changes"}`,
		"resource_changes null":   `{"resource_changes": null}`,
		"resource_changes object": `{"resource_changes": {"address": "x"}}`,
		"top level array":         `[]`,
	}
	for name, input := range cases {
		t.Run(name, func(t *testing.T) {
			_, err := ParsePlan("network", []byte(input))
			if err == nil {
				t.Fatal("ParsePlan returned no error")
			}
			if !strings.Contains(err.Error(), "the plan of unit network is not valid JSON") {
				t.Fatalf("error = %q, want the plan of unit network is not valid JSON", err)
			}
		})
	}
}

func TestParsePlanEmpty(t *testing.T) {
	unit, err := ParsePlan("network", readPlan(t, "empty.json"))
	if err != nil {
		t.Fatalf("ParsePlan: %v", err)
	}
	if unit.Add != 0 || unit.Change != 0 || unit.Destroy != 0 || len(unit.Changes) != 0 || unit.Truncated {
		t.Fatalf("empty plan = %+v, want zero counts and no changes", unit)
	}
}

func TestSummarize(t *testing.T) {
	units := []Unit{
		{Unit: "prod/vpc", Add: 1, Change: 2, Destroy: 0, Changes: []Change{{Address: "aws_vpc.main", Actions: []string{"update"}}}},
		{Unit: ".", Add: 2, Change: 0, Destroy: 1},
		{Unit: "app", Add: 0, Change: 3, Destroy: 0, Truncated: true},
	}
	got := Summarize(units)
	var order []string
	for _, u := range got.Units {
		order = append(order, u.Unit)
	}
	if want := []string{".", "app", "prod/vpc"}; !reflect.DeepEqual(order, want) {
		t.Fatalf("unit order = %v, want %v", order, want)
	}
	if got.Add != 3 || got.Change != 5 || got.Destroy != 1 {
		t.Fatalf("totals = add %d, change %d, destroy %d; want 3, 5, 1", got.Add, got.Change, got.Destroy)
	}
	if got.NoChanges() || !got.Destroys() {
		t.Fatalf("NoChanges %v, Destroys %v; want false, true", got.NoChanges(), got.Destroys())
	}
	if !reflect.DeepEqual(got.Units[2].Changes, units[0].Changes) {
		t.Fatalf("changes of prod/vpc were not kept")
	}
	if none := Summarize(nil); none.Units == nil || len(none.Units) != 0 {
		t.Fatalf("Summarize(nil).Units = %#v, want an empty non-nil slice", none.Units)
	}
}

func TestSensitiveOutputs(t *testing.T) {
	got, err := SensitiveOutputs(readPlan(t, "outputs_sensitive.json"), []string{"region", "db_password", "missing", "api_key", "bucket_name"})
	if err != nil {
		t.Fatalf("SensitiveOutputs: %v", err)
	}
	if want := []string{"api_key", "db_password"}; !reflect.DeepEqual(got, want) {
		t.Fatalf("SensitiveOutputs = %v, want %v", got, want)
	}
	none, err := SensitiveOutputs(readPlan(t, "outputs_sensitive.json"), []string{"region", "bucket_name"})
	if err != nil {
		t.Fatalf("SensitiveOutputs: %v", err)
	}
	if len(none) != 0 {
		t.Fatalf("SensitiveOutputs of non-sensitive names = %v, want none", none)
	}
}

func TestParseOutputsString(t *testing.T) {
	out := []byte(`{
		"bucket_name": {"sensitive": false, "type": "string", "value": "yd-logs"},
		"note": {"sensitive": false, "type": "string", "value": "say \"hi\""}
	}`)
	got, err := ParseOutputs(out, []string{"bucket_name", "note"})
	if err != nil {
		t.Fatalf("ParseOutputs: %v", err)
	}
	want := map[string]string{"bucket_name": "yd-logs", "note": `say "hi"`}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("ParseOutputs = %v, want %v", got, want)
	}
}

func TestParseOutputsNonString(t *testing.T) {
	out := []byte(`{
		"count": {"sensitive": false, "type": "number", "value": 42},
		"enabled": {"sensitive": false, "type": "bool", "value": true},
		"zones": {"sensitive": false, "type": ["list", "string"], "value": [ "a", "b" ]},
		"tags": {"sensitive": false, "type": ["map", "string"], "value": { "env" : "prod", "team": [ 1, 2 ] }},
		"nothing": {"sensitive": false, "type": "string", "value": null}
	}`)
	got, err := ParseOutputs(out, []string{"count", "enabled", "zones", "tags", "nothing"})
	if err != nil {
		t.Fatalf("ParseOutputs: %v", err)
	}
	want := map[string]string{
		"count":   "42",
		"enabled": "true",
		"zones":   `["a","b"]`,
		"tags":    `{"env":"prod","team":[1,2]}`,
		"nothing": "null",
	}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("ParseOutputs = %v, want %v", got, want)
	}
}

func TestParseOutputsMissing(t *testing.T) {
	out := []byte(`{"bucket_name": {"sensitive": false, "type": "string", "value": "yd-logs"}}`)
	_, err := ParseOutputs(out, []string{"nope"})
	if err == nil {
		t.Fatal("ParseOutputs returned no error for a missing output")
	}
	if want := `output "nope" is not among the unit's outputs`; err.Error() != want {
		t.Fatalf("error = %q, want %q", err, want)
	}
}

func TestParseOutputsSensitive(t *testing.T) {
	out := []byte(`{"db_password": {"sensitive": true, "type": "string", "value": "hunter2"}}`)
	_, err := ParseOutputs(out, []string{"db_password"})
	if err == nil {
		t.Fatal("ParseOutputs returned no error for a sensitive output")
	}
	if want := `output "db_password" is sensitive; Yumdrake never gives a sensitive output`; err.Error() != want {
		t.Fatalf("error = %q, want %q", err, want)
	}
}

func TestParseOutputsTooLong(t *testing.T) {
	limit := spec.MaxOutputValueLength
	// Multi-byte runes: the limit counts characters, not bytes.
	atLimit := strings.Repeat("é", limit)
	overLimit := strings.Repeat("é", limit+1)
	out := []byte(fmt.Sprintf(`{"fits": {"sensitive": false, "type": "string", "value": %q}, "long": {"sensitive": false, "type": "string", "value": %q}}`, atLimit, overLimit))

	if _, err := ParseOutputs(out, []string{"fits"}); err != nil {
		t.Fatalf("ParseOutputs of a %d-character value: %v", limit, err)
	}
	_, err := ParseOutputs(out, []string{"long"})
	if err == nil {
		t.Fatal("ParseOutputs returned no error for a value over the limit")
	}
	if want := fmt.Sprintf(`output "long" is longer than %d characters`, limit); err.Error() != want {
		t.Fatalf("error = %q, want %q", err, want)
	}
}

func TestErrorsNeverQuoteValues(t *testing.T) {
	const secret = "SECRET-TOKEN-123"
	cases := map[string]error{}

	_, err := ParsePlan("network", []byte(`{"resource_changes": [`+secret))
	cases["ParsePlan invalid JSON"] = err

	_, err = ParsePlan("network", []byte(`{"resource_changes": "`+secret+`"}`))
	cases["ParsePlan resource_changes not an array"] = err

	_, err = SensitiveOutputs([]byte(`{"planned_values": `+secret), []string{"x"})
	cases["SensitiveOutputs invalid JSON"] = err

	_, err = ParseOutputs([]byte(`{"x": `+secret), []string{"x"})
	cases["ParseOutputs invalid JSON"] = err

	sensitive := []byte(`{"token": {"sensitive": true, "type": "string", "value": "` + secret + `"}}`)
	_, err = ParseOutputs(sensitive, []string{"token"})
	cases["ParseOutputs sensitive"] = err

	long := []byte(`{"token": {"sensitive": false, "type": "string", "value": "` + secret + strings.Repeat("x", spec.MaxOutputValueLength) + `"}}`)
	_, err = ParseOutputs(long, []string{"token"})
	cases["ParseOutputs too long"] = err

	for name, err := range cases {
		if err == nil {
			t.Fatalf("%s: no error to check", name)
		}
		if strings.Contains(err.Error(), secret) {
			t.Fatalf("%s: error %q quotes the input value", name, err)
		}
	}
}
