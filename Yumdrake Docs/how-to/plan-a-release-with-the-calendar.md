# Plan a release with the calendar

Before you plan a release, check the **Calendar**. It shows, for a month or a week, whether anything is frozen, what is scheduled to run and what ran recently, so you see a clash before you start a run that will wait or fail. Everyone who can view the application sees the same calendar. It only reads: to change a freeze or a schedule, use **Freezes** or **Schedules**. To see the freezes and scheduled runs in Google Calendar, Outlook or Apple Calendar, subscribe to a private link (see [Subscribe to the calendar](subscribe-to-the-calendar.md)).

## What the calendar shows

- A **band** across the days is a freeze. It starts when the freeze was made and ends when it was lifted, or when it expires if it was not lifted. A band names the reason and the environment. Click it to open **Freezes**.
- An **entry** on a day is a run that was created that day. Click it to open the run.
- A **window band** is the open hours of a change window, for example Tuesday to Thursday 09:00 to 16:00 in the window's time zone. A band names the window. Outside the bands, a run for that environment waits in `queued` until a window opens.
- A **scheduled** entry is every time an active schedule will fire in the range shown. Click it to open the schedule.

Only active schedules appear as scheduled entries, and only from now onward. A paused schedule does not show, because it will not fire. A firing that already happened shows as the run it started, so the calendar has no separate entry for it.

The calendar does not show a run's failure details. Open the run to see why it failed.

## Open the calendar and choose a range

1. Open **Calendar** in the sidebar, after **Freezes**.
2. Choose **Month** or **Week**. A month view shows six weeks, starting on a Monday, so the days of the previous and next month that fall in those weeks are shown too.
3. Use **Previous**, **Next** and **Today** to move through the calendar. **Previous** and **Next** move by a month or by a week, depending on the view.

The view, the day it is anchored on and the filters are kept in the address of the page, for example `/calendar?view=week&date=2026-11-23&environment=prod-01`. Copy the address to show someone the same view.

Days are shown in your browser's time zone, and a week starts on Monday.

## Filter the calendar

Choose one or more values under **Environment** to see only what belongs to them, and under **Label** to see only the environments that carry it. **Type** keeps runs, scheduled runs, freezes or change windows, and **Job** keeps the entries of a job. A freeze on all jobs and the change windows apply to every job, so they stay on the calendar whichever job you choose. The filters combine. The cross on a filter removes it, and **Reset** removes them all.

A freeze on an environment that has since left the inventory has no label, so it shows only when no label is chosen.

## Read a busy day

In the month view a day shows up to three entries. When there are more, a **+N more** link opens the week that contains the day, where every entry is listed.

If a notice says that only part of the range is shown, the range has more runs than the calendar lists, or some schedules have more firings than it lists. Narrow the range with the filters, or use the week view for the days you care about.

## Plan around what you see

Before you start a release:

1. Choose the **environment** you will deploy to.
2. Look for bands over the days you plan to deploy. A run started in a frozen environment waits in `queued` until the freeze ends, so pick another day or lift the freeze first (see [Freeze an environment](freeze-an-environment.md)). If the environment has window bands, a run started between them waits until the next band opens, so plan the start inside one (see [Limit changes to change windows](limit-changes-to-change-windows.md)).
3. Look for scheduled entries in that environment. A schedule that fires during your window can start a run before you do. Pause it first if you do not want it (see [Schedule a run](schedule-a-run.md)).
4. Look at the recent runs to see which versions went out last and when.

## Limits

The calendar answers for one range of at most 62 days. It lists at most 500 runs in a range, keeping the newest, and at most 100 firings for each schedule and 1000 in all, and at most 1000 window bands. The calendar is a view of the range you ask for; a run outside it is not shown.

## From the API

`GET /api/v1/calendar` returns the same items for a range you give it, so a script or a pipeline can check for freezes, change windows and scheduled runs before it deploys. See the [API reference](../api-reference.md#get-apiv1calendar).
