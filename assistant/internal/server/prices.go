package server

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"

	"github.com/rcss-labs/yumdrake/assistant/internal/wire"
)

const (
	maxPricesBody   = 16 << 10
	maxPriceModels  = 10
	maxPriceIDRunes = 200
)

// Pricer looks up model prices; it backs POST /v1/prices.
type Pricer interface {
	Prices(ctx context.Context, req wire.PricesRequest) wire.PricesResult
}

func decodePrices(w http.ResponseWriter, r *http.Request) (wire.PricesRequest, error) {
	var req wire.PricesRequest
	dec := json.NewDecoder(http.MaxBytesReader(w, r.Body, maxPricesBody))
	dec.DisallowUnknownFields()
	if err := dec.Decode(&req); err != nil {
		return req, err
	}
	if _, err := dec.Token(); !errors.Is(err, io.EOF) {
		return req, errors.New("trailing data")
	}
	return req, nil
}

func validatePrices(req wire.PricesRequest) error {
	if req.Provider == "" {
		return errors.New("provider is required")
	}
	if len(req.Models) == 0 || len(req.Models) > maxPriceModels {
		return errors.New("models must be 1 to 10")
	}
	for _, model := range req.Models {
		if model == "" || len(model) > maxPriceIDRunes {
			return errors.New("each model must be 1 to 200 characters")
		}
	}
	return nil
}

func (s *Server) prices(w http.ResponseWriter, r *http.Request) {
	if s.deps.Pricer == nil {
		http.NotFound(w, r)
		return
	}
	if !s.beginCall() {
		http.Error(w, "shutting down", http.StatusServiceUnavailable)
		return
	}
	defer s.open.Done()
	req, err := decodePrices(w, r)
	if err == nil {
		err = validatePrices(req)
	}
	if err != nil {
		http.Error(w, "bad request: "+err.Error(), http.StatusBadRequest)
		return
	}
	writeJSON(w, http.StatusOK, s.deps.Pricer.Prices(r.Context(), req))
}
