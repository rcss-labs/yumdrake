// Package server is the assistant's internal HTTP API: every route but the two probes needs the shared key.
package server

import (
	"context"
	"crypto/sha256"
	"crypto/subtle"
	"log/slog"
	"net/http"
	"strings"
	"sync"

	"github.com/rcss-labs/yumdrake/assistant/internal/agent"
	"github.com/rcss-labs/yumdrake/assistant/internal/convo"
	"github.com/rcss-labs/yumdrake/assistant/internal/wire"
)

// Tester checks a provider configuration with one small call; it backs POST /v1/test.
type Tester interface {
	Test(ctx context.Context, req wire.TestRequest) wire.TestResult
}

// Deps is what the server needs; Ready and Log may be nil.
type Deps struct {
	SharedKey     string
	Runner        agent.Runner
	Conversations convo.Store
	Tester        Tester
	Digester      Digester
	Palette       PaletteFiller
	Pricer        Pricer
	Info          wire.Info
	Ready         func(context.Context) error
	Log           *slog.Logger
}

// Server serves the internal API.
type Server struct {
	deps    Deps
	log     *slog.Logger
	keySum  [sha256.Size]byte
	mu      sync.Mutex
	closing bool
	streams map[*stream]struct{}
	open    sync.WaitGroup
}

// New returns a server for d.
func New(d Deps) *Server {
	log := d.Log
	if log == nil {
		log = slog.New(slog.DiscardHandler)
	}
	return &Server{deps: d, log: log, keySum: sha256.Sum256([]byte(d.SharedKey)), streams: map[*stream]struct{}{}}
}

// Handler returns the routes.
func (s *Server) Handler() http.Handler {
	mux := http.NewServeMux()
	mux.HandleFunc("GET /healthz", func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(http.StatusOK) })
	mux.HandleFunc("GET /readyz", s.readyz)
	keyed := func(pattern string, h http.HandlerFunc) { mux.Handle(pattern, s.requireKey(pattern, h)) }
	keyed("POST /v1/chat", s.chat)
	keyed("GET /v1/conversations", s.listConversations)
	keyed("GET /v1/conversations/{id}", s.getConversation)
	keyed("DELETE /v1/conversations/{id}", s.deleteConversation)
	keyed("DELETE /v1/users/{id}/conversations", s.deleteUserConversations)
	keyed("POST /v1/test", s.test)
	keyed("POST /v1/digest", s.digest)
	keyed("POST /v1/palette", s.palette)
	keyed("POST /v1/prices", s.prices)
	keyed("GET /v1/info", s.info)
	return mux
}

func (s *Server) readyz(w http.ResponseWriter, r *http.Request) {
	if s.deps.Ready != nil {
		if err := s.deps.Ready(r.Context()); err != nil {
			http.Error(w, "not ready", http.StatusServiceUnavailable)
			return
		}
	}
	w.WriteHeader(http.StatusOK)
}

const unauthorizedBody = `{"error":"unauthorized"}`

// requireKey is the one credential check: constant time over SHA-256 sums, before anything reads the body.
func (s *Server) requireKey(route string, next http.HandlerFunc) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		token, ok := strings.CutPrefix(r.Header.Get("Authorization"), "Bearer ")
		sum := sha256.Sum256([]byte(token))
		if !ok || subtle.ConstantTimeCompare(sum[:], s.keySum[:]) != 1 {
			s.log.Warn("request refused", "route", route, "reason", "bad key")
			w.Header().Set("Content-Type", "application/json")
			w.WriteHeader(http.StatusUnauthorized)
			_, _ = w.Write([]byte(unauthorizedBody))
			return
		}
		next(w, r)
	})
}

// Shutdown refuses new chats, lets open streams finish until ctx ends, then writes shutting_down to the rest and
// cancels them.
func (s *Server) Shutdown(ctx context.Context) {
	s.mu.Lock()
	s.closing = true
	s.mu.Unlock()

	finished := make(chan struct{})
	go func() { s.open.Wait(); close(finished) }()
	select {
	case <-finished:
		return
	case <-ctx.Done():
	}
	s.mu.Lock()
	for st := range s.streams {
		st.abort()
	}
	s.mu.Unlock()
	<-finished
}

// begin registers a stream unless the server is shutting down.
func (s *Server) begin(st *stream) bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.closing {
		return false
	}
	s.streams[st] = struct{}{}
	s.open.Add(1)
	return true
}

func (s *Server) end(st *stream) {
	s.mu.Lock()
	delete(s.streams, st)
	s.mu.Unlock()
	s.open.Done()
}
