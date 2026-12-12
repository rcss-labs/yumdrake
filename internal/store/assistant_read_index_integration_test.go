//go:build integration

package store

import (
	"context"
	"encoding/json"
	"fmt"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/pgxpool"
)

const (
	assistantReadAuditRows = 10000
	assistantReadIndex     = "audit_log_assistant_read_request_idx"
	assistantReadAtIndex   = "audit_log_assistant_read_at_idx"
)

// planCapturingQuerier is a DBTX for one transaction. Before each Query it
// explains the statement and records the indexes the planner would use on
// audit_log and whether it would scan the whole table. Then it runs the
// statement for real.
type planCapturingQuerier struct {
	tx      pgx.Tx
	indexes map[string]bool
	seqScan bool
	plans   []string
}

func (q *planCapturingQuerier) Exec(ctx context.Context, sql string, args ...any) (pgconn.CommandTag, error) {
	return q.tx.Exec(ctx, sql, args...)
}

func (q *planCapturingQuerier) QueryRow(ctx context.Context, sql string, args ...any) pgx.Row {
	return q.tx.QueryRow(ctx, sql, args...)
}

func (q *planCapturingQuerier) Begin(ctx context.Context) (pgx.Tx, error) {
	return q.tx.Begin(ctx)
}

func (q *planCapturingQuerier) Query(ctx context.Context, sql string, args ...any) (pgx.Rows, error) {
	var raw []byte
	if err := q.tx.QueryRow(ctx, "EXPLAIN (FORMAT JSON) "+sql, args...).Scan(&raw); err != nil {
		return nil, fmt.Errorf("explain: %w", err)
	}
	q.plans = append(q.plans, string(raw))
	var plans []struct{ Plan map[string]any }
	if err := json.Unmarshal(raw, &plans); err != nil {
		return nil, fmt.Errorf("plan json: %w", err)
	}
	for _, p := range plans {
		q.record(p.Plan, "")
	}
	return q.tx.Query(ctx, sql, args...)
}

// record walks one plan node. A Bitmap Index Scan has no relation of its own;
// it belongs to the Bitmap Heap Scan above it, so the relation is inherited by
// bitmap nodes only; any other child (a subplan, say) starts with none.
func (q *planCapturingQuerier) record(node map[string]any, relation string) {
	kind, _ := node["Node Type"].(string)
	switch kind {
	case "Bitmap Index Scan", "BitmapAnd", "BitmapOr":
	default:
		relation = ""
	}
	if rel, _ := node["Relation Name"].(string); rel != "" {
		relation = rel
	}
	if relation == "audit_log" {
		if name, _ := node["Index Name"].(string); name != "" {
			q.indexes[name] = true
		}
		if kind == "Seq Scan" {
			q.seqScan = true
		}
	}
	kids, _ := node["Plans"].([]any)
	for _, k := range kids {
		if m, ok := k.(map[string]any); ok {
			q.record(m, relation)
		}
	}
}

func (q *planCapturingQuerier) reset() {
	q.indexes = map[string]bool{}
	q.seqScan = false
	q.plans = nil
}

// assertPlan fails unless the planner would use every index in want on
// audit_log and never scan the whole table. It prints the plans on failure.
func (q *planCapturingQuerier) assertPlan(t *testing.T, want ...string) {
	t.Helper()
	for _, name := range want {
		if !q.indexes[name] {
			t.Errorf("plan does not use index %s; indexes used on audit_log: %v\nplans: %v", name, q.indexes, q.plans)
		}
	}
	if q.seqScan {
		t.Errorf("plan has a Seq Scan on audit_log\nplans: %v", q.plans)
	}
}

// seedAssistantReadAudit writes assistantReadAuditRows audit rows from start on,
// all inside the test period: half are run.start, half assistant.read. Like a
// real log, most reads belong to requests that are not on the activity page
// (500 other ids); one read in a hundred points at one of requests. Then it
// refreshes the planner statistics.
//
// The shape matters: when every read in the period belongs to the page, as in
// an earlier version of this fixture, scanning the at index over the period is
// as cheap as looking up the page's requests, and PostgreSQL 19 picks it. In
// production the period holds every request's reads and the page at most 500
// ids, so the request index is the one that keeps the activity page fast.
func seedAssistantReadAudit(t *testing.T, pool *pgxpool.Pool, start time.Time, requests []string) {
	t.Helper()
	ctx := context.Background()
	if _, err := pool.Exec(ctx, `INSERT INTO audit_log (at, actor, action, target_type, target_id, detail)
SELECT $1::timestamptz + g * interval '1 second', 'tester',
       CASE WHEN g % 2 = 0 THEN 'assistant.read' ELSE 'run.start' END,
       'assistant_request', '',
       CASE WHEN g % 200 = 0
            THEN jsonb_build_object('request', ($2::text[])[1 + (g / 200) % cardinality($2::text[])],
                                    'route', '/route-' || (g % 3))
            WHEN g % 2 = 0
            THEN jsonb_build_object('request', 'unpaged-' || (g % 1000),
                                    'route', '/route-' || (g % 3))
       END
FROM generate_series(1, $3) g`, start, requests, assistantReadAuditRows); err != nil {
		t.Fatalf("seed audit_log: %v", err)
	}
	if _, err := pool.Exec(ctx, `ANALYZE audit_log`); err != nil {
		t.Fatalf("analyze audit_log: %v", err)
	}
}

func TestAssistantReadQueriesUseTheirIndexes(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	pool := newPool(t)
	ada := activityTestUser(t, pool, "read-index-ada@example.com", "Read Index Ada")
	day := time.Date(2034, 5, 10, 0, 0, 0, 0, time.UTC)
	insertActivityRequest(t, pool, activityRequest(activityFromDay, ada, day, OutcomeDone))
	insertActivityRequest(t, pool, activityRequest(activityErrorReq, ada, day.Add(time.Hour), OutcomeError))
	seedAssistantReadAudit(t, pool, day, []string{activityFromDay, activityErrorReq})

	tx, err := pool.Begin(ctx)
	if err != nil {
		t.Fatalf("Begin: %v", err)
	}
	t.Cleanup(func() { _ = tx.Rollback(context.Background()) })
	// On a few thousand rows the planner rightly prefers a sequential scan, so
	// the test turns it off to ask the question it cares about: does an index
	// match the query's predicate? With no matching index the planner still
	// falls back to a sequential scan or the primary key, and the test fails.
	if _, err := tx.Exec(ctx, "SET LOCAL enable_seqscan = off"); err != nil {
		t.Fatalf("SET LOCAL enable_seqscan: %v", err)
	}
	q := &planCapturingQuerier{tx: tx}
	period := AssistantPeriod{From: day, To: day.Add(24 * time.Hour), Zone: "UTC"}

	t.Run("activity reads per request", func(t *testing.T) {
		q.reset()
		if _, err := ListAssistantActivity(ctx, q, AssistantActivityFilter{From: period.From, To: period.To, Limit: 100}); err != nil {
			t.Fatalf("ListAssistantActivity: %v", err)
		}
		q.assertPlan(t, assistantReadIndex)
	})

	t.Run("usage reads by route", func(t *testing.T) {
		q.reset()
		if _, err := AssistantReadsByRoute(ctx, q, period); err != nil {
			t.Fatalf("AssistantReadsByRoute: %v", err)
		}
		q.assertPlan(t, assistantReadAtIndex)
	})
}
