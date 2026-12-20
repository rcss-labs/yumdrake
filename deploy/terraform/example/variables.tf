# Every site-specific value is a variable. Required variables have no default.
# See terraform.tfvars.example for placeholders.

# ---------------------------------------------------------------- where

variable "region" {
  description = "AWS region to create everything in."
  type        = string
}

variable "name_prefix" {
  description = "Prefix for the names of all resources. Lowercase letters, digits and hyphens, starting with a letter."
  type        = string
  default     = "yumdrake"

  validation {
    condition     = can(regex("^[a-z][a-z0-9-]{1,20}$", var.name_prefix))
    error_message = "name_prefix must be 2 to 21 characters: lowercase letters, digits and hyphens, starting with a letter."
  }
}

variable "environment" {
  description = "Short name of this installation (for example prod or staging). Used in the env tag and in resource names."
  type        = string

  validation {
    condition     = can(regex("^[a-z][a-z0-9-]{1,15}$", var.environment))
    error_message = "environment must be 2 to 16 characters: lowercase letters, digits and hyphens, starting with a letter."
  }
}

variable "owner" {
  description = "Who owns this installation, for the owner tag (a team name or a mailing list)."
  type        = string
}

variable "extra_tags" {
  description = "Additional tags for every resource."
  type        = map(string)
  default     = {}
}

# ---------------------------------------------------------------- network (all existing)

variable "vpc_id" {
  description = "ID of an existing VPC to put everything in."
  type        = string
}

variable "private_subnet_ids" {
  description = "IDs of at least two existing private subnets in different availability zones. Used for the load balancer, the tasks, the database and the cache."
  type        = list(string)

  validation {
    condition     = length(var.private_subnet_ids) >= 2
    error_message = "Give at least two private subnets in different availability zones."
  }
}

variable "load_balancer_subnet_cidrs" {
  description = "CIDR blocks of the subnets the load balancer sits in (the CIDRs of private_subnet_ids). They become YUMDRAKE_TRUSTED_PROXIES: the orchestrator believes X-Forwarded-For only on connections from these addresses, so the sign-in limits count the real client and not the load balancer."
  type        = list(string)

  validation {
    condition     = length(var.load_balancer_subnet_cidrs) > 0 && alltrue([for cidr in var.load_balancer_subnet_cidrs : can(cidrnetmask(cidr)) && cidr != "0.0.0.0/0"])
    error_message = "Give at least one valid IPv4 CIDR block, and not 0.0.0.0/0."
  }
}

variable "client_cidr_blocks" {
  description = "CIDR blocks of the networks that may reach the internal load balancer on port 443 (for example the office or VPN range). Never 0.0.0.0/0."
  type        = list(string)

  validation {
    condition     = length(var.client_cidr_blocks) > 0 && !contains(var.client_cidr_blocks, "0.0.0.0/0")
    error_message = "Give at least one CIDR block, and not 0.0.0.0/0."
  }
}

# ---------------------------------------------------------------- front door

variable "orchestrator_hostname" {
  description = "Host name users type to reach Yumdrake (for example yumdrake.internal.example.com). You create the DNS record yourself, pointing at the load_balancer_dns_name output. It becomes YUMDRAKE_PUBLIC_URL."
  type        = string
}

variable "certificate_arn" {
  description = "ARN of an existing ACM certificate in this region that covers orchestrator_hostname."
  type        = string
}

variable "load_balancer_idle_timeout_seconds" {
  description = "Idle timeout of the load balancer. It must stay well above the interval at which the orchestrator sends Server-Sent Events heartbeats, or the live event stream is cut."
  type        = number
  default     = 300
}

# ---------------------------------------------------------------- images and sizing

variable "image_repository" {
  description = "Registry path that holds the two images, without a tag (for example ghcr.io/your-org). Images are <image_repository>/yumdrake-orchestrator:<image_version> and yumdrake-runner."
  type        = string
}

