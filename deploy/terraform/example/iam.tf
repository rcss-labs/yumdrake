# IAM for the two services. Every statement is listed in REVIEW.md.
#
#   orchestrator task role: assumes ONLY discovery roles; decrypts only its own
#     purposes; can encrypt (never decrypt) deployment credentials; reads and
#     writes the log archive. No access to config copies.
#   runner task role: assumes ONLY deployment roles; decrypts deployment
#     credentials and the GitHub connection; uses the config-copies key and bucket;
#     with workspace_enabled, the workspace bucket; with run_code_cluster_arn, starts
#     one-off tasks in that cluster.
#   execution roles (one each for the orchestrator, the runner and the migrate
#     task): what ECS itself needs to start that task (its logs, its secrets).
#     Only the migrate role reads the database owner's password.

data "aws_iam_policy_document" "tasks_trust" {
  statement {
    actions = ["sts:AssumeRole"]
    principals {
      type        = "Service"
      identifiers = ["ecs-tasks.amazonaws.com"]
    }
    condition {
      test     = "StringEquals"
      variable = "aws:SourceAccount"
      values   = [local.account_id]
    }
  }
}

# ---------------------------------------------------------------- orchestrator

resource "aws_iam_role" "orchestrator_task" {
  name               = local.orchestrator_task_role_name
  assume_role_policy = data.aws_iam_policy_document.tasks_trust.json
}

data "aws_iam_policy_document" "orchestrator_task" {
  # Discovery roles only. With an empty list there is no statement at all.
  dynamic "statement" {
    for_each = length(var.discovery_role_arns) > 0 ? [1] : []
    content {
      sid       = "AssumeDiscoveryRolesOnly"
      actions   = ["sts:AssumeRole"]
      resources = var.discovery_role_arns
    }
  }

  statement {
    sid       = "UseOwnSecretsPurposes"
    actions   = ["kms:Decrypt", "kms:Encrypt"]
    resources = [aws_kms_key.secrets.arn]
    condition {
      test     = "StringEquals"
      variable = "kms:EncryptionContext:purpose"
      values   = local.orchestrator_purposes
    }
  }

  # Encrypt only: the orchestrator stores a deployment credential the user typed
  # but can never read one back.
  statement {
    sid       = "EncryptDeploymentSecretsNeverDecrypt"
    actions   = ["kms:Encrypt"]
    resources = [aws_kms_key.secrets.arn]
    condition {
      test     = "StringEquals"
      variable = "kms:EncryptionContext:purpose"
      values   = [local.deployment_purpose]
    }
  }

  statement {
    sid       = "ReadWriteAndPruneLogArchive" # DeleteObject: the orchestrator removes an archive and its index row together at YUMDRAKE_LOG_ARCHIVE_RETENTION
    actions   = ["s3:GetObject", "s3:PutObject", "s3:DeleteObject"]
    resources = ["${aws_s3_bucket.log_archive.arn}/*"] # every object in this one bucket: S3 object ARNs end in /*
  }

  statement {
    sid       = "ListLogArchive"
    actions   = ["s3:ListBucket"]
    resources = [aws_s3_bucket.log_archive.arn]
  }

  # The orchestrator signs the webhooks of jobs with a secret a job names, and
  # checks the signature of a webhook trigger with the secret that trigger
  # names: the same secrets, in this account and region, as the runner's grant
  # above.
  dynamic "statement" {
    for_each = var.enable_webhook_secrets ? [1] : []
    content {
      sid       = "ReadJobSecretsToSignWebhooks"
      actions   = ["secretsmanager:GetSecretValue"]
      resources = [local.job_secrets_arn_pattern] # *: the random suffix Secrets Manager adds to a secret's ARN

      dynamic "condition" {
        for_each = var.job_secrets_tag
        content {
          test     = "StringEquals"
          variable = "secretsmanager:ResourceTag/${condition.key}"
          values   = [condition.value]
        }
      }
    }
  }

  # The orchestrator deletes a run's files from the workspace when the run ends.
  dynamic "statement" {
    for_each = var.workspace_enabled ? [1] : []
    content {
      sid       = "DeleteFinishedRunFilesFromWorkspace"
      actions   = ["s3:DeleteObject"]
      resources = ["${aws_s3_bucket.workspace[0].arn}/*"] # every object in this one bucket: S3 object ARNs end in /*
    }
  }

  dynamic "statement" {
    for_each = var.workspace_enabled ? [1] : []
    content {
      sid       = "ListWorkspaceToFindRunFiles"
      actions   = ["s3:ListBucket"]
      resources = [aws_s3_bucket.workspace[0].arn]
    }
  }
}

resource "aws_iam_role_policy" "orchestrator_task" {
  name   = "orchestrator"
  role   = aws_iam_role.orchestrator_task.id
  policy = data.aws_iam_policy_document.orchestrator_task.json
}

# ---------------------------------------------------------------- runner

resource "aws_iam_role" "runner_task" {
  name               = local.runner_task_role_name
  assume_role_policy = data.aws_iam_policy_document.tasks_trust.json
}

