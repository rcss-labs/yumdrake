package store

import (
	"context"
	"fmt"
	"time"
)

// LogLine is one line of a run's log. LegID 0 marks a line the orchestrator
// wrote about the run itself.
type LogLine struct {
	RunID, LegID int64
	Seq          int64
	At           time.Time
	Level, Text  string // Level: "info" | "ok" | "warn" | "error"
}

// AppendRunLine adds a run-level line (leg 0) numbered after the highest one.
// The caller holds the run row lock (LockRun), which serializes appenders;
// without it two callers could pick the same number and one would fail with
// ErrDuplicate.
func AppendRunLine(ctx context.Context, tx DBTX, runID int64, level, text string, at time.Time) error {
	_, err := tx.Exec(ctx,
		`INSERT INTO log_lines (run_id, leg_id, seq, at, level, text)
		 SELECT $1, 0, coalesce(max(seq), 0) + 1, $2, $3, $4 FROM log_lines WHERE run_id = $1 AND leg_id = 0`,
		runID, dbTime(at), level, text)
	if err != nil {
		return fmt.Errorf("append run line: %w", mapError(err))
	}
	return nil
}

// InsertLogLines stores lines in one statement. A line whose (run, leg, seq)
// is already stored is dropped, so a repeated batch never duplicates.
func InsertLogLines(ctx context.Context, db DBTX, lines []LogLine) error {
	if len(lines) == 0 {
		return nil
	}
	runIDs := make([]int64, len(lines))
	legIDs := make([]int64, len(lines))
	seqs := make([]int64, len(lines))
	ats := make([]time.Time, len(lines))
	levels := make([]string, len(lines))
	texts := make([]string, len(lines))
	for i, l := range lines {
		runIDs[i], legIDs[i], seqs[i], ats[i], levels[i], texts[i] = l.RunID, l.LegID, l.Seq, dbTime(l.At), l.Level, l.Text
	}
	_, err := db.Exec(ctx,
		`INSERT INTO log_lines (run_id, leg_id, seq, at, level, text)
		 SELECT * FROM unnest($1::bigint[], $2::bigint[], $3::bigint[], $4::timestamptz[], $5::text[], $6::text[])
		 ON CONFLICT (run_id, leg_id, seq) DO NOTHING`,
		runIDs, legIDs, seqs, ats, levels, texts)
	if err != nil {
		return fmt.Errorf("insert log lines: %w", mapError(err))
	}
	return nil
}

// MaxLogSeq returns the highest stored sequence for (run, leg), 0 when none.
func MaxLogSeq(ctx context.Context, db DBTX, runID, legID int64) (int64, error) {
	var max int64
	err := db.QueryRow(ctx, "SELECT coalesce(max(seq), 0) FROM log_lines WHERE run_id = $1 AND leg_id = $2", runID, legID).Scan(&max)
	if err != nil {
		return 0, fmt.Errorf("max log seq: %w", mapError(err))
	}
	return max, nil
}

// AppendLegLine adds a line to a leg's log, numbered after the highest one. The
// caller holds the leg's row (it has just updated it in the same transaction),
// which keeps a runner's log writer, whose inserts lock the leg row FOR SHARE,
// from numbering the same line at the same time.
func AppendLegLine(ctx context.Context, tx DBTX, runID, legID int64, level, text string, at time.Time) error {
	_, err := tx.Exec(ctx,
		`INSERT INTO log_lines (run_id, leg_id, seq, at, level, text)
		 SELECT $1, $2, coalesce(max(seq), 0) + 1, $3, $4, $5 FROM log_lines WHERE run_id = $1 AND leg_id = $2`,
		runID, legID, dbTime(at), level, text)
	if err != nil {
		return fmt.Errorf("append leg line: %w", mapError(err))
	}
	return nil
}

// LastLogAtByLeg returns, for each leg of the run that has written a log line,
// the time of its newest line. A leg that has written none is not in the map.
func LastLogAtByLeg(ctx context.Context, db DBTX, runID int64) (map[int64]time.Time, error) {
	rows, err := db.Query(ctx, `SELECT leg_id, max(at) FROM log_lines WHERE run_id = $1 AND leg_id <> 0 GROUP BY leg_id`, runID)
	if err != nil {
		return nil, fmt.Errorf("last log time by leg: %w", mapError(err))
	}
	defer rows.Close()
	out := map[int64]time.Time{}
	for rows.Next() {
		var legID int64
		var at time.Time
		if err := rows.Scan(&legID, &at); err != nil {
			return nil, fmt.Errorf("last log time by leg: %w", mapError(err))
		}
		out[legID] = at.UTC()
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("last log time by leg: %w", mapError(err))
	}
	return out, nil
}
