output "orchestrator_task_role_arn" {
  description = "ARN of the orchestrator's task role. Give it to the target-account module as yumdrake_orchestrator_task_role_arn."
  value       = aws_iam_role.orchestrator_task.arn
}

output "runner_task_role_arn" {
  description = "ARN of the runner's task role. Give it to the target-account module as yumdrake_runner_task_role_arn."
  value       = aws_iam_role.runner_task.arn
}

output "load_balancer_dns_name" {
  description = "DNS name of the internal load balancer. Point the orchestrator_hostname record at it."
  value       = aws_lb.orchestrator.dns_name
}

output "orchestrator_url" {
  description = "The address users open (YUMDRAKE_PUBLIC_URL)."
  value       = local.public_url
}

output "ecs_cluster_name" {
  description = "Name of the ECS cluster."
  value       = aws_ecs_cluster.this.name
}

output "database_endpoint" {
  description = "Address of the PostgreSQL database (private)."
  value       = aws_db_instance.this.address
}

output "database_secret_arn" {
  description = "ARN of the Secrets Manager secret RDS keeps the database master password in. Use it for the first-time create-admin step and for restores."
  value       = aws_db_instance.this.master_user_secret[0].secret_arn
}

output "migrate_task_definition" {
  description = "Family of the one-off migrate task definition. Run it before the first start and after every upgrade (see the README)."
  value       = aws_ecs_task_definition.migrate.family
}

output "secrets_kms_key_arn" {
  description = "ARN of the KMS key for stored secrets (YUMDRAKE_KMS_KEY_ID)."
  value       = aws_kms_key.secrets.arn
}

output "config_copies_bucket" {
  description = "Name of the bucket that holds config-file copies (YUMDRAKE_ARTIFACT_BUCKET)."
  value       = aws_s3_bucket.config_copies.id
}

output "log_archive_bucket" {
  description = "Name of the bucket that holds archived run logs (YUMDRAKE_LOG_BUCKET)."
  value       = aws_s3_bucket.log_archive.id
}

# The permission the run-code execution role needs for a step's secrets: ECS reads
# each value with it when the task starts. The example does not create that role;
# attach this document to it (add kms:Decrypt on the key if a customer-managed
# key encrypts the secrets).
data "aws_iam_policy_document" "run_code_secrets" {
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

output "run_code_secrets_policy_json" {
  description = "IAM policy document to attach to the run-code execution role (run_code_execution_role_arn) so ECS can read the secrets a run-code step uses, limited to job_secrets_prefix."
  value       = data.aws_iam_policy_document.run_code_secrets.json
}

output "assistant_task_role_arn" {
  description = "ARN of the assistant's task role (null unless assistant_enabled). Its policy allows only bedrock:InvokeModel and bedrock:InvokeModelWithResponseStream on the foundation-model ARNs of assistant_bedrock_model_ids, secretsmanager:GetSecretValue under assistant_secrets_prefix, and pricing:GetProducts (the public price list; it has no resource-level permissions)."
  value       = var.assistant_enabled ? aws_iam_role.assistant_task[0].arn : null
}
