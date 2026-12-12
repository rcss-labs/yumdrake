# Limit changes to change windows

A change window is a set of hours in which runs may start. Use it for a rule such as "production changes only on weekday mornings". Outside the hours, a run waits. It does not fail.

Only administrators add, change and remove change windows. Everyone who can view the application can see them.

## What a window is

A window has:

- an **environment**, or a **label**. A label window covers every environment that carries the label. It is one or the other, not both.
- **weekdays**, one or more days of the week.
- a **start** and an **end**, in HH:MM, in a named **time zone** such as `Europe/Berlin`. The end may be `24:00`, which means midnight at the end of the day.
- **enabled**. A disabled window is kept but does not apply.

A window follows daylight saving. `09:00-16:00 Europe/Berlin` is 08:00 to 15:00 UTC in winter and 07:00 to 14:00 UTC in summer.

A window never crosses midnight. For a span such as Friday 22:00 to Saturday 02:00, add two windows: Friday from 22:00 to `24:00`, and Saturday from `00:00` to 02:00.

Several enabled windows that apply to one environment unite. A run may start while any one of them is open. An environment that no enabled window applies to has no change window restriction.

## Add a window

1. Open **Admin, Change windows**. Only administrators see this page.
2. Select **New change window**. Enter a **name** (1 to 100 characters), choose the **environment** or the **label**, the **weekdays**, the **start**, the **end** and the **time zone**.
3. Save.

To change a window, edit it on the same page. To stop a window from applying without deleting it, turn it off. A waiting run is checked against the windows that remain.

## What happens to a run started outside a window

When a run is started and an enabled window applies to its environment, the run may leave `queued` only while one of those windows is open. Outside the windows it waits in `queued` with a wait reason such as:

```
outside change window: Prod hours; next opens 2026-12-15 08:00 UTC
```

The reason names the windows that apply and the next time one opens, in UTC. The run starts by itself when a window opens, if nothing else holds it.

A run that is already running is not stopped when a window closes. Windows are checked only when a queued run is about to start.

If no window opens in the next week, the reason says `no window opens in the next 7 days`. Check the windows if that happens.

## What is not held by a window

- **Freezes come first.** A run in a frozen environment waits for the freeze, and its reason says `frozen: ...`. The window does not change that. See [Freeze an environment](freeze-an-environment.md).
- **Restores are never held by a window.** An automatic restore must not wait for days. A restore cannot use an emergency start, because there is nothing to hold.
- **Jobs that a run-job step starts are not held.** Their parent run was checked when it started.

## Other AWS accounts

A run that changes another AWS account is also held by the windows of that account's environments, as it is by freezes. The run waits while an environment of that account is governed by enabled windows and none of them is open. The reason adds the environment and the account, for example `(environment prod-eu, account 222222222222)`. See [Concepts](../concepts.md#changing-another-aws-account).

## See when a window opens

- The **run page** shows the change window of a queued run, with its windows and the next opening. The **plan** of the run shows the same.
- The **Calendar** shows each open span of a window as a band, so you can see the hours of a day or a week. See [Plan a release with the calendar](plan-a-release-with-the-calendar.md).
- **Admin, Change windows** lists every window with its timing in words. The API also gives the next opening of each enabled window.

## Start a run outside its windows

An emergency start lets one queued run go ahead outside its windows. It is for an urgent fix, when waiting is worse than starting late. It needs two people:

1. The first person has permission to start the run. They open the run, select **Emergency start**, give a **reason** of up to 300 characters and select **Ask for emergency start**.
2. A second person opens the run and selects **Confirm emergency start**. The second person needs `approve` on the run's environment, and on every environment and job the run changes that an approval would need. The person who asked may not confirm, and that includes an administrator.

Both steps are written to the audit log, as `run.emergency_start_request` and `run.emergency_start_confirm`. The run page shows the reason, who asked and who confirmed.

An emergency start does not lift a freeze. A frozen run still waits for the freeze to end or be lifted.

You can ask while the run is planned, waiting for approval or queued, as long as an enabled window applies to it, so a run can be cleared before it reaches the queue. It is refused when no enabled window applies to the run, and for restores. A confirmed emergency start starts a queued run at once.

## From the API

Read the windows with `GET /api/v1/change-windows`. An administrator creates, changes and deletes them with `POST /api/v1/admin/change-windows`, `PUT /api/v1/admin/change-windows/{id}` and `DELETE /api/v1/admin/change-windows/{id}`. See the [API reference](../api-reference.md#change-windows).

Ask for an emergency start with `POST /api/v1/runs/{id}/emergency-start`, and send a body with the reason:

```json
{"reason": "Hotfix for the failed payment webhook"}
```

The second person confirms with `POST /api/v1/runs/{id}/emergency-start/confirm`, with no body. The run detail carries `change_window` and `emergency_start`, described in the [API reference](../api-reference.md#the-run).
