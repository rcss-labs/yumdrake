# Require approvals

Approvals make a second person look at the plan before a run changes an environment. You decide per job and per label.

## 1. Say which labels need approval

In the job file, list the labels in `approval.when.labels`. Every label there must also be in `environment.labels`.

```yaml
environment:
  labels: [dev, preprod, prod]

approval:
  when:
    labels: [prod]
  expires: 24h
```

`expires` is how long an approver has once the run asks. It defaults to 24 hours. See the [YAML reference](../yaml-reference.md#job-files).

## 2. Give some people `approve`

Create a group, for example "Production approvers", and give it the `approve` action, limited to label `prod` (and, if you like, to a folder). Add the people. See [Manage users, groups and permissions](manage-users-groups-and-permissions.md).

## Tell approvers in Slack

If Slack is set up, the approval messages (asked, approved, rejected, expired) go to one channel. Which one depends on `approval.slack`:

- A channel, such as `"#prod-approvals"`: the approval messages go there.
- `none`: the approval messages are sent nowhere.
- Left out: they go to `notify.slack`, when the job has it.

Started and finished messages always go to `notify.slack`.

```yaml
approval:
  when:
    labels: [prod]
  slack: "#prod-approvals"

notify:
  slack: "#deployments"
```

Write the channel in quotes. An unquoted `#prod-approvals` is a YAML comment, and the file is refused. See [Set up Slack notifications](set-up-slack-notifications.md).

## What happens

1. A person plans a run in a `prod` environment and starts it. The run goes to `waiting_approval` and holds no locks. If Slack is set up, the approval channel is told (see "Tell approvers in Slack" above).
2. An approver opens **Approvals**, or the run, reads the plan and selects **Approve** or **Reject**, with an optional comment. From a terminal: `yumdrake approvals list`, then `yumdrake approvals approve RUN`.
3. On approval the run is queued and goes on as any run. On rejection it ends `rejected`.
4. If nobody decides in time, the run ends `expired`.

## Rules to know

- **Two people.** The approver cannot be the person who started the run, and only the person who planned a run can start it, so the approver is always someone other than the requester. A global admin can approve their own run, unless the job sets `approval.from`: then nobody, administrators included, approves a run they started, and only the people it names may approve. A label of `approval.when` that no `approval.from` entry names keeps the plain rules, so a global admin may approve their own run there. Rejecting a job approval needs only the `approve` permission, as before. Mid-run approvals differ: there, rejecting also needs to be named in `from`.
- **Scope.** The approver needs `approve` for the run's label, environment and folder. The Approvals page shows why you cannot approve a run ("You started this run." or "You do not have approve permission in prod.").
- **The plan you saw.** Approving names the plan the approver was shown. If the run was planned again since, the server refuses with "The plan changed. Reload and review it again."
- **Late decisions.** A decision after the window expires the run instead.
- **Restores follow the same rule.** A restore needs approval if the job's current good version requires it for the environment's current label, or if the job has no good version.
- **Cancelling** a run that waits for approval withdraws the approval.

Approvals are in the audit log (`run.approve`, `run.reject`, `run.expire`).
