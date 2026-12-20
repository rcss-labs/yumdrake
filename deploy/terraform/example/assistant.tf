# The optional AI assistant: a third ECS service, off unless assistant_enabled.
# Every resource here is gated on that variable.
#
# There is no load balancer and no listener. The orchestrator is the assistant's
# only client and the assistant is not reachable from anywhere else, so they
# find each other through ECS Service Connect (orchestrator:8080 and
# assistant:8090) and the security groups below allow exactly that traffic.

locals {
  assistant_task_role_name = "${local.name}-assistant-task"
}

resource "aws_service_discovery_http_namespace" "assistant" {
  count = var.assistant_enabled ? 1 : 0

  name        = "${local.name}-internal"
  description = "Service Connect namespace for the orchestrator and the assistant"
}

# ---------------------------------------------------------------- network

resource "aws_security_group" "assistant" {
  count = var.assistant_enabled ? 1 : 0

  name        = "${local.name}-assistant"
  description = "Assistant tasks (inbound from the orchestrator only)"
  vpc_id      = var.vpc_id
}

resource "aws_vpc_security_group_ingress_rule" "assistant_from_orchestrator" {
  count = var.assistant_enabled ? 1 : 0

  security_group_id            = aws_security_group.assistant[0].id
  description                  = "From the orchestrator only"
  referenced_security_group_id = aws_security_group.orchestrator.id
  ip_protocol                  = "tcp"
  from_port                    = 8090
  to_port                      = 8090
}

# The model provider (Bedrock or a provider's API) and Secrets Manager are
# reached over HTTPS. 0.0.0.0/0 is a route, not an exposure: nothing can connect
# in. Tighten it to your NAT or VPC endpoint ranges if you can.
resource "aws_vpc_security_group_egress_rule" "assistant_https" {
  count = var.assistant_enabled ? 1 : 0

  security_group_id = aws_security_group.assistant[0].id
  description       = "HTTPS to the model provider and AWS APIs"
  cidr_ipv4         = "0.0.0.0/0"
  ip_protocol       = "tcp"
  from_port         = 443
  to_port           = 443
}

resource "aws_vpc_security_group_egress_rule" "assistant_to_database" {
  count = var.assistant_enabled ? 1 : 0

  security_group_id            = aws_security_group.assistant[0].id
  description                  = "PostgreSQL"
  referenced_security_group_id = aws_security_group.database.id
  ip_protocol                  = "tcp"
  from_port                    = 5432
  to_port                      = 5432
}

resource "aws_vpc_security_group_egress_rule" "assistant_to_orchestrator" {
  count = var.assistant_enabled ? 1 : 0

  security_group_id            = aws_security_group.assistant[0].id
  description                  = "The orchestrator's API (the assistant reads as the signed-in person)"
  referenced_security_group_id = aws_security_group.orchestrator.id
  ip_protocol                  = "tcp"
  from_port                    = 8080
  to_port                      = 8080
}

# ---------------------------------------------------------------- IAM

resource "aws_iam_role" "assistant_task" {
  count = var.assistant_enabled ? 1 : 0

  name               = local.assistant_task_role_name
  assume_role_policy = data.aws_iam_policy_document.tasks_trust.json
}

