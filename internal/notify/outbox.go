package notify

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"strconv"
	"strings"
	"time"

	"github.com/rcss-labs/yumdrake/internal/store"
)

// Enqueue renders e and adds it to the outbox in tx, so the message exists
// exactly when the transition that caused it does. An empty channel (a job
// without notify.slack) does nothing, and a run gets at most one message per
// kind.
func Enqueue(ctx context.Context, tx store.DBTX, channel string, e Event, publicURL string, now time.Time) error {
	if channel == "" {
		return nil
	}
	payload, err := json.Marshal(Compose(e, publicURL))
	if err != nil {
		return fmt.Errorf("render notification: %w", err)
	}
	return store.EnqueueNotification(ctx, tx, store.Notification{
		RunID: e.Run.ID, Kind: e.Kind, Channel: channel, Payload: payload, NextAttemptAt: now, CreatedAt: now,
	})
}

// KindBreakGlassSignIn is the kind of the message that tells people a local
// (break-glass) account signed in. It is not about a run.
const KindBreakGlassSignIn = "break_glass_sign_in"

// EnqueueBreakGlassSignIn adds one message per channel saying who signed in with
// a local account and when. The email is escaped for Slack like every other
// value.
func EnqueueBreakGlassSignIn(ctx context.Context, db store.DBTX, channels []string, email string, at time.Time) error {
	payload, err := json.Marshal(struct {
		Text string `json:"text"`
	}{fmt.Sprintf("Break-glass sign-in: %s signed in with a local account at %s.", slackEscape(email), at.UTC().Format("2006-01-02 15:04:05 UTC"))})
	if err != nil {
		return fmt.Errorf("render notification: %w", err)
	}
	for _, channel := range channels {
		if err := store.EnqueueNotification(ctx, db, store.Notification{
			Kind: KindBreakGlassSignIn, Channel: channel, Payload: payload, NextAttemptAt: at, CreatedAt: at,
		}); err != nil {
			return err
		}
	}
	return nil
}

// KindScheduleRefused is the kind of the message that tells people a schedule
// was due but its run could not be started. It is not about a run.
const KindScheduleRefused = "schedule_refused"

// EnqueueScheduleRefused adds a message to the channel saying the schedule could
// not start its run and why. An empty channel (a job without notify.slack) does
// nothing. The name and the reason are escaped for Slack like every other value.
func EnqueueScheduleRefused(ctx context.Context, db store.DBTX, channel, scheduleName, reason string, at time.Time) error {
	if channel == "" {
		return nil
	}
	payload, err := json.Marshal(struct {
		Text string `json:"text"`
	}{fmt.Sprintf("Scheduled run %s could not start: %s", slackEscape(scheduleName), slackEscape(reason))})
	if err != nil {
		return fmt.Errorf("render notification: %w", err)
	}
	return store.EnqueueNotification(ctx, db, store.Notification{
		Kind: KindScheduleRefused, Channel: channel, Payload: payload, NextAttemptAt: at, CreatedAt: at,
	})
}

// KindStepMessagePrefix starts the kind of a message a slack-message step
// posts. The rest of the kind is the step and a hash of the channel and the
// text, so legs of one step whose filled-in message is the same share one
// message, because a run has at most one notification per kind.
const KindStepMessagePrefix = "step_message:"

// EnqueueStepMessage adds the message of a slack-message step: text, a newline
// and the run's link. The text is posted as it stands; the plan already
// escaped the values filled into it. Queuing a message the run already has
// (same step, channel and text) does nothing.
func EnqueueStepMessage(ctx context.Context, tx store.DBTX, runID, stepID int64, channel, text, publicURL string, now time.Time) error {
	sum := sha256.Sum256([]byte(channel + "\x00" + text))
	kind := fmt.Sprintf("%s%d:%s", KindStepMessagePrefix, stepID, hex.EncodeToString(sum[:8]))
	body := fmt.Sprintf("%s\n%s/runs/%d", text, strings.TrimRight(publicURL, "/"), runID)
	payload, err := json.Marshal(Message{Text: body})
	if err != nil {
		return fmt.Errorf("render notification: %w", err)
	}
	return store.EnqueueNotification(ctx, tx, store.Notification{
		RunID: runID, Kind: kind, Channel: channel, Payload: payload, NextAttemptAt: now, CreatedAt: now,
	})
}

