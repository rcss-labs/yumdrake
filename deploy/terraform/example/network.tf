# Security groups. The VPC and subnets already exist (variables).

resource "aws_security_group" "load_balancer" {
  name        = "${local.name}-load-balancer"
  description = "Internal load balancer in front of the orchestrator"
  vpc_id      = var.vpc_id
}

resource "aws_security_group" "orchestrator" {
  name        = "${local.name}-orchestrator"
  description = "Orchestrator tasks"
  vpc_id      = var.vpc_id
}

# The runner has no inbound rule at all: nothing is ever sent to it.
resource "aws_security_group" "runner" {
  name        = "${local.name}-runner"
  description = "Runner tasks (no inbound rules)"
  vpc_id      = var.vpc_id
}

resource "aws_security_group" "database" {
  name        = "${local.name}-database"
  description = "PostgreSQL, reachable from the two services only"
  vpc_id      = var.vpc_id
}

resource "aws_security_group" "cache" {
  name        = "${local.name}-cache"
  description = "Valkey, reachable from the two services only"
  vpc_id      = var.vpc_id
}

# ---- load balancer

resource "aws_vpc_security_group_ingress_rule" "load_balancer_from_clients" {
  for_each = toset(var.client_cidr_blocks)

  security_group_id = aws_security_group.load_balancer.id
  description       = "HTTPS from the client network"
  cidr_ipv4         = each.value
  ip_protocol       = "tcp"
  from_port         = 443
  to_port           = 443
}

resource "aws_vpc_security_group_egress_rule" "load_balancer_to_orchestrator" {
  security_group_id            = aws_security_group.load_balancer.id
  description                  = "To the orchestrator tasks"
  referenced_security_group_id = aws_security_group.orchestrator.id
  ip_protocol                  = "tcp"
  from_port                    = 8080
  to_port                      = 8080
}

# ---- orchestrator

resource "aws_vpc_security_group_ingress_rule" "orchestrator_from_load_balancer" {
  security_group_id            = aws_security_group.orchestrator.id
  description                  = "From the load balancer only"
  referenced_security_group_id = aws_security_group.load_balancer.id
  ip_protocol                  = "tcp"
  from_port                    = 8080
  to_port                      = 8080
}

# The Prometheus listener (metrics_mode includes prometheus). Only the scraper's group may connect; no CIDR.
resource "aws_vpc_security_group_ingress_rule" "orchestrator_metrics_from_scraper" {
  count = local.prometheus_scrape_enabled ? 1 : 0

  security_group_id            = aws_security_group.orchestrator.id
  description                  = "Prometheus metrics from the scraper group only"
  referenced_security_group_id = var.metrics_scrape_security_group_id
  ip_protocol                  = "tcp"
  from_port                    = 9464
  to_port                      = 9464
}

# GitHub, Slack, the identity provider and the AWS APIs are reached over HTTPS.
# 0.0.0.0/0 here is a route, not an exposure: nothing can connect in. Tighten it
# to your NAT or VPC endpoint ranges if you can.
resource "aws_vpc_security_group_egress_rule" "orchestrator_https" {
  security_group_id = aws_security_group.orchestrator.id
  description       = "HTTPS to GitHub, Slack and AWS APIs"
  cidr_ipv4         = "0.0.0.0/0"
  ip_protocol       = "tcp"
  from_port         = 443
  to_port           = 443
}

# OTLP traces on a port other than 443 (a collector on 4318). Exists only when
# otlp_endpoint is set, one rule per otlp_egress_cidr_blocks entry; the default
# empty list adds nothing. An https endpoint on 443 is covered by the rule above.
resource "aws_vpc_security_group_egress_rule" "orchestrator_otlp" {
  for_each = var.otlp_endpoint == "" ? toset([]) : toset(var.otlp_egress_cidr_blocks)

  security_group_id = aws_security_group.orchestrator.id
  description       = "OTLP traces to the collector"
  cidr_ipv4         = each.value
  ip_protocol       = "tcp"
  from_port         = var.otlp_port
  to_port           = var.otlp_port
}

resource "aws_vpc_security_group_egress_rule" "orchestrator_to_database" {
  security_group_id            = aws_security_group.orchestrator.id
  description                  = "PostgreSQL"
  referenced_security_group_id = aws_security_group.database.id
  ip_protocol                  = "tcp"
  from_port                    = 5432
  to_port                      = 5432
}

