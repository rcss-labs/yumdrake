package server

import (
	"bytes"
	"context"
	"encoding/json"
	"net/http"
	"sync"

	"github.com/rcss-labs/yumdrake/assistant/internal/wire"
)

// stream writes one chat's frames. Writes are serialised and nothing is written after done.
type stream struct {
	mu     sync.Mutex
	w      http.ResponseWriter
	flush  func()
	done   bool
	counts map[string]int
	cancel context.CancelFunc
}

func newStream(w http.ResponseWriter, cancel context.CancelFunc) *stream {
	flush := func() {}
	if f, ok := w.(http.Flusher); ok {
		flush = f.Flush
	}
	return &stream{w: w, flush: flush, counts: map[string]int{}, cancel: cancel}
}

// emit writes one frame; it is a no-op once done was written.
func (st *stream) emit(ev wire.Event) {
	st.mu.Lock()
	defer st.mu.Unlock()
	st.write(ev)
}

func (st *stream) write(ev wire.Event) {
	if st.done {
		return
	}
	data, err := json.Marshal(ev.Data)
	if err != nil {
		return
	}
	var b bytes.Buffer
	b.WriteString("event: ")
	b.WriteString(ev.Name)
	b.WriteString("\ndata: ")
	b.Write(data)
	b.WriteString("\n\n")
	_, _ = st.w.Write(b.Bytes())
	st.flush()
	st.counts[ev.Name]++
	if ev.Name == wire.EventDone {
		st.done = true
	}
}

// fail ends the stream with an error and done{error}, unless done was already written.
func (st *stream) fail(code, message string) {
	st.mu.Lock()
	defer st.mu.Unlock()
	st.write(wire.Event{Name: wire.EventError, Data: wire.ErrorEvent{Code: code, Message: message}})
	st.write(wire.Event{Name: wire.EventDone, Data: wire.Done{Reason: wire.DoneError}})
}

// abort is the shutdown deadline: tell the client, then cancel the runner.
func (st *stream) abort() {
	st.fail("shutting_down", "The assistant is restarting. Ask again in a moment.")
	st.cancel()
}

func (st *stream) eventCounts() map[string]int {
	st.mu.Lock()
	defer st.mu.Unlock()
	out := make(map[string]int, len(st.counts))
	for k, v := range st.counts {
		out[k] = v
	}
	return out
}
