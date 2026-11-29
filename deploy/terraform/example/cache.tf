# ElastiCache for Valkey, encrypted at rest and in transit, private.
#
# NOTE: with encryption in transit on, clients must connect with TLS.
# ecs.tf sets YUMDRAKE_VALKEY_TLS=true for both services, which makes the
# application connect over TLS (needs a version that reads it; see the README).

resource "aws_elasticache_subnet_group" "this" {
  name       = "${local.name}-cache"
  subnet_ids = var.private_subnet_ids
}

resource "aws_elasticache_replication_group" "this" {
  replication_group_id = "${local.name}-cache"
  description          = "Yumdrake sessions and wake-ups"

  engine               = "valkey"
  engine_version       = var.cache_engine_version
  node_type            = var.cache_node_type
  parameter_group_name = var.cache_parameter_group_name
  port                 = 6379

  num_cache_clusters         = var.cache_node_count
  automatic_failover_enabled = var.cache_node_count > 1
  multi_az_enabled           = var.cache_node_count > 1

  subnet_group_name  = aws_elasticache_subnet_group.this.name
  security_group_ids = [aws_security_group.cache.id]

  at_rest_encryption_enabled = true
  transit_encryption_enabled = true
  user_group_ids             = [aws_elasticache_user_group.this.user_group_id]

  snapshot_retention_limit = 1
  apply_immediately        = false
}

# Each service signs in as its own user, and the default user is off. The
# access strings are "on" followed by the rules in internal/cache/acl.go
# (cache.OrchestratorACLRules and cache.RunnerACLRules with an empty key
# prefix), except that the words resetkeys and resetchannels are left out:
# ElastiCache does not list them, and a new user starts with no keys, channels
# or commands anyway. deploy/deploy_files_test.go keeps the rest equal. The
# orchestrator may use every command except the administrative and dangerous
# groups; the runner can only send and receive wake-ups.
#
# The passwords are write-only: each is generated once, stored in its Secrets
# Manager secret (secrets.tf), and read back from that secret as an ephemeral
# value, so nothing is kept in the state. To change
# one, raise local.service_password_version.
resource "aws_elasticache_user" "orchestrator" {
  user_id       = "${local.name}-cache-orchestrator"
  user_name     = local.orchestrator_cache_user
  engine        = "valkey"
  access_string = "on ~* &* +@all -@admin -@dangerous"

  passwords_wo         = ephemeral.aws_secretsmanager_secret_version.cache["orchestrator-cache"].secret_string
  passwords_wo_version = local.service_password_version
}

resource "aws_elasticache_user" "runner" {
  user_id       = "${local.name}-cache-runner"
  user_name     = local.runner_cache_user
  engine        = "valkey"
  access_string = "on -@all &wake:* +subscribe +unsubscribe +publish +ping"

  passwords_wo         = ephemeral.aws_secretsmanager_secret_version.cache["runner-cache"].secret_string
  passwords_wo_version = local.service_password_version
}

# ElastiCache has a default user in every group; this one replaces it with a
# user that is off and can do nothing, and needs no password because it cannot
# sign in.
resource "aws_elasticache_user" "default" {
  user_id              = "${local.name}-cache-default"
  user_name            = "default"
  engine               = "valkey"
  access_string        = "off ~* &* -@all"
  no_password_required = true
}

resource "aws_elasticache_user_group" "this" {
  user_group_id = "${local.name}-cache"
  engine        = "valkey"
  user_ids = [
    aws_elasticache_user.default.user_id,
    aws_elasticache_user.orchestrator.user_id,
    aws_elasticache_user.runner.user_id,
  ]
}
