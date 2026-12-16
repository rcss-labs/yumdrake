# ECS on Fargate: the orchestrator behind the load balancer, the runner with no
# inbound traffic and with scaling on slot utilization.
#
# Comments marked "read from plan N onward" name settings that the application
# reads only from that plan of the implementation onward; earlier versions
# ignore them, so setting them is harmless, but the feature they switch on is
# not there until then.

resource "aws_ecs_cluster" "this" {
  name = local.name

  setting {
    name  = "containerInsights"
    value = "enabled"
  }

  # Service Connect lets the orchestrator and the assistant find each other by
  # name. Absent unless the assistant is enabled, so a deployment without it
  # plans no change to the cluster.
  dynamic "service_connect_defaults" {
    for_each = var.assistant_enabled ? [1] : []
    content {
      namespace = aws_service_discovery_http_namespace.assistant[0].arn
    }
  }
}

# Fargate for the orchestrator and the first runners, Fargate Spot for the runners scaling adds.
resource "aws_ecs_cluster_capacity_providers" "this" {
  cluster_name       = aws_ecs_cluster.this.name
  capacity_providers = ["FARGATE", "FARGATE_SPOT"]
}

resource "aws_cloudwatch_log_group" "orchestrator" {
  name              = "/${local.name}/orchestrator"
  retention_in_days = var.cloudwatch_log_retention_days
}

resource "aws_cloudwatch_log_group" "runner" {
  name              = "/${local.name}/runner"
  retention_in_days = var.cloudwatch_log_retention_days
}

resource "aws_cloudwatch_log_group" "migrate" {
  name              = "/${local.name}/migrate"
  retention_in_days = var.cloudwatch_log_retention_days
}

