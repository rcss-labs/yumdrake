package store

import (
	"context"
	"errors"
	"fmt"
	"sort"
	"time"

	"github.com/jackc/pgx/v5"
)

// notificationLease is how long a claimed notification belongs to its sender.
// A sender that dies after claiming leaves the row to be claimed again once
// the lease has run out.
const notificationLease = 2 * time.Minute

// Notification is one outgoing message in the outbox. A run has at most one
// per Kind.
type Notification struct {
	ID, RunID     int64
	Kind, Channel string
	Payload       []byte
	State         string // "pending" | "sent" | "failed"
	Attempts      int
	NextAttemptAt time.Time
	LastError     string
	CreatedAt     time.Time
	SentAt        *time.Time
}

// run_id is NULL for a notification that is not about a run; RunID is 0 then.
const notificationColumns = `id, coalesce(run_id, 0), kind, channel, payload, state, attempts, next_attempt_at, last_error, created_at, sent_at`

func scanNotification(r rowScanner) (Notification, error) {
	var n Notification
	err := r.Scan(&n.ID, &n.RunID, &n.Kind, &n.Channel, &n.Payload, &n.State, &n.Attempts, &n.NextAttemptAt, &n.LastError, &n.CreatedAt, &n.SentAt)
	return n, err
}

// EnqueueNotification adds a pending message in the caller's transaction, so
// it exists exactly when the state change that caused it does. It silently
// does nothing when the run already has a message of that Kind. A zero
// NextAttemptAt or CreatedAt means now.
func EnqueueNotification(ctx context.Context, tx DBTX, n Notification) error {
	var next, created any
	if !n.NextAttemptAt.IsZero() {
		next = dbTime(n.NextAttemptAt)
	}
	if !n.CreatedAt.IsZero() {
		created = dbTime(n.CreatedAt)
	}
	payload := n.Payload
	if payload == nil {
		payload = []byte{} // a nil slice would be written as NULL
	}
	_, err := tx.Exec(ctx,
		`INSERT INTO notifications (run_id, kind, channel, payload, next_attempt_at, created_at)
		 VALUES (nullif($1::bigint, 0), $2, $3, $4, coalesce($5::timestamptz, now()), coalesce($6::timestamptz, now()))
		 ON CONFLICT (run_id, kind) DO NOTHING`,
		n.RunID, n.Kind, n.Channel, payload, next, created)
	if err != nil {
		return fmt.Errorf("enqueue notification: %w", mapError(err))
	}
	return nil
}

// ClaimDueNotifications returns up to limit pending notifications whose
// NextAttemptAt is not after now, oldest (lowest id) first, and claims them
// for notificationLease. A notification is never returned while an earlier
// (lower id) one of the same run is still pending, whether that one is due,
// waiting for a retry or in flight, so a run's messages go out in order. A
// failed (given up) or sent message does not hold back later ones.
//
// What is guaranteed. The rows are chosen with FOR UPDATE SKIP LOCKED, but
// that lock lasts only until db's transaction ends:
//   - db is a transaction: concurrent claimers skip the rows until it commits
//     or rolls back, so a sender that claims, posts and marks inside one
//     transaction needs nothing more.
//   - db is a pool: each call is its own statement and the row lock is gone
//     when it returns, so the lock alone would let a second sender claim the
//     same rows. The claim therefore also pushes claimed_until forward in the
//     same statement and rows with an unexpired claim are not returned. Two
//     concurrent senders never get the same row until the lease (a couple of
//     minutes) has run out; that only happens if the first sender died or
//     stalled, in which case the message is tried again. MarkNotificationSent
//     and MarkNotificationRetry release the claim.
//
// Delivery is therefore at least once, never concurrent while a lease holds.
// Audit deliveries (kind "audit:") are not Slack messages and are never
// returned here; ClaimDueAudit claims them.
func ClaimDueNotifications(ctx context.Context, db DBTX, now time.Time, limit int) ([]Notification, error) {
	return claimDue(ctx, db, now, limit, queueSlack)
}

// ClaimDueWebhooks is ClaimDueNotifications for the webhook calls (rows whose
// kind starts with "webhook:"). Webhook calls and Slack messages are two
// queues: neither holds back the other, and a call that keeps failing delays
// nothing but the later calls of its own run. Audit deliveries are excluded
// here too; ClaimDueAudit claims them.
func ClaimDueWebhooks(ctx context.Context, db DBTX, now time.Time, limit int) ([]Notification, error) {
	return claimDue(ctx, db, now, limit, queueWebhook)
}

