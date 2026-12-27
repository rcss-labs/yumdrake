// The one hand-kept list of what the How-to and Steps and blocks screens show. The text itself is never copied
// here: titles come from each document's first heading and entry text from the documentation's own sections.
// A guide or step added to the documentation must be added here; catalog.test.ts fails until it is.

import { jobBlock, serviceBlock, stepBlock, stepUse, type UsedIn } from './uses'

export interface Group {
  id: string
  name: string
  hint: string
}

export interface GuideEntry {
  /** File name in "Yumdrake Docs/how-to/". */
  file: string
  group: string
  summary: string
  /** Date (YYYY-MM-DD) of the commit that added the file. */
  added: string
}

export interface SourceSection {
  /** Path of the document under "Yumdrake Docs/", for example "yaml-reference.md". */
  doc: string
  heading: string
  /** Which of several equal headings (0 is the first, the default). */
  nth?: number
}

export type ReferenceKind = 'step' | 'job block' | 'step block' | 'service block'

export interface ReferenceEntry {
  id: string
  /** The YAML key the entry documents, when it is not the id (two entries cannot share an id). */
  key?: string
  kind: ReferenceKind
  category: string
  /** One line taken from the first sentence of the entry's section. */
  summary: string
  /** The sections that make the entry's text, shown one after the other. */
  sources: SourceSection[]
  /** True for a fenced code block of a guide that uses the entry (see uses.ts). */
  usedIn: UsedIn
  added: string
}

export const groups: Group[] = [
  { id: 'start', name: 'Start here', hint: 'From nothing to a first deployment.' },
  { id: 'deploy', name: 'Deploy', hint: 'One guide per kind of thing you ship.' },
  { id: 'jobs', name: 'Build better jobs', hint: 'Pieces that make a job shorter or safer.' },
  { id: 'auto', name: 'Automate and notify', hint: 'Runs that start themselves and report back.' },
  { id: 'recover', name: 'When a run goes wrong', hint: 'Read what happened, clean up, go back.' },
  { id: 'control', name: 'Control who and when', hint: 'Approvals, freezes, people and secrets.' },
  { id: 'setup', name: 'Set up', hint: 'Done once per account or organisation.' },
]