locals {
  # Settings both services read. Secrets are never plain values: the database
  # and cache passwords come from Secrets Manager (see secrets below). The
  # database URL and the cache user are each service's own (added below).
  common_environment = concat(
    [
      { name = "AWS_REGION", value = var.region },
      { name = "YUMDRAKE_ENV", value = "prod" }, # read from plan 4 onward
      { name = "YUMDRAKE_LOG_LEVEL", value = var.log_level },
      # Where job secrets may live: the orchestrator checks an entry when it is saved,
      # the runner again when it plans a step that uses it.
      { name = "YUMDRAKE_SECRETS_ACCOUNT", value = local.account_id },
      { name = "YUMDRAKE_SECRETS_PREFIX", value = var.job_secrets_prefix },
      { name = "YUMDRAKE_VALKEY_ADDR", value = local.valkey_addr },
      { name = "YUMDRAKE_VALKEY_TLS", value = "true" },                  # read by the orchestrator once it supports TLS; the cache has encryption in transit
      { name = "YUMDRAKE_SECRETS_MODE", value = "kms" },                 # read from plan 5 onward
      { name = "YUMDRAKE_KMS_KEY_ID", value = aws_kms_key.secrets.arn }, # read from plan 5 onward
    ],
    var.aws_endpoint_url == "" ? [] : [
      { name = "YUMDRAKE_AWS_ENDPOINT_URL", value = var.aws_endpoint_url }, # read from plan 5 onward
    ],
  )

  # The database URLs have no password. The PostgreSQL client library reads the
  # PGPASSWORD environment variable when the URL has none. Each task gets only
  # its own: the services their own role's password, and the migrate task the
  # owner's password (the "password" field of the secret RDS manages) together
  # with the two service passwords it sets. Check that your version of the
  # application's database driver reads PGPASSWORD (see the README).
  orchestrator_secrets = concat([
    { name = "PGPASSWORD", valueFrom = aws_secretsmanager_secret.service["orchestrator-database"].arn },
    { name = "YUMDRAKE_VALKEY_PASSWORD", valueFrom = aws_secretsmanager_secret.service["orchestrator-cache"].arn },
    ], var.assistant_enabled ? [
    { name = "YUMDRAKE_ASSISTANT_SHARED_KEY", valueFrom = aws_secretsmanager_secret.service["assistant-shared-key"].arn },
  ] : [])
  runner_secrets = [
    { name = "PGPASSWORD", valueFrom = aws_secretsmanager_secret.service["runner-database"].arn },
    { name = "YUMDRAKE_VALKEY_PASSWORD", valueFrom = aws_secretsmanager_secret.service["runner-cache"].arn },
  ]
  migrate_secrets = concat([
    { name = "PGPASSWORD", valueFrom = "${aws_db_instance.this.master_user_secret[0].secret_arn}:password::" },
    { name = "YUMDRAKE_ORCHESTRATOR_DATABASE_PASSWORD", valueFrom = aws_secretsmanager_secret.service["orchestrator-database"].arn },
    { name = "YUMDRAKE_RUNNER_DATABASE_PASSWORD", valueFrom = aws_secretsmanager_secret.service["runner-database"].arn },
    ], var.assistant_enabled ? [
    { name = "YUMDRAKE_ASSISTANT_DATABASE_PASSWORD", valueFrom = aws_secretsmanager_secret.service["assistant-database"].arn },
  ] : [])

  # What the orchestrator and the migrate task share: the migrate task loads the
  # orchestrator's settings too, and only its database URL differs.
  orchestrator_base_environment = concat(local.common_environment, [
    { name = "YUMDRAKE_PUBLIC_URL", value = local.public_url },
    { name = "YUMDRAKE_HTTP_ADDR", value = ":8080" },
    { name = "YUMDRAKE_LOG_BUCKET", value = aws_s3_bucket.log_archive.id }, # read from plan 5 onward
    # The same retention as the bucket's lifecycle rule (default 365 days = 8760h), so the index rows go when the objects do.
    { name = "YUMDRAKE_LOG_ARCHIVE_RETENTION", value = "${var.log_archive_retention_days * 24}h" },
    { name = "YUMDRAKE_METRICS", value = var.metrics_mode },
    { name = "YUMDRAKE_METRICS_INTERVAL", value = "${var.metrics_interval_seconds}s" },
    # The dimensions the alarms and scaling expect on every metric (Name=value,Name=value; empty for none).
    { name = "YUMDRAKE_METRICS_DIMENSIONS", value = join(",", [for k, v in var.metric_dimensions : "${k}=${v}"]) },
  ])

  # The Prometheus listener is mapped and its port opened only when a scraper group is named (network.tf).
  prometheus_scrape_enabled = contains(split(",", var.metrics_mode), "prometheus") && var.metrics_scrape_security_group_id != ""

  # Traces are off unless an OTLP endpoint is set; the orchestrator and the runner get the same two settings.
  tracing_environment = var.otlp_endpoint == "" ? [] : [
    { name = "YUMDRAKE_TRACES", value = "otlp" },
    { name = "OTEL_EXPORTER_OTLP_ENDPOINT", value = var.otlp_endpoint },
  ]

  # The workspace bucket: the orchestrator deletes a run's files from it, the runner moves them.
  workspace_environment = var.workspace_enabled ? [{ name = "YUMDRAKE_WORKSPACE_BUCKET", value = aws_s3_bucket.workspace[0].id }] : []

  run_code_environment = local.run_code_enabled ? concat([
    { name = "YUMDRAKE_RUN_CODE_CLUSTER", value = var.run_code_cluster_arn },
    { name = "YUMDRAKE_RUN_CODE_SUBNETS", value = join(",", var.run_code_subnet_ids) },
    { name = "YUMDRAKE_RUN_CODE_SECURITY_GROUPS", value = join(",", var.run_code_security_group_ids) },
    { name = "YUMDRAKE_RUN_CODE_EXECUTION_ROLE_ARN", value = var.run_code_execution_role_arn },
    { name = "YUMDRAKE_RUN_CODE_LOG_GROUP", value = var.run_code_log_group_name },
    ], var.run_code_task_role_arn == "" ? [] : [
    { name = "YUMDRAKE_RUN_CODE_TASK_ROLE_ARN", value = var.run_code_task_role_arn },
  ]) : []

  orchestrator_environment = concat(local.orchestrator_base_environment, local.workspace_environment, local.tracing_environment, [
    { name = "YUMDRAKE_DATABASE_URL", value = local.orchestrator_database_url },
    { name = "YUMDRAKE_VALKEY_USERNAME", value = local.orchestrator_cache_user },
    # The migrate task applies the migrations before the service starts.
    { name = "YUMDRAKE_MIGRATE_ON_START", value = "false" },
    # The load balancer is the only proxy whose X-Forwarded-For is believed.
    { name = "YUMDRAKE_TRUSTED_PROXIES", value = join(",", var.load_balancer_subnet_cidrs) },
    ], var.assistant_enabled ? [
    # The assistant's Service Connect name (assistant.tf).
    { name = "YUMDRAKE_ASSISTANT_URL", value = "http://assistant:8090" },
  ] : [])

  migrate_environment = concat(local.orchestrator_base_environment, [
    { name = "YUMDRAKE_DATABASE_URL", value = local.migrate_database_url },
  ])

  runner_environment = concat(local.common_environment, [
    { name = "YUMDRAKE_DATABASE_URL", value = local.runner_database_url },
    { name = "YUMDRAKE_VALKEY_USERNAME", value = local.runner_cache_user },
    { name = "YUMDRAKE_RUNNER_CONCURRENCY", value = tostring(var.runner_concurrency) }, # read from plan 4 onward
    # Legs get this long to finish after SIGTERM; the 30 s left of stopTimeout cover the stop grace, the releases,
    # the last registry write, the log flush and the span export.
    { name = "YUMDRAKE_SHUTDOWN_TIMEOUT", value = "${var.runner_stop_timeout_seconds - 30}s" },
    # s3-publish unpacks the folder it publishes here: the one writable path of the runner.
    { name = "YUMDRAKE_TEMP_DIR", value = "/tmp" },
    { name = "YUMDRAKE_ARTIFACT_BUCKET", value = aws_s3_bucket.config_copies.id },    # read from plan 5 onward
    { name = "YUMDRAKE_ARTIFACT_KMS_KEY_ID", value = aws_kms_key.config_copies.arn }, # read from plan 5 onward
  ], local.workspace_environment, local.run_code_environment, local.tracing_environment)

  # Disk for s3-publish: per leg that publishes at once, the workspace unpack
  # limit (YUMDRAKE_WORKSPACE_MAX_UNPACKED_BYTES, 2 GiB) plus the archive of the
  # previous state (at most 4 GiB with the S3 artifact store). Fargate allows 21
  # to 200 GiB.
  runner_ephemeral_storage_gib = coalesce(var.runner_ephemeral_storage_gib, min(200, max(21, var.runner_concurrency * 6 + 1)))

  repository_credentials = var.registry_credentials_secret_arn == null ? {} : {
    repositoryCredentials = { credentialsParameter = var.registry_credentials_secret_arn }
  }
}

