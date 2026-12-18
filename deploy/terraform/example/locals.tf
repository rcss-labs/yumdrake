data "aws_caller_identity" "current" {}
data "aws_partition" "current" {}

locals {
  name       = "${var.name_prefix}-${var.environment}"
  account_id = data.aws_caller_identity.current.account_id
  partition  = data.aws_partition.current.partition

  tags = merge(var.extra_tags, {
    app   = "yumdrake"
    env   = var.environment
    owner = var.owner
  })

  orchestrator_image = "${var.image_repository}/yumdrake-orchestrator:${var.image_version}"
  runner_image       = "${var.image_repository}/yumdrake-runner:${var.image_version}"
  assistant_image    = var.assistant_image != "" ? var.assistant_image : "${var.image_repository}/yumdrake-assistant:${var.image_version}"

  # The task roles are named here, not read from the role resources, so the KMS
  # key policies can name them without a dependency cycle (the roles' policies
  # name the keys).
  orchestrator_task_role_name = "${local.name}-orchestrator-task"
  runner_task_role_name       = "${local.name}-runner-task"
  orchestrator_task_role_arn  = "arn:${local.partition}:iam::${local.account_id}:role/${local.orchestrator_task_role_name}"
  runner_task_role_arn        = "arn:${local.partition}:iam::${local.account_id}:role/${local.runner_task_role_name}"

  # Encryption-context purposes (the application passes {"purpose": <name>}).
  # Split by who may decrypt: see kms.tf and iam.tf.
  orchestrator_purposes = ["aws-discovery", "github-connection", "terraducktel-connection", "snyk-connection", "helm-repository", "slack", "saml-sp-key", "saml-relay-key"]
  runner_secret_purposes = [
    "aws-deploy",              # deployment credentials: the runner only
    "github-connection",       # the runner reads env files from GitHub too
    "terraducktel-connection", # the runner calls TerraDuckTel with the API key
    "snyk-connection",         # the runner reads Snyk with the API token
    "helm-repository",         # the runner passes a chart repository's password to the Helm task
  ]
  # Purposes only the runner both encrypts and decrypts: the plan key of a
  # Terragrunt leg is wrapped and unwrapped on the runner and never leaves it.
  runner_own_purposes = ["terragrunt-plan-key"]
  deployment_purpose  = "aws-deploy"

  config_copies_bucket_name = "${local.name}-config-copies-${local.account_id}"
  workspace_bucket_name     = "${local.name}-workspace-${local.account_id}"

  run_code_enabled = var.run_code_cluster_arn != ""
  # The cluster's name is the last part of its ARN.
  run_code_cluster_name   = local.run_code_enabled ? element(split("/", var.run_code_cluster_arn), 1) : ""
  run_code_passable_roles = compact([var.run_code_execution_role_arn, var.run_code_task_role_arn])
  # The secrets a job step may use: this account and region, this prefix only.
  job_secrets_arn_pattern = "arn:${local.partition}:secretsmanager:${var.region}:${local.account_id}:secret:${var.job_secrets_prefix == "*" ? "*" : "${var.job_secrets_prefix}*"}"
  log_archive_bucket_name = "${local.name}-log-archive-${local.account_id}"

  # One database URL per login, none with a password (PGPASSWORD carries it).
  # The owner's URL is for the migrate task alone; each service connects as its
  # own least-privilege role (created by the migrate task).
  database_address          = "${aws_db_instance.this.address}:${aws_db_instance.this.port}/${var.database_name}?sslmode=require"
  migrate_database_url      = "postgres://${var.database_username}@${local.database_address}"
  orchestrator_database_url = "postgres://yumdrake_orchestrator@${local.database_address}"
  runner_database_url       = "postgres://yumdrake_runner@${local.database_address}"
  assistant_database_url    = "postgres://yumdrake_assistant@${local.database_address}"

  # The ElastiCache users (cache.tf) the two services sign in as.
  orchestrator_cache_user = "orchestrator"
  runner_cache_user       = "runner"

  valkey_addr = "${aws_elasticache_replication_group.this.primary_endpoint_address}:6379"
  public_url  = "https://${var.orchestrator_hostname}"
}