data "aws_iam_policy_document" "runner_task" {
  # The runner protects its own task from scale-in while it has legs in flight.
  statement {
    sid       = "ProtectOwnTaskFromScaleIn"
    actions   = ["ecs:GetTaskProtection", "ecs:UpdateTaskProtection"]
    resources = ["arn:${local.partition}:ecs:${var.region}:${local.account_id}:task/${aws_ecs_cluster.this.name}/*"]
  }

  # Deployment roles only. With an empty list there is no statement at all.
  dynamic "statement" {
    for_each = length(var.deployment_role_arns) > 0 ? [1] : []
    content {
      sid       = "AssumeDeploymentRolesOnly"
      actions   = ["sts:AssumeRole"]
      resources = var.deployment_role_arns
    }
  }

  statement {
    sid       = "DecryptDeploymentSecretsAndGithub"
    actions   = ["kms:Decrypt"]
    resources = [aws_kms_key.secrets.arn]
    condition {
      test     = "StringEquals"
      variable = "kms:EncryptionContext:purpose"
      values   = local.runner_secret_purposes
    }
  }

  statement {
    sid       = "UseOwnRunnerPurposes"
    actions   = ["kms:Encrypt", "kms:Decrypt"]
    resources = [aws_kms_key.secrets.arn]
    condition {
      test     = "StringEquals"
      variable = "kms:EncryptionContext:purpose"
      values   = local.runner_own_purposes
    }
  }

  # S3 server-side encryption calls KMS as the caller; ViaService limits the key
  # to requests that come through S3.
  statement {
    sid       = "UseConfigCopiesKeyThroughS3"
    actions   = ["kms:Decrypt", "kms:GenerateDataKey"]
    resources = [aws_kms_key.config_copies.arn]
    condition {
      test     = "StringEquals"
      variable = "kms:ViaService"
      values   = ["s3.${var.region}.amazonaws.com"]
    }
  }

  statement {
    sid       = "ReadAndWriteConfigCopies"
    actions   = ["s3:GetObject", "s3:PutObject"]
    resources = ["${aws_s3_bucket.config_copies.arn}/*"] # every object in this one bucket: S3 object ARNs end in /*
  }

  statement {
    sid       = "ListConfigCopies"
    actions   = ["s3:ListBucket"]
    resources = [aws_s3_bucket.config_copies.arn]
  }

  # The workspace, with the runner's own identity: it moves files between steps,
  # signs the links a run-code task uses, and clears what a build left. Also the
  # previous state of a publish is kept in the config-copies bucket above, not here.
  dynamic "statement" {
    for_each = var.workspace_enabled ? [1] : []
    content {
      sid       = "ReadWriteAndDeleteWorkspaceFiles"
      actions   = ["s3:GetObject", "s3:PutObject", "s3:DeleteObject", "s3:AbortMultipartUpload"]
      resources = ["${aws_s3_bucket.workspace[0].arn}/*"] # every object in this one bucket: S3 object ARNs end in /*
    }
  }

  dynamic "statement" {
    for_each = var.workspace_enabled ? [1] : []
    content {
      sid       = "ListWorkspace"
      actions   = ["s3:ListBucket"]
      resources = [aws_s3_bucket.workspace[0].arn]
    }
  }

  # run-code. ECS has no resource-level control for registering a task
  # definition, so the resource has to be "*"; the runner registers families
  # named yumdrake-run-code-<hash> and nothing else.
  dynamic "statement" {
    for_each = local.run_code_enabled ? [1] : []
    content {
      sid       = "RegisterAndReadRunCodeTaskDefinitions"
      actions   = ["ecs:RegisterTaskDefinition", "ecs:DescribeTaskDefinition"]
      resources = ["*"]
    }
  }

  dynamic "statement" {
    for_each = local.run_code_enabled ? [1] : []
    content {
      sid       = "RunTasksOfTheRunCodeFamiliesInTheNamedCluster"
      actions   = ["ecs:RunTask"]
      resources = ["arn:${local.partition}:ecs:${var.region}:${local.account_id}:task-definition/yumdrake-run-code-*:*"] # every revision of the yumdrake-run-code-<hash> families
      condition {
        test     = "ArnEquals"
        variable = "ecs:cluster"
        values   = [var.run_code_cluster_arn]
      }
    }
  }

  dynamic "statement" {
    for_each = local.run_code_enabled ? [1] : []
    content {
      sid       = "ObserveAndStopTasksOfTheNamedCluster"
      actions   = ["ecs:DescribeTasks", "ecs:StopTask"]
      resources = ["arn:${local.partition}:ecs:${var.region}:${local.account_id}:task/${local.run_code_cluster_name}/*"] # tasks of the one named cluster
    }
  }

  # ListTasks has no resource to name; the condition keeps it to the one cluster.
  dynamic "statement" {
    for_each = local.run_code_enabled ? [1] : []
    content {
      sid       = "ListTasksOfTheNamedCluster"
      actions   = ["ecs:ListTasks"]
      resources = ["*"]
      condition {
        test     = "ArnEquals"
        variable = "ecs:cluster"
        values   = [var.run_code_cluster_arn]
      }
    }
  }

  dynamic "statement" {
    for_each = local.run_code_enabled ? [1] : []
    content {
      sid       = "ReadRunCodeLogs"
      actions   = ["logs:GetLogEvents"]
      resources = ["arn:${local.partition}:logs:${var.region}:${local.account_id}:log-group:${var.run_code_log_group_name}:*"] # log streams of that one group
    }
  }

  # Read a job secret's value only to mask it in the run log (ECS reads it for the
  # task with the execution role). Secrets under the prefix, in this account and
  # region. Add kms:Decrypt on the key if a customer-managed key encrypts them.
  dynamic "statement" {
    for_each = local.run_code_enabled ? [1] : []
    content {
      sid       = "ReadJobSecretsToMaskThem"
      actions   = ["secretsmanager:GetSecretValue"]
      resources = [local.job_secrets_arn_pattern] # *: the random suffix Secrets Manager adds to a secret's ARN

      dynamic "condition" {
        for_each = var.job_secrets_tag
        content {
          test     = "StringEquals"
          variable = "secretsmanager:ResourceTag/${condition.key}"
          values   = [condition.value]
        }
      }
    }
  }

  dynamic "statement" {
    for_each = local.run_code_enabled ? [1] : []
    content {
      sid       = "PassOnlyTheRunCodeRolesToEcs"
      actions   = ["iam:PassRole"]
      resources = local.run_code_passable_roles
      condition {
        test     = "StringEquals"
        variable = "iam:PassedToService"
        values   = ["ecs-tasks.amazonaws.com"]
      }
    }
  }
}

