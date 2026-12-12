# Send a weekly digest to each team

A weekly digest is one Slack message per team that sums up the last 7 days of its runs: what shipped, what failed, what was restored, which steps are slow or flaky, and which runs found drift. The message is written by the assistant when you turn that on, and by a plain template otherwise. You set the day and the time for each team.

## Before you start

- Slack is set up: the bot token is stored in **Admin, Slack** and the bot is invited to the team's channel. See [Set up Slack notifications](set-up-slack-notifications.md).
- A job names the channel in `notify.slack`. A team is that channel, so it does not appear in the digest settings until a job names it.
- You have the `manage_connections` permission to set a digest.
- Optional: the assistant is on. No grant is needed for digests. See [Turn on the assistant](turn-on-the-assistant.md).

## Choose when each team gets its digest

1. Open **Admin, Weekly digests**. Each team that a job names is listed.
2. Choose the team and turn the digest **on**.
3. Set the **day of the week**, the **time** as `HH:MM` and the **time zone**, an IANA name such as `Europe/Berlin`.
4. Save.

To stop a team's digest, choose **Stop digests**. That removes the setting for the team.

A digest is never due before the moment its setting was last saved.

If the orchestrator was down at the due time, the digest is still sent up to 12 hours late. A digest that is later than that is skipped for that week.

## What the digest covers

Each digest covers the 7 days before the moment it is due, for the runs that belong to the team. A run belongs to the team when the job file it ran with named that channel. The slow and flaky steps cover the last 7 days counted in whole UTC days, as the step health report counts them.

The digest has these sections:

- **Shipped**: the deploy runs that succeeded, with their versions.
- **Failed**: the deploy runs that failed, partly succeeded or need reconciliation, with the failed step and its reason.
- **Restores**: the restore runs in the week that ran.
- **Slow steps**: the three steps with the highest 90th percentile duration, from the [step health report](find-flaky-steps.md) for the team.
- **Flaky steps**: the three steps that failed and then passed with nothing changed, the ones that cost the most time first.
- **Drift**: the runs whose revalidate step found that the targets had changed since planning.

Every run the digest names links to its run page. A week with no runs sends the header and the line "Nothing ran for this team this week."

A long digest keeps its footer and ends with a line saying how many lines were left out.

## What the digest says

With the template, the sections are plain lines built from the runs.

With the assistant, the assistant writes the summary from the same facts. It uses the fast model and has no tools: it cannot look anything up, and it sees only what the digest gives it. The assistant's text is escaped for Slack, so it cannot mention `@channel` or post its own links. Only `run <id>` of a run in the week becomes a link, to that run.

## Let the assistant write it

Turn on **Write it with the assistant** for a team. The assistant writes the digest only when the assistant itself is on, as set in [Turn on the assistant](turn-on-the-assistant.md).

The digest uses the template instead when any of these is true:

- the assistant is not configured or is off;
- the data policy of an environment label in the week does not allow its data to go to the chosen provider. The whole digest then uses the template. Nothing partial is sent;
- the monthly budget is used up;
- the assistant fails, refuses to answer or reaches the per-answer limit.

Labels whose policy redacts are redacted before anything is sent, and the real values are put back into the answer.

## Why a digest used the template

Open **Admin, Weekly digests**. Under **Last digest** each team shows when the last digest was due, its state (**Queued**, **Building** or **Failed**), whether the assistant or the template wrote it, and the reason when the template was used. A failed digest says "the digest could not be built; see the orchestrator log".

## Send it to your own system too

A digest can also go to an address of yours. Set a **webhook URL** and, optionally, a **webhook secret** name for the team. The secret is a name in **Admin, Secrets**, the same as a job webhook. See [Send run events to your own system](send-run-events-to-your-own-system.md).

The URL must be `https`. A secret name needs a URL.

Yumdrake sends a `POST` with `Content-Type: application/json`. When a secret name is set, the request is signed with it in the header `X-Yumdrake-Signature`, exactly as job webhooks are:

```json
{"version": 1, "event": "weekly_digest", "channel": "#payments",
 "from": "2026-12-05T08:00:00Z", "to": "2026-12-12T08:00:00Z",
 "summary_by": "assistant", "text": "...the Slack text, mrkdwn...",
 "run_ids": [42, 43], "at": "2026-12-12T08:00:03Z"}
```

`summary_by` is `assistant` or `template`. `run_ids` lists the runs the digest names.

## How it is delivered

The digest is queued in the notification outbox, as the other Slack messages are. It is retried in the same way and follows the same rule for a paused Slack token. If you run more than one orchestrator, only one of them builds each digest.

## What it costs

Each digest the assistant writes is one request in the usage ledger, with the task `weekly_digest`. It shows as "Weekly digests" on the assistant usage pages and is not counted as a person. Its cost counts toward the monthly budget. It is not limited by the per-person daily allowance. One digest may use at most the per-answer limit (`turn_units`).

Each change to a team's digest setting is written to the audit log as `digest.set` or `digest.delete`. Each digest the assistant writes is recorded as `assistant.digest`.

## Set it through the API

The routes `GET`, `PUT` and `DELETE` on `/api/v1/admin/digests` are described in the [API reference](../api-reference.md#administration).