// Order here is the order on the home screen and for Previous and Next.
export const guides: GuideEntry[] = [
  { file: 'write-the-yaml-files.md', group: 'start', summary: 'Accounts, services and jobs, block by block.', added: '2026-11-30' },
  { file: 'deploy-from-the-web.md', group: 'start', summary: 'Pick a job, choose versions, read the plan, run.', added: '2026-11-28' },
  { file: 'deploy-from-the-cli-or-a-pipeline.md', group: 'start', summary: 'The same run, started by a command or a token.', added: '2026-11-28' },
  { file: 'find-anything-with-the-keyboard.md', group: 'start', summary: 'Cmd+K or Ctrl+K: jump to a page, job, service, run or environment, or fill a run form from plain words.', added: '2026-12-12' },
  { file: 'filter-and-sort-a-list.md', group: 'start', summary: 'Search, filter and sort any list, and share the address of what you see.', added: '2026-12-27' },
  { file: 'deploy-a-frontend.md', group: 'deploy', summary: 'Build, publish to S3 and clear or switch the CDN.', added: '2026-12-01' },
  { file: 'deploy-a-lambda-function.md', group: 'deploy', summary: 'Publish a version, move the alias, call it.', added: '2026-12-03' },
  { file: 'shift-lambda-traffic-gradually.md', group: 'deploy', summary: 'Canary: move an alias to a new version in steps, checked by CloudWatch, back to the old one on a failure.', added: '2026-12-19' },
  { file: 'promote-an-image.md', group: 'deploy', summary: 'Copy an image between repositories, then deploy.', added: '2026-12-03' },
  { file: 'check-images-with-snyk.md', group: 'deploy', summary: 'Gate a promote, or a step of its own, on the Snyk findings of an image.', added: '2026-12-18' },
  { file: 'run-terragrunt-from-a-job.md', group: 'deploy', summary: 'Plan Terragrunt units in a run location, get an approval, apply the saved plan and read its outputs.', added: '2026-12-18' },
  { file: 'run-helm-from-a-job.md', group: 'deploy', summary: 'Diff a Helm release, upgrade it after an approval, roll it back or uninstall it, from a run location.', added: '2026-12-18' },
  { file: 'run-kubernetes-steps-from-a-job.md', group: 'deploy', summary: 'Restart, scale, wait for, shut down, resume and apply Kubernetes workloads, and run Jobs and CronJobs, from a run location.', added: '2026-12-18' },
  { file: 'update-eks-node-groups-and-add-ons.md', group: 'deploy', summary: 'Upgrade an EKS node group or add-on, or scale a node group, with an optional approval and a wait for the update.', added: '2026-12-18' },
  { file: 'deploy-an-ecs-service-blue-green.md', group: 'deploy', summary: 'Let ECS shift traffic and roll back; Yumdrake waits on its verdict.', added: '2026-12-12' },
  { file: 'build-a-release-from-several-jobs.md', group: 'deploy', summary: 'One job starts others and waits for each.', added: '2026-12-04' },
  { file: 'stop-and-start-services.md', group: 'deploy', summary: 'Shut an environment down and bring it back.', added: '2026-11-30' },
  { file: 'run-terraducktel-from-a-job.md', group: 'deploy', summary: 'Plan a Terraform workspace in TerraDuckTel, then apply it after an approval in Yumdrake.', added: '2026-12-18' },
  { file: 'pass-a-value-from-one-step-to-the-next.md', group: 'jobs', summary: 'Outputs, and where a later step may read them.', added: '2026-12-04' },
  { file: 'share-steps-between-jobs.md', group: 'jobs', summary: 'A steps file with parameters, used by many jobs.', added: '2026-12-03' },
  { file: 'pause-scheduled-rules-during-a-deploy.md', group: 'jobs', summary: 'Switch rules off, deploy, always switch them on.', added: '2026-12-03' },
  { file: 'schedule-a-run.md', group: 'auto', summary: 'A job that runs once or every week at set times.', added: '2026-12-03' },
  { file: 'start-a-run-from-a-trigger.md', group: 'auto', summary: 'A new version or a signed request starts a run.', added: '2026-12-04' },
  { file: 'set-up-slack-notifications.md', group: 'auto', summary: 'Who hears about which run events.', added: '2026-11-28' },
  { file: 'send-run-events-to-your-own-system.md', group: 'auto', summary: 'A signed request for each event you choose.', added: '2026-12-04' },
  { file: 'send-a-weekly-digest-to-each-team.md', group: 'auto', summary: 'Send each team a weekly summary of its runs in its Slack channel.', added: '2026-12-12' },
  { file: 'mark-deploys-in-cloudwatch-and-coralogix.md', group: 'auto', summary: 'A marker on your graphs for each deploy and restore.', added: '2026-12-12' },
  { file: 'mark-deploys-in-grafana-and-datadog.md', group: 'auto', summary: 'An annotation or change event for each deploy and restore.', added: '2026-12-12' },
  { file: 'handle-a-failed-or-unknown-run.md', group: 'recover', summary: 'What each end state means and what to do next.', added: '2026-11-28' },
  { file: 'clean-up-after-a-failed-run.md', group: 'recover', summary: 'Steps that run only after a failure, or always.', added: '2026-12-04' },
  { file: 'restore-a-previous-version.md', group: 'recover', summary: 'Put the services of a run back to what ran before.', added: '2026-11-28' },
  { file: 'read-logs-and-system-health.md', group: 'recover', summary: 'Where to look first.', added: '2026-11-28' },
  { file: 'find-flaky-steps.md', group: 'recover', summary: 'See which steps fail and pass when run again, and what they cost.', added: '2026-12-12' },
  { file: 'read-a-run-timeline.md', group: 'recover', summary: 'Where the time of a run went: its steps, and its waits.', added: '2026-12-12' },
  { file: 'run-yumdrake-highly-available.md', group: 'recover', summary: 'Two orchestrators behind a load balancer and three runners: what happens when one dies, what to watch, which settings matter.', added: '2026-12-12' },
  { file: 'check-that-a-backup-restores.md', group: 'recover', summary: 'Restore the latest backup into a scratch database and check it, weekly.', added: '2026-12-12' },
  { file: 'require-approvals.md', group: 'control', summary: 'Which runs wait for a second person.', added: '2026-11-28' },
  { file: 'ask-for-approval-in-the-middle-of-a-run.md', group: 'control', summary: 'A run pauses at a step until the people you name approve it.', added: '2026-12-18' },
  { file: 'freeze-an-environment.md', group: 'control', summary: 'Stop new runs for a while.', added: '2026-11-28' },
  { file: 'limit-changes-to-change-windows.md', group: 'control', summary: 'Start runs only in set hours, and ask for an emergency start.', added: '2026-12-12' },
  { file: 'plan-a-release-with-the-calendar.md', group: 'control', summary: 'Freezes, schedules and recent runs on one calendar.', added: '2026-12-12' },
  { file: 'subscribe-to-the-calendar.md', group: 'control', summary: 'Freezes and scheduled runs in Google Calendar or Outlook.', added: '2026-12-12' },
  { file: 'promote-only-what-staging-ran.md', group: 'control', summary: 'Refuse prod runs that staging has not run first.', added: '2026-12-07' },
  { file: 'manage-users-groups-and-permissions.md', group: 'control', summary: 'Who may see, run and approve what.', added: '2026-11-28' },
  { file: 'manage-secrets.md', group: 'control', summary: 'A secret is a name that points at AWS Secrets Manager; use it in steps.', added: '2026-12-02' },
  { file: 'rotate-secrets-and-tokens.md', group: 'control', summary: 'What can be rotated, and where this version has no replace operation.', added: '2026-11-28' },
  { file: 'use-yumdrake-from-hermes.md', group: 'control', summary: 'Let a Hermes agent use Yumdrake with a limited token.', added: '2026-12-10' },
  { file: 'stream-the-audit-log.md', group: 'control', summary: 'A tamper-evident copy of every audit event, and how to check it.', added: '2026-12-12' },
  { file: 'connect-an-aws-account.md', group: 'setup', summary: 'The two separate credentials a connection holds.', added: '2026-11-28' },
  { file: 'connect-github.md', group: 'setup', summary: 'Where your YAML files and repositories are read from.', added: '2026-11-28' },
  { file: 'set-up-sso.md', group: 'setup', summary: 'Sign in with your identity provider.', added: '2026-11-28' },
  { file: 'change-or-reset-a-password.md', group: 'setup', summary: 'For accounts that do not use SSO.', added: '2026-11-29' },
  { file: 'turn-on-the-assistant.md', group: 'setup', summary: 'Switch on the optional assistant, then grant it to a group.', added: '2026-12-11' },
  { file: 'scale-runners-on-queue-depth.md', group: 'setup', summary: 'Add runners when legs queue, remove idle ones, never stop a busy one.', added: '2026-12-12' },
  { file: 'install-on-eks-with-helm.md', group: 'setup', summary: 'Install Yumdrake on EKS with the Helm chart, from the Secrets and IAM roles to upgrades.', added: '2026-12-12' },
]