variable "image_version" {
  description = "Exact version tag of both images (for example v1.2.3). Never latest."
  type        = string

  validation {
    condition     = var.image_version != "latest" && var.image_version != ""
    error_message = "Use an exact version tag, not latest."
  }
}

variable "registry_credentials_secret_arn" {
  description = "ARN of a Secrets Manager secret holding {username, password} for a private registry. Leave null if the images can be pulled anonymously or the task execution role can pull them by other means."
  type        = string
  default     = null
}

variable "cpu_architecture" {
  description = "CPU architecture of the Fargate tasks. Both images are published for both."
  type        = string
  default     = "X86_64"

  validation {
    condition     = contains(["X86_64", "ARM64"], var.cpu_architecture)
    error_message = "cpu_architecture must be X86_64 or ARM64."
  }
}

variable "orchestrator_desired_count" {
  description = "Number of orchestrator tasks. Two or more for availability."
  type        = number
  default     = 2
}

variable "orchestrator_cpu" {
  description = "Fargate CPU units for each orchestrator task."
  type        = number
  default     = 512
}

variable "orchestrator_memory" {
  description = "Fargate memory in MiB for each orchestrator task."
  type        = number
  default     = 1024
}

variable "runner_min_count" {
  description = "Fewest runner tasks. Keep at 2 or more so one runner can resume the work of another."
  type        = number
  default     = 2

  validation {
    condition     = var.runner_min_count >= 1 && floor(var.runner_min_count) == var.runner_min_count
    error_message = "runner_min_count must be a whole number of at least 1."
  }
}

variable "runner_on_demand_count" {
  description = "How many runner tasks run on Fargate; every runner above this many runs on Fargate Spot."
  type        = number
  default     = 2
}

variable "runner_max_count" {
  description = "Most runner tasks the utilization scaling may start."
  type        = number
  default     = 10

  validation {
    condition     = var.runner_max_count >= var.runner_min_count
    error_message = "runner_max_count must be at least runner_min_count."
  }
}

variable "runner_cpu" {
  description = "Fargate CPU units for each runner task."
  type        = number
  default     = 512
}

variable "runner_memory" {
  description = "Fargate memory in MiB for each runner task."
  type        = number
  default     = 1024
}

variable "runner_ephemeral_storage_gib" {
  description = "Ephemeral storage in GiB of each runner task (21 to 200), mounted at /tmp for s3-publish, which unpacks the folder it publishes there and builds the archive of the previous state. Each publish running at once needs the workspace unpack limit (YUMDRAKE_WORKSPACE_MAX_UNPACKED_BYTES, 2 GiB) plus the archive cap (4 GiB with the S3 artifact store), so with null the size is runner_concurrency x 6 GiB + 1, between 21 and 200. Set it lower when you lower the limits, or lower runner_concurrency if 200 GiB is not enough."
  type        = number
  default     = null

  validation {
    condition     = var.runner_ephemeral_storage_gib == null ? true : (var.runner_ephemeral_storage_gib >= 21 && var.runner_ephemeral_storage_gib <= 200)
    error_message = "runner_ephemeral_storage_gib must be between 21 and 200, or null."
  }
}

variable "runner_concurrency" {
  description = "Legs one runner executes at once (YUMDRAKE_RUNNER_CONCURRENCY)."
  type        = number
  default     = 8
}

variable "runner_utilization_target" {
  description = "Target of the RunnerUtilization metric (legs queued or in flight as a percentage of the runners' slots) for runner scaling. Above it, more runners start."
  type        = number
  default     = 70
}

variable "runner_scale_out_cooldown_seconds" {
  description = "Seconds after a scale-out before the runner scaling policy may scale out again. Short, so a burst of queued legs gets runners quickly."
  type        = number
  default     = 60

  validation {
    condition     = var.runner_scale_out_cooldown_seconds >= 0 && var.runner_scale_out_cooldown_seconds <= 3600 && floor(var.runner_scale_out_cooldown_seconds) == var.runner_scale_out_cooldown_seconds
    error_message = "runner_scale_out_cooldown_seconds must be a whole number from 0 to 3600."
  }
}

