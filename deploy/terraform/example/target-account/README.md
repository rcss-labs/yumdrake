# Roles for an AWS account Yumdrake deploys to

**This is an example to adapt, not a module to apply as it is.** Review every
statement in `iam.tf` and have it reviewed before use. It has been checked with
`terraform fmt` and `terraform validate` only, and never planned or applied.

Apply this once in each AWS account that Yumdrake manages (it may also be the
account Yumdrake itself runs in).

## What it creates

- `<name_prefix>-discovery`: a read-only role. The orchestrator assumes it to
  list ECS clusters, services and tasks and ECR image tags. It trusts only the
  orchestrator task role, and only with the discovery external id.
- `<name_prefix>-deployment`: the role the runner assumes to deploy. It can
  register task definitions, tag revisions of named families, update named
  services, tag and untag the named services (the ecs-shutdown and ecs-resume
  steps keep a task count there), read and lower auto scaling and read load
  balancer target health (the shutdown, resume and verify steps; both calls
  accept only `*` as the resource), read named ECR repositories, read and write the named config
  buckets, and `iam:PassRole` for the named task and execution roles only, and
  only to ECS tasks. It trusts only the runner task role, and only with the
  deployment external id. It may use the KMS keys in `config_bucket_kms_key_arns`
  through S3 only, and that permission exists only when that variable is set.
  For frontend jobs, and only for the lists you fill in: it reads the files of
  `build_bucket_names` (`s3-action get`), lists, writes, replaces, deletes and
  reads the files of `site_bucket_names` (`s3-publish`, `s3-action put` and
  `delete`; reading is for the copy a publish keeps of every file it replaces or
  removes), and creates and reads invalidations of the distributions in
  `cloudfront_distribution_arns` and reads those distributions (`cf-invalidation`;
  these three CloudFront actions accept a distribution as the resource); with
  `enable_cf_origin` it also reads and replaces the configuration of those distributions (`cf-origin`,
  and its restore), so name only distributions a job may switch.
  For `route53-record` jobs, and only with `enable_route53_record`: it reads the records of the hosted zones in
  `route53_hosted_zone_ids` and changes them, narrowed to the names in `route53_record_names` when that list is
  set, and waits for Route 53 to apply a change (`GetChange`). Name only zones a job may change.
  With `enable_ec2_actions` it describes EC2 instances, asks which Auto Scaling group they belong to
  (`autoscaling:DescribeAutoScalingInstances`, which the `ec2-action` plan check
  needs) and starts, stops and reboots those of this account (`ec2-action`); with `enable_asg_actions` it
  describes Auto Scaling groups and their refreshes, and resizes, tags and
  refreshes those of this account (`asg-action`); with `enable_events_rules` it lists
  EventBridge rules, reads, disables, enables, tags and untags those of this account
  (`events-rule`); with `enable_eks_actions` it reads EKS clusters, node groups, add-ons and their updates,
  updates the versions and sizes of node groups and the versions of add-ons of this account
  (`eks-nodegroup`, `eks-addon`). Those four variables default to false.
  With `enable_rds_actions` (default false) it describes RDS instances, clusters and snapshots, starts, stops
  and reboots the instances and starts and stops the clusters of this account (`rds-action`), and creates
  snapshots of them and tags those snapshots, with names starting with `yumdrake-`; it cannot delete a
  snapshot. Snapshots are found by name and tag, so the snapshot statements are limited to that prefix.
  The describe and list calls take no resource, so they are open to `*`.
  With `enable_ecr_promote` (default false) it takes part in `ecr-promote`: it uploads layers and puts
  images into `ecr_promote_destination_repository_arns` (the account that receives the image), and reads
  manifests and layers of `ecr_promote_source_repository_arns` (the account the image comes from; the
  source account needs this same module with its own source list, and nothing is written there). The source
  statement includes `ecr:DescribeImageScanFindings` for `scan`; `ecr_promote_read_signing_status` adds
  `ecr:DescribeImageSigningStatus` for `signed_by`, and `ecr_promote_read_enhanced_findings` adds
  `inspector2:ListFindings` and `inspector2:ListCoverage`, which `scan` needs with enhanced scanning.
  No authorization token is needed, because the calls go through the ECR API and not a Docker client.
  With `enable_ssm_command` (default false) it sends the `AWS-RunShellScript` document through
  Systems Manager to the instances of this account that carry `ssm_command_instance_tag`
  (`ssm-command`), and reads and cancels those commands. The tag is required when the
  variable is on. The send is limited to that one document and to instances with the tag; the
  reads cannot be limited to a resource. A command runs as root on each instance, so set the
  tag only on instances a job may run commands on.
  With `enable_ecs_run_task` it runs one-off tasks of the named task-definition
  families in the named clusters, stops them and tags them (`ecs-run-task`), and
  reads the log groups in `log_group_names` to show the last lines of a failed task.
  It defaults to false. `ecs-scale` needs no variable: it uses the auto scaling
  permissions the role already has for `ecs-shutdown` and `ecs-resume`.
  With `enable_log_check` (default false) it reads the log groups in `log_group_names`
  with `logs:FilterLogEvents` (`log-check`). Finding the log groups of a service's
  task definition uses `ecs:DescribeServices` and `ecs:DescribeTaskDefinition`, which it has.
  With `enable_lambda` (default false) and the function names in `lambda_function_names` it reads the
  named functions, their versions and aliases, and updates the code of, publishes a version of, points an alias of and calls
  those functions (`lambda-deploy`, `lambda-alias`, `lambda-shift`, `lambda-invoke`; `lambda-check` only reads them),
  in any region of this account, and no other function. It also reads object
  versions in `build_bucket_names` and the layers of images in the named ECR repositories,
  which Lambda reads with the caller's permissions when it takes a package.
  `lambda-check` and `lambda-shift` read CloudWatch metrics (`cloudwatch:GetMetricData`) and alarm states
  (`cloudwatch:DescribeAlarms`) with resource `*`, since the calls take no finer resource for metrics.
  The discovery role may also list `build_bucket_names` and read the head of
  their objects, to offer the folders of a build bucket as versions.

