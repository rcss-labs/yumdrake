package helm

import (
	"fmt"
	"strings"
	"testing"
)

func TestParseChanges(t *testing.T) {
	tests := []struct {
		name string
		raw  string
		want Summary
	}{
		{"empty file", "", Summary{}},
		{"blank file", " \n", Summary{}},
		{"null", "null", Summary{}},
		{"empty list", "[]", Summary{}},
		{
			"each change",
			`[
			  {"api":"v1","kind":"Service","namespace":"web","name":"b","change":"ADD"},
			  {"api":"apps/v1","kind":"Deployment","namespace":"web","name":"a","change":"MODIFY"},
			  {"api":"v1","kind":"ConfigMap","namespace":"web","name":"c","change":"REMOVE"},
			  {"api":"v1","kind":"Secret","namespace":"web","name":"d","change":"OWNERSHIP"}
			]`,
			Summary{Add: 1, Change: 2, Remove: 1, Resources: []Resource{
				{Change: "remove", API: "v1", Kind: "ConfigMap", Namespace: "web", Name: "c"},
				{Change: "change", API: "apps/v1", Kind: "Deployment", Namespace: "web", Name: "a"},
				{Change: "change", API: "v1", Kind: "Secret", Namespace: "web", Name: "d"},
				{Change: "add", API: "v1", Kind: "Service", Namespace: "web", Name: "b"},
			}},
		},
		{
			"unknown fields are ignored and sorting goes kind, namespace, name",
			`[{"kind":"Pod","namespace":"b","name":"x","change":"ADD","diff":"password: hunter2"},
			  {"kind":"Pod","namespace":"a","name":"z","change":"ADD"},
			  {"kind":"Pod","namespace":"a","name":"y","change":"ADD"}]`,
			Summary{Add: 3, Resources: []Resource{
				{Change: "add", Kind: "Pod", Namespace: "a", Name: "y"},
				{Change: "add", Kind: "Pod", Namespace: "a", Name: "z"},
				{Change: "add", Kind: "Pod", Namespace: "b", Name: "x"},
			}},
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got, err := ParseChanges([]byte(tt.raw))
			if err != nil {
				t.Fatal(err)
			}
			if fmt.Sprintf("%+v", got) != fmt.Sprintf("%+v", tt.want) {
				t.Fatalf("got  %+v\nwant %+v", got, tt.want)
			}
		})
	}
}

func TestParseChangesTruncates(t *testing.T) {
	var b strings.Builder
	b.WriteString("[")
	total := MaxResources + 25
	for i := 0; i < total; i++ {
		if i > 0 {
			b.WriteString(",")
		}
		fmt.Fprintf(&b, `{"kind":"ConfigMap","namespace":"n","name":"cm-%05d","change":"ADD"}`, i)
	}
	b.WriteString("]")
	got, err := ParseChanges([]byte(b.String()))
	if err != nil {
		t.Fatal(err)
	}
	if got.Add != total || len(got.Resources) != MaxResources || !got.Truncated {
		t.Fatalf("add=%d listed=%d truncated=%v", got.Add, len(got.Resources), got.Truncated)
	}
	if got.Resources[0].Name != "cm-00000" {
		t.Fatalf("the first listed resource is %q, the list is not sorted before the cut", got.Resources[0].Name)
	}
}

func TestParseChangesErrorsNeverQuoteTheFile(t *testing.T) {
	const secret = "hunter2-secret"
	tests := map[string]string{
		"syntax":         `[{"kind":"Secret","name":"` + secret + `" "change":"ADD"}]`,
		"not a list":     `{"kind":"` + secret + `"}`,
		"wrong type":     `[{"kind":"` + secret + `","name":5,"change":"ADD"}]`,
		"unknown change": `[{"kind":"Secret","name":"x","change":"` + secret + `"}]`,
		"no change":      `[{"kind":"Secret","name":"` + secret + `"}]`,
		"trailing":       `[] ` + secret,
		"not json":       secret,
	}
	for name, raw := range tests {
		t.Run(name, func(t *testing.T) {
			_, err := ParseChanges([]byte(raw))
			if err == nil {
				t.Fatal("want an error")
			}
			if strings.Contains(err.Error(), secret) {
				t.Fatalf("the error quotes the file: %v", err)
			}
		})
	}
}

func TestParseChangesBounded(t *testing.T) {
	if _, err := ParseChanges([]byte("[" + strings.Repeat(" ", 16<<20) + "]")); err == nil {
		t.Fatal("a report over 16 MiB must be refused")
	}
}

func TestParseMeta(t *testing.T) {
	digest := "sha256:" + strings.Repeat("ab", 32)
	render := strings.Repeat("0f", 32)
	got, err := ParseMeta([]byte("revision=7\nchart_digest=" + digest + "\nrender=" + render + "\ntarget=5\nfuture=whatever\n\n"))
	if err != nil {
		t.Fatal(err)
	}
	if got != (Meta{Revision: 7, ChartDigest: digest, Render: render, Target: 5}) {
		t.Fatalf("got %+v", got)
	}
	if got, err = ParseMeta([]byte("revision=0\n")); err != nil || got != (Meta{}) {
		t.Fatalf("not installed: %+v, %v", got, err)
	}
	for name, raw := range map[string]string{
		"bad revision":   "revision=x7\n",
		"negative":       "revision=-1\n",
		"huge":           "revision=99999999999999999999\n",
		"bad target":     "target=1.5\n",
		"no equals":      "revision\n",
		"bad digest":     "chart_digest=sha256:zz\n",
		"bad render":     "render=nothex\n",
		"empty revision": "revision=\n",
	} {
		t.Run(name, func(t *testing.T) {
			if _, err := ParseMeta([]byte(raw)); err == nil {
				t.Fatal("want an error")
			}
		})
	}
}

func TestParseResult(t *testing.T) {
	got, err := ParseResult([]byte("revision=12\n"))
	if err != nil || got != 12 {
		t.Fatalf("got %d, %v", got, err)
	}
	if got, err = ParseResult([]byte("revision=0\n")); err != nil || got != 0 {
		t.Fatalf("got %d, %v", got, err)
	}
	for _, raw := range []string{"", "other=1\n", "revision=x\n", "revision=-3\n"} {
		if _, err := ParseResult([]byte(raw)); err == nil {
			t.Fatalf("%q: want an error", raw)
		}
	}
}