# ---------------------------------------------------------------- orchestrator

resource "aws_ecs_task_definition" "orchestrator" {
  family                   = "${local.name}-orchestrator"
  requires_compatibilities = ["FARGATE"]
  network_mode             = "awsvpc"
  cpu                      = var.orchestrator_cpu
  memory                   = var.orchestrator_memory
  execution_role_arn       = aws_iam_role.execution["orchestrator"].arn
  task_role_arn            = aws_iam_role.orchestrator_task.arn

  runtime_platform {
    operating_system_family = "LINUX"
    cpu_architecture        = var.cpu_architecture
  }

  container_definitions = jsonencode([
    merge({
      name      = "orchestrator"
      image     = local.orchestrator_image
      essential = true

      # The port is named only when Service Connect publishes it.
      portMappings = concat(
        [merge({ containerPort = 8080, protocol = "tcp" }, var.assistant_enabled ? { name = "orchestrator" } : {})],
        local.prometheus_scrape_enabled ? [{ containerPort = 9464, protocol = "tcp" }] : [],
      )
      environment            = local.orchestrator_environment
      secrets                = local.orchestrator_secrets
      readonlyRootFilesystem = true
      stopTimeout            = 30

      # The image has no shell, so the check is the binary's own subcommand.
      healthCheck = {
        command     = ["CMD", "/yumdrake-orchestrator", "healthcheck"]
        interval    = 15
        timeout     = 5
        retries     = 3
        startPeriod = 30
      }

      logConfiguration = {
        logDriver = "awslogs"
        options = {
          "awslogs-group"         = aws_cloudwatch_log_group.orchestrator.name
          "awslogs-region"        = var.region
          "awslogs-stream-prefix" = "orchestrator"
        }
      }
    }, local.repository_credentials)
  ])
}

resource "aws_ecs_service" "orchestrator" {
  name            = "${local.name}-orchestrator"
  cluster         = aws_ecs_cluster.this.id
  task_definition = aws_ecs_task_definition.orchestrator.arn
  desired_count   = var.orchestrator_desired_count
  launch_type     = "FARGATE"

  health_check_grace_period_seconds  = 90
  deployment_minimum_healthy_percent = 100
  deployment_maximum_percent         = 200
  propagate_tags                     = "SERVICE"

  deployment_circuit_breaker {
    enable   = true
    rollback = true
  }

  network_configuration {
    subnets          = var.private_subnet_ids
    security_groups  = [aws_security_group.orchestrator.id]
    assign_public_ip = false
  }

  load_balancer {
    target_group_arn = aws_lb_target_group.orchestrator.arn
    container_name   = "orchestrator"
    container_port   = 8080
  }

  # Publishes orchestrator:8080 to the assistant, and lets this service find
  # assistant:8090. Absent when the assistant is off.
  dynamic "service_connect_configuration" {
    for_each = var.assistant_enabled ? [1] : []
    content {
      enabled   = true
      namespace = aws_service_discovery_http_namespace.assistant[0].arn

      service {
        port_name      = "orchestrator"
        discovery_name = "orchestrator"
        client_alias {
          port     = 8080
          dns_name = "orchestrator"
        }
      }
    }
  }

  depends_on = [aws_lb_listener.https]
}

