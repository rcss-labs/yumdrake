# The passwords of the services' own logins, one secret each, so that every task
# can be given only its own:
#
#   orchestrator-database, runner-database: the PostgreSQL roles yumdrake_orchestrator
#     and yumdrake_runner. The migrate task sets them on the roles; the services
#     read their own as PGPASSWORD.
#   orchestrator-cache, runner-cache: the two ElastiCache users (cache.tf). The
#     services read their own as YUMDRAKE_VALKEY_PASSWORD.
#
# The passwords are generated as ephemeral values and only ever passed to
# write-only arguments (the secret's secret_string_wo and the cache user's
# passwords_wo), so they are never stored in the Terraform state or the plan.
# Each write-only argument is rewritten only when local.service_password_version
# is raised, which is how a password is rotated (then run the migrate task, for
# the two database passwords). The secrets use the AWS-managed Secrets Manager
# key, as the RDS-managed master secret does.

locals {
  service_password_version = 1

  # The assistant's two (its database login and the key the orchestrator and
  # the assistant share) exist only with assistant_enabled. The shared key is
  # 40 characters, above the 32 the services require.
  service_passwords = toset(concat(
    [
      "orchestrator-database",
      "runner-database",
      "orchestrator-cache",
      "runner-cache",
    ],
    var.assistant_enabled ? ["assistant-database", "assistant-shared-key"] : [],
  ))
}

ephemeral "aws_secretsmanager_random_password" "service" {
  for_each = local.service_passwords

  password_length = 40
  # Letters and digits only: the cache accepts a limited set of characters and
  # the database URL and shell snippets stay free of escaping.
  exclude_punctuation = true
}

resource "aws_secretsmanager_secret" "service" {
  for_each = local.service_passwords

  name        = "${local.name}-${each.key}-password"
  description = "Yumdrake ${each.key} password"
}

resource "aws_secretsmanager_secret_version" "service" {
  for_each = local.service_passwords

  secret_id                = aws_secretsmanager_secret.service[each.key].id
  secret_string_wo         = ephemeral.aws_secretsmanager_random_password.service[each.key].random_password
  secret_string_wo_version = local.service_password_version
}

# The ElastiCache users (cache.tf) take their password from the stored secret,
# not from the generator again, so a user that is replaced or created again
# always gets the same password as the secret the service reads. Reading the
# secret is ephemeral too, and the dependency on the secret version makes the
# read wait until the password is stored.
ephemeral "aws_secretsmanager_secret_version" "cache" {
  for_each = toset(["orchestrator-cache", "runner-cache"])

  secret_id = aws_secretsmanager_secret_version.service[each.key].secret_id
}
