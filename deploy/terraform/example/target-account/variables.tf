variable "region" {
  description = "AWS region of the target account the ECS clusters and ECR repositories are in."
  type        = string
}

variable "name_prefix" {
  description = "Prefix for the names of the roles. Lowercase letters, digits and hyphens, starting with a letter."
  type        = string
  default     = "yumdrake"

  validation {
    condition     = can(regex("^[a-z][a-z0-9-]{1,20}$", var.name_prefix))
    error_message = "name_prefix must be 2 to 21 characters: lowercase letters, digits and hyphens, starting with a letter."
  }
}

variable "owner" {
  description = "Who owns these roles, for the owner tag."
  type        = string
}

variable "environment" {
  description = "Short name for the env tag (for example prod, or the name of this target account)."
  type        = string
}

variable "yumdrake_orchestrator_task_role_arn" {
  description = "ARN of Yumdrake's orchestrator task role (output orchestrator_task_role_arn of the root example). Trusted by the discovery role."
  type        = string
}

variable "yumdrake_runner_task_role_arn" {
  description = "ARN of Yumdrake's runner task role (output runner_task_role_arn of the root example). Trusted by the deployment role."
  type        = string
}

variable "discovery_external_id" {
  description = "External id the orchestrator must present to assume the discovery role. Choose a long random value and enter the same one when connecting this account in Yumdrake. It is a shared identifier, not a credential, but keep it out of version control."
  type        = string
  sensitive   = true

  validation {
    condition     = length(var.discovery_external_id) >= 16
    error_message = "Use an external id of at least 16 characters."
  }
}

variable "deployment_external_id" {
  description = "External id the runner must present to assume the deployment role. Use a different value from the discovery one."
  type        = string
  sensitive   = true

  validation {
    condition     = length(var.deployment_external_id) >= 16
    error_message = "Use an external id of at least 16 characters."
  }
}

variable "ecs_cluster_names" {
  description = "Names of the ECS clusters Yumdrake may read and deploy to in this account."
  type        = list(string)
}

variable "ecr_repository_arns" {
  description = "ARNs of the ECR repositories Yumdrake may read image tags and digests from. A pattern such as arn:aws:ecr:REGION:ACCOUNT:repository/team-* is allowed if you want a whole family; list them explicitly if you can."
  type        = list(string)
}

variable "config_bucket_names" {
  description = "Names of the S3 buckets that hold the configuration files Yumdrake writes. Only these can be written."
  type        = list(string)
}

variable "config_bucket_kms_key_arns" {
  description = "ARNs of the KMS keys that encrypt the config buckets, when they use SSE-KMS. Leave empty when the buckets use S3-managed keys. The deployment role may use these keys only through S3."
  type        = list(string)
  default     = []

  validation {
    condition     = alltrue([for arn in var.config_bucket_kms_key_arns : can(regex("^arn:aws[a-z-]*:kms:[a-z0-9-]+:[0-9]{12}:key/[A-Za-z0-9-]+$", arn))])
    error_message = "Give full KMS key ARNs (arn:aws:kms:REGION:ACCOUNT:key/ID), with no alias and no wildcard."
  }
}

variable "task_definition_families" {
  description = "Task definition family names of the services Yumdrake deploys. Only revisions of these families can be tagged."
  type        = list(string)
}

variable "passable_role_arns" {
  description = "ARNs of the task roles and task execution roles of the services Yumdrake deploys. These are the only roles the deployment role may pass to ECS. Full ARNs, no wildcard."
  type        = list(string)

  validation {
    condition     = length(var.passable_role_arns) > 0 && alltrue([for arn in var.passable_role_arns : can(regex("^arn:aws[a-z-]*:iam::[0-9]{12}:role/[A-Za-z0-9+=,.@_/-]+$", arn))])
    error_message = "Give at least one full IAM role ARN, with no wildcard."
  }
}

variable "build_bucket_names" {
  description = "Names of the S3 buckets that hold the builds (for example {version}/{service}.zip) Yumdrake lists to offer versions and reads with s3-action get. Read-only: the discovery role may list them and read their object heads, the deployment role may also read their objects. Leave empty when no job reads a build from this account."
  type        = list(string)
  default     = []
}

variable "site_bucket_names" {
  description = "Names of the S3 buckets that hold a published site (s3-publish, and s3-action put and delete). The deployment role may list them and write, replace and delete their objects, and read them (a publish saves the previous files before it changes anything). Name only the buckets a job may change. Leave empty when no job writes a site into this account."
  type        = list(string)
  default     = []
}

variable "cloudfront_distribution_arns" {
  description = "ARNs of the CloudFront distributions a cf-invalidation step may invalidate in this account (arn:aws:cloudfront::ACCOUNT:distribution/ID). The deployment role may create and read invalidations of these distributions and read the distributions themselves. Leave empty when no job invalidates a distribution here."
  type        = list(string)
  default     = []

  validation {
    condition     = alltrue([for arn in var.cloudfront_distribution_arns : can(regex("^arn:aws[a-z-]*:cloudfront::[0-9]{12}:distribution/[A-Z0-9]+$", arn))])
    error_message = "Give full distribution ARNs (arn:aws:cloudfront::ACCOUNT:distribution/ID), with no wildcard."
  }
}

variable "enable_ec2_actions" {
  description = "Let the deployment role find, start, stop and reboot EC2 instances of this account, for ec2-action steps (it also lets the role ask which Auto Scaling group an instance belongs to, which the plan check needs). The describe calls cannot be limited to a resource; the three that change an instance are limited to instances of this account. Leave false when no job uses ec2-action here."
  type        = bool
  default     = false
}

variable "enable_asg_actions" {
  description = "Let the deployment role read, resize, tag and refresh Auto Scaling groups of this account, for asg-action steps. The describe calls cannot be limited to a resource; the four that change a group are limited to groups of this account. Leave false when no job uses asg-action here."
  type        = bool
  default     = false
}

variable "enable_ecr_promote" {
  description = "Let the deployment role take part in ecr-promote steps in this account: write images into ecr_promote_destination_repository_arns (this account is the environment's) and read images from ecr_promote_source_repository_arns (this account is where the image is built or tested). Leave false when no job uses ecr-promote here."
  type        = bool
  default     = false
}

variable "ecr_promote_destination_repository_arns" {
  description = "ARNs of the ECR repositories an ecr-promote step may put images into: the service repositories of the environments in this account. Needs enable_ecr_promote. Name only the repositories a job may write to."
  type        = list(string)
  default     = []

  validation {
    condition     = alltrue([for arn in var.ecr_promote_destination_repository_arns : can(regex("^arn:aws[a-z-]*:ecr:[a-z0-9-]+:[0-9]{12}:repository/[a-z0-9._/-]+$", arn))])
    error_message = "Give full repository ARNs (arn:aws:ecr:REGION:ACCOUNT:repository/NAME), with no wildcard."
  }
}

variable "ecr_promote_source_repository_arns" {
  description = "ARNs of the ECR repositories an ecr-promote step may read images from (their manifests and layers), in this account. Needs enable_ecr_promote. Nothing is written to them."
  type        = list(string)
  default     = []

  validation {
    condition     = alltrue([for arn in var.ecr_promote_source_repository_arns : can(regex("^arn:aws[a-z-]*:ecr:[a-z0-9-]+:[0-9]{12}:repository/[a-z0-9._/-]+$", arn))])
    error_message = "Give full repository ARNs (arn:aws:ecr:REGION:ACCOUNT:repository/NAME), with no wildcard."
  }
}
