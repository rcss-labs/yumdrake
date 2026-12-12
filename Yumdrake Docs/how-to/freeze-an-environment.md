# Freeze an environment

A freeze stops deployments to one environment, of all jobs or of the jobs you pick, until a time you choose. Use it for a release window, an incident or a holiday.

You need `freeze` to create a freeze and `lift_freeze` to lift one. Both can be limited to a label or an environment, so a person may be able to freeze `dev` but not `prod`. Everyone can see the **Freezes** screen, but the form appears only for people with `freeze`, and offers only the environments they may freeze. A **Lift** button appears only on freezes in environments where the person has `lift_freeze`. `manage_access` does not cover freezes; global admins can do both everywhere.

## Create a freeze

1. Open **Freezes** in the sidebar. You can also press Cmd+K or Ctrl+K and choose **Freeze <environment>**, which opens this form with the environment already chosen. See [Find anything with the keyboard](find-anything-with-the-keyboard.md).
2. Under **Freeze deployments**, choose the **environment**, then **All jobs** or **Specific jobs** and pick the jobs. A freeze on specific jobs leaves every other job in that environment free to deploy.
3. Enter a **reason**. It is shown to everyone who tries to deploy while the freeze lasts. Up to 300 characters.
4. Choose when it **ends**. It must be in the future and at most 30 days away.
5. Save.

## What a freeze does

A freeze does not stop people from planning, approving or starting runs, but a plan made while it lasts shows a failed `Frozen` check with the reason, so people see it before they start. A freeze also stops a started run from **taking its locks**. The run waits in `queued` with the wait reason `frozen: <reason>, until <time>` (the reason is followed by the job names when the freeze lists jobs) and goes on by itself when the freeze ends or is lifted.

Runs that already hold locks, and so are already running, are not interrupted. Restores are held back by a freeze too.

If several freezes apply to a run, the run names the one that ends last.

## Lift a freeze early

On **Freezes**, lift the freeze from the list of active freezes. Waiting runs continue. The page keeps recently ended freezes (the last 30 days, up to 50) for reference.

Creating and lifting a freeze are written to the audit log (`freeze.create`, `freeze.lift`).

## From the API

`GET /api/v1/freezes` lists them, `POST /api/v1/admin/freezes` creates one and `DELETE /api/v1/admin/freezes/{id}` lifts one. See the [API reference](../api-reference.md#freezes).

## Freezes made before job freezes

Freezes used to cover a whole label. Label freezes no longer exist: upgrading deletes the ones still active, which lifts them, so create an environment freeze if you still need one.
