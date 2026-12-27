# Yumdrake documentation

Yumdrake is a YAML-driven deployment tool for Amazon ECS. This folder is the full documentation: how it works, how to install and run it, and how to use it from the web and the command line.

## Start here

| Page | What it covers |
| --- | --- |
| [Introduction](introduction.md) | What Yumdrake is, who it is for, and the model: environments, services, jobs, runs, steps and legs. |
| [Quick start](quick-start.md) | Try the demo with one command, or go from nothing to a first real deployment with Docker Compose. |
| [Concepts](concepts.md) | How runs behave: plans, approvals, freezes, locks, the queue, unknown outcomes, restore and config files. |

## Set it up

| Page | What it covers |
| --- | --- |
| [Installation](installation.md) | The Docker Compose setup for one host and the Terraform example for ECS. |
| [Configuration](configuration.md) | Every environment variable of the orchestrator and the runner. |
| [YAML reference](yaml-reference.md) | `accounts.yaml`, service files and job files, field by field. |

## Do things

| How-to | What it covers |
| --- | --- |
| [Write the YAML files](how-to/write-the-yaml-files.md) | A beginner's guide to `accounts.yaml`, service files and job files, with examples. Also in the web application as **How-To use Yumdrake**. |
| [Connect an AWS account](how-to/connect-an-aws-account.md) | Give Yumdrake a discovery credential and a deployment credential. |
| [Connect GitHub](how-to/connect-github.md) | Token or GitHub App, the inventory source and job files. |
| [Set up SSO and group mappings](how-to/set-up-sso.md) | SAML sign-in and mapping identity-provider groups to Yumdrake groups. |
| [Manage users, groups and permissions](how-to/manage-users-groups-and-permissions.md) | Local users, service accounts, groups and grants. |
| [Change or reset a password](how-to/change-or-reset-a-password.md) | Change your own password, send a reset link, and break-glass reset from the command line. |
| [Manage secrets](how-to/manage-secrets.md) | Reference secrets in AWS Secrets Manager by name; Yumdrake never stores a value. |
| [Set up Slack notifications](how-to/set-up-slack-notifications.md) | A bot token and a channel per job. |
| [Send run events to your own system](how-to/send-run-events-to-your-own-system.md) | A signed JSON webhook per job, and which events are sent. |
| [Send a weekly digest to each team](how-to/send-a-weekly-digest-to-each-team.md) | A Slack summary of each team's last 7 days of runs, on a day and time you set, written by the assistant or a template. |
| [Stream the audit log](how-to/stream-the-audit-log.md) | The hash chain on every audit event, sent to S3 with Object Lock, CloudWatch Logs or a signed webhook, and how to check it. |
| [Require approvals](how-to/require-approvals.md) | Make a label need a second person. |
| [Freeze an environment](how-to/freeze-an-environment.md) | Stop deployments of all jobs, or of chosen jobs, to an environment for a while. |
| [Plan a release with the calendar](how-to/plan-a-release-with-the-calendar.md) | See freezes, scheduled runs and recent runs by day or week, filtered by environment and label, before you plan a release. |
| [Subscribe to the calendar](how-to/subscribe-to-the-calendar.md) | Show freezes and scheduled runs in Google Calendar, Outlook or Apple Calendar with a private link that you can turn off. |
| [Promote only what staging ran](how-to/promote-only-what-staging-ran.md) | Refuse a prod run unless a staging run already succeeded with the same versions, or another job's run succeeded in time. |
| [Start a run from a trigger](how-to/start-a-run-from-a-trigger.md) | Start a run when a new version appears or a signed request arrives, as the person who switched the trigger on. |
| [Schedule a run](how-to/schedule-a-run.md) | Start a run later, once or every week, with the authority of the person who saved the schedule. |
| [Deploy from the web](how-to/deploy-from-the-web.md) | Plan, review and start a run in the browser. |
| [Deploy from the CLI or a pipeline](how-to/deploy-from-the-cli-or-a-pipeline.md) | Tokens, exit codes and `-o json`. |
| [Filter and sort a list](how-to/filter-and-sort-a-list.md) | Search, filter and sort any list, and share the address of what you see. |
| [Find anything with the keyboard](how-to/find-anything-with-the-keyboard.md) | Cmd+K or Ctrl+K to jump to a page, job, service, run or environment, and to start a run or a freeze. |
| [Use Yumdrake from Hermes](how-to/use-yumdrake-from-hermes.md) | Let a Hermes agent read runs and, if you allow it, start or approve them with a limited token of its own. |
| [Promote an image and deploy it](how-to/promote-an-image.md) | Copy the tested image into an environment's repository by digest and deploy exactly it. |
| [Deploy a Lambda function](how-to/deploy-a-lambda-function.md) | Deploy a function from an S3 zip, from Git or from an image, call it, and restore the alias. |
| [Deploy a frontend](how-to/deploy-a-frontend.md) | Build a website from a zip in S3, publish it, clear the CDN and check the address. |
| [Share steps between jobs](how-to/share-steps-between-jobs.md) | Write steps once in a steps file and include it in many jobs. |
| [Build a release from several jobs](how-to/build-a-release-from-several-jobs.md) | Start other jobs from one job with `run-job`, approve them together and wait for each. |
| [Pass a value from one step to the next](how-to/pass-a-value-from-one-step-to-the-next.md) | Let a `run-code` step write a value, such as a bundle hash, that a later step uses in a message, a command, an environment variable or a payload. |
| [Stop and start services](how-to/stop-and-start-services.md) | Shut services down, start them again, restart them and check their health; stop and start EC2 instances and Auto Scaling groups found by tag. |
| [Pause scheduled rules during a deploy](how-to/pause-scheduled-rules-during-a-deploy.md) | Switch EventBridge rules found by tag off before a deploy and on again afterwards. |
| [Clean up after a failed run](how-to/clean-up-after-a-failed-run.md) | Run steps and restore automatically when a run fails; run steps after a successful run or in every case. |
| [Handle a failed or unknown run](how-to/handle-a-failed-or-unknown-run.md) | Check again, reconcile, re-run, release locks. |
| [Restore a previous version](how-to/restore-a-previous-version.md) | Put a run's services back as they were. |
| [Read logs and the System health page](how-to/read-logs-and-system-health.md) | Where to look when something is wrong. |
| [Find flaky steps](how-to/find-flaky-steps.md) | See which steps fail and then pass when run again, and how much time they cost. |
| [Read a run timeline](how-to/read-a-run-timeline.md) | Each leg of a run on one time axis, with its waits (approval, lock, freeze, capacity, batch wave). |
| [Run Yumdrake highly available](how-to/run-yumdrake-highly-available.md) | Two orchestrators behind a load balancer and three runners: what happens when one dies, what to watch, which settings matter. |
| [Rotate secrets and tokens](how-to/rotate-secrets-and-tokens.md) | Tokens, passwords, AWS credentials and the encryption key. |

## Reference

| Page | What it covers |
| --- | --- |
| [CLI reference](cli-reference.md) | Every `yumdrake` command, flag and exit code. |
| [API reference](api-reference.md) | Every HTTP route with its permission, request and response. |

## Operate it

| Page | What it covers |
| --- | --- |
| [Operations](operations.md) | Health, metrics and alarms, logs, backup and restore, upgrades, scaling. |
| [Security](security.md) | The security model and how to report a vulnerability. |
| [Troubleshooting](troubleshooting.md) | Symptoms, causes and fixes. |
| [FAQ](faq.md) | Short answers to common questions. |

## Contribute

| Page | What it covers |
| --- | --- |
| [Contributing](contributing.md) | Development setup, `make` targets, test layers, CI and conventions. |

Yumdrake is free software under the MIT License.
