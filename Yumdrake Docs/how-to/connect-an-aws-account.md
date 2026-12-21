# Connect an AWS account

Every AWS account that holds a service you deploy, or an environment's ECR repository, must be connected before runs can be created for it. A connection holds **two separate credentials**:

- **Discovery**: read-only. The orchestrator uses it to list ECS services, tasks and ECR image tags.
- **Deployment**: the runners use it to read ECR, write config files to S3, register task definitions and update ECS services.

They are separate on purpose: the orchestrator can never decrypt or use the deployment credential. See [Security](../security.md#credential-separation).

You need the `manage_connections` permission.

## Before you start

1. Create the two roles in the target account. The Terraform example in `deploy/terraform/example/target-account` creates `<name_prefix>-discovery` and `<name_prefix>-deployment` with least-privilege policies; see [Installation](../installation.md#the-target-account-module). Each role trusts only the matching Yumdrake task role, and only with an external ID.
2. Note both role ARNs and both external IDs.

For jobs that use `ecs-run-task`, set `enable_ecs_run_task` to `true` (default false). It adds `ecs:RunTask` on the named task-definition families, limited by condition to the named clusters, and `ecs:StopTask` and `ecs:TagResource` on tasks of the named clusters; reading the task and registering a revision are already allowed, and `iam:PassRole` stays limited to the roles you name. Name the CloudWatch log groups of those services in `log_group_names` to let the step show the last lines of a failed task (`logs:GetLogEvents` on those groups only). `ecs-scale` needs no variable: it uses `application-autoscaling:DescribeScalableTargets` and `RegisterScalableTarget`, which `ecs-shutdown` and `ecs-resume` already need.

For jobs whose `run-code` steps use `run_in`, set `enable_run_location` to `true` (default false) and fill in `run_location_vpc_id`, `run_location_subnet_ids` and, if the code reaches a database, `run_location_egress_ports`. See [Run locations for run-code](#run-locations-for-run-code) below.

For jobs that use `log-check`, set `enable_log_check` to `true` (default false) and name the CloudWatch log groups in `log_group_names` (the same list the failed-task log tail uses). The role then gets `logs:FilterLogEvents` on those groups only; finding the groups of a service's task definition uses `ecs:DescribeServices` and `ecs:DescribeTaskDefinition`, which it has. The permission covers log groups of the account in its configured region only: a container whose `awslogs-region` names another region cannot be read. Without the variable, or for a group not named, the step fails at once with `AccessDeniedException`.

For the live checks (the three `live` reads of a service, which the assistant also uses for "is it healthy right now", "why did the task stop" and "show the recent errors"), set `enable_assistant_live_checks` to `true` (default false). This adds to the **discovery** role, never the deployment role, and all read-only: `logs:FilterLogEvents` on the groups in `log_group_names` and on `/aws/lambda/<name>` for each function in `lambda_function_names`; `lambda:GetFunctionConfiguration` and `lambda:ListAliases` on those functions; and `cloudwatch:GetMetricData` with resource `*`, because metrics take no finer resource. The ECS reads (`DescribeServices`, `DescribeTaskDefinition`, `ListTasks`, `DescribeTasks`) the discovery role already has. Log lines can contain anything an application prints, so name only groups that people with `view_logs` may read. Without the variable, or for a group not named, the live reads answer with the AWS error code `AccessDeniedException` for that part and still return the rest.

For jobs that use `cf-origin`, set `enable_cf_origin` to `true` (default false) and list the distributions in `cloudfront_distribution_arns` (full ARNs). The deployment role then gets `cloudfront:GetDistributionConfig`, `cloudfront:GetDistribution` and `cloudfront:UpdateDistribution` on those distributions only. `UpdateDistribution` replaces the whole configuration of a distribution: name only distributions a job may switch.

For jobs that use `route53-record`, set `enable_route53_record` to `true` (default false) in the target account's Terraform and list the hosted zone ids in `route53_hosted_zone_ids` (ids, not names). The deployment role then gets `route53:GetHostedZone`, `route53:ListResourceRecordSets` and `route53:ChangeResourceRecordSets` on those zones, and `route53:GetChange` on changes. Name the records in `route53_record_names` to limit the role to them (the condition `route53:ChangeResourceRecordSetsNormalizedRecordNames`); without names it can change every record of a named zone. Name every record a job shifts, so that the role and the step cover the same records. A zone in another account must be connected too, and the job must be allowed to run in one of that account's environments, as for any [changed account](../concepts.md#changing-another-aws-account).

For jobs that use `lambda-deploy` or `lambda-invoke`, set `enable_lambda` to `true` (default false) and list the functions in `lambda_function_names` (names, not ARNs). Both are needed: with `enable_lambda` and no names the role gets no Lambda permission. The deployment role then gets, on those functions only (the function, its versions and its aliases, any region of the account): `lambda:GetFunction`, `lambda:GetFunctionConfiguration`, `lambda:GetAlias`, `lambda:ListVersionsByFunction`, `lambda:UpdateFunctionCode`, `lambda:PublishVersion`, `lambda:UpdateAlias` and `lambda:InvokeFunction`; and, for the packages Lambda reads with the role's permissions, `s3:GetObjectVersion` on the build buckets and `ecr:GetDownloadUrlForLayer` on the named repositories. See [Deploy a Lambda function](deploy-a-lambda-function.md).

A function deployed from a container image needs one more thing on the repository side, which this module does not grant: Lambda itself must be allowed to pull from the repository. Either the repository has a policy that allows the principal `lambda.amazonaws.com` to `ecr:BatchGetImage` and `ecr:GetDownloadUrlForLayer` (with a condition on the function's ARN if you want it narrow), or the deployment role holds `ecr:GetRepositoryPolicy` and `ecr:SetRepositoryPolicy` on the repository so that Lambda can add the policy itself the first time. Add one of the two yourself; nothing is granted for it by default.

For jobs that use `ec2-action` or `asg-action`, set `enable_ec2_actions` or `enable_asg_actions` to `true` in the target account's Terraform (both default to false). They add to the deployment role: `ec2:DescribeInstances`, `ec2:DescribeInstanceStatus`, `ec2:StartInstances`, `ec2:StopInstances` and `ec2:RebootInstances`; and `autoscaling:DescribeAutoScalingGroups`, `autoscaling:DescribeInstanceRefreshes`, `autoscaling:UpdateAutoScalingGroup`, `autoscaling:CreateOrUpdateTags`, `autoscaling:DeleteTags` and `autoscaling:StartInstanceRefresh`. `autoscaling:DescribeAutoScalingInstances` is added by either variable, because the `ec2-action` plan check uses it to refuse an instance that belongs to an Auto Scaling group. Starting an instance whose EBS volumes use a customer-managed KMS key also needs `kms:CreateGrant` on that key (the key policy or an IAM statement you add; the Terraform example does not); without it the instance returns to `stopped` and the leg times out. A missing permission fails the plan check with the action's name.

For jobs that use `eks-nodegroup` or `eks-addon`, set `enable_eks_actions` to `true` in the target account's Terraform (default false). It adds to the deployment role: `eks:DescribeCluster`, `eks:DescribeNodegroup`, `eks:DescribeAddon`, `eks:DescribeAddonVersions`, `eks:ListUpdates` and `eks:DescribeUpdate`, which read the clusters, node groups, add-ons and their updates of this account; and `eks:UpdateNodegroupVersion`, `eks:UpdateNodegroupConfig` and `eks:UpdateAddon`, which change node group versions and sizes and add-on versions of this account only.

For jobs that use `rds-action`, set `enable_rds_actions` to `true` in the target account's Terraform (default false). It adds to the deployment role: `rds:DescribeDBInstances`, `rds:DescribeDBClusters`, `rds:StopDBInstance`, `rds:StartDBInstance`, `rds:RebootDBInstance`, `rds:StopDBCluster`, `rds:StartDBCluster`, `rds:DescribeDBSnapshots`, `rds:DescribeDBClusterSnapshots`, `rds:CreateDBSnapshot` and `rds:CreateDBClusterSnapshot`. `rds:AddTagsToResource` is added only for the tags written in the snapshot's create call, and it is scoped to snapshot ARNs. There is no delete action, so Yumdrake cannot delete a snapshot. A missing permission fails the plan check with the action's name.

For jobs that use `ssm-command`, set `enable_ssm_command` to `true` in the target account's Terraform (default false) and set `ssm_command_instance_tag` to the tag key and value that the instances must carry. The deployment role then gets:

- `ssm:SendCommand` on the document `arn:aws:ssm:<region>::document/AWS-RunShellScript` and on instances that carry that tag only (the condition is `ssm:resourceTag/<key>`);
- `ssm:CancelCommand`; and
- `ssm:DescribeInstanceInformation`, `ssm:ListCommands`, `ssm:ListCommandInvocations` and `ssm:GetCommandInvocation` on `*`, because AWS does not take a narrower resource for these reads.

The `ec2` block of the step is read with `ec2:DescribeInstances`, which `enable_ec2_actions` adds. Each instance needs the SSM agent and an instance profile that allows the agent to reach Systems Manager. Anyone who can write a job file can run a command as root on the tagged instances; read [What ssm-command can reach](../security.md#what-ssm-command-can-reach) before you tag an instance.

For jobs that use `events-rule`, set `enable_events_rules` to `true` (default false). It adds `events:ListRules`, which cannot be limited to a resource, and `events:ListTagsForResource`, `events:DescribeRule`, `events:DisableRule`, `events:EnableRule`, `events:TagResource` and `events:UntagResource` on the rules of the account (any region, any event bus). Be aware that this lets the deployment role switch off any rule of the account.

### Run locations for run-code

A `run-code` step with `run_in` starts its task in a run location of the environment's account, with the deployment role of that account. The account needs:

- an ECS cluster with the Fargate capacity provider (and `FARGATE_SPOT` if a location uses it), a log group, and a task execution role (image pull, logs, and `secretsmanager:GetSecretValue` on the job secrets);
- subnets with a route out to the image registry, CloudWatch Logs and S3 (a NAT or VPC endpoints), because the task fetches its workspace through presigned S3 links and nothing connects to it, and a security group the databases allow on their port;
- on the deployment role: `ecs:RunTask` on the `yumdrake-run-code-*` task definitions, only when started in that cluster (the `ecs:cluster` condition); `ecs:DescribeTasks` and `ecs:StopTask` on the tasks of that cluster; `ecs:ListTasks` on `*`, only for that cluster (the `ecs:cluster` condition, because ListTasks is not authorized against a task ARN); `ecs:DescribeClusters` on that cluster (the plan check `run location is usable` calls it); the task definition permissions the role already has (register and describe, on `*`); `iam:PassRole` on the execution role (and the task role, if the location has one); `logs:GetLogEvents` on the log group; and `secretsmanager:GetSecretValue` on the job secrets.

The security group the example creates allows egress only on `run_location_egress_ports` (default 443, which S3, the image registry and CloudWatch Logs use). Add the port of each database the code reaches. If the code installs packages at run time, add the port of the package mirror too (80 for Debian's default sources); an image that already holds what the code needs avoids that.

With `enable_run_location = true` the target-account example creates the cluster, the log group, the execution role and the security group, and adds those statements to the deployment role. Its outputs `run_location` and `run_location_accounts_yaml` give the values to write under `run_locations` in `accounts.yaml` (see [YAML reference](../yaml-reference.md#run-locations)). The subnets are yours to name. The example creates no task role, so it grants no `iam:PassRole` for one: add the role to the statement if a location uses `task_role`.

An `ecs-run-task` step with `entrypoint` registers a one-off task definition revision and deregisters it afterwards, so the deployment role also needs `ecs:DeregisterTaskDefinition` on the named families. `enable_ecs_run_task` adds it.

### Access for ecr-promote

An `ecr-promote` step uses the deployment role of two accounts: the environment's, which receives the image, and the account named in `from_account` (the environment's own when it is left out), which holds the image. Both accounts must be connected, and the source one may be a read-only account in `accounts.yaml`. In the target-account Terraform of each, set `enable_ecr_promote = true` and fill in the repositories that account plays a part in (it is off by default):

- **The account that receives the image:** `ecr_promote_destination_repository_arns`, the service repositories. The deployment role may then call `ecr:BatchCheckLayerAvailability`, `InitiateLayerUpload`, `UploadLayerPart`, `CompleteLayerUpload`, `PutImage`, `BatchGetImage` and `DescribeImages` on them. With `to_regions`, the list must hold the repository's ARN in every listed region.
- **The account that holds the image:** `ecr_promote_source_repository_arns`, the repositories the images are read from. The deployment role may then call `ecr:BatchGetImage`, `GetDownloadUrlForLayer`, `DescribeImages` and `BatchCheckLayerAvailability` on them, and nothing is written. It may also call `ecr:DescribeImageScanFindings` (used by `scan`) on them; with enhanced scanning (Amazon Inspector) the role also needs `inspector2:ListFindings` and `inspector2:ListCoverage` (resource `*`), which the example grants with `ecr_promote_read_enhanced_findings = true`. With `signed_by`, it may also call `ecr:DescribeImageSigningStatus` on them, which the example grants with `ecr_promote_read_signing_status = true`.

Both lists name full repository ARNs, with no wildcard. No `ecr:GetAuthorizationToken` is needed: Yumdrake uses the ECR API, not a Docker client.

## Connect the account

1. Open **Admin, AWS accounts**.
2. Under **Connect AWS account**, enter a **Name** (up to 100 characters, unique) and the 12-digit **AWS account ID**.
3. For both **Discovery** and **Deployment**, choose the access method:
   - **Role (recommended)**: enter the **role ARN** and, if the role requires it, the **external ID**. Nothing long-lived is stored; Yumdrake assumes the role when it needs it. The role must be in the account you entered.
   - **Access key and secret key**: enter the key ID (12 to 128 letters and digits) and the secret (no spaces, up to 512 characters). The secret is stored encrypted and can never be read back.
4. Save.

Use **Test** on the account row. The test makes a real call with the discovery credential and checks that it signs in to the right account. For the deployment credential it only checks that a role ARN is in the right account: the runner confirms the account itself when it plans a run.

An account is matched to environments by `aws_account` in `accounts.yaml`, where each account lists its environments, so the row shows which environments use it.

## Edit a connection

On the account's row, choose **Edit**. You can change the name and both credentials. The AWS account ID cannot change; to use another account, connect it as a new one.

A stored secret shows **Unchanged** and is kept as it is. To replace it, press **Replace** and enter the new one. A new access key ID needs its new secret.

If someone else saved a change to this account after you opened the form, the save fails with a 409 message. Reload the page and make your changes again.

## What can go wrong

| Result | Meaning |
| --- | --- |
| `AccountMismatch` | The credential belongs to another account than the one you entered. |
| `AccessDenied` or another AWS code | AWS refused to assume the role. Check the role's trust policy and the external ID. |
| `Timeout` | AWS did not answer within 20 seconds. |
| `422`, "a role is in another account than the connection" | A role ARN is in a different account than `account_id`. |
| `409` | An account with that name or ID already exists. |
| A run cannot be created: an account is not connected | The environment's account, or the account of a service's ECR repository, has no connection. |

See also [Rotate secrets and tokens](rotate-secrets-and-tokens.md) for replacing keys later, and the [API reference](../api-reference.md#connections).
