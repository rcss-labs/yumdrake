package tools

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
)

type fakeDocs struct {
	hits     []DocHit
	sections map[string]DocSection
	searches []fakeSearchCall
}

type fakeSearchCall struct {
	query string
	limit int
}

func (f *fakeDocs) Search(query string, limit int) []DocHit {
	f.searches = append(f.searches, fakeSearchCall{query, limit})
	if limit < len(f.hits) {
		return f.hits[:limit]
	}
	return f.hits
}

func (f *fakeDocs) Read(guide, heading string) (DocSection, bool) {
	section, ok := f.sections[guide+"#"+heading]
	return section, ok
}

func newFakeDocs() *fakeDocs {
	passValue := DocSection{
		Guide:     "pass-values",
		Heading:   "Pass a value",
		HeadingID: "pass-a-value",
		Text:      "Set a value under inputs in the job file, then read it in a step with the inputs prefix.",
		Link:      "/how-to/pass-values#pass-a-value",
	}
	return &fakeDocs{
		hits: []DocHit{
			{Guide: "pass-values", Heading: "Pass a value", HeadingID: "pass-a-value", Snippet: "Use inputs to pass a value into a step.", Link: "/how-to/pass-values#pass-a-value", Score: 9},
			{Guide: "yaml-reference", Heading: "Steps", HeadingID: "steps", Snippet: "A step runs one action in order.", Link: "/reference#steps", Score: 4},
		},
		sections: map[string]DocSection{"pass-values#pass-a-value": passValue},
	}
}

func docTool(t *testing.T, docs DocSearcher, name string) Tool {
	t.Helper()
	for _, tool := range docTools(Deps{Docs: docs}) {
		if tool.Def().Name == name {
			return tool
		}
	}
	t.Fatalf("docTools has no tool named %q", name)
	return nil
}

// resultJSON projects a result onto the golden shape: label, handles and fields of each row, and the notes.
func resultJSON(t *testing.T, result Result) any {
	t.Helper()
	rows := make([]any, 0, len(result.Rows))
	for _, row := range result.Rows {
		rows = append(rows, map[string]any{"label": row.Label, "handles": row.Handles, "fields": row.Fields})
	}
	notes := result.Notes
	if notes == nil {
		notes = []string{}
	}
	raw, err := json.Marshal(map[string]any{"rows": rows, "notes": notes})
	if err != nil {
		t.Fatal(err)
	}
	var generic any
	if err := json.Unmarshal(raw, &generic); err != nil {
		t.Fatal(err)
	}
	return generic
}

func assertGolden(t *testing.T, result Result, goldenPath string) {
	t.Helper()
	golden := readGolden(t, goldenPath)
	if got := resultJSON(t, result); !reflect.DeepEqual(got, golden) {
		gotRaw, _ := json.MarshalIndent(got, "", "  ")
		t.Errorf("result differs from %s:\n%s", goldenPath, gotRaw)
	}
}

func readGolden(t *testing.T, path string) any {
	t.Helper()
	raw, err := os.ReadFile(filepath.Clean(path))
	if err != nil {
		t.Fatal(err)
	}
	var golden any
	if err := json.Unmarshal(raw, &golden); err != nil {
		t.Fatalf("%s is not JSON: %v", path, err)
	}
	return golden
}

func TestSearchDocsShape(t *testing.T) {
	docs := newFakeDocs()
	tool := docTool(t, docs, "search_docs")

	result, status, err := tool.Run(context.Background(), json.RawMessage(`{"query":"pass value","limit":2}`))
	if err != nil || status != StatusOK {
		t.Fatalf("Run = status %q, err %v; want ok", status, err)
	}
	if want := []fakeSearchCall{{"pass value", 2}}; !reflect.DeepEqual(docs.searches, want) {
		t.Errorf("Search calls = %v, want %v", docs.searches, want)
	}
	assertGolden(t, result, "testdata/search_docs.golden.json")
}