variable "runner_scale_in_cooldown_seconds" {
  description = "Seconds after a scale-in before the runner scaling policy may scale in again. Longer than the scale-out cooldown, so a pause between the jobs of one release does not stop runners the next job needs."
  type        = number
  default     = 300

  validation {
    condition     = var.runner_scale_in_cooldown_seconds >= 0 && var.runner_scale_in_cooldown_seconds <= 3600 && floor(var.runner_scale_in_cooldown_seconds) == var.runner_scale_in_cooldown_seconds
    error_message = "runner_scale_in_cooldown_seconds must be a whole number from 0 to 3600."
  }
}

variable "runner_stop_timeout_seconds" {
  description = "stopTimeout of the runner container: seconds ECS waits after SIGTERM before it kills the task (40 to 120, the Fargate maximum). The runner gets this minus 30 seconds (YUMDRAKE_SHUTDOWN_TIMEOUT) to finish its legs, then releases the rest to the queue. 120 covers a Fargate Spot reclaim's two-minute warning."
  type        = number
  default     = 120

  validation {
    condition     = var.runner_stop_timeout_seconds >= 40 && var.runner_stop_timeout_seconds <= 120 && floor(var.runner_stop_timeout_seconds) == var.runner_stop_timeout_seconds
    error_message = "runner_stop_timeout_seconds must be a whole number from 40 to 120."
  }
}

variable "metric_dimensions" {
  description = "Dimensions the application puts on its CloudWatch metrics, as name to value. Empty if it sets none. Must match what the orchestrator emits for the alarms and scaling to see data."
  type        = map(string)
  default     = {}
}

variable "log_level" {
  description = "Application log level (YUMDRAKE_LOG_LEVEL): debug, info, warn or error."
  type        = string
  default     = "info"
}

# ---------------------------------------------------------------- application settings read from later plans

variable "aws_endpoint_url" {
  description = "Override of the AWS API endpoint (YUMDRAKE_AWS_ENDPOINT_URL). Leave empty on real AWS; it exists for local test setups."
  type        = string
  default     = ""
}

variable "metrics_mode" {
  description = "Value of YUMDRAKE_METRICS: a comma-separated list of emf and prometheus. emf makes the orchestrator write CloudWatch embedded-metric-format log lines (every metrics_interval_seconds); prometheus serves /metrics on port 9464. The alarms and runner scaling here depend on emf."
  type        = string
  default     = "emf"

  validation {
    condition = var.metrics_mode == "" || (
      alltrue([for mode in split(",", var.metrics_mode) : contains(["emf", "prometheus"], mode)]) &&
      length(distinct(split(",", var.metrics_mode))) == length(split(",", var.metrics_mode))
    )
    error_message = "metrics_mode is empty (metrics off) or a comma-separated list of emf and prometheus without repeats, for example emf or emf,prometheus."
  }
}

variable "metrics_interval_seconds" {
  description = "Value of YUMDRAKE_METRICS_INTERVAL in seconds: how often the orchestrator writes the EMF metrics. 60 (the default) is as before. 10, 30 or a multiple of 60 are allowed. Under 60 the metrics are CloudWatch high-resolution metrics, which cost more, and the log volume is 6 times larger at 10. The alarms here keep their 60-second period. Target tracking reads one-minute data whatever the interval; for faster runner scale-out set runner_fast_scale_out, which needs 10 or 30."
  type        = number
  default     = 60

  validation {
    condition     = var.metrics_interval_seconds == 10 || var.metrics_interval_seconds == 30 || (var.metrics_interval_seconds >= 60 && var.metrics_interval_seconds % 60 == 0)
    error_message = "metrics_interval_seconds must be 10, 30 or a multiple of 60."
  }
}

