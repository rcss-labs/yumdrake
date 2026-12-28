package logs

import (
	"io"
	"log/slog"
	"testing"
	"time"
)

func TestQueuedCountsTheLinesWaitingForALeg(t *testing.T) {
	w := &Writer{
		now: time.Now, legs: map[int64]*legBuffer{}, maxQueued: 100,
		kick: make(chan struct{}, 1), log: slog.New(slog.NewTextHandler(io.Discard, nil)),
	}
	if got := w.Queued(7); got != 0 {
		t.Fatalf("Queued of an unknown leg = %d", got)
	}
	for i := 0; i < 3; i++ {
		if err := w.Write(1, 7, 1, "info", "line"); err != nil {
			t.Fatal(err)
		}
	}
	if got, other := w.Queued(7), w.Queued(8); got != 3 || other != 0 {
		t.Errorf("Queued = %d (leg 7), %d (leg 8)", got, other)
	}
}