// ClaimDueMarkers is ClaimDueNotifications for the deploy markers (rows whose
// kind starts with "marker:"), a queue of its own. Markers have no order: a
// pending marker of a run does not hold back another of the same run, and a
// Slack message or webhook call never holds back a marker.
func ClaimDueMarkers(ctx context.Context, db DBTX, now time.Time, limit int) ([]Notification, error) {
	return claimDue(ctx, db, now, limit, queueMarker)
}

// outboxQueue says which of the three queues of the outbox a sender works.
type outboxQueue string

const (
	queueSlack   outboxQueue = "slack"
	queueWebhook outboxQueue = "webhook"
	queueMarker  outboxQueue = "marker"
)

// queueOf is the SQL that classifies a row's kind, written with the alias of
// the row; its value is one of the outboxQueue constants, or "audit" for an
// audit delivery, which none of these senders takes (ClaimDueAudit does).
func queueOf(alias string) string {
	return `(CASE WHEN ` + alias + `kind LIKE 'webhook:%' THEN 'webhook' WHEN ` + alias + `kind LIKE 'marker:%' THEN 'marker' WHEN ` + alias + `kind LIKE 'audit:%' THEN 'audit' ELSE 'slack' END)`
}

func claimDue(ctx context.Context, db DBTX, now time.Time, limit int, queue outboxQueue) ([]Notification, error) {
	if limit < 1 {
		return []Notification{}, nil
	}
	now = dbTime(now)
	rows, err := db.Query(ctx,
		`WITH picked AS MATERIALIZED (
		     SELECT n.id FROM notifications n
		     WHERE n.state = 'pending' AND n.next_attempt_at <= $1
		       AND `+queueOf("n.")+` = $4
		       AND (n.claimed_until IS NULL OR n.claimed_until <= $1)
		       AND ($4::text = 'marker' OR NOT EXISTS (SELECT 1 FROM notifications earlier
		                       WHERE earlier.run_id = n.run_id AND earlier.id < n.id AND earlier.state = 'pending'
		                         AND `+queueOf("earlier.")+` = $4))
		     ORDER BY n.id LIMIT $2
		     FOR UPDATE SKIP LOCKED)
		 UPDATE notifications SET claimed_until = $3
		 WHERE id IN (SELECT id FROM picked)
		   AND state = 'pending' AND (claimed_until IS NULL OR claimed_until <= $1)
		 RETURNING `+notificationColumns, now, limit, now.Add(notificationLease), string(queue))
	if err != nil {
		return nil, fmt.Errorf("claim notifications: %w", mapError(err))
	}
	defer rows.Close()
	claimed := []Notification{}
	for rows.Next() {
		n, err := scanNotification(rows)
		if err != nil {
			return nil, fmt.Errorf("claim notifications: %w", mapError(err))
		}
		claimed = append(claimed, n)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("claim notifications: %w", mapError(err))
	}
	sort.Slice(claimed, func(i, j int) bool { return claimed[i].ID < claimed[j].ID }) // RETURNING has no order
	return claimed, nil
}

// The Mark functions only touch a pending message. A sender that stalled past
// its lease and finds the message already settled by another sender must not
// overwrite that result, so for a message that is not pending they change
// nothing and return ErrNotFound, as for an unknown id.

// MarkNotificationSent records a delivered message and releases its claim.
// ErrNotFound for an unknown id or a message that is no longer pending.
func MarkNotificationSent(ctx context.Context, db DBTX, id int64, at time.Time) error {
	tag, err := db.Exec(ctx,
		`UPDATE notifications SET state = 'sent', sent_at = $2, claimed_until = NULL, last_error = ''
		 WHERE id = $1 AND state = 'pending'`,
		id, dbTime(at))
	if err != nil {
		return fmt.Errorf("mark notification sent: %w", mapError(err))
	}
	if tag.RowsAffected() == 0 {
		return fmt.Errorf("mark notification sent: %w", ErrNotFound)
	}
	return nil
}