func TestSearchDocsDefaultLimit(t *testing.T) {
	docs := newFakeDocs()
	tool := docTool(t, docs, "search_docs")

	if _, _, err := tool.Run(context.Background(), json.RawMessage(`{"query":"steps"}`)); err != nil {
		t.Fatal(err)
	}
	if want := []fakeSearchCall{{"steps", 8}}; !reflect.DeepEqual(docs.searches, want) {
		t.Errorf("Search calls = %v, want %v", docs.searches, want)
	}
}

func TestSearchDocsBadArguments(t *testing.T) {
	cases := map[string]string{
		"missing query":     `{"limit":3}`,
		"empty query":       `{"query":""}`,
		"limit above 8":     `{"query":"steps","limit":9}`,
		"limit below 1":     `{"query":"steps","limit":0}`,
		"wrong type":        `{"query":5}`,
		"unknown field":     `{"query":"steps","guide":"x"}`,
		"not a JSON object": `"steps"`,
	}
	for name, args := range cases {
		t.Run(name, func(t *testing.T) {
			docs := newFakeDocs()
			tool := docTool(t, docs, "search_docs")
			result, status, err := tool.Run(context.Background(), json.RawMessage(args))
			if err != nil {
				t.Fatalf("Run returned a Go error: %v", err)
			}
			if status != StatusError {
				t.Errorf("status = %q, want %q", status, StatusError)
			}
			if len(result.Notes) == 0 {
				t.Errorf("no note says what is wrong")
			}
			if len(docs.searches) != 0 {
				t.Errorf("a bad argument still searched: %v", docs.searches)
			}
		})
	}
}

func TestReadDocShape(t *testing.T) {
	tool := docTool(t, newFakeDocs(), "read_doc")

	result, status, err := tool.Run(context.Background(), json.RawMessage(`{"guide":"pass-values","heading":"pass-a-value"}`))
	if err != nil || status != StatusOK {
		t.Fatalf("Run = status %q, err %v; want ok", status, err)
	}
	assertGolden(t, result, "testdata/read_doc.golden.json")
}

func TestReadDocUnknownSection(t *testing.T) {
	tool := docTool(t, newFakeDocs(), "read_doc")

	result, status, err := tool.Run(context.Background(), json.RawMessage(`{"guide":"pass-values","heading":"no-such-heading"}`))
	if err != nil {
		t.Fatalf("Run returned a Go error: %v", err)
	}
	if status != StatusError {
		t.Errorf("status = %q, want %q", status, StatusError)
	}
	if len(result.Notes) != 1 || !strings.Contains(result.Notes[0], "no such section") {
		t.Errorf("notes = %v, want one note with %q", result.Notes, "no such section")
	}
}

func TestReadDocBadArguments(t *testing.T) {
	cases := map[string]string{
		"missing guide":     `{"heading":"pass-a-value"}`,
		"missing heading":   `{"guide":"pass-values"}`,
		"wrong type":        `{"guide":"pass-values","heading":3}`,
		"unknown field":     `{"guide":"pass-values","heading":"pass-a-value","limit":2}`,
		"not a JSON object": `[]`,
	}
	for name, args := range cases {
		t.Run(name, func(t *testing.T) {
			tool := docTool(t, newFakeDocs(), "read_doc")
			result, status, err := tool.Run(context.Background(), json.RawMessage(args))
			if err != nil {
				t.Fatalf("Run returned a Go error: %v", err)
			}
			if status != StatusError {
				t.Errorf("status = %q, want %q", status, StatusError)
			}
			if len(result.Notes) == 0 {
				t.Errorf("no note says what is wrong")
			}
		})
	}
}

func TestDocDefsAreValidSchemas(t *testing.T) {
	for _, tool := range docTools(Deps{Docs: newFakeDocs()}) {
		def := tool.Def()
		var schema map[string]any
		if err := json.Unmarshal(def.Schema, &schema); err != nil {
			t.Errorf("%s: schema is not JSON: %v", def.Name, err)
			continue
		}
		if schema["additionalProperties"] != false {
			t.Errorf("%s: schema does not set additionalProperties to false", def.Name)
		}
		if _, ok := schema["required"]; !ok {
			t.Errorf("%s: schema has no required list", def.Name)
		}
	}
}