variable "runner_fast_scale_out" {
  description = "Add a step-scaling policy and a high-resolution alarm that scale the runners out after about three metrics intervals (30 seconds at 10) of legs waiting, instead of the three to five minutes target tracking needs. Steps: +1 runner at utilization 100-200, +2 at 200-400, +4 above 400, with a 60 second cooldown. Target tracking keeps scaling in. Needs metrics_interval_seconds of 10 or 30; costs one high-resolution alarm."
  type        = bool
  default     = false

  validation {
    condition     = !var.runner_fast_scale_out || var.metrics_interval_seconds == 10 || var.metrics_interval_seconds == 30
    error_message = "runner_fast_scale_out needs metrics_interval_seconds of 10 or 30, because the alarm uses that period and a period of 60 or more is no faster than target tracking."
  }
}

variable "metrics_scrape_security_group_id" {
  description = "Optional security group of the Prometheus scraper. When set and metrics_mode includes prometheus, port 9464 of the orchestrator opens to this group only. Empty opens nothing."
  type        = string
  default     = ""
}

variable "otlp_endpoint" {
  description = "Optional OTLP/HTTP endpoint for traces (OTEL_EXPORTER_OTLP_ENDPOINT), for example an OpenTelemetry Collector. When set, the orchestrator and the runner send spans there (YUMDRAKE_TRACES=otlp). Empty turns tracing off."
  type        = string
  default     = ""

  validation {
    condition     = var.otlp_endpoint == "" || can(regex("^https?://[^[:space:]]+$", var.otlp_endpoint))
    error_message = "otlp_endpoint must be empty or an http or https URL."
  }
}

variable "otlp_port" {
  description = "TCP port of the OTLP collector, opened for outbound traffic on the orchestrator and the runner when otlp_endpoint is set and otlp_egress_cidr_blocks is not empty. 4318 is the OTLP/HTTP default. Not needed for an https endpoint on 443."
  type        = number
  default     = 4318

  validation {
    condition     = var.otlp_port >= 1 && var.otlp_port <= 65535 && floor(var.otlp_port) == var.otlp_port
    error_message = "otlp_port must be a whole number from 1 to 65535."
  }
}

variable "otlp_egress_cidr_blocks" {
  description = "CIDR blocks the orchestrator and the runner may reach on otlp_port. Used only when otlp_endpoint is set. The default, an empty list, adds no rule: an https endpoint on 443 needs nothing, because HTTPS egress is already open."
  type        = list(string)
  default     = []

  validation {
    condition     = alltrue([for cidr in var.otlp_egress_cidr_blocks : can(cidrhost(cidr, 0))])
    error_message = "Each otlp_egress_cidr_blocks entry must be a CIDR block, for example 10.0.0.0/16."
  }
}

# ---------------------------------------------------------------- connected accounts

variable "discovery_role_arns" {
  description = "ARNs of the discovery roles (read-only) in the AWS accounts Yumdrake manages. The orchestrator may assume exactly these and nothing else. May be empty at first, and filled in once target-account is applied."
  type        = list(string)
  default     = []

  validation {
    condition     = alltrue([for arn in var.discovery_role_arns : can(regex("^arn:aws[a-z-]*:iam::[0-9]{12}:role/[A-Za-z0-9+=,.@_/-]+$", arn))])
    error_message = "Each entry must be a full IAM role ARN with no wildcard."
  }
}

variable "deployment_role_arns" {
  description = "ARNs of the deployment roles in the AWS accounts Yumdrake deploys to. The runner may assume exactly these and nothing else. May be empty at first."
  type        = list(string)
  default     = []

  validation {
    condition     = alltrue([for arn in var.deployment_role_arns : can(regex("^arn:aws[a-z-]*:iam::[0-9]{12}:role/[A-Za-z0-9+=,.@_/-]+$", arn))])
    error_message = "Each entry must be a full IAM role ARN with no wildcard."
  }
}

# ---------------------------------------------------------------- keys and storage

