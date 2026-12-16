# Schedule a run

A schedule saves "run this job, in this environment, with these services and versions" and starts it later: once at a time you choose, or every week on the days you choose. Use it for a release at a set hour, or for stopping and starting development environments outside working hours.

When a schedule comes due, Yumdrake creates an ordinary run and starts it, as the person who owns the schedule. Everything a run started by hand gets still applies: the plan and its checks, freezes, locks, quotas, notifications, restore and re-run.

## Who may do what

- Everyone who can sign in can see the **Schedules** screen and every schedule.
- To create or edit a schedule you need `manage_schedules` and `run`, both for the schedule's target: the environment's label, the environment, and the job's folder. `manage_schedules` can be limited by label, environment and folder, like `run`. If the selection changes an AWS account other than the environment's own, you need `run` in every environment of that account the job allows, the same check as a run started by hand.
- To pause, resume or delete a schedule you need `manage_schedules` for its target. These do not change who owns it.
- Global admins can do all of it.

The buttons appear only for people who may use them.

## The owner

A scheduled run runs with the authority of the **owner**: the person who last saved the schedule. Whoever edits a schedule becomes its owner, so nobody can change what runs under another person's name. The run's "started by" is the owner.

The owner's permissions are read again each time the schedule fires, not when it was saved. If the owner has since lost `run`, has been disabled, or reached their run quota, the firing is refused with that reason.

A schedule does not depend on the owner being signed in. It keeps firing however long ago the owner last signed in, and the SSO sign-in age limit (`YUMDRAKE_TOKEN_SSO_MAX_AGE`) does not apply to it.

**Disabling a user pauses the schedules they own** with the reason `owner disabled`. Enabling the user again does not resume them: edit the schedule to take it over, then resume it. Someone who owns a schedule cannot be deleted, only disabled.

## Create a schedule

1. Open **Schedules** in the sidebar and choose **New schedule**. From a job, open the **Run** tab, set the environment and versions, and choose **Schedule…**: the form opens with those choices filled in.
2. Give the schedule a **name**.
3. Choose the **job**, then the **environment** and the services and versions, with the same controls as the Run tab. That includes **Env config branch**: a branch you choose is kept and used by every firing, and it never falls back to `dev`, so a firing whose branch has been deleted fails its plan. If the inventory changes so that the group's services no longer have env files in the environment, the firing is refused and the schedule's history shows the reason.
4. Choose **Once** or **Weekly**. Once takes a date and a time. Weekly takes one or more weekdays and a time of day.
5. Check the **time zone**. A new schedule starts with the instance default time zone (**Admin > General**, `UTC` until an administrator changes it), and the time is read in the zone you choose. Weekday pickers start on the first day of the week set there, Sunday or Monday. A new schedule starts with the matching work week selected (Sun–Thu or Mon–Fri). An existing schedule keeps its own zone.
6. Save.

A schedule is refused, with the reason, when:

- the job has problems or was never read, or the environment is unknown or not allowed by the job's labels;
- the selection is not valid for the job and the inventory;
- the job needs approval in that environment, by its own label or because the selection changes an account whose environments need approval: `This job needs approval in <environment>, so it cannot be scheduled.` The form shows an environment disabled when the job's own approval labels cover it; an approval needed only because of a foreign account is refused when you save, with that message;
- a one-off time is in the past or more than 365 days ahead, or a weekly schedule has no weekday;
- you already own 50 schedules.

## What fixed means

The **versions are fixed**: the ones chosen when the schedule was saved. A weekly schedule deploys the same versions each week; it does not pick the newest one. The plan is made when the schedule fires, so every check reflects that moment, and a version that has since left the registry makes that firing fail its plan.

## What happens when it comes due

The orchestrator looks for due schedules every sweep, a couple of seconds, so a firing can be late by up to that interval. For each due schedule, one of these happens, and it is recorded on the schedule's page with the time, the outcome and the reason:

| Outcome | When |
| --- | --- |
| **created** | A run was created and started. The firing links to it. |
| **missed** | The due time was more than 10 minutes in the past, for example because the orchestrator was down. Nothing is created and there is no catch-up. |
| **skipped** | The previous run this schedule created has not reached a final state. Nothing is created. |
| **refused** | The run could not be created: the owner lacks `run`, is disabled or is over the quota, the job now needs approval, the job has problems, the selection is no longer valid, or an account is not connected. The reason is recorded. When the system itself fails while creating the run, the reason is `internal error; see the orchestrator log`, and the cause is in that log. |

A **refused** firing is also posted to the job's `notify.slack` channel when it has one: `Scheduled run <name> could not start: <reason>`.

A job's `requires` rule is checked at each firing, not when the schedule is saved, because the answer changes over time. When the rule is not met, the firing is refused with the reason `the job's requires rule is not met: <lines>`, where the lines are joined with `; `.

The schedule stays active and tries again at its next time. A one-off schedule becomes **done** after its single firing, whatever the outcome. A scheduled run counts against its owner's run quota like any run. A freeze needs nothing special: the run is created and waits in `queued` with the freeze as its reason. A run's own failure is an ordinary failed run with ordinary notifications.

## Daylight saving

Times are kept in the schedule's time zone. A local time that does not exist on a day (the clock jumps forward) fires at the first instant after the gap. A local time that occurs twice (the clock goes back) fires once, at the first occurrence.

## Pause, resume, edit and delete

- **Pause** stops it firing; **Resume** starts it again at its next time. A schedule whose owner is disabled cannot be resumed: edit it first.
- **Edit** changes any setting and makes you the owner. It does not pause or resume by itself, except that it clears the pause reason `owner disabled`. Editing a done one-off and giving it a future time makes it active again.
- **Delete** removes the schedule and its firing history. Runs it already started stay; they keep `via` `schedule`, but with no link, because the schedule is gone.

## Where to see a scheduled run

A run started by a schedule shows `Started by schedule <name>, owned by <person>` on its page, with a link to the schedule, and `via` is `schedule` in the API. The person is the one the run ran as, who may no longer own the schedule if someone has edited it since. The audit log records `schedule.create`, `schedule.update` (with the old and new owner), `schedule.pause`, `schedule.resume`, `schedule.delete`, and the `run.create` entry names the schedule.

## What schedules do not do

There are no cron expressions or intervals shorter than a day (make several schedules), no "newest version at that moment", and no scheduled restores or re-runs. The command-line tool has no schedule commands yet; use the web application or the [API](../api-reference.md#schedules).
