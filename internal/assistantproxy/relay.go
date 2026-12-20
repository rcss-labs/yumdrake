package assistantproxy

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"time"

	"github.com/rcss-labs/yumdrake/internal/store"
)

// Hooks let the caller book usage and vet cards while the stream passes.
type Hooks struct {
	// RequestID, when set, is put on the meta event so the web can rate the answer by its ledger row.
	RequestID string
	// OnUsage receives each usage event; true means the allowance is spent.
	OnUsage func(Usage) (spent bool)
	// OnCard receives each card; false drops it, otherwise the returned card is forwarded.
	OnCard func(CardEvent) (CardEvent, bool)
}

var knownEvents = map[string]bool{
	EventMeta: true, EventTool: true, EventText: true, EventCite: true, EventCard: true,
	EventRisk: true, EventUsage: true, EventError: true, EventDone: true,
}

type errorPayload struct {
	Code    string `json:"code"`
	Message string `json:"message"`
}

type donePayload struct {
	Reason string `json:"reason"`
}

type parsed struct {
	ev  Event
	err error
}

// Relay re-frames upstream events to send until done, the context ends, or the
// allowance is spent. It returns the outcome for the ledger. If upstream is an
// io.Closer it is closed on return, which ends the reading goroutine.
func Relay(ctx context.Context, upstream io.Reader, send func([]byte) error, keepAlive time.Duration, h Hooks) string {
	stop := make(chan struct{})
	defer close(stop)
	if c, ok := upstream.(io.Closer); ok {
		defer func() { _ = c.Close() }()
	}
	events := make(chan parsed)
	go func() {
		p := NewParser(upstream)
		for {
			e, err := p.Next()
			select {
			case events <- parsed{e, err}:
			case <-stop:
				return
			}
			if err != nil {
				return
			}
		}
	}()

	emit := func(name string, payload any) bool {
		data, err := json.Marshal(payload)
		if err != nil {
			return false
		}
		var buf bytes.Buffer
		if WriteEvent(&buf, Event{Name: name, Data: data}) != nil {
			return false
		}
		return send(buf.Bytes()) == nil
	}
	// finish sends the closing error and done pair.
	finish := func(code, message, reason string) {
		if emit(EventError, errorPayload{code, message}) {
			emit(EventDone, donePayload{reason})
		}
	}

	if keepAlive <= 0 {
		keepAlive = time.Hour
	}
	timer := time.NewTimer(keepAlive)
	defer timer.Stop()
	resetTimer := func() {
		if !timer.Stop() {
			select {
			case <-timer.C:
			default:
			}
		}
		timer.Reset(keepAlive)
	}

	sawError := false
	for {
		if err := ctx.Err(); err != nil {
			return endedByContext(err, finish)
		}
		select {
		case <-ctx.Done():
			return endedByContext(ctx.Err(), finish)
		case <-timer.C:
			var buf bytes.Buffer
			_ = WriteComment(&buf, "keep-alive")
			if send(buf.Bytes()) != nil {
				return store.OutcomeCancelled
			}
			timer.Reset(keepAlive)
		case p := <-events:
			if p.err != nil {
				if ctx.Err() != nil {
					return endedByContext(ctx.Err(), finish)
				}
				finish("stream_lost", "The answer was cut off.", "error")
				return store.OutcomeError
			}
			if !knownEvents[p.ev.Name] {
				continue
			}
			payload, ok := decode(p.ev)
			if !ok {
				continue
			}
			switch p.ev.Name {
			case EventMeta:
				if fields, isObject := payload.(map[string]any); isObject && h.RequestID != "" {
					fields["request_id"] = h.RequestID
				}
			case EventUsage:
				u := payload.(Usage)
				if h.OnUsage != nil && h.OnUsage(u) {
					if !emit(EventUsage, u) {
						return store.OutcomeCancelled
					}
					finish("assistant_budget", "This answer used up your allowance.", "limit_units")
					return store.OutcomeBudget
				}
			case EventCard:
				c := payload.(CardEvent)
				if h.OnCard == nil {
					continue
				}
				var keep bool
				if c, keep = h.OnCard(c); !keep {
					continue
				}
				payload = c
			case EventError:
				sawError = true
			}
			if !emit(p.ev.Name, payload) {
				return store.OutcomeCancelled
			}
			resetTimer()
			if p.ev.Name == EventDone {
				if sawError {
					return store.OutcomeError
				}
				return store.OutcomeDone
			}
		}
	}
}

func endedByContext(err error, finish func(code, message, reason string)) string {
	if errors.Is(err, context.DeadlineExceeded) {
		finish("timeout", "The answer took too long.", "limit_time")
		return store.OutcomeTimeout
	}
	return store.OutcomeCancelled
}

// decode parses a known event's payload into a value that is safe to re-encode.
func decode(e Event) (any, bool) {
	var target any
	switch e.Name {
	case EventUsage:
		target = new(Usage)
	case EventCard:
		target = new(CardEvent)
	default:
		var v any
		dec := json.NewDecoder(bytes.NewReader(e.Data))
		dec.UseNumber()
		if dec.Decode(&v) != nil || dec.More() {
			return nil, false
		}
		return v, true
	}
	if json.Unmarshal(e.Data, target) != nil {
		return nil, false
	}
	switch t := target.(type) {
	case *Usage:
		return *t, true
	default:
		return *target.(*CardEvent), true
	}
}
