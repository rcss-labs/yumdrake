# An optional run location: the place in this account where a run-code step with
# run_in starts its task. Nothing here is created unless enable_run_location is
# true. The runner only calls the AWS API (with the deployment role); the task
# only makes outbound connections. Nothing in Yumdrake's account connects into
# this VPC.

locals {
  run_location_enabled = var.enable_run_location

  run_location_cluster_name = "${var.name_prefix}-tasks"
  run_location_log_group    = "/${var.name_prefix}/tasks"

  run_location_cluster_arn   = "arn:${local.partition}:ecs:${var.region}:${local.account_id}:cluster/${local.run_location_cluster_name}"
  run_location_task_arns     = "arn:${local.partition}:ecs:${var.region}:${local.account_id}:task/${local.run_location_cluster_name}/*"
  run_location_log_group_arn = "arn:${local.partition}:logs:${var.region}:${local.account_id}:log-group:${local.run_location_log_group}:*"
  run_location_family_arns   = "arn:${local.partition}:ecs:${var.region}:${local.account_id}:task-definition/yumdrake-run-code-*:*"        # every revision of the yumdrake-run-code-<hash> families
  job_secrets_arn_pattern    = "arn:${local.partition}:secretsmanager:${var.region}:${local.account_id}:secret:${var.job_secrets_prefix}*" # *: the random suffix Secrets Manager adds to a secret's ARN
}

resource "aws_ecs_cluster" "run_location" {
  count = local.run_location_enabled ? 1 : 0

  name = local.run_location_cluster_name
}

resource "aws_ecs_cluster_capacity_providers" "run_location" {
  count = local.run_location_enabled ? 1 : 0

  cluster_name       = aws_ecs_cluster.run_location[0].name
  capacity_providers = ["FARGATE", "FARGATE_SPOT"]
}

resource "aws_cloudwatch_log_group" "run_location" {
  count = local.run_location_enabled ? 1 : 0

  name              = local.run_location_log_group
  retention_in_days = var.run_location_log_retention_days
}

# The tasks have no inbound rule at all: nothing is ever sent to them.
resource "aws_security_group" "run_location" {
  count = local.run_location_enabled ? 1 : 0

  name        = "${var.name_prefix}-tasks"
  description = "Yumdrake run-code tasks (no inbound rules)"
  vpc_id      = var.run_location_vpc_id
}

# 0.0.0.0/0 here is a route, not an exposure: nothing can connect in. The task
# reaches S3, the image registry and CloudWatch Logs on 443, and the databases the
# code talks to on their ports. Tighten it to your NAT, endpoint and database ranges if you can.
resource "aws_vpc_security_group_egress_rule" "run_location" {
  for_each = local.run_location_enabled ? toset([for port in var.run_location_egress_ports : tostring(port)]) : toset([])

  security_group_id = aws_security_group.run_location[0].id
  description       = "TCP ${each.value} out"
  cidr_ipv4         = "0.0.0.0/0"
  ip_protocol       = "tcp"
  from_port         = tonumber(each.value)
  to_port           = tonumber(each.value)
}

data "aws_iam_policy_document" "run_location_execution_trust" {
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

# What ECS itself needs to start a run-code task: pull the image, write the log,
# and read the job secrets it sets as environment variables.
resource "aws_iam_role" "run_location_execution" {
  count = local.run_location_enabled ? 1 : 0

  name               = "${var.name_prefix}-task-execution"
  assume_role_policy = data.aws_iam_policy_document.run_location_execution_trust.json
}

data "aws_iam_policy_document" "run_location_execution" {
  statement {
    sid       = "WriteTheLogOfRunCodeTasks"
    actions   = ["logs:CreateLogStream", "logs:PutLogEvents"]
    resources = [local.run_location_log_group_arn]
  }

  # ecr:GetAuthorizationToken takes no resource.
  dynamic "statement" {
    for_each = length(var.run_location_ecr_repository_arns) > 0 ? [1] : []
    content {
      sid       = "GetAnEcrLoginToken"
      actions   = ["ecr:GetAuthorizationToken"]
      resources = ["*"]
    }
  }

  dynamic "statement" {
    for_each = length(var.run_location_ecr_repository_arns) > 0 ? [1] : []
    content {
      sid       = "PullNamedImages"
      actions   = ["ecr:BatchGetImage", "ecr:GetDownloadUrlForLayer"]
      resources = var.run_location_ecr_repository_arns
    }
  }

  # Add kms:Decrypt on the key if a customer-managed key encrypts the secrets.
  statement {
    sid       = "ReadJobSecretsForRunCodeTasks"
    actions   = ["secretsmanager:GetSecretValue"]
    resources = [local.job_secrets_arn_pattern]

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

resource "aws_iam_role_policy" "run_location_execution" {
  count = local.run_location_enabled ? 1 : 0

  name   = "execution"
  role   = aws_iam_role.run_location_execution[0].id
  policy = data.aws_iam_policy_document.run_location_execution.json

  lifecycle {
    precondition {
      condition     = var.run_location_vpc_id != "" && length(var.run_location_subnet_ids) > 0
      error_message = "A run location needs run_location_vpc_id and at least one id in run_location_subnet_ids."
    }
  }
}
