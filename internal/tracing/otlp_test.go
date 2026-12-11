package tracing

import (
	"bytes"
	"encoding/json"
	"math"
	"os"
	"strings"
	"testing"
	"time"
)

func otlpTestResource() Resource {
	return Resource{Attrs: []Attr{
		{Key: "service.name", Value: "yumdrake"},
		{Key: "deployment.environment", Value: "test"},
	}}
}

func otlpTestSpans() []Span {
	traceID := TraceID{1, 2, 3, 4, 5, 6, 7, 8, 9, 10, 11, 12, 13, 14, 15, 16}
	rootID := SpanID{0x11, 0x12, 0x13, 0x14, 0x15, 0x16, 0x17, 0x18}
	childID := SpanID{0x21, 0x22, 0x23, 0x24, 0x25, 0x26, 0x27, 0x28}
	linkTrace := TraceID{0xaa, 0xaa, 0xaa, 0xaa, 0xaa, 0xaa, 0xaa, 0xaa, 0xaa, 0xaa, 0xaa, 0xaa, 0xaa, 0xaa, 0xaa, 0xaa}
	linkSpan := SpanID{0xbb, 0xbb, 0xbb, 0xbb, 0xbb, 0xbb, 0xbb, 0xbb}
	return []Span{
		{
			TraceID: traceID,
			SpanID:  rootID,
			Name:    "run",
			Start:   time.Unix(1700000000, 0),
			End:     time.Unix(1700000001, 500000000),
			Attrs: []Attr{
				{Key: AttrRunID, Value: int64(42)},
				{Key: AttrRunKind, Value: "apply"},
				{Key: AttrRunApprovalRequired, Value: true},
				{Key: AttrRunApprovalWaitMS, Value: 12.5},
			},
			Links:  []Link{{TraceID: linkTrace, SpanID: linkSpan}},
			Status: StatusOK,
		},
		{
			TraceID:       traceID,
			SpanID:        childID,
			Parent:        rootID,
			Name:          "leg",
			Start:         time.Unix(1700000000, 250000000),
			End:           time.Unix(1700000000, 750000000),
			Status:        StatusError,
			StatusMessage: "plan failed",
		},
	}
}

func otlpTestSpan() Span {
	return Span{
		TraceID: TraceID{1},
		SpanID:  SpanID{1},
		Name:    "run",
		Start:   time.Unix(1700000000, 0),
		End:     time.Unix(1700000001, 0),
	}
}

func indentJSON(t *testing.T, raw []byte) string {
	t.Helper()
	var out bytes.Buffer
	if err := json.Indent(&out, bytes.TrimSpace(raw), "", "  "); err != nil {
		t.Fatalf("json.Indent: %v", err)
	}
	return out.String()
}

// decodeEncodedSpan returns the first span object of an encoded request.
func decodeEncodedSpan(t *testing.T, raw []byte) map[string]any {
	t.Helper()
	var doc struct {
		ResourceSpans []struct {
			ScopeSpans []struct {
				Spans []map[string]any `json:"spans"`
			} `json:"scopeSpans"`
		} `json:"resourceSpans"`
	}
	if err := json.Unmarshal(raw, &doc); err != nil {
		t.Fatalf("encoded request is not JSON: %v", err)
	}
	return doc.ResourceSpans[0].ScopeSpans[0].Spans[0]
}

func TestEncodeGolden(t *testing.T) {
	got, err := EncodeRequest(otlpTestResource(), otlpTestSpans())
	if err != nil {
		t.Fatalf("EncodeRequest: %v", err)
	}
	want, err := os.ReadFile("testdata/otlp.golden.json")
	if err != nil {
		t.Fatalf("read golden: %v", err)
	}
	if g, w := indentJSON(t, got), indentJSON(t, want); g != w {
		t.Fatalf("encoded request differs from golden\n--- got\n%s\n--- want\n%s", g, w)
	}
}

func TestEncodeLeavesOutWhatIsEmpty(t *testing.T) {
	got, err := EncodeRequest(Resource{}, []Span{otlpTestSpan()})
	if err != nil {
		t.Fatalf("EncodeRequest: %v", err)
	}
	span := decodeEncodedSpan(t, got)
	for _, key := range []string{"parentSpanId", "links", "attributes", "status"} {
		if _, ok := span[key]; ok {
			t.Errorf("root span without %s has the member %q", key, key)
		}
	}
}

func TestEncodeWritesInt64AsString(t *testing.T) {
	const big = int64(1) << 60
	span := otlpTestSpan()
	span.Attrs = []Attr{{Key: "yumdrake.test.big", Value: big}}
	got, err := EncodeRequest(otlpTestResource(), []Span{span})
	if err != nil {
		t.Fatalf("EncodeRequest: %v", err)
	}
	attrs, ok := decodeEncodedSpan(t, got)["attributes"].([]any)
	if !ok || len(attrs) != 1 {
		t.Fatalf("attributes = %v, want one attribute", attrs)
	}
	value := attrs[0].(map[string]any)["value"].(map[string]any)
	text, ok := value["intValue"].(string)
	if !ok {
		t.Fatalf("intValue = %v (%T), want a string", value["intValue"], value["intValue"])
	}
	if text != "1152921504606846976" {
		t.Fatalf("intValue = %q, want %q", text, "1152921504606846976")
	}
}

