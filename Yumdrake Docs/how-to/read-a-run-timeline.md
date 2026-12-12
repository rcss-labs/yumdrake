# Read a run timeline

A slow deploy can be slow because of the steps, or because the run waited. The **Timeline** shows both on one time axis, so you can see where the time went.

## Open the timeline

Open a run. Under **Progress**, press **Show timeline**. The address of the page gets `?timeline=1`, so a link to the run opens the timeline already shown.

## What it shows

The chart has one row per leg, in this order: **Resolve**, **Revalidate**, then each service of each step in run order. Every row uses the same time axis, which starts when the run was created.

Each row has a bar from the time its leg started to the time it finished. The bar takes the colour of the leg's state, as it does elsewhere: green for done, blue for running, red for failed, and grey for skipped or not started. Before the bar, a lighter part shows the time the leg sat queued for a runner.

A retried leg shows its last try only, because the earlier tries are not kept with its times.

## Waits

A wait is a time when the run could not go on. Each kind of wait has its own colour and a hatched pattern, so it still reads without colour:

- **Approval**: the run waits for someone to approve it.
- **Lock**: another run holds a lock this run needs. The reason names that run.
- **Freeze**: a freeze covers the environment or the job.
- **Capacity**: the limit on legs running at once, per environment or per AWS account, is full.
- **Batch wave**: the pause after one wave of a batched step, before the next wave starts.

Waits that apply to the whole run are on a **Run** row at the top. A batch wave is on the rows of the legs of the wave that waited.

## Live runs

While the run goes on, its bars grow, and an open bar, one that has not ended yet, ends at the current time.

## Details

Hover a bar, or move the keyboard focus to it, to see its start, end, duration and reason.

To use the keyboard, press Tab until a bar has focus, then use the arrow keys to move between bars. **Home** goes to the first bar and **End** to the last, and **Escape** hides the details. Times are in your browser's time zone.

Press **Table** to see the same bars as a table. A screen reader reads the table row by row.

## Limits

Runs made before this version show no approval, lock, freeze or capacity waits, because those were not recorded then. Batch waves are worked out from the times of the legs, so they show for older runs too.

## Find where the time went

A run took 40 minutes. On its timeline, the Run row shows a 25-minute Lock wait for run #N, which held a lock this run needed. The deploy itself took the other 15 minutes, so it was fast. To shorten the next deploy, look at run #N and at what held its lock, not at the steps of this run.

## From the API

The run detail and the `state` event of the [run stream](../api-reference.md#get-apiv1runsidevents) have a `waits` list. See the [API reference](../api-reference.md#the-run).
