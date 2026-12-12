package server

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"unicode/utf8"

	"github.com/rcss-labs/yumdrake/assistant/internal/palette"
	"github.com/rcss-labs/yumdrake/assistant/internal/wire"
)

const (
	maxPaletteTextRunes = 300
	maxPaletteJobs      = 200
	maxPaletteLabels    = 100
)

// PaletteFiller answers one palette request; it backs POST /v1/palette. It returns palette.ErrDataPolicy, having
// sent nothing, when the policy keeps a label of the request from the provider.
type PaletteFiller interface {
	Palette(ctx context.Context, req wire.PaletteRequest) (wire.PaletteResult, error)
}

func decodePalette(w http.ResponseWriter, r *http.Request) (wire.PaletteRequest, error) {
	var req wire.PaletteRequest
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

func validatePalette(req wire.PaletteRequest) error {
	switch {
	case !requestIDPattern.MatchString(req.RequestID):
		return errors.New("request_id must be a UUID")
	case req.Provider == "" || req.Model == "":
		return errors.New("provider and model are required")
	case req.Text == "" || utf8.RuneCountInString(req.Text) > maxPaletteTextRunes:
		return errors.New("text must be 1 to 300 characters")
	case len(req.Jobs) == 0 || len(req.Jobs) > maxPaletteJobs:
		return errors.New("jobs must be 1 to 200")
	case req.MaxUnits <= 0:
		return errors.New("max_units must be positive")
	case len(req.Labels) > maxPaletteLabels:
		return errors.New("at most 100 labels")
	}
	for _, job := range req.Jobs {
		if job.ID == "" || len(job.Environments) == 0 {
			return errors.New("each job needs an id and at least one environment")
		}
	}
	return nil
}

func (s *Server) palette(w http.ResponseWriter, r *http.Request) {
	if !s.beginCall() {
		http.Error(w, "shutting down", http.StatusServiceUnavailable)
		return
	}
	defer s.open.Done()
	req, err := decodePalette(w, r)
	if err == nil {
		err = validatePalette(req)
	}
	if err != nil {
		http.Error(w, "bad request: "+err.Error(), http.StatusBadRequest)
		return
	}
	res, err := s.deps.Palette.Palette(r.Context(), req)
	if errors.Is(err, palette.ErrDataPolicy) {
		s.log.Info("palette refused", "request_id", req.RequestID, "provider", req.Provider, "reason", "data policy")
		http.Error(w, "data policy", http.StatusForbidden)
		return
	}
	if err != nil {
		s.log.Error("palette failed", "request_id", req.RequestID)
		http.Error(w, "the palette failed", http.StatusInternalServerError)
		return
	}
	writeJSON(w, http.StatusOK, res)
}
