# FAQ

## What is Yumdrake for?

For the narrow job of putting config files in place and rolling a new image version onto ECS services, with a plan you can read first. See the [Introduction](introduction.md).

## Does it replace my CI?

No. It replaces the deployment stage. Your CI builds the image and pushes it to ECR; Yumdrake deploys it when a person or a pipeline asks.

## Does it build images or create ECS services?

No. The ECS cluster, service, task roles and buckets must exist. A deployment registers a new revision of the service's current task definition with the new image, and updates the service.

## Can it deploy automatically when I push a tag?

Yes, with a trigger. A `new-version` trigger starts a run when a new version of a group's services appears, for example after your pipeline pushes a tag to ECR and the tag matches the version pattern. A version that sorts older than the newest one does not start a run. A `webhook` trigger lets your pipeline start a run with a signed request. A person must switch each trigger on first, and its runs are started as that person. See [Start a run from a trigger](how-to/start-a-run-from-a-trigger.md).

Without a trigger, you can [schedule a run](how-to/schedule-a-run.md) for a time, once or weekly. A pipeline can also start a run with `yumdrake run ... --yes --watch` and a service account token. See [Deploy from the CLI or a pipeline](how-to/deploy-from-the-cli-or-a-pipeline.md).

## Which labels exist? Can I add `staging`?

Any label you choose, as long as it is lowercase letters, digits and hyphens, starts with a letter and is at most 32 characters. `dev`, `preprod` and `prod` are common examples. Environments carry one label, and a job, approval or grant can name any valid label, even one no environment uses yet. Use the environment name for finer distinctions.

## Can one run deploy to several environments?

No. A run targets one environment. Run the job once per environment.

## Why does a `prod` run wait for approval?

Because the job says so: `approval.when.labels` lists `prod`. See [Require approvals](how-to/require-approvals.md).

## Can I approve my own run?

Only a global admin can. Everyone else needs a second person with `approve`.

## Can I force a run past requires?

No. Nobody can, administrators included: a run that the job's [requires](yaml-reference.md#requires) rule does not allow is refused, and a button that skipped the rule would make promotion a habit again. There are two ways out. Run the required job first (for example, deploy the version to staging), or change the rule in the job's YAML, which is reviewed in Git and visible in the job's history. A restore is never blocked by requires, so getting out of a bad state never depends on the rule.

## What does "unknown" mean, and is my service broken?

Yumdrake could not tell whether a change happened (for example, a write got no answer). The service may be fine or half-updated. Look at it, then check again or reconcile. The run keeps its locks until you do. See [Handle a failed or unknown run](how-to/handle-a-failed-or-unknown-run.md).

## What happens if a runner dies in the middle of a deployment?

Another runner takes the leg over after the lease runs out (30 seconds by default), asks AWS what the world looks like, and carries on. If it cannot tell, the leg becomes `unknown`. See [Run Yumdrake highly available](how-to/run-yumdrake-highly-available.md) for each failure.

## Does it show my secrets in the plan?

No. A plan shows the names of env file keys that are added, removed or changed, never values.

## Where do env files come from?

From GitHub, from the branch with the same name as the version (`v2.213.0` reads branch `v2.213.0`, `dev` reads `dev`). In an environment with `config_fallback` on (the default for label `dev`), a missing branch falls back to `dev` with a warning; otherwise it fails the plan.

## How long are config copies kept?

30 days. A restore after that can only put back the task definition.

## Can I restore a deployment?

Yes: **Restore** on the finished run, or `yumdrake restore RUN`. It restores the previous task definition and config files and is planned like any run. See [Restore a previous version](how-to/restore-a-previous-version.md).

## Can I change the encryption key later?

No. There is no re-encryption. Keep the key for the life of the installation. See [Rotate secrets and tokens](how-to/rotate-secrets-and-tokens.md).

## How do I change a user's password?

This version has no operation for it. See [Rotate secrets and tokens](how-to/rotate-secrets-and-tokens.md#passwords).

## Do I need AWS to try it?

No. `make demo` runs against a local AWS emulator. See the [Quick start](quick-start.md).

## Can I run it on Kubernetes?

Yumdrake ships a Docker Compose setup and a Terraform example for ECS Fargate. The images are ordinary containers configured by environment variables, so other platforms can work, but they are not documented or tested here.

## What do I need to run it on ECS?

An existing VPC, an ACM certificate, an SNS topic, and the container images. The [Terraform example](installation.md#terraform-example-on-ecs) creates the rest. Running `terraform plan` and `terraform apply` is up to you.

## Does Yumdrake send data anywhere?

Only to GitHub, AWS, and (if you set them up) Slack and your identity provider. There is no telemetry. See [Security](security.md#what-data-leaves-the-system).

## Can the assistant approve or deploy?

No. It never approves or rejects a plan, and it never restores, freezes or lifts a freeze. It does not deploy on its own and does not write YAML. When it suggests a run, a re-run of failed services or a cancel, it shows a card, and the card runs only after the person presses **Review and confirm** and confirms it. The run then follows the normal rules: approval, freezes, [requires](yaml-reference.md#requires) and quotas. See [The assistant](concepts.md#the-assistant).

## Which model provider sees my data?

One provider serves the whole installation. An administrator chooses it in Admin > Assistant: Amazon Bedrock (the default), the Anthropic API, OpenAI or Gemini. The provider is not switched inside a conversation. Each environment label has a data policy: `bedrock_only` (the default for every label without a policy row), `any` or `none`. When a label's policy does not allow the active provider, the assistant refuses to use that label's data and says so. With Bedrock, models run only in the one region the administrator configured.

Where a label's policy asks for redaction, hosts, addresses, accounts and e-mail addresses are replaced before the provider sees them, and credentials are always removed. Redaction is pattern-based and can miss a value. With an external provider, that provider's own retention applies.

## Why does it say rows were hidden?

Because the active provider may not see some of the data. In a list that spans labels (runs, the queue, approvals, freezes, inventory, running versions or the audit list), each row whose label's policy forbids the active provider is left out of what the assistant reads. The answer says how many rows were hidden and why, for example "3 prod rows hidden: data policy". If any label in a result asks for redaction, the whole result is redacted. The rows are not deleted, and the ordinary pages are not changed by this.

## Why did it stop mid-answer?

Because a limit was reached. The assistant stops and says which limit it hit and when it resets. The limits are set by an administrator in Admin > Assistant, with these defaults:

- 60 000 units for one answer, where one unit is one token, input and output together;
- 200 000 units per person per day, counted in the installation's time zone;
- $150 per month, from the prices looked up for each model (nobody types them);
- 120 seconds for one answer.

If a limit is already reached when a person asks, the question does not start. A person may have two answers open at the same time.

## How do I report a security problem?

Privately, through GitHub's vulnerability reporting. See [Security](security.md#reporting-a-vulnerability).

## What licence is it under?

The MIT License. See `LICENSE`.