variable "kms_key_administrator_arns" {
  description = "ARNs of the IAM roles or users that administer the two KMS keys (not use them). Not the task roles."
  type        = list(string)

  validation {
    condition     = length(var.kms_key_administrator_arns) > 0
    error_message = "Name at least one key administrator, or nobody can manage the keys."
  }
}

variable "log_archive_retention_days" {
  description = "Days an archived run log is kept in the log bucket before it expires. Also sets YUMDRAKE_LOG_ARCHIVE_RETENTION so the orchestrator drops the index rows with the objects. The default matches the orchestrator's own default of 8760h."
  type        = number
  default     = 365
}

variable "cloudwatch_log_retention_days" {
  description = "Days the service logs are kept in CloudWatch Logs. Must be a value CloudWatch accepts (for example 30, 90, 365)."
  type        = number
  default     = 90
}

# ---------------------------------------------------------------- database

variable "database_name" {
  description = "Name of the PostgreSQL database."
  type        = string
  default     = "yumdrake"
}

variable "database_username" {
  description = "Master user name of the database. Its password is generated and kept in Secrets Manager by RDS; it is never in Terraform configuration."
  type        = string
  default     = "yumdrake"
}

variable "database_engine_version" {
  description = "PostgreSQL version. A major version alone (for example 18) lets RDS pick the minor."
  type        = string
  default     = "18"
}

variable "database_parameter_group_family" {
  description = "Parameter group family matching database_engine_version (for example postgres18)."
  type        = string
  default     = "postgres18"
}

variable "database_instance_class" {
  description = "RDS instance class."
  type        = string
  default     = "db.t4g.medium"
}

variable "database_allocated_storage_gb" {
  description = "Initial database storage in GiB."
  type        = number
  default     = 50
}

variable "database_max_allocated_storage_gb" {
  description = "Upper limit in GiB for storage autoscaling."
  type        = number
  default     = 200
}

variable "database_backup_retention_days" {
  description = "Days of automated backups, and so of point-in-time recovery. At least 1."
  type        = number
  default     = 14

  validation {
    condition     = var.database_backup_retention_days >= 1 && var.database_backup_retention_days <= 35
    error_message = "Backups (and point-in-time recovery) need 1 to 35 days."
  }
}

variable "database_multi_az" {
  description = "Keep a standby database in a second availability zone."
  type        = bool
  default     = true
}

# ---------------------------------------------------------------- cache

variable "cache_node_type" {
  description = "ElastiCache node type."
  type        = string
  default     = "cache.t4g.small"
}

variable "cache_engine_version" {
  description = "Valkey version."
  type        = string
  default     = "9.1"
}

variable "cache_parameter_group_name" {
  description = "Parameter group matching cache_engine_version (for example default.valkey9). Prefer one that sets maxmemory-policy to noeviction: every key Yumdrake stores expires, so the default volatile-lru would evict sessions and sign-in lockout counters under memory pressure instead of refusing new writes."
  type        = string
  default     = "default.valkey9"
}

variable "cache_node_count" {
  description = "Number of cache nodes (one primary plus replicas). Two or more allows automatic failover."
  type        = number
  default     = 2
}

# ---------------------------------------------------------------- alarms

variable "alarm_topic_arn" {
  description = "ARN of an existing SNS topic that receives the alarms."
  type        = string
}

variable "aws_throttles_alarm_threshold" {
  description = "Alarm when AWS throttles Yumdrake more than this many times in a minute (the alarm needs 3 of 5 such minutes)."
  type        = number
  default     = 10
}

variable "oldest_queued_leg_age_alarm_seconds" {
  description = "Alarm when the oldest queued leg has waited longer than this many seconds."
  type        = number
  default     = 300
}

# ---------------------------------------------------------------- frontend steps (s3-action, run-code, s3-publish)

