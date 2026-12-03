# Set up Slack notifications

Yumdrake posts a short message to a Slack channel when a run asks for approval, is approved or rejected, starts, and finishes. The channels are set per job.

You need the `manage_connections` permission to store the Slack token, and a way to change the job file (a pull request) to choose the channel.

## 1. Create a Slack app and get a bot token

In Slack, create an app, give its bot the permission to post messages (the `chat:write` scope, used through Slack's `chat.postMessage` method), install it in your workspace and copy the **bot token** (it starts with `xoxb-`).

Invite the bot to every channel it should post in, including the approval channel if the job has one. A bot that is not a member of the channel cannot post there.

## 2. Store the token

1. Open **Admin, Slack**.
2. Paste the **bot token** and save. It is stored encrypted and never shown again. Saving again replaces it.
3. Enter a **channel** (for example `#deployments`) and use the test button. Yumdrake posts a test message and reports Slack's answer. If Slack refuses, the page shows Slack's error code, such as `channel_not_found` or `not_in_channel`.

If Slack rejects the stored token at any time, the page marks it invalid and nothing is sent until you store a new one.

## 3. Choose the channel in the job

Add `notify` to the job file. To send the approval messages to another channel, add `slack` under `approval` too:

```yaml
approval:
  when:
    labels: [prod]
  slack: "#prod-approvals"

notify:
  slack: "#deployments"
```

Both values must start with `#` and be in quotes. `approval.slack` can also be `none`, which sends no approval messages. Without `approval.slack`, the approval messages go to `notify.slack`. Started and finished messages always go to `notify.slack`. A job with neither field sends nothing. See the [YAML reference](../yaml-reference.md#job-files).

## What is sent

Each event is one card in the channel. Its edge is coloured by outcome (amber waiting for approval, blue started, green approved or succeeded, red rejected, failed or partly succeeded, grey cancelled or expired). The card has a title with a link to the run, the facts as labelled fields (who, the environment, each group's version and service count, how long it took), a button to the run, and a line with the run number, the environment and the AWS account. Notification previews on phones and desktops show a one-line summary.

| When | Channel | Message |
| --- | --- | --- |
| A run waits for approval | `approval.slack`, else `notify.slack` | Who wants to run what, where, with which versions, and a link to the run. |
| An approver approves | `approval.slack`, else `notify.slack` | "Approved by ...". |
| An approver rejects | `approval.slack`, else `notify.slack` | "Rejected by ...". |
| The approval window expires | `approval.slack`, else `notify.slack` | "The approval request ... expired." |
| A run starts running | `notify.slack` | "Started: ... by ...". |
| A scheduled run could not start (refused firing) | `notify.slack` | "Scheduled run <name> could not start: <reason>". There is no run to link to. See [Schedule a run](schedule-a-run.md). |
| A run ends as succeeded, partially succeeded, failed or cancelled, or goes to needs reconciliation | `notify.slack` | The outcome, how many services were updated, up to ten failures with a short reason, and a link. |

Every sign-in with a local account (the break-glass admin, for example) also sends "Break-glass sign-in: <email> signed in with a local account at <time>" to the `notify.slack` channel of every job that can run in a `prod` environment. A job that sets only `approval.slack` gets none.

Messages never contain env file values, log text or raw error bodies.

## If messages do not arrive

Messages are queued and sent by the orchestrator every `YUMDRAKE_NOTIFY_INTERVAL` (5 seconds). Look at **Admin, System health**: the **Notifications** section shows how many are pending and how many failed in the last day, and the **Connections** section shows whether Slack failed its last attempt and why. The CloudWatch alarm `notification-failures` of the Terraform example fires on the `NotificationFailures` metric. See [Read logs and the System health page](read-logs-and-system-health.md).