# The whole of what the assistant may do in AWS: invoke the listed models, read
# its own secrets and read the public AWS price list (to look up what the models cost). Each model is one foundation-model ARN of this region,
# unless assistant_bedrock_global_profiles also allows its global inference
# profile; the secrets are those under the one prefix.
data "aws_iam_policy_document" "assistant_task" {
  count = var.assistant_enabled ? 1 : 0

  # Without a model id there is no statement (an empty resource list is invalid).
  dynamic "statement" {
    for_each = length(var.assistant_bedrock_model_ids) > 0 ? [1] : []
    content {
      sid     = "InvokeListedModelsOnly"
      actions = ["bedrock:InvokeModel", "bedrock:InvokeModelWithResponseStream"]
      resources = [
        for id in var.assistant_bedrock_model_ids : "arn:${local.partition}:bedrock:${var.region}::foundation-model/${id}"
      ]
    }
  }

  # With assistant_bedrock_global_profiles, also the global inference profile of each model
  # (global.<id>, the only way current Claude models are offered on Bedrock), and the model in
  # every region that profile may send a call to: Bedrock checks both. The profile is named in
  # this region; the foundation model is named for any region and for the global destination.
  dynamic "statement" {
    for_each = var.assistant_bedrock_global_profiles && length(var.assistant_bedrock_model_ids) > 0 ? [1] : []
    content {
      sid     = "InvokeListedModelsThroughTheGlobalProfile"
      actions = ["bedrock:InvokeModel", "bedrock:InvokeModelWithResponseStream"]
      resources = flatten([
        for id in var.assistant_bedrock_model_ids : [
          "arn:${local.partition}:bedrock:${var.region}:${local.account_id}:inference-profile/global.${id}",
          "arn:${local.partition}:bedrock:*::foundation-model/${id}",
          "arn:${local.partition}:bedrock:::foundation-model/${id}",
        ]
      ])
    }
  }

  statement {
    sid       = "ReadOwnSecretsOnly"
    actions   = ["secretsmanager:GetSecretValue"]
    resources = ["arn:${local.partition}:secretsmanager:${var.region}:${local.account_id}:secret:${var.assistant_secrets_prefix}*"] # *: the random suffix Secrets Manager adds to a secret's ARN
  }

  # The Bedrock model prices come from the AWS Price List API. pricing:GetProducts reads public price
  # data only and has no resource-level permissions, so a wildcard is the only resource it accepts.
  statement {
    sid       = "ReadPublicPriceList"
    actions   = ["pricing:GetProducts"]
    resources = ["*"]
  }
}

resource "aws_iam_role_policy" "assistant_task" {
  count = var.assistant_enabled ? 1 : 0

  name   = "assistant"
  role   = aws_iam_role.assistant_task[0].id
  policy = data.aws_iam_policy_document.assistant_task[0].json
}

resource "aws_iam_role" "assistant_execution" {
  count = var.assistant_enabled ? 1 : 0

  name               = "${local.name}-execution-assistant"
  assume_role_policy = data.aws_iam_policy_document.tasks_trust.json
}

# What ECS needs to start the assistant task: its logs and its two secrets
# (the AWS-managed Secrets Manager key needs no extra grant, as in iam.tf).
data "aws_iam_policy_document" "assistant_execution" {
  count = var.assistant_enabled ? 1 : 0

  statement {
    sid       = "WriteOwnLogs"
    actions   = ["logs:CreateLogStream", "logs:PutLogEvents"]
    resources = ["${aws_cloudwatch_log_group.assistant[0].arn}:*"] # :* is the log streams of this one group
  }

  statement {
    sid     = "ReadOwnSecretsAndRegistryCredentials"
    actions = ["secretsmanager:GetSecretValue"]
    resources = compact([
      aws_secretsmanager_secret.service["assistant-database"].arn,
      aws_secretsmanager_secret.service["assistant-shared-key"].arn,
      var.registry_credentials_secret_arn,
    ])
  }
}

resource "aws_iam_role_policy" "assistant_execution" {
  count = var.assistant_enabled ? 1 : 0

  name   = "execution"
  role   = aws_iam_role.assistant_execution[0].id
  policy = data.aws_iam_policy_document.assistant_execution[0].json
}

# The two existing tasks that gain one secret each when the assistant is on.
# They are separate policies so iam.tf is the same with the assistant off.
data "aws_iam_policy_document" "orchestrator_execution_assistant" {
  count = var.assistant_enabled ? 1 : 0

  statement {
    sid       = "ReadAssistantSharedKey"
    actions   = ["secretsmanager:GetSecretValue"]
    resources = [aws_secretsmanager_secret.service["assistant-shared-key"].arn]
  }
}

resource "aws_iam_role_policy" "orchestrator_execution_assistant" {
  count = var.assistant_enabled ? 1 : 0

  name   = "assistant-shared-key"
  role   = aws_iam_role.execution["orchestrator"].id
  policy = data.aws_iam_policy_document.orchestrator_execution_assistant[0].json
}