// MarkNotificationRetry records a failed attempt (Attempts goes up by one) and
// releases the claim. With failed false the message stays pending and is tried
// again at next; with failed true it is given up on (state "failed") and no
// longer holds back later messages of its run. ErrNotFound for an unknown id
// or a message that is no longer pending. A given-up message gets failed_at =
// next, so pass the current time as next when failed is true.
func MarkNotificationRetry(ctx context.Context, db DBTX, id int64, lastError string, next time.Time, failed bool) error {
	state := "pending"
	var failedAt *time.Time
	if failed {
		state = "failed"
		failedAt = dbTimePtr(&next)
	}
	// A given-up message adds to notification_failures in the same statement.
	var updated int
	err := db.QueryRow(ctx,
		`WITH upd AS (
			UPDATE notifications SET state = $2, attempts = attempts + 1, last_error = $3, next_attempt_at = $4, claimed_until = NULL,
				failed_at = $5
			WHERE id = $1 AND state = 'pending'
			RETURNING id
		), ins AS (
			INSERT INTO metric_totals (name, value) SELECT '`+TotalNotificationFailures+`', 1 FROM upd WHERE $6::boolean
			ON CONFLICT (name, kind, state, environment, le) DO UPDATE SET value = metric_totals.value + EXCLUDED.value
		)
		SELECT count(*) FROM upd`, id, state, lastError, dbTime(next), failedAt, failed).Scan(&updated)
	if err != nil {
		return fmt.Errorf("mark notification retry: %w", mapError(err))
	}
	if updated == 0 {
		return fmt.Errorf("mark notification retry: %w", ErrNotFound)
	}
	return nil
}

// DeferNotification releases a claim and moves the next attempt to next
// without counting an attempt: for a message that could not be tried (no Slack
// connection) or whose try was cut short (shutdown). ErrNotFound for an
// unknown id or a message that is no longer pending.
func DeferNotification(ctx context.Context, db DBTX, id int64, next time.Time) error {
	tag, err := db.Exec(ctx,
		`UPDATE notifications SET next_attempt_at = $2, claimed_until = NULL WHERE id = $1 AND state = 'pending'`,
		id, dbTime(next))
	if err != nil {
		return fmt.Errorf("defer notification: %w", mapError(err))
	}
	if tag.RowsAffected() == 0 {
		return fmt.Errorf("defer notification: %w", ErrNotFound)
	}
	return nil
}

// ExpireStaleNotifications gives up on pending messages created before
// createdBefore (and not being posted right now at now), recording reason as
// their error, and returns how many it ended. Without it a long Slack outage
// would leave a backlog that grows without bound. Audit deliveries are never
// given up on, so they are not expired here.
func ExpireStaleNotifications(ctx context.Context, db DBTX, createdBefore, now time.Time, reason string) (int, error) {
	return expireStale(ctx, db, createdBefore, now, reason, queueSlack)
}

// ExpireStaleWebhooks is ExpireStaleNotifications for the webhook calls.
func ExpireStaleWebhooks(ctx context.Context, db DBTX, createdBefore, now time.Time, reason string) (int, error) {
	return expireStale(ctx, db, createdBefore, now, reason, queueWebhook)
}

// ExpireStaleMarkers is ExpireStaleNotifications for the deploy markers.
func ExpireStaleMarkers(ctx context.Context, db DBTX, createdBefore, now time.Time, reason string) (int, error) {
	return expireStale(ctx, db, createdBefore, now, reason, queueMarker)
}

func expireStale(ctx context.Context, db DBTX, createdBefore, now time.Time, reason string, queue outboxQueue) (int, error) {
	// The messages given up add to notification_failures in the same statement.
	var expired int
	err := db.QueryRow(ctx,
		`WITH upd AS (
			UPDATE notifications SET state = 'failed', last_error = $3, claimed_until = NULL, failed_at = $2
			WHERE state = 'pending' AND created_at < $1 AND (claimed_until IS NULL OR claimed_until <= $2)
			  AND `+queueOf("")+` = $4
			RETURNING id
		), ins AS (
			INSERT INTO metric_totals (name, value) SELECT '`+TotalNotificationFailures+`', count(*) FROM upd HAVING count(*) > 0
			ON CONFLICT (name, kind, state, environment, le) DO UPDATE SET value = metric_totals.value + EXCLUDED.value
		)
		SELECT count(*) FROM upd`,
		dbTime(createdBefore), dbTime(now), reason, string(queue)).Scan(&expired)
	if err != nil {
		return 0, fmt.Errorf("expire notifications: %w", mapError(err))
	}
	return expired, nil
}