resource "aws_iam_role_policy" "runner_task" {
  name   = "runner"
  role   = aws_iam_role.runner_task.id
  policy = data.aws_iam_policy_document.runner_task.json

  # The settings of run-code belong together: a half-set group would give the runner
  # permissions for tasks it cannot start, or tasks it cannot read the log of.
  lifecycle {
    precondition {
      condition     = !local.run_code_enabled || var.workspace_enabled
      error_message = "run-code keeps its files in the workspace: set workspace_enabled to true with run_code_cluster_arn."
    }
    precondition {
      condition = !local.run_code_enabled || (
        length(var.run_code_subnet_ids) > 0 && length(var.run_code_security_group_ids) > 0 &&
        var.run_code_execution_role_arn != "" && var.run_code_log_group_name != ""
      )
      error_message = "With run_code_cluster_arn set, also set run_code_subnet_ids, run_code_security_group_ids, run_code_execution_role_arn and run_code_log_group_name."
    }
  }
}

# ---------------------------------------------------------------- execution roles

# One execution role per task definition, so that each task's secrets can be
# read by its own role alone. Only the migrate role may read the database
# owner's password (the secret RDS manages); the services read their own
# passwords. The secrets are encrypted with the AWS-managed Secrets Manager key,
# whose key policy already lets principals that may call Secrets Manager use it.
locals {
  execution_roles = {
    orchestrator = {
      log_group_arn = aws_cloudwatch_log_group.orchestrator.arn
      secret_arns = [
        aws_secretsmanager_secret.service["orchestrator-database"].arn,
        aws_secretsmanager_secret.service["orchestrator-cache"].arn,
      ]
    }
    runner = {
      log_group_arn = aws_cloudwatch_log_group.runner.arn
      secret_arns = [
        aws_secretsmanager_secret.service["runner-database"].arn,
        aws_secretsmanager_secret.service["runner-cache"].arn,
      ]
    }
    migrate = {
      log_group_arn = aws_cloudwatch_log_group.migrate.arn
      secret_arns = [
        aws_db_instance.this.master_user_secret[0].secret_arn,
        aws_secretsmanager_secret.service["orchestrator-database"].arn,
        aws_secretsmanager_secret.service["runner-database"].arn,
      ]
    }
  }
}

resource "aws_iam_role" "execution" {
  for_each = local.execution_roles

  name               = "${local.name}-execution-${each.key}"
  assume_role_policy = data.aws_iam_policy_document.tasks_trust.json
}

data "aws_iam_policy_document" "execution" {
  for_each = local.execution_roles

  statement {
    sid       = "WriteOwnLogs"
    actions   = ["logs:CreateLogStream", "logs:PutLogEvents"]
    resources = ["${each.value.log_group_arn}:*"] # :* is the log streams of this one group
  }

  statement {
    sid       = "ReadOwnSecretsAndRegistryCredentials"
    actions   = ["secretsmanager:GetSecretValue"]
    resources = compact(concat(each.value.secret_arns, [var.registry_credentials_secret_arn]))
  }
}

resource "aws_iam_role_policy" "execution" {
  for_each = local.execution_roles

  name   = "execution"
  role   = aws_iam_role.execution[each.key].id
  policy = data.aws_iam_policy_document.execution[each.key].json
}