# ---------------------------------------------------------------- migrate

# A one-off task, not a service: run it before the first start and after every
# upgrade (see the README). It is the only task that holds the database owner's
# password; it applies the migrations and sets the two service roles' passwords.
# It has no task role, because it calls no AWS API.
resource "aws_ecs_task_definition" "migrate" {
  family                   = "${local.name}-migrate"
  requires_compatibilities = ["FARGATE"]
  network_mode             = "awsvpc"
  cpu                      = var.orchestrator_cpu
  memory                   = var.orchestrator_memory
  execution_role_arn       = aws_iam_role.execution["migrate"].arn

  runtime_platform {
    operating_system_family = "LINUX"
    cpu_architecture        = var.cpu_architecture
  }

  container_definitions = jsonencode([
    merge({
      name      = "migrate"
      image     = local.orchestrator_image
      essential = true
      command   = ["migrate"]

      environment            = local.migrate_environment
      secrets                = local.migrate_secrets
      readonlyRootFilesystem = true

      logConfiguration = {
        logDriver = "awslogs"
        options = {
          "awslogs-group"         = aws_cloudwatch_log_group.migrate.name
          "awslogs-region"        = var.region
          "awslogs-stream-prefix" = "migrate"
        }
      }
    }, local.repository_credentials)
  ])
}

# ---------------------------------------------------------------- runner

resource "aws_ecs_task_definition" "runner" {
  family                   = "${local.name}-runner"
  requires_compatibilities = ["FARGATE"]
  network_mode             = "awsvpc"
  cpu                      = var.runner_cpu
  memory                   = var.runner_memory
  execution_role_arn       = aws_iam_role.execution["runner"].arn
  task_role_arn            = aws_iam_role.runner_task.arn

  runtime_platform {
    operating_system_family = "LINUX"
    cpu_architecture        = var.cpu_architecture
  }

  # The root file system is read-only; s3-publish needs room to unpack a folder
  # and to build the archive of the previous state, so /tmp is a task volume on
  # the task's ephemeral storage (size: var.runner_ephemeral_storage_gib).
  ephemeral_storage {
    size_in_gib = local.runner_ephemeral_storage_gib
  }

  volume {
    name = "tmp"
  }

  container_definitions = jsonencode([
    merge({
      name      = "runner"
      image     = local.runner_image
      essential = true

      # No port mappings: the runner takes no inbound traffic. Its own health
      # endpoint listens on loopback inside the container only.
      environment            = local.runner_environment
      secrets                = local.runner_secrets
      readonlyRootFilesystem = true
      stopTimeout            = var.runner_stop_timeout_seconds

      mountPoints = [{ sourceVolume = "tmp", containerPath = "/tmp", readOnly = false }]

      healthCheck = {
        command     = ["CMD", "/yumdrake-runner", "healthcheck"]
        interval    = 15
        timeout     = 5
        retries     = 3
        startPeriod = 30
      }

      logConfiguration = {
        logDriver = "awslogs"
        options = {
          "awslogs-group"         = aws_cloudwatch_log_group.runner.name
          "awslogs-region"        = var.region
          "awslogs-stream-prefix" = "runner"
        }
      }
    }, local.repository_credentials)
  ])
}

resource "aws_ecs_service" "runner" {
  name            = "${local.name}-runner"
  cluster         = aws_ecs_cluster.this.id
  task_definition = aws_ecs_task_definition.runner.arn
  desired_count   = var.runner_min_count

  deployment_minimum_healthy_percent = 100
  deployment_maximum_percent         = 200
  propagate_tags                     = "SERVICE"
  # Lets a change of runner_on_demand_count (the capacity provider strategy) roll out as a
  # new deployment in place; without it the provider replaces the whole service.
  force_new_deployment = true

  # The first runner_on_demand_count tasks run on Fargate, every task above them on
  # Fargate Spot. A Spot reclaim stops a runner with two minutes' notice; the runner
  # releases the legs it had on SIGTERM (or their lease does, if it is killed
  # first) and another runner resumes them.
  capacity_provider_strategy {
    capacity_provider = "FARGATE"
    base              = var.runner_on_demand_count
    weight            = 0
  }

  capacity_provider_strategy {
    capacity_provider = "FARGATE_SPOT"
    weight            = 1
  }

  deployment_circuit_breaker {
    enable   = true
    rollback = true
  }

  network_configuration {
    subnets          = var.private_subnet_ids
    security_groups  = [aws_security_group.runner.id]
    assign_public_ip = false
  }

  depends_on = [aws_ecs_cluster_capacity_providers.this]

  # Scaling owns the count after creation.
  lifecycle {
    ignore_changes = [desired_count]
  }
}

