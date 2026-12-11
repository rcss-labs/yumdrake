package tracing

import "errors"

// EncodeRequest encodes spans as an OTLP/HTTP JSON export request. Stub.
func EncodeRequest(res Resource, spans []Span) ([]byte, error) {
	return nil, errors.New("tracing: EncodeRequest is not written yet")
}