const YAML_GUIDE = 'how-to/write-the-yaml-files.md'
const YAML_REFERENCE = 'yaml-reference.md'

function step(id: string, category: string, summary: string, added: string, source: SourceSection): ReferenceEntry {
  return { id, kind: 'step', category, summary, sources: [source], usedIn: stepUse(id), added }
}

const action = (id: string): SourceSection => ({ doc: YAML_GUIDE, heading: `Action: ${id}` })
const inReference = (heading: string): SourceSection => ({ doc: YAML_REFERENCE, heading })

type BlockShape = 'inline' | 'mapping' | 'any'

function block(
  id: string,
  kind: Exclude<ReferenceKind, 'step'>,
  category: string,
  summary: string,
  added: string,
  source: SourceSection,
  shape: BlockShape = 'any',
): ReferenceEntry {
  const usedIn = kind === 'job block' ? jobBlock(id) : kind === 'service block' ? serviceBlock(id) : stepBlock(id, shape)
  return { id, kind, category, summary, sources: [source], usedIn, added }
}

export const reference: ReferenceEntry[] = [
  step('ecs-deploy', 'ECS', 'Changes the version that is running: ECS runs the image of the chosen version and waits for the old containers to be replaced.', '2026-11-28', action('ecs-deploy')),
  step('ecs-restart', 'ECS', 'Starts the containers of a service again without changing anything about them.', '2026-11-30', action('ecs-restart')),
  step('ecs-scale', 'ECS', "Sets a service's desired count and, when you give them, the bounds of its auto scaling.", '2026-12-03', action('ecs-scale')),
  step('ecs-run-task', 'ECS', "Runs the service's code once with another command and waits for it to exit.", '2026-12-03', action('ecs-run-task')),
  step('ecs-shutdown', 'ECS', 'Stops a service without deleting it, remembering how many tasks it had.', '2026-11-30', action('ecs-shutdown')),
  step('ecs-resume', 'ECS', 'Starts a service that ecs-shutdown stopped.', '2026-11-30', action('ecs-resume')),
  step('ecr-promote', 'ECS', "Runs the image that was tested, not a rebuild: the step copies the image tagged with the group's version in the source repository into the service's ecr_repository in the run's environment.", '2026-12-03', inReference('ecr-promote')),
  step('snyk-check', 'ECS', 'Checks an ECR image against the vulnerabilities Snyk found in it, and fails or asks for an approval on them; copies and changes nothing.', '2026-12-18', inReference('snyk-check')),
  step('copy-config', 'ECS', "Puts a service's config files in place, in their S3 destinations.", '2026-11-28', action('copy-config')),
  step('lambda-deploy', 'Lambda', "Puts a package on the Lambda function that a service's lambda block names.", '2026-12-03', action('lambda-deploy')),
  step('lambda-invoke', 'Lambda', 'Calls a function and checks its answer.', '2026-12-03', action('lambda-invoke')),
  step('lambda-alias', 'Lambda', 'Points an alias of each function at an existing version.', '2026-12-19', action('lambda-alias')),
  step('lambda-shift', 'Lambda', "Shifts an alias's traffic to a new version step by step, checking it on the way.", '2026-12-19', action('lambda-shift')),
  step('lambda-check', 'Lambda', 'Checks the CloudWatch metrics and alarms of each function.', '2026-12-19', action('lambda-check')),
  step('s3-publish', 'S3 and CloudFront', 'Makes a folder in S3 hold exactly the files of a folder in the workspace.', '2026-12-01', action('s3-publish')),
  step('s3-action', 'S3 and CloudFront', "Moves files between S3 and the run's workspace, or deletes them from S3.", '2026-12-01', action('s3-action')),
  step('cf-invalidation', 'S3 and CloudFront', 'Tells CloudFront to forget its cached copies of some paths.', '2026-12-01', action('cf-invalidation')),
  step('cf-origin', 'S3 and CloudFront', 'Switches one cache behaviour of a CloudFront distribution from one origin to another.', '2026-12-04', action('cf-origin')),
  step('route53-record', 'S3 and CloudFront', 'Shifts traffic by changing the weights of a weighted Route 53 record or the target of an alias record.', '2026-12-07', action('route53-record')),
  step('ec2-action', 'Instances and rules', "Starts, stops or reboots the EC2 instances that a service's ec2 block selects by tag.", '2026-12-02', action('ec2-action')),
  step('rds-action', 'Instances and rules', "Stops, starts or reboots the RDS databases a service's rds block selects by tag, or takes a snapshot of them.", '2026-12-07', action('rds-action')),
  step('ssm-command', 'Instances and rules', "Runs a shell command through Systems Manager on the EC2 instances that a service's ec2 block selects by tag.", '2026-12-07', action('ssm-command')),
  step('asg-action', 'Instances and rules', "Stops, starts, resizes or refreshes the Auto Scaling groups that a service's asg block selects by tag.", '2026-12-02', action('asg-action')),
  step('eks-nodegroup', 'Instances and rules', 'Updates the Kubernetes or AMI release version of an EKS managed node group, or scales it, after an optional approval.', '2026-12-18', action('eks-nodegroup')),
  step('eks-addon', 'Instances and rules', 'Updates an EKS add-on of a cluster to an exact version, after an optional approval.', '2026-12-18', action('eks-addon')),
  step('events-rule', 'Instances and rules', "Switches the EventBridge rules that a service's events block selects by tag off and on again.", '2026-12-03', action('events-rule')),
  step('verify', 'Checks', 'Checks that a service is healthy and changes nothing.', '2026-11-30', action('verify')),
  step('log-check', 'Checks', "Watches a service's log for a while and fails when a pattern shows up too often.", '2026-12-04', action('log-check')),
  step('run-code', 'Code and other systems', 'Runs your own shell code in a one-off container with the workspace files it needs.', '2026-12-01', action('run-code')),
  step('terragrunt-plan', 'Code and other systems', 'Plans Terragrunt units in a run location and shows what would change, without changing anything.', '2026-12-18', inReference('terragrunt-plan')),
  step('terragrunt-apply', 'Code and other systems', 'Applies the exact plan that a person approved, in a run location, and gives chosen Terraform outputs to later steps.', '2026-12-18', inReference('terragrunt-apply')),
  step('helm-diff', 'Code and other systems', 'Shows what a Helm release would change, per resource, without changing anything.', '2026-12-18', inReference('helm-diff')),
  step('helm-upgrade', 'Code and other systems', 'Upgrades a Helm release after a diff and an approval, and refuses a change that moved since the diff.', '2026-12-18', inReference('helm-upgrade')),
  step('helm-rollback', 'Code and other systems', 'Rolls a Helm release back to a chosen revision, after a diff and an approval.', '2026-12-18', inReference('helm-rollback')),
  step('helm-uninstall', 'Code and other systems', 'Removes a Helm release after an approval of the resources it removes.', '2026-12-18', inReference('helm-uninstall')),
  step('k8s-job', 'Code and other systems', 'Runs one Job from a manifest or a CronJob on an EKS cluster and waits for it, printing the log tail when it fails.', '2026-12-18', inReference('k8s-job')),
  step('k8s-restart', 'Code and other systems', 'Restarts a deployment, statefulset or daemonset and waits for the rollout.', '2026-12-18', inReference('k8s-restart')),
  step('k8s-scale', 'Code and other systems', 'Sets the replicas of a deployment or statefulset, or the bounds of an HPA, after an inspection and an optional approval.', '2026-12-18', inReference('k8s-scale')),
  step('k8s-shutdown', 'Code and other systems', 'Scales a namespace to zero and suspends its CronJobs, recording what each one was so that k8s-resume can put it back.', '2026-12-18', inReference('k8s-shutdown')),
  step('k8s-resume', 'Code and other systems', 'Puts back what k8s-shutdown changed, from the records it wrote, and waits until the workloads are ready.', '2026-12-18', inReference('k8s-resume')),
  step('k8s-wait', 'Code and other systems', 'Waits until workloads are ready, or a condition holds, and changes nothing.', '2026-12-18', inReference('k8s-wait')),
  step('k8s-apply', 'Code and other systems', 'Diffs plain manifests or a kustomization on the server and applies exactly what was diffed, after an optional approval.', '2026-12-18', inReference('k8s-apply')),
  step('k8s-cronjob', 'Code and other systems', 'Suspends or resumes a CronJob, or runs it once now.', '2026-12-18', inReference('k8s-cronjob')),
  step('git-checkout', 'Code and other systems', 'Takes a repository from GitHub instead of a build from S3.', '2026-12-03', inReference('git-checkout')),
  step('github-workflow', 'Code and other systems', 'Runs a test suite or a build that already lives in GitHub Actions as one step of a run.', '2026-12-04', inReference('github-workflow')),
  step('slack-message', 'Code and other systems', 'Tells a channel something at a chosen point of a run.', '2026-12-03', inReference('slack-message')),
  step('run-job', 'Code and other systems', 'Starts another job of the repository in the same environment and waits for it.', '2026-12-04', inReference('run-job')),
  step('approval', 'Code and other systems', 'Pauses the run until the named people approve, keeping its locks.', '2026-12-18', inReference('approval')),
  step('http-request', 'Code and other systems', 'Sends one request to another system, such as a status page or a webhook, and checks its answer; it is never sent twice.', '2026-12-07', inReference('http-request')),
  step('terraducktel-apply', 'Code and other systems', 'Plans a Terraform workspace in TerraDuckTel, waits for an approval in Yumdrake, then has TerraDuckTel apply the plan.', '2026-12-18', inReference('terraducktel-apply')),
  step('terraducktel-plan', 'Code and other systems', 'Plans a Terraform workspace in TerraDuckTel without applying it; expect: no-changes makes it a drift gate.', '2026-12-18', inReference('terraducktel-plan')),
  step('terraducktel-drift', 'Code and other systems', 'Reads the latest drift report of a TerraDuckTel workspace and fails on drift or on a report that is too old.', '2026-12-18', inReference('terraducktel-drift')),
  block('needs', 'step block', 'Blocks on a step', 'Makes one step wait for another; the order of steps in the file means nothing.', '2026-11-28', {
    doc: YAML_GUIDE,
    heading: 'Putting steps in order: needs',
  }),
  block('when', 'step block', 'Blocks on a step', 'Runs a step for a service only when the condition holds in the environment of the run.', '2026-11-28', inReference('When'), 'inline'),
  block('retry', 'step block', 'Blocks on a step', 'Only on actions that are safe to repeat: verify, git-checkout, run-code, cf-invalidation, ecs-scale, ecr-promote and s3-action with do: get.', '2026-12-03', inReference('retry'), 'mapping'),
  block('batch', 'step block', 'Blocks on a step', 'Rolls a step out in fixed waves of services and stops at the first wave that does not succeed.', '2026-12-07', inReference('batch'), 'mapping'),
  block('allow_failure', 'step block', 'Blocks on a step', 'For a step that is worth trying but not worth failing a deploy over.', '2026-12-04', inReference('allow_failure'), 'inline'),
  block('outputs', 'step block', 'Blocks on a step', 'A run-code step can hand a value to a later step.', '2026-12-04', inReference('Outputs')),
  block('include', 'step block', 'Blocks on a step', 'Writes steps once in a steps file and lets each job include it.', '2026-12-03', {
    doc: YAML_GUIDE,
    heading: 'Sharing steps between jobs: include',
  }),
  block('inputs', 'job block', 'Blocks on a job', 'A job can ask questions when a run starts; the answers fill {input.name}.', '2026-12-01', inReference('Inputs')),
  block('on_failure', 'job block', 'Blocks on a job', 'Steps that run only after a run has failed, and whether Yumdrake then restores what the run changed.', '2026-12-04', inReference('on_failure')),
  block('on_success', 'job block', 'Blocks on a job', 'Steps that run only after a run whose ordinary steps all succeeded.', '2026-12-04', inReference('on_success and always')),
  block('always', 'job block', 'Blocks on a job', 'Steps that run whatever the outcome.', '2026-12-01', inReference('on_success and always')),
  block('notify', 'job block', 'Blocks on a job', "Where this job's runs are announced and marked: Slack, a webhook, Coralogix, Grafana and Datadog.", '2026-11-28', { doc: YAML_GUIDE, heading: 'Optional block: notify' }),
  block('triggers', 'job block', 'Blocks on a job', 'A trigger starts a run without a person pressing Run.', '2026-12-04', inReference('triggers')),
  // The approval step owns the id "approval"; the job block keeps finding its YAML key.
  {
    ...block('job-approval', 'job block', 'Blocks on a job', 'A run in an environment with one of these labels waits until a second person approves it.', '2026-11-28', {
      doc: YAML_GUIDE,
      heading: 'Optional block: approval',
    }),
    key: 'approval',
    usedIn: jobBlock('approval'),
  },
  block('requires', 'job block', 'Blocks on a job', 'A run starts only when another run of a job has already succeeded, such as staging before prod.', '2026-12-07', inReference('requires')),
  block('health', 'service block', 'Blocks on a service', 'Writes once the address that verify asks, instead of in every job.', '2026-11-30', {
    doc: YAML_GUIDE,
    heading: 'Checking an address',
  }),
  block('cloudwatch_dashboards', 'service block', 'Blocks on a service', 'The CloudWatch dashboards that get a deploy or restore marker.', '2026-12-12', {
    doc: 'how-to/mark-deploys-in-cloudwatch-and-coralogix.md',
    heading: 'Dashboard annotations',
  }),
]

/**
 * The first date that counts as new: guides and entries added on or after it (the feature wave of December 2026)
 * are tagged New for a while. Move it forward when a later release should reset what counts as new.
 */
export const firstNewDate = '2026-12-03'
const newForDays = 30

/** True for something added on or after `firstNewDate` and within the last 30 days; it then carries the New tag. */
export function isRecent(added: string, today: Date = new Date()): boolean {
  if (added < firstNewDate) return false
  const [year, month, day] = added.split('-').map(Number)
  if (!year || !month || !day) return false
  // Whole calendar days, so a clock change in between does not move the edge.
  const days = (Date.UTC(today.getFullYear(), today.getMonth(), today.getDate()) - Date.UTC(year, month - 1, day)) / 86_400_000
  return days >= 0 && days <= newForDays
}
