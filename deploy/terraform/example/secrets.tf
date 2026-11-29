# The passwords of the services' own logins, one secret each, so that every task
# can be given only its own:
#
#   orchestrator-database, runner-database: the PostgreSQL roles yumdrake_orchestrator
#     and yumdrake_runner. The migrate task sets them on the roles; the services
#     read their own as PGPASSWORD.
#   orchestrator-cache, runner-cache: the two ElastiCache users (cache.tf). The
#     services read their own as YUMDRAKE_VALKEY_PASSWORD.
#
# The passwords are generated here and therefore also sit in the Terraform
# state, as the cache users' passwords must come from the configuration. Keep
# the state private (TerraDuckTel holds it). The secrets use the AWS-managed
# Secrets Manager key, as the RDS-managed master secret does.

locals {
  service_passwords = toset([
    "orchestrator-database",
    "runner-database",
    "orchestrator-cache",
    "runner-cache",
  ])
}

resource "random_password" "service" {
  for_each = local.service_passwords

  length = 40
  # Letters and digits only: the cache accepts a limited set of characters and
  # the database URL and shell snippets stay free of escaping.
  special = false
}

resource "aws_secretsmanager_secret" "service" {
  for_each = local.service_passwords

  name        = "${local.name}-${each.key}-password"
  description = "Yumdrake ${each.key} password"
}

resource "aws_secretsmanager_secret_version" "service" {
  for_each = local.service_passwords

  secret_id     = aws_secretsmanager_secret.service[each.key].id
  secret_string = random_password.service[each.key].result
}