func badSpanCases() map[string]Span {
	badInt := otlpTestSpan()
	badInt.Attrs = []Attr{{Key: "yumdrake.test.int", Value: 7}}
	zeroTrace := otlpTestSpan()
	zeroTrace.TraceID = TraceID{}
	zeroSpan := otlpTestSpan()
	zeroSpan.SpanID = SpanID{}
	emptyName := otlpTestSpan()
	emptyName.Name = ""
	endBeforeStart := otlpTestSpan()
	endBeforeStart.End = endBeforeStart.Start.Add(-time.Second)
	return map[string]Span{
		"int attribute":    badInt,
		"zero trace id":    zeroTrace,
		"zero span id":     zeroSpan,
		"empty name":       emptyName,
		"end before start": endBeforeStart,
	}
}

// encodedSpanNames lists the span names of an encoded request.
func encodedSpanNames(t *testing.T, raw []byte) []string {
	t.Helper()
	var doc struct {
		ResourceSpans []struct {
			ScopeSpans []struct {
				Spans []struct {
					Name string `json:"name"`
				} `json:"spans"`
			} `json:"scopeSpans"`
		} `json:"resourceSpans"`
	}
	if err := json.Unmarshal(raw, &doc); err != nil {
		t.Fatalf("encoded request is not JSON: %v", err)
	}
	var names []string
	for _, sp := range doc.ResourceSpans[0].ScopeSpans[0].Spans {
		names = append(names, sp.Name)
	}
	return names
}

func TestEncodeSkipsBadSpansAndKeepsTheRest(t *testing.T) {
	for name, bad := range badSpanCases() {
		first, last := otlpTestSpan(), otlpTestSpan()
		first.Name, last.Name = "first", "last"
		bad.Name = "bad-" + strings.ReplaceAll(name, " ", "-")
		if name == "empty name" {
			bad.Name = ""
		}
		body, skipped, err := encodeRequest(otlpTestResource(), []Span{first, bad, last})
		if err != nil {
			t.Fatalf("%s: encodeRequest failed the whole batch: %v", name, err)
		}
		if skipped != 1 {
			t.Errorf("%s: skipped = %d, want 1", name, skipped)
		}
		if got := strings.Join(encodedSpanNames(t, body), ","); got != "first,last" {
			t.Errorf("%s: spans = %q, want first,last", name, got)
		}
		public, err := EncodeRequest(otlpTestResource(), []Span{first, bad, last})
		if err != nil || strings.Join(encodedSpanNames(t, public), ",") != "first,last" {
			t.Errorf("%s: EncodeRequest = %v, %v", name, encodedSpanNames(t, public), err)
		}
	}
}

func TestEncodeSkipsAWholeBatchOfBadSpans(t *testing.T) {
	bad := badSpanCases()["end before start"]
	_, skipped, err := encodeRequest(otlpTestResource(), []Span{bad, bad})
	if err != nil || skipped != 2 {
		t.Fatalf("skipped, err = %d, %v; want 2, nil", skipped, err)
	}
}

func TestEncodeWritesNonFiniteFloatsAsStrings(t *testing.T) {
	span := otlpTestSpan()
	span.Attrs = []Attr{
		{Key: "a", Value: math.NaN()},
		{Key: "b", Value: math.Inf(1)},
		{Key: "c", Value: math.Inf(-1)},
		{Key: "d", Value: 1.5},
	}
	got, skipped, err := encodeRequest(otlpTestResource(), []Span{span})
	if err != nil || skipped != 0 {
		t.Fatalf("skipped, err = %d, %v; want a span that encodes", skipped, err)
	}
	if !json.Valid(got) {
		t.Fatalf("not valid JSON: %s", got)
	}
	out := string(got)
	for _, want := range []string{`"stringValue":"NaN"`, `"stringValue":"+Inf"`, `"stringValue":"-Inf"`, `"doubleValue":1.5`} {
		if !strings.Contains(out, want) {
			t.Errorf("encoded request lacks %s: %s", want, out)
		}
	}
}

func TestEncodeIsValidJSON(t *testing.T) {
	span := otlpTestSpan()
	span.Name = `run "quoted"` + "\n" + "ünïcode ✓"
	span.Attrs = []Attr{{Key: "yumdrake.test.text", Value: "a \"quote\"\nnew line, café"}}
	got, err := EncodeRequest(otlpTestResource(), []Span{span})
	if err != nil {
		t.Fatalf("EncodeRequest: %v", err)
	}
	if !json.Valid(got) {
		t.Fatalf("encoded request is not valid JSON: %s", got)
	}
}
