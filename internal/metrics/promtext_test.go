package metrics

import (
	"bytes"
	"math"
	"os"
	"strings"
	"testing"
)

// goldenFamilies is the input of testdata/exposition.golden.
func goldenFamilies() []Family {
	return []Family{
		{Name: "yumdrake_runners_active", Help: "Runners seen recently.", Kind: PromGauge,
			Series: []Series{{Value: 3}}},
		{Name: "yumdrake_legs", Help: "Legs waiting, by state.", Kind: PromGauge,
			Series: []Series{
				{Labels: []Label{{"state", "queued"}}, Value: 3},
				{Labels: []Label{{"state", "running"}}, Value: 1.5},
			}},
		{Name: "yumdrake_events_total", Help: "Events by kind.\nPath \\ root", Kind: PromCounter,
			Series: []Series{{Labels: []Label{{"kind", "say \"hi\"\\\n"}}, Value: 2}}},
		{Name: "yumdrake_run_duration_seconds", Help: "Run time.", Kind: PromHistogram,
			Histograms: []Histogram{
				{Labels: []Label{{"kind", "deploy"}}, Bounds: []float64{10, 30}, Counts: []uint64{1, 0, 2}, Sum: 61.5},
				{Labels: []Label{{"kind", "teardown"}}, Bounds: []float64{10, 30}, Counts: []uint64{0, 3, 0}, Sum: 25},
			}},
	}
}

func TestWriteTextGolden(t *testing.T) {
	want, err := os.ReadFile("testdata/exposition.golden")
	if err != nil {
		t.Fatalf("read golden: %v", err)
	}
	var out bytes.Buffer
	if err := WriteText(&out, goldenFamilies()); err != nil {
		t.Fatalf("WriteText: %v", err)
	}
	if out.String() != string(want) {
		t.Fatalf("exposition differs from testdata/exposition.golden\n--- got ---\n%s--- want ---\n%s", out.String(), want)
	}
}

func TestWriteTextFormatsValues(t *testing.T) {
	families := []Family{{
		Name: "yumdrake_values", Help: "Values.", Kind: PromGauge,
		Series: []Series{
			{Labels: []Label{{"v", "0"}}, Value: 0},
			{Labels: []Label{{"v", "1"}}, Value: 1},
			{Labels: []Label{{"v", "1.5"}}, Value: 1.5},
			{Labels: []Label{{"v", "1e21"}}, Value: 1e21},
			{Labels: []Label{{"v", "inf"}}, Value: math.Inf(1)},
			{Labels: []Label{{"v", "nan"}}, Value: math.NaN()},
		},
	}}
	want := `# HELP yumdrake_values Values.
# TYPE yumdrake_values gauge
yumdrake_values{v="0"} 0
yumdrake_values{v="1"} 1
yumdrake_values{v="1.5"} 1.5
yumdrake_values{v="1e21"} 1e+21
yumdrake_values{v="inf"} +Inf
yumdrake_values{v="nan"} NaN
`
	var out bytes.Buffer
	if err := WriteText(&out, families); err != nil {
		t.Fatalf("WriteText: %v", err)
	}
	if out.String() != want {
		t.Fatalf("got:\n%s\nwant:\n%s", out.String(), want)
	}
}

func TestWriteTextSkipsEmptyFamilyAndEmptyLabel(t *testing.T) {
	families := []Family{
		{Name: "yumdrake_empty", Help: "Empty.", Kind: PromGauge},
		{Name: "yumdrake_none", Help: "No histograms.", Kind: PromHistogram},
		{Name: "yumdrake_blank", Help: "Blank label.", Kind: PromGauge,
			Series: []Series{
				{Labels: []Label{{"state", ""}}, Value: 2},
				{Labels: []Label{{"state", ""}, {"kind", "x"}}, Value: 3},
			}},
	}
	want := `# HELP yumdrake_blank Blank label.
# TYPE yumdrake_blank gauge
yumdrake_blank 2
yumdrake_blank{kind="x"} 3
`
	var out bytes.Buffer
	if err := WriteText(&out, families); err != nil {
		t.Fatalf("WriteText: %v", err)
	}
	if out.String() != want {
		t.Fatalf("got:\n%s\nwant:\n%s", out.String(), want)
	}
}

func TestWriteTextCumulatesBuckets(t *testing.T) {
	families := []Family{{
		Name: "yumdrake_cumulative_seconds", Help: "Cumulative.", Kind: PromHistogram,
		Histograms: []Histogram{{Bounds: []float64{1, 2, 3}, Counts: []uint64{1, 0, 2, 1}, Sum: 9}},
	}}
	want := `# HELP yumdrake_cumulative_seconds Cumulative.
# TYPE yumdrake_cumulative_seconds histogram
yumdrake_cumulative_seconds_bucket{le="1"} 1
yumdrake_cumulative_seconds_bucket{le="2"} 1
yumdrake_cumulative_seconds_bucket{le="3"} 3
yumdrake_cumulative_seconds_bucket{le="+Inf"} 4
yumdrake_cumulative_seconds_sum 9
yumdrake_cumulative_seconds_count 4
`
	var out bytes.Buffer
	if err := WriteText(&out, families); err != nil {
		t.Fatalf("WriteText: %v", err)
	}
	if out.String() != want {
		t.Fatalf("got:\n%s\nwant:\n%s", out.String(), want)
	}
}

