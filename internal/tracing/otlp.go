package tracing

import (
	"encoding/hex"
	"encoding/json"
	"fmt"
	"math"
	"strconv"
)

// OTLP/HTTP JSON mapping of ExportTraceServiceRequest (OTLP "JSON Protobuf
// Encoding"). Field order here is the order of the output.
type (
	exportRequest struct {
		ResourceSpans []resourceSpans `json:"resourceSpans"`
	}
	resourceSpans struct {
		Resource   otlpResource `json:"resource"`
		ScopeSpans []scopeSpans `json:"scopeSpans"`
	}
	otlpResource struct {
		Attributes []keyValue `json:"attributes,omitempty"`
	}
	scopeSpans struct {
		Scope otlpScope  `json:"scope"`
		Spans []otlpSpan `json:"spans"`
	}
	otlpScope struct {
		Name string `json:"name"`
	}
	otlpSpan struct {
		TraceID           string      `json:"traceId"`
		SpanID            string      `json:"spanId"`
		ParentSpanID      string      `json:"parentSpanId,omitempty"`
		Name              string      `json:"name"`
		Kind              int         `json:"kind"`
		StartTimeUnixNano string      `json:"startTimeUnixNano"`
		EndTimeUnixNano   string      `json:"endTimeUnixNano"`
		Attributes        []keyValue  `json:"attributes,omitempty"`
		Links             []otlpLink  `json:"links,omitempty"`
		Status            *otlpStatus `json:"status,omitempty"`
	}
	keyValue struct {
		Key   string   `json:"key"`
		Value anyValue `json:"value"`
	}
	anyValue struct {
		StringValue *string  `json:"stringValue,omitempty"`
		IntValue    *string  `json:"intValue,omitempty"`
		BoolValue   *bool    `json:"boolValue,omitempty"`
		DoubleValue *float64 `json:"doubleValue,omitempty"`
	}
	otlpLink struct {
		TraceID string `json:"traceId"`
		SpanID  string `json:"spanId"`
	}
	otlpStatus struct {
		Code    int    `json:"code"`
		Message string `json:"message,omitempty"`
	}
)

// spanKindInternal is OTLP's SPAN_KIND_INTERNAL: every span here is internal.
const spanKindInternal = 1

// OTLP status codes.
const (
	otlpStatusOK    = 1
	otlpStatusError = 2
)

// EncodeRequest encodes spans as an OTLP/HTTP JSON export request, one
// resource with one scope. A span without a trace or span id, with an empty
// name, that ends before it starts, or with an attribute whose value is not a
// string, int64, bool or float64 is left out, so one bad span cannot cost the
// batch. encoding/json does all the escaping.
func EncodeRequest(res Resource, spans []Span) ([]byte, error) {
	body, _, err := encodeRequest(res, spans)
	return body, err
}

// encodeRequest is EncodeRequest that also says how many spans it left out.
func encodeRequest(res Resource, spans []Span) ([]byte, int, error) {
	out := make([]otlpSpan, 0, len(spans))
	skipped := 0
	for _, s := range spans {
		encoded, err := encodeSpan(s)
		if err != nil {
			skipped++
			continue
		}
		out = append(out, encoded)
	}
	resourceAttrs, err := encodeAttrs(res.Attrs)
	if err != nil {
		return nil, skipped, fmt.Errorf("tracing: resource: %w", err)
	}
	request := exportRequest{ResourceSpans: []resourceSpans{{
		Resource:   otlpResource{Attributes: resourceAttrs},
		ScopeSpans: []scopeSpans{{Scope: otlpScope{Name: ScopeName}, Spans: out}},
	}}}
	body, err := json.Marshal(request)
	return body, skipped, err
}

func encodeSpan(s Span) (otlpSpan, error) {
	if s.TraceID == (TraceID{}) {
		return otlpSpan{}, fmt.Errorf("zero trace id")
	}
	if s.SpanID == (SpanID{}) {
		return otlpSpan{}, fmt.Errorf("zero span id")
	}
	if s.Name == "" {
		return otlpSpan{}, fmt.Errorf("empty name")
	}
	if s.End.Before(s.Start) {
		return otlpSpan{}, fmt.Errorf("ends before it starts")
	}
	attrs, err := encodeAttrs(s.Attrs)
	if err != nil {
		return otlpSpan{}, err
	}
	encoded := otlpSpan{
		TraceID:           hex.EncodeToString(s.TraceID[:]),
		SpanID:            hex.EncodeToString(s.SpanID[:]),
		Name:              s.Name,
		Kind:              spanKindInternal,
		StartTimeUnixNano: strconv.FormatInt(s.Start.UnixNano(), 10),
		EndTimeUnixNano:   strconv.FormatInt(s.End.UnixNano(), 10),
		Attributes:        attrs,
		Status:            encodeStatus(s.Status, s.StatusMessage),
	}
	if s.Parent != (SpanID{}) {
		encoded.ParentSpanID = hex.EncodeToString(s.Parent[:])
	}
	for _, link := range s.Links {
		encoded.Links = append(encoded.Links, otlpLink{
			TraceID: hex.EncodeToString(link.TraceID[:]),
			SpanID:  hex.EncodeToString(link.SpanID[:]),
		})
	}
	return encoded, nil
}

// encodeStatus returns nil for an unset status, which OTLP leaves out.
func encodeStatus(status Status, message string) *otlpStatus {
	switch status {
	case StatusOK:
		return &otlpStatus{Code: otlpStatusOK}
	case StatusError:
		return &otlpStatus{Code: otlpStatusError, Message: message}
	default:
		return nil
	}
}

func encodeAttrs(attrs []Attr) ([]keyValue, error) {
	if len(attrs) == 0 {
		return nil, nil
	}
	out := make([]keyValue, 0, len(attrs))
	for _, a := range attrs {
		value, err := encodeAnyValue(a.Value)
		if err != nil {
			return nil, fmt.Errorf("attribute %q: %w", a.Key, err)
		}
		out = append(out, keyValue{Key: a.Key, Value: value})
	}
	return out, nil
}

func encodeAnyValue(v any) (anyValue, error) {
	switch x := v.(type) {
	case string:
		return anyValue{StringValue: &x}, nil
	case int64:
		text := strconv.FormatInt(x, 10)
		return anyValue{IntValue: &text}, nil
	case bool:
		return anyValue{BoolValue: &x}, nil
	case float64:
		// JSON has no NaN or infinity; keep the attribute as text.
		if math.IsNaN(x) || math.IsInf(x, 0) {
			text := strconv.FormatFloat(x, 'g', -1, 64)
			return anyValue{StringValue: &text}, nil
		}
		return anyValue{DoubleValue: &x}, nil
	default:
		return anyValue{}, fmt.Errorf("unsupported type %T", v)
	}
}
