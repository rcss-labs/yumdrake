package engine

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"
	"time"

	"github.com/rcss-labs/yumdrake/internal/store"
)

// LegSkip is a pending leg to skip and the reason that stays on it.
type LegSkip struct {
	LegID  int64
	Reason string
}

// BatchStop is the run log line for one step whose later waves were skipped
// because an earlier wave did not succeed, and the legs it skipped: Advance
// writes the line only when at least one of them moved.
type BatchStop struct {
	Step   string
	LegIDs []int64
	Line   string
}

// batchSkipped is a skipped leg with the wave and service the log line names.
type batchSkipped struct {
	Batch   int
	Service string
}

// batchStopLine words the run log line for a stopped step from the reason its
// legs were skipped with ("not started: batch 2 of 4 did not succeed (api
// failed)") and the legs, in leg order.
func batchStopLine(step, reason string, skipped []batchSkipped) string {
	var waves, services []string
	seen := map[int]bool{}
	for _, s := range skipped {
		if !seen[s.Batch] {
			seen[s.Batch] = true
			waves = append(waves, fmt.Sprint(s.Batch))
		}
		services = append(services, s.Service)
	}
	which := "Batch " + waves[0] + " is"
	if len(waves) > 1 {
		which = "Batches " + strings.Join(waves[:len(waves)-1], ", ") + " and " + waves[len(waves)-1] + " are"
	}
	return fmt.Sprintf("Step %s: %s. %s not started: %s.",
		step, strings.TrimPrefix(reason, "not started: "), which, strings.Join(services, ", "))
}

// batchStops collects the legs skipped by a stopped wave, per step in the order
// the steps are first met.
type batchStops struct {
	skips  []LegSkip
	steps  []string
	byStep map[string]*batchStopOfStep
}

type batchStopOfStep struct {
	reason  string
	legIDs  []int64
	skipped []batchSkipped
}

func (b *batchStops) add(step string, l store.Leg, reason string) {
	if b.byStep == nil {
		b.byStep = map[string]*batchStopOfStep{}
	}
	s, ok := b.byStep[step]
	if !ok {
		s = &batchStopOfStep{reason: reason}
		b.byStep[step] = s
		b.steps = append(b.steps, step)
	}
	b.skips = append(b.skips, LegSkip{LegID: l.ID, Reason: reason})
	s.legIDs = append(s.legIDs, l.ID)
	s.skipped = append(s.skipped, batchSkipped{Batch: l.Batch, Service: l.Service})
}

// lines gives the stop of each step; nil when no leg was skipped.
func (b *batchStops) lines() []BatchStop {
	var out []BatchStop
	for _, name := range b.steps {
		s := b.byStep[name]
		out = append(out, BatchStop{Step: name, LegIDs: s.legIDs, Line: batchStopLine(name, s.reason, s.skipped)})
	}
	return out
}

// skipStoppedBatchLegs skips the legs d says an earlier wave stopped, with the
// reason, and writes each stopped step's run log line when at least one of its
// legs moved: a leg another orchestrator already skipped (or started) is left
// alone, so the line is written once.
func skipStoppedBatchLegs(ctx context.Context, tx store.DBTX, runID int64, d Decision, now time.Time) error {
	skips := slices.Clone(d.LegSkips)
	slices.SortFunc(skips, func(a, b LegSkip) int { return int(a.LegID - b.LegID) })
	moved := map[int64]bool{}
	for _, s := range skips {
		err := store.SkipLeg(ctx, tx, s.LegID, s.Reason, now)
		if errors.Is(err, store.ErrLegMoved) {
			continue
		}
		if err != nil {
			return err
		}
		moved[s.LegID] = true
	}
	for _, stop := range d.BatchStops {
		if !slices.ContainsFunc(stop.LegIDs, func(id int64) bool { return moved[id] }) {
			continue
		}
		if err := store.AppendRunLine(ctx, tx, runID, "info", stop.Line, now); err != nil {
			return err
		}
	}
	return nil
}

// DatabaseNow is the database's current time: the clock that stamps the finish
// of a leg a runner ended, which the batch wait counts from.
func DatabaseNow(ctx context.Context, db store.DBTX) (time.Time, error) {
	var now time.Time
	if err := db.QueryRow(ctx, "SELECT clock_timestamp()").Scan(&now); err != nil {
		return time.Time{}, fmt.Errorf("read the database clock: %w", err)
	}
	return now, nil
}

// databaseNow is the time the batch wait is judged on: the database's, or the
// engine's own clock when one was given (tests).
func (e *Engine) databaseNow(ctx context.Context, tx store.DBTX) (time.Time, error) {
	if !e.dbClock {
		return e.now(), nil
	}
	return DatabaseNow(ctx, tx)
}
