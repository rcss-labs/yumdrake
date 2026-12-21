# Turn on the assistant

The assistant reads your runs, jobs, plans and logs, and explains them in words with links to the exact lines and keys it used. It can also propose a run, a re-run or a cancel, which you confirm yourself. It is an optional third service and it is off after installation. Turning it on takes two steps for whoever runs the installation, then a few in **Admin > Assistant** and a grant for the people who should use it.

## Start the service

1. Turn on the Compose profile `assistant`, or set `assistant_enabled` to `true` in the Terraform example and deploy. Until then nothing about the assistant is reachable or shown. See [Installation](../installation.md).
2. Run `migrate` with `YUMDRAKE_ASSISTANT_DATABASE_PASSWORD` set, so the assistant's database role exists.

## Enable it in Admin

3. Open **Admin > Assistant**. Choose **Bedrock** as the provider and its region. By default, prod and preprod data may only go to Bedrock.
4. Set the **models** for the `fast` and `deep` slots. Current Claude models are offered on Bedrock only through inference profiles, so pick the **(global)** entries, such as `global.anthropic.claude-sonnet-5-5`, and set `assistant_bedrock_global_profiles = true` in Terraform. A global profile may serve a call from any commercial AWS region. You do not type any price: the assistant looks up what each model costs and the page shows it. The assistant needs outbound HTTPS to the AWS price list (Bedrock) or to `openrouter.ai` for that.
5. Press **Test**. The assistant asks the chosen model for a one-line reply, so you see the provider and the model work before anyone uses them.
6. Leave the level at **Read and explain** and turn the assistant on.

## Let people use it

7. Grant `use_assistant` to one group, on a non-prod label such as `dev`. Administrators can always use it; everyone else needs the grant. The grant works like `run`: it is limited by label, environment and folder, and on a page for a run, approval or job the person needs it on that target. See [Manage users, groups and permissions](manage-users-groups-and-permissions.md).
8. When the team wants cards, widen the grant, and set the level to **Suggest actions**. Until then the assistant answers and cites, but proposes nothing you can click.

## The command palette

The assistant is also used from the command palette (Cmd+K or Ctrl+K). A person who types plain words, such as `deploy web 1.4.2 to qa`, gets an entry that fills the job's run form. Nothing runs until they press Run. Each such request counts against the same monthly budget and per-person daily allowance as the chat, appears on the usage and activity pages as **Fill the run form (palette)**, and is audited as `assistant.palette` without the words. The palette uses the `fast` model and offers only environments whose label the data policy lets the provider see. See [Find anything with the keyboard](find-anything-with-the-keyboard.md#fill-the-run-form-in-plain-words).

## Weekly digests

When **Write it with the assistant** is on for a team's [weekly digest](send-a-weekly-digest-to-each-team.md), the assistant writes that team's summary with the fast model, from the facts of the week only and with no tools. Each digest it writes counts toward the monthly budget. When the assistant is off, or a digest cannot use it, the digest uses a plain template, and **Admin, Weekly digests** says why.

## Turn single features or tools off

An administrator can switch off one assistant feature (explain a failure, summarise a plan, explain a job, explain an inventory sync, ask questions, write the weekly digest, run from words in the command palette) for everyone, whatever their permissions. A switched-off feature is refused with the code `assistant_feature_off`, before anything is sent to the provider. The same document holds switches for tool categories (jobs, runs, run comparison, approvals and queue, schedules and overview, inventory and audit, docs, actions) and for single tools; a category switch keeps the per-tool choices, so switching it back on restores them. `whoami` cannot be switched off.

When a tool a feature needs is off, the feature is stopped too. Tools that are off are not offered to the model, and the model is told which ones, so it does not ask for them. With **Write it with the assistant** on but the weekly digest feature off, the digest is sent from the plain template and **Admin, Weekly digests** says the summary is turned off by an admin. Each change is recorded in the audit log as `assistant.settings.update`.

## Stopping it

There are five ways to stop it, from the quickest:

- **The switch:** turn the assistant off on **Admin > Assistant**. It stops at once, with no deploy.
- **A feature:** switch it off under `features` in the assistant settings (the Features section on **Admin > Assistant** draws these switches).
- **The level:** set it back to **Read and explain** to stop cards.
- **The grant:** remove `use_assistant` from a group.
- **The data policy:** set a label's data policy to `none`, and the assistant stops using that label's data.
- **The service:** turn off the Compose profile or set `assistant_enabled` back to `false`, and deploy. Nothing about the assistant is then reachable.

## What it can and cannot do

It reads as you. It uses a read-only token that lasts five minutes and carries only your own reach: what you may see, it may read, and nothing more. A 403 is shown to you and is not worked around.

It can explain a failed run, summarise a plan for an approver, answer questions about state (why a run is queued, what differs between two environments, who deployed what), and explain a job. Its answers link to the log lines and config keys they cite.

It can propose three things, each as a card: a run, a re-run of the failed services, or a cancel. A card does nothing until you confirm it in the web with your own session, and then the normal checks apply: the plan, approvals and freezes. A run started from a card shows **via assistant** on its run page.

It cannot approve, reject or freeze anything, roll a service back to an earlier version, or write anything at all.

Answers can be wrong. Redaction is pattern-based and can miss a value. With an external provider, that provider's own retention rules apply to what it receives.
