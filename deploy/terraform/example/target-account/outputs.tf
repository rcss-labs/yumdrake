output "discovery_role_arn" {
  description = "ARN of the discovery role. Add it to discovery_role_arns of the root example and enter it when connecting this account in Yumdrake."
  value       = aws_iam_role.discovery.arn
}

output "deployment_role_arn" {
  description = "ARN of the deployment role. Add it to deployment_role_arns of the root example and enter it when connecting this account in Yumdrake."
  value       = aws_iam_role.deployment.arn
}

output "run_location_security_group_id" {
  description = "Id of the run location's security group, or null when enable_run_location is false. Allow it on the port of each database a run-code task must reach."
  value       = one(aws_security_group.run_location[*].id)
}

output "run_location" {
  description = "The run location as it goes under run_locations of this account in accounts.yaml (choose the location's name yourself), or null when enable_run_location is false. Paste output run_location_accounts_yaml, or write the same fields by hand."
  value = local.run_location_enabled ? {
    region          = var.region
    cluster         = aws_ecs_cluster.run_location[0].name
    subnets         = var.run_location_subnet_ids
    security_groups = [aws_security_group.run_location[0].id]
    execution_role  = aws_iam_role.run_location_execution[0].arn
    log_group       = aws_cloudwatch_log_group.run_location[0].name
  } : null
}

output "run_location_accounts_yaml" {
  description = "The same values as YAML, ready to indent under run_locations of this account in accounts.yaml, or null when enable_run_location is false."
  value = local.run_location_enabled ? yamlencode({
    region          = var.region
    cluster         = aws_ecs_cluster.run_location[0].name
    subnets         = var.run_location_subnet_ids
    security_groups = [aws_security_group.run_location[0].id]
    execution_role  = aws_iam_role.run_location_execution[0].arn
    log_group       = aws_cloudwatch_log_group.run_location[0].name
  }) : null
}
