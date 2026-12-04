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

For jobs that use `lambda-deploy` or `lambda-invoke`, set `enable_lambda` to `true` (default false) and list the functions in `lambda_function_names` (names, not ARNs). Both are needed: with `enable_lambda` and no names the role gets no Lambda permission. The deployment role then gets, on those functions only (the function, its versions and its aliases, any region of the account): `lambda:GetFunction`, `lambda:GetFunctionConfiguration`, `lambda:GetAlias`, `lambda:ListVersionsByFunction`, `lambda:UpdateFunctionCode`, `lambda:PublishVersion`, `lambda:UpdateAlias` and `lambda:InvokeFunction`; and, for the packages Lambda reads with the role's permissions, `s3:GetObjectVersion` on the build buckets and `ecr:GetDownloadUrlForLayer` on the named repositories. See [Deploy a Lambda function](deploy-a-lambda-function.md).

A function deployed from a container image needs one more thing on the repository side, which this module does not grant: Lambda itself must be allowed to pull from the repository. Either the repository has a policy that allows the principal `lambda.amazonaws.com` to `ecr:BatchGetImage` and `ecr:GetDownloadUrlForLayer` (with a condition on the function's ARN if you want it narrow), or the deployment role holds `ecr:GetRepositoryPolicy` and `ecr:SetRepositoryPolicy` on the repository so that Lambda can add the policy itself the first time. Add one of the two yourself; nothing is granted for it by default.

For jobs that use `ec2-action` or `asg-action`, set `enable_ec2_actions` or `enable_asg_actions` to `true` in the target account's Terraform (both default to false). They add to the deployment role: `ec2:DescribeInstances`, `ec2:DescribeInstanceStatus`, `ec2:StartInstances`, `ec2:StopInstances` and `ec2:RebootInstances`; and `autoscaling:DescribeAutoScalingGroups`, `autoscaling:DescribeInstanceRefreshes`, `autoscaling:UpdateAutoScalingGroup`, `autoscaling:CreateOrUpdateTags`, `autoscaling:DeleteTags` and `autoscaling:StartInstanceRefresh`. `autoscaling:DescribeAutoScalingInstances` is added by either variable, because the `ec2-action` plan check uses it to refuse an instance that belongs to an Auto Scaling group. Starting an instance whose EBS volumes use a customer-managed KMS key also needs `kms:CreateGrant` on that key (the key policy or an IAM statement you add; the Terraform example does not); without it the instance returns to `stopped` and the leg times out. A missing permission fails the plan check with the action's name.

For jobs that use `events-rule`, set `enable_events_rules` to `true` (default false). It adds `events:ListRules`, which cannot be limited to a resource, and `events:ListTagsForResource`, `events:DescribeRule`, `events:DisableRule`, `events:EnableRule`, `events:TagResource` and `events:UntagResource` on the rules of the account (any region, any event bus). Be aware that this lets the deployment role switch off any rule of the account.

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
