# Ask for approval in the middle of a run

Some runs should stop part way through and wait for a person to say go on: after the tests pass, before the release goes out. An `approval` step does that. The run pauses at the step, keeps its locks, and carries on only when the people you name approve it.

To approve a whole run before it starts, use [Require approvals](require-approvals.md) instead.

## 1. Add an approval step

Put an `approval` step where the run should wait. It has no `group`, so it has one leg per run, and it changes nothing itself. The steps that come after it wait for it with `needs`.

```yaml
apiVersion: yumdrake/v1
kind: Job
job: release-api
title: "Release the API"
folder: Backend
environment:
  labels: [preprod, prod]

groups:
  api:
    label: API
    services: [backend-api]

steps:
  - name: build
    use: run-code
    group: api
    image: node:22.11-slim
    code: |
      npm ci && npm run build
  - name: test
    use: run-code
    group: api
    image: node:22.11-slim
    code: |
      npm test
    needs: [build]
  - name: go-ahead
    use: approval
    needs: [test]
    from: {groups: [release-managers]}
    required: 2
    expires: 4h
  - name: deploy
    use: ecs-deploy
    group: api
    needs: [go-ahead]
```

The step has three fields:

- `from` (required): the groups and the people who may approve, as `{groups: [...], users: [...]}`. Users are named by email.
- `required` (optional, 1 to 10, default 1): how many different people must approve.
- `expires` (optional, 1 minute to 7 days, default `24h`): how long the request waits. When it passes, the step fails.

See the [YAML reference](../yaml-reference.md#approval) for the full list of rules.

## 2. Choose who may approve

`from` only narrows who may approve. It never gives anyone rights they do not already have:

- Each approver also needs the `approve` grant for the run's environment. See [Manage users, groups and permissions](manage-users-groups-and-permissions.md).
- Administrators are bound by `from` too. A global admin who is not named cannot approve the step.
- The person who started the run never counts, administrators included.

## 3. Limit who may approve per label

A job can also limit the approvals it already asks for in `approval.when`. Use `approval.from` to say who approves, label by label. Without it, the job's approvals work as before.

```yaml
approval:
  when:
    labels: [preprod, prod]
  expires: 24h
  from:
    - labels: [prod]
      groups: [release-managers]
      users: [ops-lead@example.com]
    - labels: [preprod]
      groups: [team-leads]
```

Each label may appear in one entry only, and every label must also be in `approval.when.labels`. A single mapping, such as `from: {groups: [release-managers]}`, applies the same people to every label.

With `approval.from`, the person who started the run never counts, administrators included, and only the people named (with the `approve` grant) may approve.

## 4. Approve, reject, or let it expire

When the run reaches the step, the people in `from` are asked:

- In the run page, which shows what has run so far and who may approve.
- On the **Approvals** page, with the other approvals.
- From a terminal: `yumdrake approvals list` shows the open requests, with their ids. Then `yumdrake approvals approve-step <id>` or `yumdrake approvals reject-step <id>`.
- In Slack, if it is set up. The message goes where job approval messages go: the channel in `approval.slack`, or `notify.slack` when `approval.slack` is left out. See [Set up Slack notifications](set-up-slack-notifications.md).

## What happens

1. The run reaches the `approval` step and waits. It keeps its locks, so nothing else changes the same services meanwhile.
2. Approvals come in. Once `required` different people have approved, the step succeeds and the run goes on.
3. One rejection ends the request. The step fails, the run fails with it, and any `on_failure` steps run as usual.
4. If nobody decides by `expires`, the step fails in the same way.
5. Cancelling the run cancels the request.

## Rules to know

- **Where it may go.** The approval step cannot have `group`, `max_parallel`, `batch`, `timeout`, `retry` or `allow_failure`. Its length is `expires`. It cannot be in `on_failure`, `on_success` or `always`, and it gives no outputs.
- **One person, one decision.** Each person decides once. Two people must mean two different people.
- **Plain job approvals are unchanged.** Without `approval.from`, a global admin may still approve their own run, as described in [Require approvals](require-approvals.md).
- **Steps that apply after a plan.** A step that applies a change after showing its plan takes an `approve` field with the same shape as `from`. The field is for `terraducktel-apply`, `terragrunt-apply` and `helm-uninstall`, where it is required, and for `helm-upgrade`, `helm-rollback`, `eks-nodegroup` and `eks-addon`, where it is optional (those two ask only when something has to change). A job without a required `approve` is refused when the file is read.
- **Audit.** Each approve, reject and expiry is in the audit log as `step_approval.approve`, `step_approval.reject` or `step_approval.expire`. See [Mid-run approvals](../security.md#mid-run-approvals) for what the runner can and cannot do.
