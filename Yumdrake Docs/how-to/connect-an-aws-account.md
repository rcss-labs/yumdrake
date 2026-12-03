# Connect an AWS account

Every AWS account that holds a service you deploy, or an environment's ECR repository, must be connected before runs can be created for it. A connection holds **two separate credentials**:

- **Discovery**: read-only. The orchestrator uses it to list ECS services, tasks and ECR image tags.
- **Deployment**: the runners use it to read ECR, write config files to S3, register task definitions and update ECS services.

They are separate on purpose: the orchestrator can never decrypt or use the deployment credential. See [Security](../security.md#credential-separation).

You need the `manage_connections` permission.

## Before you start

1. Create the two roles in the target account. The Terraform example in `deploy/terraform/example/target-account` creates `<name_prefix>-discovery` and `<name_prefix>-deployment` with least-privilege policies; see [Installation](../installation.md#the-target-account-module). Each role trusts only the matching Yumdrake task role, and only with an external ID.
2. Note both role ARNs and both external IDs.

For jobs that use `ec2-action` or `asg-action`, set `enable_ec2_actions` or `enable_asg_actions` to `true` in the target account's Terraform (both default to false). They add to the deployment role: `ec2:DescribeInstances`, `ec2:DescribeInstanceStatus`, `ec2:StartInstances`, `ec2:StopInstances` and `ec2:RebootInstances`; and `autoscaling:DescribeAutoScalingGroups`, `autoscaling:DescribeInstanceRefreshes`, `autoscaling:UpdateAutoScalingGroup`, `autoscaling:CreateOrUpdateTags`, `autoscaling:DeleteTags` and `autoscaling:StartInstanceRefresh`. `autoscaling:DescribeAutoScalingInstances` is added by either variable, because the `ec2-action` plan check uses it to refuse an instance that belongs to an Auto Scaling group. Starting an instance whose EBS volumes use a customer-managed KMS key also needs `kms:CreateGrant` on that key (the key policy or an IAM statement you add; the Terraform example does not); without it the instance returns to `stopped` and the leg times out. A missing permission fails the plan check with the action's name.

### Access for ecr-promote

An `ecr-promote` step uses the deployment role of two accounts: the environment's, which receives the image, and the account named in `from_account` (the environment's own when it is left out), which holds the image. Both accounts must be connected, and the source one may be a read-only account in `accounts.yaml`. In the target-account Terraform of each, set `enable_ecr_promote = true` and fill in the repositories that account plays a part in (it is off by default):

- **The account that receives the image:** `ecr_promote_destination_repository_arns`, the service repositories. The deployment role may then call `ecr:BatchCheckLayerAvailability`, `InitiateLayerUpload`, `UploadLayerPart`, `CompleteLayerUpload`, `PutImage`, `BatchGetImage` and `DescribeImages` on them.
- **The account that holds the image:** `ecr_promote_source_repository_arns`, the repositories the images are read from. The deployment role may then call `ecr:BatchGetImage`, `GetDownloadUrlForLayer`, `DescribeImages` and `BatchCheckLayerAvailability` on them, and nothing is written.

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
