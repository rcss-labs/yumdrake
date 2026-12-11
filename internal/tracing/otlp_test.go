package tracing

import (
	"bytes"
	"encoding/json"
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

func TestEncodeRefusesBadSpans(t *testing.T) {
	valid := otlpTestSpan()
	if _, err := EncodeRequest(otlpTestResource(), []Span{valid}); err != nil {
		t.Fatalf("a valid span must encode, got %v", err)
	}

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

	cases := map[string]Span{
		"int attribute":    badInt,
		"zero trace id":    zeroTrace,
		"zero span id":     zeroSpan,
		"empty name":       emptyName,
		"end before start": endBeforeStart,
	}
	for name, span := range cases {
		if _, err := EncodeRequest(otlpTestResource(), []Span{span}); err == nil {
			t.Errorf("%s: EncodeRequest returned no error", name)
		}
	}
	if _, err := EncodeRequest(otlpTestResource(), []Span{badInt}); err == nil || !strings.Contains(err.Error(), "yumdrake.test.int") {
		t.Errorf("int attribute error = %v, want one that names the key", err)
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