func TestWriteTextRefusesBadInput(t *testing.T) {
	ok := Family{Name: "yumdrake_ok", Help: "Fine.", Kind: PromGauge, Series: []Series{{Value: 1}}}
	hist := func(h Histogram) Family {
		return Family{Name: "yumdrake_bad_seconds", Help: "Bad.", Kind: PromHistogram, Histograms: []Histogram{h}}
	}
	goodHist := Histogram{Bounds: []float64{1, 2}, Counts: []uint64{0, 0, 0}}

	cases := []struct {
		name     string
		families []Family
		mention  string
	}{
		{"metric name starts with a digit", []Family{{Name: "9bad", Help: "x", Kind: PromGauge, Series: []Series{{Value: 1}}}}, "9bad"},
		{"metric name has a hyphen", []Family{{Name: "yumdrake-x", Help: "x", Kind: PromGauge, Series: []Series{{Value: 1}}}}, "yumdrake-x"},
		{"label name has a hyphen", []Family{{Name: "yumdrake_x", Help: "x", Kind: PromGauge,
			Series: []Series{{Labels: []Label{{"bad-name", "v"}}, Value: 1}}}}, "bad-name"},
		{"label name starts with two underscores", []Family{{Name: "yumdrake_x", Help: "x", Kind: PromGauge,
			Series: []Series{{Labels: []Label{{"__name", "v"}}, Value: 1}}}}, "__name"},
		{"histogram label le", []Family{hist(Histogram{Labels: []Label{{"le", "x"}}, Bounds: []float64{1}, Counts: []uint64{0, 0}})}, "yumdrake_bad_seconds"},
		{"two families with one name", []Family{ok, ok}, "yumdrake_ok"},
		{"two series with the same labels", []Family{{Name: "yumdrake_dup", Help: "x", Kind: PromGauge,
			Series: []Series{{Labels: []Label{{"a", "1"}}, Value: 1}, {Labels: []Label{{"a", "1"}}, Value: 2}}}}, "yumdrake_dup"},
		{"two series whose empty labels leave the same text", []Family{{Name: "yumdrake_dup2", Help: "x", Kind: PromGauge,
			Series: []Series{{Labels: []Label{{"a", ""}}, Value: 1}, {Value: 2}}}}, "yumdrake_dup2"},
		{"gauge with histograms", []Family{{Name: "yumdrake_mixed", Help: "x", Kind: PromGauge,
			Histograms: []Histogram{goodHist}}}, "yumdrake_mixed"},
		{"counter with histograms", []Family{{Name: "yumdrake_mixed_total", Help: "x", Kind: PromCounter,
			Histograms: []Histogram{goodHist}}}, "yumdrake_mixed_total"},
		{"histogram with series", []Family{{Name: "yumdrake_mixed_seconds", Help: "x", Kind: PromHistogram,
			Series: []Series{{Value: 1}}}}, "yumdrake_mixed_seconds"},
		{"counts one short of bounds plus one", []Family{hist(Histogram{Bounds: []float64{1, 2}, Counts: []uint64{0, 0}})}, "yumdrake_bad_seconds"},
		{"bounds not ascending", []Family{hist(Histogram{Bounds: []float64{2, 1}, Counts: []uint64{0, 0, 0}})}, "yumdrake_bad_seconds"},
		{"bounds repeated", []Family{hist(Histogram{Bounds: []float64{1, 1}, Counts: []uint64{0, 0, 0}})}, "yumdrake_bad_seconds"},
		{"unknown kind", []Family{{Name: "yumdrake_summary", Help: "x", Kind: PromKind("summary"), Series: []Series{{Value: 1}}}}, "yumdrake_summary"},
		{"bad family after a good one", []Family{ok, {Name: "1bad", Help: "x", Kind: PromGauge, Series: []Series{{Value: 1}}}}, "1bad"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			var out bytes.Buffer
			err := WriteText(&out, tc.families)
			if err == nil {
				t.Fatalf("WriteText accepted the input; output:\n%s", out.String())
			}
			if !strings.Contains(err.Error(), tc.mention) {
				t.Fatalf("error %q does not name the family %q", err, tc.mention)
			}
			if out.Len() != 0 {
				t.Fatalf("refused input still wrote %d bytes", out.Len())
			}
		})
	}
}