resource "aws_vpc_security_group_egress_rule" "orchestrator_to_cache" {
  security_group_id            = aws_security_group.orchestrator.id
  description                  = "Valkey"
  referenced_security_group_id = aws_security_group.cache.id
  ip_protocol                  = "tcp"
  from_port                    = 6379
  to_port                      = 6379
}

# ---- runner (egress only)

resource "aws_vpc_security_group_egress_rule" "runner_https" {
  security_group_id = aws_security_group.runner.id
  description       = "HTTPS to GitHub and AWS APIs (see the note on the orchestrator rule)"
  cidr_ipv4         = "0.0.0.0/0"
  ip_protocol       = "tcp"
  from_port         = 443
  to_port           = 443
}

resource "aws_vpc_security_group_egress_rule" "runner_otlp" {
  for_each = var.otlp_endpoint == "" ? toset([]) : toset(var.otlp_egress_cidr_blocks)

  security_group_id = aws_security_group.runner.id
  description       = "OTLP traces to the collector"
  cidr_ipv4         = each.value
  ip_protocol       = "tcp"
  from_port         = var.otlp_port
  to_port           = var.otlp_port
}

resource "aws_vpc_security_group_egress_rule" "runner_to_database" {
  security_group_id            = aws_security_group.runner.id
  description                  = "PostgreSQL"
  referenced_security_group_id = aws_security_group.database.id
  ip_protocol                  = "tcp"
  from_port                    = 5432
  to_port                      = 5432
}

resource "aws_vpc_security_group_egress_rule" "runner_to_cache" {
  security_group_id            = aws_security_group.runner.id
  description                  = "Valkey"
  referenced_security_group_id = aws_security_group.cache.id
  ip_protocol                  = "tcp"
  from_port                    = 6379
  to_port                      = 6379
}

# ---- database and cache (inbound from the two services only)

resource "aws_vpc_security_group_ingress_rule" "database_from_services" {
  for_each = {
    orchestrator = aws_security_group.orchestrator.id
    runner       = aws_security_group.runner.id
  }

  security_group_id            = aws_security_group.database.id
  description                  = "PostgreSQL from the ${each.key}"
  referenced_security_group_id = each.value
  ip_protocol                  = "tcp"
  from_port                    = 5432
  to_port                      = 5432
}

resource "aws_vpc_security_group_ingress_rule" "cache_from_services" {
  for_each = {
    orchestrator = aws_security_group.orchestrator.id
    runner       = aws_security_group.runner.id
  }

  security_group_id            = aws_security_group.cache.id
  description                  = "Valkey from the ${each.key}"
  referenced_security_group_id = each.value
  ip_protocol                  = "tcp"
  from_port                    = 6379
  to_port                      = 6379
}

# The assistant's own group and rules are in assistant.tf. The two rules below
# are the other ends of its connections to the orchestrator.

resource "aws_vpc_security_group_egress_rule" "orchestrator_to_assistant" {
  count = var.assistant_enabled ? 1 : 0

  security_group_id            = aws_security_group.orchestrator.id
  description                  = "To the assistant"
  referenced_security_group_id = aws_security_group.assistant[0].id
  ip_protocol                  = "tcp"
  from_port                    = 8090
  to_port                      = 8090
}

resource "aws_vpc_security_group_ingress_rule" "orchestrator_from_assistant" {
  count = var.assistant_enabled ? 1 : 0

  security_group_id            = aws_security_group.orchestrator.id
  description                  = "From the assistant (it reads as the signed-in person through the orchestrator's API)"
  referenced_security_group_id = aws_security_group.assistant[0].id
  ip_protocol                  = "tcp"
  from_port                    = 8080
  to_port                      = 8080
}

resource "aws_vpc_security_group_ingress_rule" "database_from_assistant" {
  count = var.assistant_enabled ? 1 : 0

  security_group_id            = aws_security_group.database.id
  description                  = "PostgreSQL from the assistant"
  referenced_security_group_id = aws_security_group.assistant[0].id
  ip_protocol                  = "tcp"
  from_port                    = 5432
  to_port                      = 5432
}
