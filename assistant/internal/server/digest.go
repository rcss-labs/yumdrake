package server

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"unicode/utf8"

	"github.com/rcss-labs/yumdrake/assistant/internal/digest"
	"github.com/rcss-labs/yumdrake/assistant/internal/wire"
)

const (
	maxDigestFactsRunes = 60000
	maxDigestLabels     = 100
)

// Digester answers one weekly digest request; it backs POST /v1/digest. It returns digest.ErrDataPolicy, having
// sent nothing, when the policy keeps a label of the request from the provider.
type Digester interface {
	Digest(ctx context.Context, req wire.DigestRequest) (wire.DigestResult, error)
}

func decodeDigest(w http.ResponseWriter, r *http.Request) (wire.DigestRequest, error) {
	var req wire.DigestRequest
	dec := json.NewDecoder(http.MaxBytesReader(w, r.Body, maxChatBody))
	dec.DisallowUnknownFields()
	if err := dec.Decode(&req); err != nil {
		return req, err
	}
	if _, err := dec.Token(); !errors.Is(err, io.EOF) {
		return req, errors.New("trailing data")
	}
	return req, nil
}

func validateDigest(req wire.DigestRequest) error {
	switch {
	case !requestIDPattern.MatchString(req.RequestID):
		return errors.New("request_id must be a UUID")
	case req.Provider == "" || req.Model == "":
		return errors.New("provider and model are required")
	case req.Facts == "" || utf8.RuneCountInString(req.Facts) > maxDigestFactsRunes:
		return errors.New("facts must be 1 to 60000 characters")
	case req.MaxUnits <= 0:
		return errors.New("max_units must be positive")
	case len(req.Labels) > maxDigestLabels:
		return errors.New("at most 100 labels")
	}
	return nil
}

// beginCall registers a call that has no stream, unless the server is shutting down.
func (s *Server) beginCall() bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.closing {
		return false
	}
	s.open.Add(1)
	return true
}

func (s *Server) digest(w http.ResponseWriter, r *http.Request) {
	if !s.beginCall() {
		http.Error(w, "shutting down", http.StatusServiceUnavailable)
		return
	}
	defer s.open.Done()
	req, err := decodeDigest(w, r)
	if err == nil {
		err = validateDigest(req)
	}
	if err != nil {
		http.Error(w, "bad request: "+err.Error(), http.StatusBadRequest)
		return
	}
	res, err := s.deps.Digester.Digest(r.Context(), req)
	if errors.Is(err, digest.ErrDataPolicy) {
		s.log.Info("digest refused", "request_id", req.RequestID, "provider", req.Provider, "reason", "data policy")
		http.Error(w, "data policy", http.StatusForbidden)
		return
	}
	if err != nil {
		s.log.Error("digest failed", "request_id", req.RequestID)
		http.Error(w, "the digest failed", http.StatusInternalServerError)
		return
	}
	writeJSON(w, http.StatusOK, res)
}