resource "aws_appautoscaling_target" "runner" {
  service_namespace  = "ecs"
  scalable_dimension = "ecs:service:DesiredCount"
  resource_id        = "service/${aws_ecs_cluster.this.name}/${aws_ecs_service.runner.name}"
  min_capacity       = var.runner_min_count
  max_capacity       = var.runner_max_count
}

# Keep the runners' slots about runner_utilization_target percent used: RunnerUtilization
# is the legs queued or in flight over the slots of the live runners (emitted by the
# orchestrator, see metrics_mode), so it passes 100 while legs wait. Runners protect
# themselves from scale-in while they have legs in flight. The cooldowns are
# runner_scale_out_cooldown_seconds and runner_scale_in_cooldown_seconds.
resource "aws_appautoscaling_policy" "runner_utilization" {
  name               = "${local.name}-runner-utilization"
  policy_type        = "TargetTrackingScaling"
  service_namespace  = aws_appautoscaling_target.runner.service_namespace
  scalable_dimension = aws_appautoscaling_target.runner.scalable_dimension
  resource_id        = aws_appautoscaling_target.runner.resource_id

  target_tracking_scaling_policy_configuration {
    target_value       = var.runner_utilization_target
    scale_out_cooldown = var.runner_scale_out_cooldown_seconds
    scale_in_cooldown  = var.runner_scale_in_cooldown_seconds

    customized_metric_specification {
      namespace   = "Yumdrake"
      metric_name = "RunnerUtilization"
      statistic   = "Maximum"

      dynamic "dimensions" {
        for_each = var.metric_dimensions
        content {
          name  = dimensions.key
          value = dimensions.value
        }
      }
    }
  }
}

# Optional fast scale-out. Target tracking above reads one-minute data and needs three
# points, so it scales out after about three to five minutes. With runner_fast_scale_out
# this alarm watches RunnerUtilization at metrics_interval_seconds (10 or 30) and acts
# after three points above 100 in a row (about 30 s at 10 s), through a step policy. It
# is a second policy next to the target-tracking one, which keeps scaling in and the
# alarms AWS manages for it are not touched; when both ask for capacity AWS takes the
# larger. The steps are relative to the threshold of 100: utilization 100-200 adds 1
# runner, 200-400 adds 2, above 400 adds 4. The 60 s cooldown lets new runners start and
# report before the next step.
resource "aws_appautoscaling_policy" "runner_fast_scale_out" {
  count = var.runner_fast_scale_out ? 1 : 0

  name               = "${local.name}-runner-fast-scale-out"
  policy_type        = "StepScaling"
  service_namespace  = aws_appautoscaling_target.runner.service_namespace
  scalable_dimension = aws_appautoscaling_target.runner.scalable_dimension
  resource_id        = aws_appautoscaling_target.runner.resource_id

  step_scaling_policy_configuration {
    adjustment_type         = "ChangeInCapacity"
    metric_aggregation_type = "Maximum"
    cooldown                = 60

    step_adjustment {
      metric_interval_lower_bound = 0
      metric_interval_upper_bound = 100
      scaling_adjustment          = 1
    }

    step_adjustment {
      metric_interval_lower_bound = 100
      metric_interval_upper_bound = 300
      scaling_adjustment          = 2
    }

    step_adjustment {
      metric_interval_lower_bound = 300
      scaling_adjustment          = 4
    }
  }
}

resource "aws_cloudwatch_metric_alarm" "runner_fast_scale_out" {
  count = var.runner_fast_scale_out ? 1 : 0

  alarm_name          = "${local.name}-runner-fast-scale-out"
  alarm_description   = "Legs have waited for a runner slot for three metric intervals in a row: add runners now instead of waiting for target tracking."
  namespace           = "Yumdrake"
  metric_name         = "RunnerUtilization"
  dimensions          = var.metric_dimensions
  statistic           = "Maximum"
  period              = var.metrics_interval_seconds
  evaluation_periods  = 3
  datapoints_to_alarm = 3
  threshold           = 100
  comparison_operator = "GreaterThanThreshold"
  treat_missing_data  = "notBreaching"

  alarm_actions = [aws_appautoscaling_policy.runner_fast_scale_out[0].arn]
}