With `enable_assistant_live_checks` (default false) the **discovery** role (the orchestrator, never the
deployment role) also reads live state for the service page and the assistant, all read-only:
`logs:FilterLogEvents` on the groups in `log_group_names` and on `/aws/lambda/<name>` for each
function in `lambda_function_names` (any region); `lambda:GetFunctionConfiguration` and
`lambda:ListAliases` on those functions; and `cloudwatch:GetMetricData` with resource `*` (metrics
take no finer resource). The ECS reads it needs (`DescribeServices`, `DescribeTaskDefinition`,
`ListTasks`, `DescribeTasks`) the discovery role already has. Log lines can hold anything an
application prints: name only log groups that people with `view_logs` may read.

With `enable_run_location` (default false) it also creates a run location, the
place where a `run-code` step with `run_in` starts its task inside this account
(see `run-location.tf`): an ECS cluster `<name_prefix>-tasks` with the `FARGATE`
and `FARGATE_SPOT` capacity providers, the log group `/<name_prefix>/tasks`, the
task execution role `<name_prefix>-task-execution` (pull the images in
`run_location_ecr_repository_arns`, write the log, read the secrets under
`job_secrets_prefix`) and a security group with no inbound rule, which may go out
on `run_location_egress_ports` (default 443; add the database ports, and port 80 if the code installs Debian packages at run time). The deployment role then also describes that
cluster, runs the `yumdrake-run-code-*` task definitions in it, observes and
stops its tasks, reads its log group, reads the job secrets to mask them in the
run log, and passes the execution role to ECS, and nothing more. The subnets are
yours (`run_location_subnet_ids`, in `run_location_vpc_id`): they need a route
out to S3, the image registry and CloudWatch Logs, because the task fetches its
workspace through presigned links and nothing connects to it. Allow the security
group (output `run_location_security_group_id`) on the port of each database the
code reaches. The outputs `run_location` and `run_location_accounts_yaml` give the
values to write under `run_locations` of this account in `accounts.yaml`. The
location has no task role: add one yourself (and `task_role` in `accounts.yaml`)
only if the code needs AWS access.

With `enable_ecs_run_task` the deployment role may also deregister revisions of
the named task-definition families, which an `ecs-run-task` step with
`entrypoint` needs to clean up the one-off revision it registered.

## What it assumes already exists

The root example in the directory above, applied once (its outputs give the two
task role ARNs), and in this account the ECS clusters, ECR repositories, config
buckets and task roles you name in the variables.

## What to change first

Copy `terraform.tfvars.example` to `terraform.tfvars` (git-ignored) and replace
every placeholder. Pass the two external ids through the environment, not a file:
`TF_VAR_discovery_external_id` and `TF_VAR_deployment_external_id`, each a long
random value read from your secret store. Use the same values when you connect
the account in Yumdrake. Narrow the lists (clusters, repositories, buckets,
families, roles) to exactly what Yumdrake needs. Set `config_bucket_kms_key_arns`
only when the config buckets use SSE-KMS; with S3-managed keys leave it empty. Compare the ECS and S3 actions
with what the version of Yumdrake you run calls.

## Order of use

1. Apply the root example first, with empty role lists (see its README).
2. Apply this directory in each account, using the root outputs.
3. Return to the root example, add the two role ARNs from this directory's
   outputs to `discovery_role_arns` and `deployment_role_arns`, and apply again.
   The role trust cannot be created before the task roles exist, which is why the
   first step comes first.
