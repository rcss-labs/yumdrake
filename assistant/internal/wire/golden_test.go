package wire

import (
	"bytes"
	"encoding/json"
	"os"
	"testing"
)

// The golden file is byte-identical to internal/assistantproxy's side (test/e2e checks that), so the envelope the
// orchestrator marshals is read here without loss.
func TestGoldenEnvelopeSurvivesARoundTrip(t *testing.T) {
	golden, err := os.ReadFile("testdata/envelope.golden.json")
	if err != nil {
		t.Fatalf("read the golden envelope: %v", err)
	}
	decoder := json.NewDecoder(bytes.NewReader(golden))
	decoder.DisallowUnknownFields()
	var envelope Envelope
	if err := decoder.Decode(&envelope); err != nil {
		t.Fatalf("the golden envelope has a field the assistant does not know: %v", err)
	}
	again, err := json.MarshalIndent(envelope, "", "  ")
	if err != nil {
		t.Fatalf("marshal: %v", err)
	}
	again = append(again, '\n')
	if !bytes.Equal(again, golden) {
		t.Fatalf("the envelope changed on a round trip:\n got: %s\nwant: %s", again, golden)
	}
}

func TestGoldenDigestRequestSurvivesARoundTrip(t *testing.T) {
	golden, err := os.ReadFile("testdata/digest.golden.json")
	if err != nil {
		t.Fatalf("read the golden digest request: %v", err)
	}
	decoder := json.NewDecoder(bytes.NewReader(golden))
	decoder.DisallowUnknownFields()
	var request DigestRequest
	if err := decoder.Decode(&request); err != nil {
		t.Fatalf("the golden digest request has a field the assistant does not know: %v", err)
	}
	again, err := json.MarshalIndent(request, "", "  ")
	if err != nil {
		t.Fatalf("marshal: %v", err)
	}
	again = append(again, '\n')
	if !bytes.Equal(again, golden) {
		t.Fatalf("the digest request changed on a round trip:\n got: %s\nwant: %s", again, golden)
	}
}

func TestGoldenPaletteRequestSurvivesARoundTrip(t *testing.T) {
	golden, err := os.ReadFile("testdata/palette.golden.json")
	if err != nil {
		t.Fatalf("read the golden palette request: %v", err)
	}
	decoder := json.NewDecoder(bytes.NewReader(golden))
	decoder.DisallowUnknownFields()
	var request PaletteRequest
	if err := decoder.Decode(&request); err != nil {
		t.Fatalf("the golden palette request has a field the assistant does not know: %v", err)
	}
	again, err := json.MarshalIndent(request, "", "  ")
	if err != nil {
		t.Fatalf("marshal: %v", err)
	}
	again = append(again, '\n')
	if !bytes.Equal(again, golden) {
		t.Fatalf("the palette request changed on a round trip:\n got: %s\nwant: %s", again, golden)
	}
}

func TestGoldenPaletteResultSurvivesARoundTrip(t *testing.T) {
	golden, err := os.ReadFile("testdata/palette_result.golden.json")
	if err != nil {
		t.Fatalf("read the golden palette result: %v", err)
	}
	decoder := json.NewDecoder(bytes.NewReader(golden))
	decoder.DisallowUnknownFields()
	var result PaletteResult
	if err := decoder.Decode(&result); err != nil {
		t.Fatalf("the golden palette result has a field the assistant does not know: %v", err)
	}
	again, err := json.MarshalIndent(result, "", "  ")
	if err != nil {
		t.Fatalf("marshal: %v", err)
	}
	again = append(again, '\n')
	if !bytes.Equal(again, golden) {
		t.Fatalf("the palette result changed on a round trip:\n got: %s\nwant: %s", again, golden)
	}
}

func TestGoldenPricesRequestSurvivesARoundTrip(t *testing.T) {
	golden, err := os.ReadFile("testdata/prices.golden.json")
	if err != nil {
		t.Fatalf("read the golden file: %v", err)
	}
	decoder := json.NewDecoder(bytes.NewReader(golden))
	decoder.DisallowUnknownFields()
	var value PricesRequest
	if err := decoder.Decode(&value); err != nil {
		t.Fatalf("the golden file has a field the assistant does not know: %v", err)
	}
	again, err := json.MarshalIndent(value, "", "  ")
	if err != nil {
		t.Fatalf("marshal: %v", err)
	}
	again = append(again, '\n')
	if !bytes.Equal(again, golden) {
		t.Fatalf("the PricesRequest changed on a round trip:\n got: %s\nwant: %s", again, golden)
	}
}

func TestGoldenPricesResultSurvivesARoundTrip(t *testing.T) {
	golden, err := os.ReadFile("testdata/prices_result.golden.json")
	if err != nil {
		t.Fatalf("read the golden file: %v", err)
	}
	decoder := json.NewDecoder(bytes.NewReader(golden))
	decoder.DisallowUnknownFields()
	var value PricesResult
	if err := decoder.Decode(&value); err != nil {
		t.Fatalf("the golden file has a field the assistant does not know: %v", err)
	}
	again, err := json.MarshalIndent(value, "", "  ")
	if err != nil {
		t.Fatalf("marshal: %v", err)
	}
	again = append(again, '\n')
	if !bytes.Equal(again, golden) {
		t.Fatalf("the PricesResult changed on a round trip:\n got: %s\nwant: %s", again, golden)
	}
}

// The golden conversation is what GET /v1/conversations/{id} returns and the web reads; the file is byte-identical to
// the orchestrator side's copy (test/e2e checks that). It holds an answer stored before the redesign and one after.
func TestGoldenConversationSurvivesARoundTrip(t *testing.T) {
	golden, err := os.ReadFile("testdata/conversation.golden.json")
	if err != nil {
		t.Fatalf("read the golden conversation: %v", err)
	}
	decoder := json.NewDecoder(bytes.NewReader(golden))
	decoder.DisallowUnknownFields()
	var conversation Conversation
	if err := decoder.Decode(&conversation); err != nil {
		t.Fatalf("the golden conversation has a field the assistant does not know: %v", err)
	}
	again, err := json.MarshalIndent(conversation, "", "  ")
	if err != nil {
		t.Fatalf("marshal: %v", err)
	}
	again = append(again, '\n')
	if !bytes.Equal(again, golden) {
		t.Fatalf("the conversation changed on a round trip:\n got: %s\nwant: %s", again, golden)
	}
}

func TestEnvelopeWithDisabledToolsIsAccepted(t *testing.T) {
	decoder := json.NewDecoder(bytes.NewReader([]byte(`{"request_id":"r","task":"ask","disabled_tools":["get_plan"]}`)))
	decoder.DisallowUnknownFields()
	var envelope Envelope
	if err := decoder.Decode(&envelope); err != nil {
		t.Fatalf("decode: %v", err)
	}
	if len(envelope.DisabledTools) != 1 || envelope.DisabledTools[0] != "get_plan" {
		t.Fatalf("DisabledTools = %v", envelope.DisabledTools)
	}
}