variable "workspace_enabled" {
  description = "Create the workspace bucket: the S3 bucket where a run keeps the files its steps pass to each other (s3-action get and put, run-code, s3-publish), and give the runner and the orchestrator the access they need to it. Leave it false when no job uses these steps."
  type        = bool
  default     = false
}

variable "workspace_retention_days" {
  description = "Days after which the files of a run (under runs/) are deleted from the workspace bucket. Yumdrake deletes them itself when a run ends; this is the backstop. Longer than your longest run."
  type        = number
  default     = 7

  validation {
    condition     = var.workspace_retention_days >= 2
    error_message = "Keep run files for at least 2 days: S3 expiry works in whole days and a run must not lose its files."
  }
}

variable "workspace_cache_retention_days" {
  description = "Days after which a reused build (under cache/, written by run-code steps with cache: true) is deleted from the workspace bucket."
  type        = number
  default     = 30

  validation {
    condition     = var.workspace_cache_retention_days >= 1
    error_message = "Keep cached builds for at least 1 day."
  }
}

variable "run_code_cluster_arn" {
  description = "ARN of the ECS cluster the run-code tasks run in (it needs the FARGATE_SPOT capacity provider attached). Empty means run-code is not configured: the runner gets no permission to start tasks and the plan check run-code is configured fails for a job that uses it. Needs workspace_enabled."
  type        = string
  default     = ""

  validation {
    condition     = var.run_code_cluster_arn == "" || can(regex("^arn:aws[a-z-]*:ecs:[a-z0-9-]+:[0-9]{12}:cluster/[A-Za-z0-9_-]+$", var.run_code_cluster_arn))
    error_message = "Give the full ECS cluster ARN (arn:aws:ecs:REGION:ACCOUNT:cluster/NAME), or leave it empty."
  }
}

variable "run_code_subnet_ids" {
  description = "Subnet ids for the network interface of a run-code task. They need a route to S3, to the image registry and to CloudWatch Logs (NAT gateway or VPC endpoints). Required when run_code_cluster_arn is set."
  type        = list(string)
  default     = []
}

variable "run_code_security_group_ids" {
  description = "Security group ids for a run-code task. It needs outbound access only; give it no inbound rule. Required when run_code_cluster_arn is set."
  type        = list(string)
  default     = []
}

variable "run_code_execution_role_arn" {
  description = "ARN of the ECS task execution role of the run-code tasks (it pulls the image and writes the log: AmazonECSTaskExecutionRolePolicy). Required when run_code_cluster_arn is set. The runner may pass this role to ECS and no other."
  type        = string
  default     = ""

  validation {
    condition     = var.run_code_execution_role_arn == "" || can(regex("^arn:aws[a-z-]*:iam::[0-9]{12}:role/[A-Za-z0-9+=,.@_/-]+$", var.run_code_execution_role_arn))
    error_message = "Give the full IAM role ARN, with no wildcard, or leave it empty."
  }
}

variable "run_code_task_role_arn" {
  description = "ARN of the role the user's code runs as. Yumdrake needs it to have no permission at all; give it only what a build itself needs. Empty means the code has no AWS identity. The runner may pass this role to ECS."
  type        = string
  default     = ""

  validation {
    condition     = var.run_code_task_role_arn == "" || can(regex("^arn:aws[a-z-]*:iam::[0-9]{12}:role/[A-Za-z0-9+=,.@_/-]+$", var.run_code_task_role_arn))
    error_message = "Give the full IAM role ARN, with no wildcard, or leave it empty."
  }
}

variable "job_secrets_prefix" {
  description = "Prefix of the AWS Secrets Manager names that job steps may use as secrets (Admin, Secrets). It ends with /, or it is * for any secret name in the account (then limit access with job_secrets_tag). The runner may read, and the run-code execution role (see the run_code_secrets_policy_json output) should be allowed to read, secrets under this prefix in this account and region only."
  type        = string
  default     = "yumdrake-jobs/"

  validation {
    condition     = var.job_secrets_prefix == "*" || can(regex("^[A-Za-z0-9_+=.@-]+(/[A-Za-z0-9_+=.@-]+)*/$", var.job_secrets_prefix))
    error_message = "Give * or a name prefix that ends with /, such as yumdrake-jobs/."
  }
}