data "aws_iam_policy_document" "migrate_execution_assistant" {
  count = var.assistant_enabled ? 1 : 0

  statement {
    sid       = "ReadAssistantDatabasePassword"
    actions   = ["secretsmanager:GetSecretValue"]
    resources = [aws_secretsmanager_secret.service["assistant-database"].arn]
  }
}

resource "aws_iam_role_policy" "migrate_execution_assistant" {
  count = var.assistant_enabled ? 1 : 0

  name   = "assistant-database"
  role   = aws_iam_role.execution["migrate"].id
  policy = data.aws_iam_policy_document.migrate_execution_assistant[0].json
}

# ---------------------------------------------------------------- service

resource "aws_cloudwatch_log_group" "assistant" {
  count = var.assistant_enabled ? 1 : 0

  name              = "/${local.name}/assistant"
  retention_in_days = var.cloudwatch_log_retention_days
}

resource "aws_ecs_task_definition" "assistant" {
  count = var.assistant_enabled ? 1 : 0

  family                   = "${local.name}-assistant"
  requires_compatibilities = ["FARGATE"]
  network_mode             = "awsvpc"
  cpu                      = var.assistant_cpu
  memory                   = var.assistant_memory
  execution_role_arn       = aws_iam_role.assistant_execution[0].arn
  task_role_arn            = aws_iam_role.assistant_task[0].arn

  runtime_platform {
    operating_system_family = "LINUX"
    cpu_architecture        = var.cpu_architecture
  }

  container_definitions = jsonencode([
    merge({
      name      = "assistant"
      image     = local.assistant_image
      essential = true

      portMappings = [{ name = "assistant", containerPort = 8090, protocol = "tcp" }]
      environment = [
        { name = "AWS_REGION", value = var.region },
        { name = "YUMDRAKE_ASSISTANT_DATABASE_URL", value = local.assistant_database_url },
        { name = "YUMDRAKE_ORCHESTRATOR_URL", value = "http://orchestrator:8080" },
        { name = "YUMDRAKE_ASSISTANT_SECRETS_PREFIX", value = var.assistant_secrets_prefix },
        { name = "YUMDRAKE_ASSISTANT_MIGRATE_ON_START", value = "true" },
      ]
      secrets = [
        { name = "PGPASSWORD", valueFrom = aws_secretsmanager_secret.service["assistant-database"].arn },
        { name = "YUMDRAKE_ASSISTANT_SHARED_KEY", valueFrom = aws_secretsmanager_secret.service["assistant-shared-key"].arn },
      ]
      readonlyRootFilesystem = true
      stopTimeout            = 30

      # The image has no shell, so the check is the binary's own subcommand.
      healthCheck = {
        command     = ["CMD", "/yumdrake-assistant", "healthcheck"]
        interval    = 15
        timeout     = 5
        retries     = 3
        startPeriod = 30
      }

      logConfiguration = {
        logDriver = "awslogs"
        options = {
          "awslogs-group"         = aws_cloudwatch_log_group.assistant[0].name
          "awslogs-region"        = var.region
          "awslogs-stream-prefix" = "assistant"
        }
      }
    }, local.repository_credentials)
  ])
}

resource "aws_ecs_service" "assistant" {
  count = var.assistant_enabled ? 1 : 0

  name            = "${local.name}-assistant"
  cluster         = aws_ecs_cluster.this.id
  task_definition = aws_ecs_task_definition.assistant[0].arn
  desired_count   = 1
  launch_type     = "FARGATE"

  deployment_minimum_healthy_percent = 100
  deployment_maximum_percent         = 200
  propagate_tags                     = "SERVICE"

  deployment_circuit_breaker {
    enable   = true
    rollback = true
  }

  network_configuration {
    subnets          = var.private_subnet_ids
    security_groups  = [aws_security_group.assistant[0].id]
    assign_public_ip = false
  }

  service_connect_configuration {
    enabled   = true
    namespace = aws_service_discovery_http_namespace.assistant[0].arn

    service {
      port_name      = "assistant"
      discovery_name = "assistant"
      client_alias {
        port     = 8090
        dns_name = "assistant"
      }
    }
  }
}
