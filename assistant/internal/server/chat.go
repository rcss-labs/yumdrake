package server

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"regexp"
	"time"

	"github.com/rcss-labs/yumdrake/assistant/internal/router"
	"github.com/rcss-labs/yumdrake/assistant/internal/wire"
)

const maxChatBody = 1 << 20

var requestIDPattern = regexp.MustCompile(`^[0-9a-fA-F]{8}-[0-9a-fA-F]{4}-[0-9a-fA-F]{4}-[0-9a-fA-F]{4}-[0-9a-fA-F]{12}$`)

func decodeEnvelope(w http.ResponseWriter, r *http.Request) (wire.Envelope, error) {
	var e wire.Envelope
	dec := json.NewDecoder(http.MaxBytesReader(w, r.Body, maxChatBody))
	dec.DisallowUnknownFields()
	if err := dec.Decode(&e); err != nil {
		return e, err
	}
	if _, err := dec.Token(); !errors.Is(err, io.EOF) {
		return e, errors.New("trailing data")
	}
	return e, nil
}

func validateEnvelope(e wire.Envelope) error {
	switch {
	case !requestIDPattern.MatchString(e.RequestID):
		return errors.New("request_id must be a UUID")
	case e.User.ID <= 0:
		return errors.New("user.id must be positive")
	case e.DelegatedToken == "":
		return errors.New("delegated_token is required")
	case e.Limits.MaxUnits <= 0:
		return errors.New("limits.max_units must be positive")
	case e.Limits.MaxToolCalls < 1 || e.Limits.MaxToolCalls > 12:
		return errors.New("limits.max_tool_calls must be 1 to 12")
	}
	if _, err := router.Plan(e.Task); err != nil {
		return errors.New("unknown task")
	}
	return nil
}

func (s *Server) chat(w http.ResponseWriter, r *http.Request) {
	started := time.Now()
	s.mu.Lock()
	closing := s.closing
	s.mu.Unlock()
	if closing {
		http.Error(w, "shutting down", http.StatusServiceUnavailable)
		return
	}
	env, err := decodeEnvelope(w, r)
	if err == nil {
		err = validateEnvelope(env)
	}
	if err != nil {
		http.Error(w, "bad request: "+err.Error(), http.StatusBadRequest)
		return
	}

	ctx, cancel := context.WithCancel(r.Context())
	defer cancel()
	st := newStream(w, cancel)
	if !s.begin(st) {
		http.Error(w, "shutting down", http.StatusServiceUnavailable)
		return
	}
	defer s.end(st)

	h := w.Header()
	h.Set("Content-Type", "text/event-stream")
	h.Set("Cache-Control", "no-cache")
	h.Set("X-Accel-Buffering", "no")
	w.WriteHeader(http.StatusOK)
	st.flush()

	runErr := s.run(ctx, env, st)
	if runErr != nil {
		st.fail("internal", "The assistant failed while answering.")
	} else {
		st.mu.Lock()
		finished := st.done
		st.mu.Unlock()
		if !finished {
			st.fail("internal", "The assistant failed while answering.")
		}
	}
	s.log.Info("chat finished", "route", "POST /v1/chat", "request_id", env.RequestID, "user_id", env.User.ID,
		"task", env.Task, "events", st.eventCounts(), "failed", runErr != nil, "duration", time.Since(started).String())
}

// run calls the runner and turns a panic into an error; the panic value is never logged or sent.
func (s *Server) run(ctx context.Context, env wire.Envelope, st *stream) (err error) {
	defer func() {
		if recover() != nil {
			err = errors.New("runner panicked")
		}
	}()
	return s.deps.Runner.Run(ctx, env, st.emit)
}