variable "job_secrets_tag" {
  description = "Tags a secret must have for the runner and the run-code execution role to read it, as a map such as { yumdrake_job = \"yes\" }. Use it with job_secrets_prefix = \"*\", where IAM is the only limit on which secrets a job can name. Empty means no tag condition."
  type        = map(string)
  default     = {}
}

variable "enable_webhook_secrets" {
  description = "Lets the orchestrator read the secrets under job_secrets_prefix (and with job_secrets_tag, only those with the tags) so it can sign the webhooks of jobs (notify.webhook.secret) and check the signature of requests to a webhook trigger (a trigger's secret). Off by default: a job's webhook is then sent unsigned or its run is refused. The orchestrator reads a secret only when a webhook names it."
  type        = bool
  default     = false
}

variable "run_code_log_group_name" {
  description = "Name of the CloudWatch Logs group the run-code tasks write to. It must exist (the runner does not create it). Required when run_code_cluster_arn is set."
  type        = string
  default     = ""

  validation {
    condition     = var.run_code_log_group_name == "" || can(regex("^[A-Za-z0-9_./#-]{1,512}$", var.run_code_log_group_name))
    error_message = "Give the log group name: letters, digits and _ . / # - only."
  }
}

# ---------------------------------------------------------------- assistant (optional third service)

variable "assistant_enabled" {
  description = "Run the optional AI assistant service (a third ECS service, reached from the orchestrator over ECS Service Connect). Off by default: with false, nothing of the assistant is planned."
  type        = bool
  default     = false
}

variable "assistant_bedrock_model_ids" {
  description = "Amazon Bedrock model ids the assistant may invoke, for example anthropic.claude-sonnet-5-5. Each becomes one foundation-model ARN in this region, and with assistant_bedrock_global_profiles also its global inference profile. Leave empty to give the assistant no Bedrock access (it then uses a provider API key instead)."
  type        = list(string)
  default     = []

  validation {
    condition     = alltrue([for id in var.assistant_bedrock_model_ids : startswith(id, "anthropic.") && !strcontains(id, ":") && !strcontains(id, "/")])
    error_message = "Each assistant_bedrock_model_ids entry must start with anthropic. and must not contain : or / (plain model ids only, no versions with a colon, no inference profiles or ARNs)."
  }
}

variable "assistant_bedrock_global_profiles" {
  description = "Also let the assistant invoke the global inference profile of each model in assistant_bedrock_model_ids (global.anthropic.<model> in Admin, Assistant). Current Claude models are offered on Bedrock only through inference profiles, and a global profile may serve a call from any commercial AWS region, so the assistant's prompts can leave this region. Off by default."
  type        = bool
  default     = false
}

variable "assistant_image" {
  description = "Full image reference of the assistant, with an exact tag. Leave empty to use <image_repository>/yumdrake-assistant:<image_version>."
  type        = string
  default     = ""

  validation {
    condition     = !endswith(var.assistant_image, ":latest")
    error_message = "Use an exact version tag, not latest."
  }
}

variable "assistant_secrets_prefix" {
  description = "Prefix of the Secrets Manager secrets the assistant may read (its provider API keys). Must end in /."
  type        = string
  default     = "yumdrake/assistant/"

  validation {
    condition     = endswith(var.assistant_secrets_prefix, "/") && length(var.assistant_secrets_prefix) > 1
    error_message = "assistant_secrets_prefix must end in / and name a prefix (not just /)."
  }
}

variable "assistant_cpu" {
  description = "Fargate CPU units for the assistant task."
  type        = number
  default     = 256
}

variable "assistant_memory" {
  description = "Fargate memory in MiB for the assistant task."
  type        = number
  default     = 512
}