// WebhookFailure is why the run's latest webhook call that was given up on did
// not arrive (its last error: a short safe code such as "HTTP 500"), and
// whether there is one. A call that will be tried again is not a failure yet.
func WebhookFailure(ctx context.Context, db DBTX, runID int64) (reason string, found bool, err error) {
	err = db.QueryRow(ctx,
		`SELECT last_error FROM notifications
		 WHERE run_id = $1 AND kind LIKE 'webhook:%' AND state = 'failed'
		 ORDER BY id DESC LIMIT 1`, runID).Scan(&reason)
	if errors.Is(err, pgx.ErrNoRows) {
		return "", false, nil
	}
	if err != nil {
		return "", false, fmt.Errorf("webhook failure: %w", mapError(err))
	}
	return reason, true, nil
}

// NotificationStats is for system health: how many messages are pending and
// failed, and when the oldest pending one was created (nil when none). Audit
// deliveries are not counted: they are a stream's lag, reported by its metric.
func NotificationStats(ctx context.Context, db DBTX) (pending, failed int, oldestPending *time.Time, err error) {
	err = db.QueryRow(ctx,
		`SELECT count(*) FILTER (WHERE state = 'pending'), count(*) FILTER (WHERE state = 'failed'),
		        min(created_at) FILTER (WHERE state = 'pending')
		 FROM notifications WHERE kind NOT LIKE 'audit:%'`).Scan(&pending, &failed, &oldestPending)
	if err != nil {
		return 0, 0, nil, fmt.Errorf("notification stats: %w", mapError(err))
	}
	return pending, failed, oldestPending, nil
}

// ProductionNotificationChannels lists, without repeats, the Slack channels of
// the jobs that can run in an environment labelled prod: the channels that
// already hear about production runs.
func ProductionNotificationChannels(ctx context.Context, db DBTX) ([]string, error) {
	rows, err := db.Query(ctx, `
SELECT DISTINCT last_good->>'slack_channel' AS channel FROM job_sources
WHERE last_good IS NOT NULL
  AND coalesce(last_good->>'slack_channel', '') <> ''
  AND last_good->'labels' ? 'prod'
ORDER BY channel`)
	if err != nil {
		return nil, fmt.Errorf("list production notification channels: %w", mapError(err))
	}
	defer rows.Close()
	out := []string{}
	for rows.Next() {
		var channel string
		if err := rows.Scan(&channel); err != nil {
			return nil, fmt.Errorf("scan production notification channel: %w", err)
		}
		out = append(out, channel)
	}
	return out, rows.Err()
}

// PruneNotifications deletes the sent and failed messages settled before
// olderThan whose run is finished (finished before olderThan and not waiting
// for reconciliation), or that belong to no run. Pending messages and messages
// of unfinished runs stay: HasNotification and the unique (run_id, kind) key
// dedupe messages, and a pruned row could be sent again. It returns how many
// it deleted.
func PruneNotifications(ctx context.Context, db DBTX, olderThan time.Time) (int, error) {
	tag, err := db.Exec(ctx,
		`DELETE FROM notifications n
		 WHERE n.state IN ('sent', 'failed')
		   AND coalesce(n.sent_at, n.failed_at, n.created_at) < $1
		   AND (n.run_id IS NULL OR EXISTS (
		         SELECT 1 FROM runs r
		         WHERE r.id = n.run_id AND r.finished_at < $1 AND r.state <> 'needs_reconciliation'))`,
		dbTime(olderThan))
	if err != nil {
		return 0, fmt.Errorf("prune notifications: %w", mapError(err))
	}
	return int(tag.RowsAffected()), nil
}

// HasNotification reports whether the run already has a message of the kind.
func HasNotification(ctx context.Context, db DBTX, runID int64, kind string) (bool, error) {
	var found bool
	if err := db.QueryRow(ctx, `SELECT EXISTS (SELECT 1 FROM notifications WHERE run_id = $1 AND kind = $2)`, runID, kind).Scan(&found); err != nil {
		return false, fmt.Errorf("has notification: %w", mapError(err))
	}
	return found, nil
}