// KindTerraDuckTelApprovedOutsidePrefix starts the kind of the alert that a
// terraducktel-apply run was approved in TerraDuckTel instead of Yumdrake. The
// rest is the leg's id, so each leg alerts once (a run has at most one
// notification per kind).
const KindTerraDuckTelApprovedOutsidePrefix = "terraducktel_approved_outside:"

// EnqueueTerraDuckTelApprovedOutside adds the alert for a leg whose TerraDuckTel
// run was approved there by approver. Queuing it again for the same leg does
// nothing. An empty channel does nothing.
func EnqueueTerraDuckTelApprovedOutside(ctx context.Context, tx store.DBTX, runID, legID int64, step, approver, channel, publicURL string, now time.Time) error {
	if channel == "" {
		return nil
	}
	text := fmt.Sprintf("Run #%d, step %s: the TerraDuckTel run was approved in TerraDuckTel by %s, not through Yumdrake.\n%s/runs/%d",
		runID, slackEscape(step), slackEscape(approver), strings.TrimRight(publicURL, "/"), runID)
	payload, err := json.Marshal(Message{Text: text})
	if err != nil {
		return fmt.Errorf("render notification: %w", err)
	}
	return store.EnqueueNotification(ctx, tx, store.Notification{
		RunID: runID, Kind: KindTerraDuckTelApprovedOutsidePrefix + strconv.FormatInt(legID, 10), Channel: channel,
		Payload: payload, NextAttemptAt: now, CreatedAt: now,
	})
}

// KindSecretRotation is the kind of a reminder to rotate a secret. It is not
// about a run.
const KindSecretRotation = "secret_rotation"

// EnqueueSecretReminder adds the reminder r to the outbox for r.Owner: the
// secret's label and name, the rotate-by date, how far away it is, and a link
// to the Secrets page. Never the ARN or a value. Label and name are escaped
// for Slack.
func EnqueueSecretReminder(ctx context.Context, db store.DBTX, r store.SecretReminder, publicURL string, now time.Time) error {
	payload, err := json.Marshal(Message{Text: secretReminderText(r, publicURL, now)})
	if err != nil {
		return fmt.Errorf("render notification: %w", err)
	}
	return store.EnqueueNotification(ctx, db, store.Notification{
		Kind: KindSecretRotation, Channel: r.Owner, Payload: payload, NextAttemptAt: now, CreatedAt: now,
	})
}

// secretReminderText is the message for r at now: days are counted between
// UTC dates, so the wording does not depend on the hour.
func secretReminderText(r store.SecretReminder, publicURL string, now time.Time) string {
	n := now.UTC()
	today := time.Date(n.Year(), n.Month(), n.Day(), 0, 0, 0, 0, time.UTC)
	due := time.Date(r.RotateBy.Year(), r.RotateBy.Month(), r.RotateBy.Day(), 0, 0, 0, 0, time.UTC)
	date := due.Format("2006-01-02")
	link := strings.TrimRight(publicURL, "/") + "/secrets"
	who := fmt.Sprintf("Secret %s (%s)", slackEscape(r.Label), slackEscape(r.Name))
	days := int(due.Sub(today).Hours() / 24)
	switch {
	case days < 0:
		return fmt.Sprintf("%s is overdue for rotation: it was due on %s. %s", who, date, link)
	case days == 0:
		return fmt.Sprintf("%s should be rotated by %s, today. %s", who, date, link)
	case days == 1:
		return fmt.Sprintf("%s should be rotated by %s, in 1 day. %s", who, date, link)
	default:
		return fmt.Sprintf("%s should be rotated by %s, in %d days. %s", who, date, days, link)
	}
}
