# Freeze an environment

A freeze stops deployments to one label or one environment until a time you choose. Use it for a release window, an incident or a holiday.

You need `manage_access` to create or lift a freeze. Everyone can see the **Freezes** screen, but the form and the **Lift** buttons appear only for people with `manage_access`.

## Create a freeze

1. Open **Freezes** in the sidebar.
2. Under **Freeze deployments**, choose what to freeze: **A label** (any label you use, such as `dev`, `preprod` or `prod`) or **An environment**. Exactly one of the two.
3. Enter a **reason**. It is shown to everyone who tries to deploy while the freeze lasts. Up to 300 characters.
4. Choose when it **ends**. It must be in the future and at most 30 days away.
5. Save.

## What a freeze does

A freeze does not stop people from planning, approving or starting runs, but a plan made while it lasts shows a failed `Frozen` check with the reason, so people see it before they start. A freeze also stops a started run from **taking its locks**. The run waits in `queued` with the wait reason `frozen: <reason>, until <time>` and goes on by itself when the freeze ends or is lifted.

Runs that already hold locks, and so are already running, are not interrupted. Restores are held back by a freeze too.

If several freezes apply to a run, the run names the one that ends last.

## Lift a freeze early

On **Admin, Freezes**, lift the freeze from the list of active freezes. Waiting runs continue. The page keeps recently ended freezes (the last 30 days, up to 50) for reference.

Creating and lifting a freeze are written to the audit log (`freeze.create`, `freeze.lift`).

## From the API

`GET /api/v1/freezes` lists them, `POST /api/v1/admin/freezes` creates one and `DELETE /api/v1/admin/freezes/{id}` lifts one. See the [API reference](../api-reference.md#freezes).
