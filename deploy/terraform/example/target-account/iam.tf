# Two roles in the account Yumdrake works on:
#   discovery:  read-only, assumed by the orchestrator, to list clusters, services and image tags.
#   deployment: the changes a deployment makes, assumed by the runner only.
# Each trusts exactly one Yumdrake task role, and only with its external id.

data "aws_caller_identity" "current" {}
data "aws_partition" "current" {}

locals {
  account_id = data.aws_caller_identity.current.account_id
  partition  = data.aws_partition.current.partition

  cluster_arns = [for name in var.ecs_cluster_names : "arn:${local.partition}:ecs:${var.region}:${local.account_id}:cluster/${name}"]
  service_arns = [for name in var.ecs_cluster_names : "arn:${local.partition}:ecs:${var.region}:${local.account_id}:service/${name}/*"] # all services in a named cluster
  task_arns    = [for name in var.ecs_cluster_names : "arn:${local.partition}:ecs:${var.region}:${local.account_id}:task/${name}/*"]    # all tasks in a named cluster

  service_deployment_arns = [for name in var.ecs_cluster_names : "arn:${local.partition}:ecs:${var.region}:${local.account_id}:service-deployment/${name}/*"] # all service deployments in a named cluster
  service_revision_arns   = [for name in var.ecs_cluster_names : "arn:${local.partition}:ecs:${var.region}:${local.account_id}:service-revision/${name}/*"]   # all service revisions in a named cluster

  log_group_arns  = [for name in var.log_group_names : "arn:${local.partition}:logs:${var.region}:${local.account_id}:log-group:${name}:*"]
  task_definition = [for family in var.task_definition_families : "arn:${local.partition}:ecs:${var.region}:${local.account_id}:task-definition/${family}:*"]
  bucket_arns     = [for name in var.config_bucket_names : "arn:${local.partition}:s3:::${name}"]
  object_arns     = [for name in var.config_bucket_names : "arn:${local.partition}:s3:::${name}/*"] # every object in a named bucket

  build_bucket_arns = [for name in var.build_bucket_names : "arn:${local.partition}:s3:::${name}"]
  build_object_arns = [for name in var.build_bucket_names : "arn:${local.partition}:s3:::${name}/*"] # every object in a named build bucket
  site_bucket_arns  = [for name in var.site_bucket_names : "arn:${local.partition}:s3:::${name}"]
  site_object_arns  = [for name in var.site_bucket_names : "arn:${local.partition}:s3:::${name}/*"] # every object in a named site bucket
  has_build_buckets = length(var.build_bucket_names) > 0
  has_site_buckets  = length(var.site_bucket_names) > 0
  has_distributions = length(var.cloudfront_distribution_arns) > 0

  route53_zone_arns = [for zone_id in var.route53_hosted_zone_ids : "arn:${local.partition}:route53:::hostedzone/${zone_id}"]
  has_route53_zones = length(var.route53_hosted_zone_ids) > 0
  has_route53_names = length(var.route53_record_names) > 0

  # ec2-action and asg-action find their targets by tag in any region of this account.
  ec2_instance_arns = ["arn:${local.partition}:ec2:*:${local.account_id}:instance/*"]
  asg_group_arns    = ["arn:${local.partition}:autoscaling:*:${local.account_id}:autoScalingGroup:*:autoScalingGroupName/*"]

  # eks-nodegroup and eks-addon name their cluster, node group and add-on, in any region of this account.
  eks_cluster_arns   = ["arn:${local.partition}:eks:*:${local.account_id}:cluster/*"]
  eks_nodegroup_arns = ["arn:${local.partition}:eks:*:${local.account_id}:nodegroup/*/*/*"]
  eks_addon_arns     = ["arn:${local.partition}:eks:*:${local.account_id}:addon/*/*/*"]

  # lambda-deploy, lambda-alias, lambda-shift, lambda-check, lambda-invoke and
  # restore-lambda act only on the functions the operator names (one or several
  # per service), in any region: the function itself and its alias and version
  # forms (function:name:qualifier).
  lambda_function_arns = flatten([
    for name in var.lambda_function_names : [
      "arn:${local.partition}:lambda:*:${local.account_id}:function:${name}",
      "arn:${local.partition}:lambda:*:${local.account_id}:function:${name}:*",
    ]
  ])
  has_lambda_functions = var.enable_lambda && length(var.lambda_function_names) > 0

  # The live checks of the assistant (the orchestrator, through the discovery
  # role): the named log groups, and the log group Lambda makes for each named
  # function (/aws/lambda/<name>, in the function's own region).
  has_live_logs              = var.enable_assistant_live_checks && length(var.log_group_names) > 0
  lambda_live_log_group_arns = [for name in var.lambda_function_names : "arn:${local.partition}:logs:*:${local.account_id}:log-group:/aws/lambda/${name}:*"]
  has_live_lambda            = var.enable_assistant_live_checks && length(var.lambda_function_names) > 0

  # events-rule finds rules by tag on any event bus of this account, in any region.
  events_rule_arns = ["arn:${local.partition}:events:*:${local.account_id}:rule/*"]

  # rds-action finds its targets by tag in any region of this account. Snapshots
  # it creates are named yumdrake-<run id>-<database>, so the snapshot ARNs are
  # limited to that prefix.
  rds_instance_arns         = ["arn:${local.partition}:rds:*:${local.account_id}:db:*"]
  rds_cluster_arns          = ["arn:${local.partition}:rds:*:${local.account_id}:cluster:*"]
  rds_snapshot_arns         = ["arn:${local.partition}:rds:*:${local.account_id}:snapshot:yumdrake-*"]
  rds_cluster_snapshot_arns = ["arn:${local.partition}:rds:*:${local.account_id}:cluster-snapshot:yumdrake-*"]
}

# ---------------------------------------------------------------- discovery

data "aws_iam_policy_document" "discovery_trust" {
  statement {
    actions = ["sts:AssumeRole"]
    principals {
      type        = "AWS"
      identifiers = [var.yumdrake_orchestrator_task_role_arn]
    }
    condition {
      test     = "StringEquals"
      variable = "sts:ExternalId"
      values   = [var.discovery_external_id]
    }
  }
}

resource "aws_iam_role" "discovery" {
  name               = "${var.name_prefix}-discovery"
  assume_role_policy = data.aws_iam_policy_document.discovery_trust.json
}

data "aws_iam_policy_document" "discovery" {
  # AWS offers no resource-level control for these list and describe calls, so
  # the resource has to be "*". They are read-only.
  statement {
    sid       = "ListClustersAndTaskDefinitions"
    actions   = ["ecs:ListClusters", "ecs:ListTaskDefinitions", "ecs:DescribeTaskDefinition", "ecs:ListTagsForResource"]
    resources = ["*"]
  }

  statement {
    sid       = "ReadNamedClusters"
    actions   = ["ecs:DescribeClusters", "ecs:ListServices", "ecs:DescribeServices", "ecs:ListTasks", "ecs:DescribeTasks"]
    resources = concat(local.cluster_arns, local.service_arns, local.task_arns)
  }

  statement {
    sid       = "ReadNamedRepositories"
    actions   = ["ecr:DescribeRepositories", "ecr:DescribeImages", "ecr:ListImages"]
    resources = var.ecr_repository_arns
  }

  # Versions of a frontend are the folders of a build bucket: the orchestrator
  # lists a bucket and looks at the head of one object in each folder.
  # HeadObject is authorised by s3:GetObject, so the object statement is the
  # one that reads; the role can fetch objects of these buckets and nothing else.
  dynamic "statement" {
    for_each = local.has_build_buckets ? [1] : []
    content {
      sid       = "ListNamedBuildBuckets"
      actions   = ["s3:ListBucket"]
      resources = local.build_bucket_arns
    }
  }

  dynamic "statement" {
    for_each = local.has_build_buckets ? [1] : []
    content {
      sid       = "HeadObjectsOfNamedBuildBuckets"
      actions   = ["s3:GetObject"]
      resources = local.build_object_arns
    }
  }

  # Live checks (enable_assistant_live_checks): what the service page and the
  # assistant read when someone asks how a service is doing right now. All
  # read-only. The ECS reads they need (DescribeServices, DescribeTaskDefinition,
  # ListTasks, DescribeTasks) are already above.
  dynamic "statement" {
    for_each = local.has_live_logs || local.has_live_lambda ? [1] : []
    content {
      sid       = "LiveChecksReadNamedLogGroups"
      actions   = ["logs:FilterLogEvents"]
      resources = concat(local.has_live_logs ? local.log_group_arns : [], local.has_live_lambda ? local.lambda_live_log_group_arns : [])
    }
  }

  dynamic "statement" {
    for_each = local.has_live_lambda ? [1] : []
    content {
      sid       = "LiveChecksReadNamedFunctions"
      actions   = ["lambda:GetFunctionConfiguration", "lambda:ListAliases"]
      resources = [for name in var.lambda_function_names : "arn:${local.partition}:lambda:*:${local.account_id}:function:${name}"]
    }
  }

  # CloudWatch metrics take no resource, so this is "*". It reads numbers
  # (invocations, errors, throttles, duration) of the named functions only
  # because the orchestrator asks only for those.
  dynamic "statement" {
    for_each = local.has_live_lambda ? [1] : []
    content {
      sid       = "LiveChecksReadLambdaMetrics"
      actions   = ["cloudwatch:GetMetricData"]
      resources = ["*"]
    }
  }
}

resource "aws_iam_role_policy" "discovery" {
  name   = "discovery"
  role   = aws_iam_role.discovery.id
  policy = data.aws_iam_policy_document.discovery.json
}

# ---------------------------------------------------------------- deployment

data "aws_iam_policy_document" "deployment_trust" {
  statement {
    actions = ["sts:AssumeRole"]
    principals {
      type        = "AWS"
      identifiers = [var.yumdrake_runner_task_role_arn]
    }
    condition {
      test     = "StringEquals"
      variable = "sts:ExternalId"
      values   = [var.deployment_external_id]
    }
  }
}

resource "aws_iam_role" "deployment" {
  name               = "${var.name_prefix}-deployment"
  assume_role_policy = data.aws_iam_policy_document.deployment_trust.json
}

data "aws_iam_policy_document" "deployment" {
  # AWS offers no resource-level control for registering or reading task
  # definitions, so the resource has to be "*".
  statement {
    sid       = "RegisterAndReadTaskDefinitions"
    actions   = ["ecs:RegisterTaskDefinition", "ecs:DescribeTaskDefinition", "ecs:ListTaskDefinitions"]
    resources = ["*"]
  }

  statement {
    sid       = "TagRevisionsOfNamedFamilies"
    actions   = ["ecs:TagResource", "ecs:ListTagsForResource"]
    resources = local.task_definition
  }

  # ecs-shutdown remembers a service's task count and auto scaling in a tag on the
  # service (yumdrake:resume); ecs-resume reads it back and removes it. Reading the
  # tags is also what DescribeServices with tags needs.
  statement {
    sid       = "TagNamedServicesToRememberTheirTaskCount"
    actions   = ["ecs:TagResource", "ecs:UntagResource", "ecs:ListTagsForResource"]
    resources = local.service_arns
  }

  # Application Auto Scaling offers no resource-level control for these two calls
  # on an ECS service's scalable target, so the resource has to be "*". The
  # runner only lowers, restores and (ecs-scale) sets the minimum, the maximum
  # and the suspensions of a target that exists; it never creates, deletes or
  # changes a policy. ecs-scale needs nothing beyond these two calls.
  statement {
    sid       = "ReadAndLowerAutoScalingOfServices"
    actions   = ["application-autoscaling:DescribeScalableTargets", "application-autoscaling:RegisterScalableTarget"]
    resources = ["*"]
  }

  # The verify step reads target health; ELB has no resource-level control for it.
  statement {
    sid       = "ReadLoadBalancerTargetHealth"
    actions   = ["elasticloadbalancing:DescribeTargetHealth"]
    resources = ["*"]
  }

  statement {
    sid       = "UpdateAndObserveNamedServices"
    actions   = ["ecs:UpdateService", "ecs:DescribeServices", "ecs:DescribeClusters", "ecs:ListServices", "ecs:ListTasks", "ecs:DescribeTasks", "ecs:ListServiceDeployments"]
    resources = concat(local.cluster_arns, local.service_arns, local.task_arns)
  }

  # Reads ECS's service deployments to follow its verdict (circuit breaker, blue/green, rollback).
  # StopServiceDeployment lets a restore roll back a deployment that is still in progress.
  statement {
    sid       = "ReadAndStopNamedServiceDeployments"
    actions   = ["ecs:DescribeServiceDeployments", "ecs:StopServiceDeployment"]
    resources = local.service_deployment_arns
  }

  statement {
    sid       = "ReadNamedServiceRevisions"
    actions   = ["ecs:DescribeServiceRevisions"]
    resources = local.service_revision_arns
  }

  statement {
    sid       = "ReadNamedRepositories"
    actions   = ["ecr:DescribeRepositories", "ecr:DescribeImages", "ecr:ListImages", "ecr:BatchGetImage"]
    resources = var.ecr_repository_arns
  }

  statement {
    sid       = "ReadAndWriteConfigFiles"
    actions   = ["s3:GetObject", "s3:PutObject"]
    resources = local.object_arns
  }

  statement {
    sid       = "ListConfigBuckets"
    actions   = ["s3:ListBucket"]
    resources = local.bucket_arns
  }

  # s3-action get: read a build from the named build buckets, nothing else.
  dynamic "statement" {
    for_each = local.has_build_buckets ? [1] : []
    content {
      sid       = "ReadFilesOfNamedBuildBuckets"
      actions   = ["s3:GetObject"]
      resources = local.build_object_arns
    }
  }

  dynamic "statement" {
    for_each = local.has_build_buckets ? [1] : []
    content {
      sid       = "ListNamedBuildBuckets"
      actions   = ["s3:ListBucket"]
      resources = local.build_bucket_arns
    }
  }

  # s3-publish and s3-action put and delete: write a site into the named site
  # buckets. GetObject is for the copy a publish keeps of every file it replaces
  # or removes; AbortMultipartUpload cleans up a large file that failed half-way.
  dynamic "statement" {
    for_each = local.has_site_buckets ? [1] : []
    content {
      sid       = "WriteReplaceAndDeleteFilesOfNamedSiteBuckets"
      actions   = ["s3:GetObject", "s3:PutObject", "s3:DeleteObject", "s3:AbortMultipartUpload"]
      resources = local.site_object_arns
    }
  }

  dynamic "statement" {
    for_each = local.has_site_buckets ? [1] : []
    content {
      sid       = "ListNamedSiteBuckets"
      actions   = ["s3:ListBucket"]
      resources = local.site_bucket_arns
    }
  }

  # cf-invalidation. These three actions accept a distribution as the resource.
  dynamic "statement" {
    for_each = local.has_distributions ? [1] : []
    content {
      sid       = "InvalidateNamedDistributions"
      actions   = ["cloudfront:CreateInvalidation", "cloudfront:GetInvalidation", "cloudfront:GetDistribution"]
      resources = var.cloudfront_distribution_arns
    }
  }

  # cf-origin and its restore: read the configuration and send it back with one
  # origin changed. UpdateDistribution replaces the whole configuration.
  dynamic "statement" {
    for_each = var.enable_cf_origin && local.has_distributions ? [1] : []
    content {
      sid       = "SwitchOriginsOfNamedDistributions"
      actions   = ["cloudfront:GetDistributionConfig", "cloudfront:GetDistribution", "cloudfront:UpdateDistribution"]
      resources = var.cloudfront_distribution_arns
    }
  }

  # route53-record: read the records of the named zones (the plan and the restore read them first).
  dynamic "statement" {
    for_each = var.enable_route53_record && local.has_route53_zones ? [1] : []
    content {
      sid       = "ReadRecordsOfNamedHostedZones"
      actions   = ["route53:GetHostedZone", "route53:ListResourceRecordSets"]
      resources = local.route53_zone_arns
    }
  }

  # route53-record: change the records of the named zones. Without route53_record_names
  # the role may change every record of those zones, so the condition is set only when names are given.
  dynamic "statement" {
    for_each = var.enable_route53_record && local.has_route53_zones ? [1] : []
    content {
      sid       = "ChangeRecordsOfNamedHostedZones"
      actions   = ["route53:ChangeResourceRecordSets"]
      resources = local.route53_zone_arns

      dynamic "condition" {
        for_each = local.has_route53_names ? [1] : []
        content {
          test     = "ForAllValues:StringEquals"
          variable = "route53:ChangeResourceRecordSetsNormalizedRecordNames"
          values   = var.route53_record_names
        }
      }
    }
  }

  # route53-record: wait for Route 53 to apply a change. GetChange has no finer resource.
  dynamic "statement" {
    for_each = var.enable_route53_record && local.has_route53_zones ? [1] : []
    content {
      sid       = "WaitForRoute53Changes"
      actions   = ["route53:GetChange"]
      resources = ["arn:${local.partition}:route53:::change/*"]
    }
  }

  # ecr-promote, destination side: put layers and images into the named
  # repositories. The calls are made with the API, so no authorization token is needed.
  dynamic "statement" {
    for_each = var.enable_ecr_promote && length(var.ecr_promote_destination_repository_arns) > 0 ? [1] : []
    content {
      sid = "PutImagesIntoNamedRepositories"
      actions = [
        "ecr:BatchCheckLayerAvailability", "ecr:InitiateLayerUpload", "ecr:UploadLayerPart", "ecr:CompleteLayerUpload", "ecr:PutImage",
        "ecr:BatchGetImage", "ecr:DescribeImages", "ecr:DescribeRepositories",
      ]
      resources = var.ecr_promote_destination_repository_arns
    }
  }

  # ecr-promote, source side: read manifests and layers of the named repositories.
  dynamic "statement" {
    for_each = var.enable_ecr_promote && length(var.ecr_promote_source_repository_arns) > 0 ? [1] : []
    content {
      sid = "ReadImagesOfNamedSourceRepositories"
      actions = concat(
        ["ecr:BatchGetImage", "ecr:GetDownloadUrlForLayer", "ecr:DescribeImages", "ecr:BatchCheckLayerAvailability", "ecr:DescribeImageScanFindings"],
        var.ecr_promote_read_signing_status ? ["ecr:DescribeImageSigningStatus"] : []
      )
      resources = var.ecr_promote_source_repository_arns
    }
  }

  # ecr-promote scan with enhanced scanning: ECR reads the findings from Amazon
  # Inspector with the caller's permissions. Both calls are read-only and take
  # no resource ARN.
  dynamic "statement" {
    for_each = var.enable_ecr_promote && var.ecr_promote_read_enhanced_findings ? [1] : []
    content {
      sid       = "ReadInspectorFindingsForEcrPromote"
      actions   = ["inspector2:ListFindings", "inspector2:ListCoverage"]
      resources = ["*"]
    }
  }

  # ec2-action. The Describe calls take no resource, so they are open to *; the
  # three that change an instance are limited to instances of this account.
  dynamic "statement" {
    for_each = var.enable_ec2_actions ? [1] : []
    content {
      sid       = "ReadEc2InstancesAndTheirStatus"
      actions   = ["ec2:DescribeInstances", "ec2:DescribeInstanceStatus"]
      resources = ["*"]
    }
  }

  dynamic "statement" {
    for_each = var.enable_ec2_actions ? [1] : []
    content {
      sid       = "StartStopAndRebootInstancesOfThisAccount"
      actions   = ["ec2:StartInstances", "ec2:StopInstances", "ec2:RebootInstances"]
      resources = local.ec2_instance_arns
    }
  }

  # ec2-action refuses an instance that belongs to an Auto Scaling group, and
  # finds out with this call, so it is allowed with either variable.
  dynamic "statement" {
    for_each = var.enable_ec2_actions || var.enable_asg_actions ? [1] : []
    content {
      sid       = "FindWhichAutoScalingGroupAnInstanceBelongsTo"
      actions   = ["autoscaling:DescribeAutoScalingInstances"]
      resources = ["*"]
    }
  }

  # asg-action. The Describe calls take no resource; the four that change a group
  # are limited to groups of this account.
  dynamic "statement" {
    for_each = var.enable_asg_actions ? [1] : []
    content {
      sid       = "ReadAutoScalingGroupsAndRefreshes"
      actions   = ["autoscaling:DescribeAutoScalingGroups", "autoscaling:DescribeInstanceRefreshes"]
      resources = ["*"]
    }
  }

  dynamic "statement" {
    for_each = var.enable_asg_actions ? [1] : []
    content {
      sid       = "ResizeTagAndRefreshAutoScalingGroupsOfThisAccount"
      actions   = ["autoscaling:UpdateAutoScalingGroup", "autoscaling:CreateOrUpdateTags", "autoscaling:DeleteTags", "autoscaling:StartInstanceRefresh"]
      resources = local.asg_group_arns
    }
  }

  # eks-nodegroup and eks-addon. ListAddonVersions takes no resource; the reads and
  # the two updates are limited to the clusters, node groups and add-ons of this account.
  dynamic "statement" {
    for_each = var.enable_eks_actions ? [1] : []
    content {
      sid       = "ListEKSAddOnVersions"
      actions   = ["eks:DescribeAddonVersions"]
      resources = ["*"]
    }
  }

  dynamic "statement" {
    for_each = var.enable_eks_actions ? [1] : []
    content {
      sid       = "ReadEKSClustersNodeGroupsAddOnsAndUpdatesOfThisAccount"
      actions   = ["eks:DescribeCluster", "eks:DescribeNodegroup", "eks:DescribeAddon", "eks:ListUpdates", "eks:DescribeUpdate"]
      resources = concat(local.eks_cluster_arns, local.eks_nodegroup_arns, local.eks_addon_arns)
    }
  }

  dynamic "statement" {
    for_each = var.enable_eks_actions ? [1] : []
    content {
      sid       = "UpdateEKSNodeGroupsAndAddOnsOfThisAccount"
      actions   = ["eks:UpdateNodegroupVersion", "eks:UpdateNodegroupConfig", "eks:UpdateAddon"]
      resources = concat(local.eks_nodegroup_arns, local.eks_addon_arns)
    }
  }

  # events-rule. ListRules takes no resource, so it is open to *; everything
  # else works on one rule and is limited to rules of this account (a rule on a
  # custom bus has the ARN rule/<bus>/<name>, which rule/* also covers).
  dynamic "statement" {
    for_each = var.enable_events_rules ? [1] : []
    content {
      sid       = "ListEventBridgeRules"
      actions   = ["events:ListRules"]
      resources = ["*"]
    }
  }

  dynamic "statement" {
    for_each = var.enable_events_rules ? [1] : []
    content {
      sid = "ReadAndSwitchOffAndOnEventBridgeRulesOfThisAccount"
      actions = [
        "events:ListTagsForResource", "events:DescribeRule", "events:DisableRule", "events:EnableRule",
      ]
      resources = local.events_rule_arns
    }
  }

  # The record Yumdrake keeps on a rule is one tag, so tagging and untagging
  # are limited to that key.
  dynamic "statement" {
    for_each = var.enable_events_rules ? [1] : []
    content {
      sid       = "TagAndUntagOnlyTheYumdrakeResumeRecordOfEventBridgeRulesOfThisAccount"
      actions   = ["events:TagResource", "events:UntagResource"]
      resources = local.events_rule_arns
      condition {
        test     = "ForAllValues:StringEquals"
        variable = "aws:TagKeys"
        values   = ["yumdrake:resume"]
      }
    }
  }

  # ssm-command. The reads take no resource, so they are open to *. The one
  # document it sends is AWS-RunShellScript, and it may send to instances of this
  # account that carry the named tag only; the cancel of a command it sent takes *.
  dynamic "statement" {
    for_each = var.enable_ssm_command ? [1] : []
    content {
      sid       = "ReadManagedInstancesAndCommandResults"
      actions   = ["ssm:DescribeInstanceInformation", "ssm:ListCommands", "ssm:ListCommandInvocations", "ssm:GetCommandInvocation"]
      resources = ["*"]
    }
  }

  dynamic "statement" {
    for_each = var.enable_ssm_command ? [1] : []
    content {
      sid       = "SendRunShellScriptDocument"
      actions   = ["ssm:SendCommand"]
      resources = ["arn:${local.partition}:ssm:*::document/AWS-RunShellScript"]
    }
  }

  dynamic "statement" {
    for_each = var.enable_ssm_command ? [1] : []
    content {
      sid       = "SendCommandToInstancesWithTheSsmCommandTag"
      actions   = ["ssm:SendCommand"]
      resources = local.ec2_instance_arns
      condition {
        test     = "StringEquals"
        variable = "ssm:resourceTag/${var.ssm_command_instance_tag.key}"
        values   = [var.ssm_command_instance_tag.value]
      }
    }
  }

  dynamic "statement" {
    for_each = var.enable_ssm_command ? [1] : []
    content {
      sid       = "CancelSsmCommands"
      actions   = ["ssm:CancelCommand"]
      resources = ["*"]
    }
  }

  # rds-action. The Describe calls take no resource, so they are open to *; the
  # rest are limited to databases of this account, and to yumdrake-* snapshots.
  dynamic "statement" {
    for_each = var.enable_rds_actions ? [1] : []
    content {
      sid = "ReadRdsInstancesClustersAndSnapshots"
      actions = [
        "rds:DescribeDBInstances", "rds:DescribeDBClusters", "rds:DescribeDBSnapshots", "rds:DescribeDBClusterSnapshots",
      ]
      resources = ["*"]
    }
  }

  dynamic "statement" {
    for_each = var.enable_rds_actions ? [1] : []
    content {
      sid       = "StartStopAndRebootDbInstancesOfThisAccount"
      actions   = ["rds:StartDBInstance", "rds:StopDBInstance", "rds:RebootDBInstance"]
      resources = local.rds_instance_arns
    }
  }

  dynamic "statement" {
    for_each = var.enable_rds_actions ? [1] : []
    content {
      sid       = "StartAndStopDbClustersOfThisAccount"
      actions   = ["rds:StartDBCluster", "rds:StopDBCluster"]
      resources = local.rds_cluster_arns
    }
  }

  # CreateDBSnapshot needs the database and the snapshot ARN; the cluster form
  # needs the cluster and the cluster-snapshot ARN.
  dynamic "statement" {
    for_each = var.enable_rds_actions ? [1] : []
    content {
      sid       = "CreateDbSnapshotsOfThisAccountNamedYumdrake"
      actions   = ["rds:CreateDBSnapshot"]
      resources = concat(local.rds_instance_arns, local.rds_snapshot_arns)
    }
  }

  dynamic "statement" {
    for_each = var.enable_rds_actions ? [1] : []
    content {
      sid       = "CreateDbClusterSnapshotsOfThisAccountNamedYumdrake"
      actions   = ["rds:CreateDBClusterSnapshot"]
      resources = concat(local.rds_cluster_arns, local.rds_cluster_snapshot_arns)
    }
  }

  # The create calls put their tags on the snapshot, so this is needed for tags
  # only, and it is limited to the snapshots the create calls name.
  dynamic "statement" {
    for_each = var.enable_rds_actions ? [1] : []
    content {
      sid       = "TagYumdrakeSnapshotsOfThisAccount"
      actions   = ["rds:AddTagsToResource"]
      resources = concat(local.rds_snapshot_arns, local.rds_cluster_snapshot_arns)
    }
  }

  # ecs-run-task runs a service's code once. RunTask is limited to the named
  # task-definition families and, by condition, to the named clusters; StopTask
  # (a cancel or a timeout) and TagResource (the run and leg tags RunTask puts on
  # the task) to tasks of the named clusters. Reading the task is already allowed
  # above (ecs:DescribeTasks, ecs:ListTasks).
  dynamic "statement" {
    for_each = var.enable_ecs_run_task ? [1] : []
    content {
      sid       = "RunTasksOfNamedTaskDefinitionsInNamedClusters"
      actions   = ["ecs:RunTask"]
      resources = local.task_definition
      condition {
        test     = "ArnEquals"
        variable = "ecs:cluster"
        values   = local.cluster_arns
      }
    }
  }

  dynamic "statement" {
    for_each = var.enable_ecs_run_task ? [1] : []
    content {
      sid       = "StopAndTagTasksOfNamedClusters"
      actions   = ["ecs:StopTask", "ecs:TagResource"]
      resources = local.task_arns
    }
  }

  # The last lines of a failed task's log. Only the named log groups.
  dynamic "statement" {
    for_each = var.enable_ecs_run_task && length(var.log_group_names) > 0 ? [1] : []
    content {
      sid       = "ReadNamedLogGroupsToShowAFailedTask"
      actions   = ["logs:GetLogEvents"]
      resources = local.log_group_arns
    }
  }

  # log-check watches the log of a service for a pattern. FilterLogEvents only
  # reads, and only the named log groups. Finding the groups of a service's task
  # definition needs ecs:DescribeServices and ecs:DescribeTaskDefinition, which
  # the role already has.
  dynamic "statement" {
    for_each = var.enable_log_check && length(var.log_group_names) > 0 ? [1] : []
    content {
      sid       = "FilterEventsOfNamedLogGroupsForLogCheck"
      actions   = ["logs:FilterLogEvents"]
      resources = local.log_group_arns
    }
  }

  # lambda-deploy, lambda-alias, lambda-shift, lambda-check, lambda-invoke and
  # restore-lambda. Reading a function, its versions and its aliases is separate
  # from changing or calling one, so the plan checks hold no permission to change
  # anything.
  dynamic "statement" {
    for_each = local.has_lambda_functions ? [1] : []
    content {
      sid       = "ReadNamedFunctionsVersionsAndAliases"
      actions   = ["lambda:GetFunction", "lambda:GetFunctionConfiguration", "lambda:GetAlias", "lambda:ListVersionsByFunction"]
      resources = local.lambda_function_arns
    }
  }

  dynamic "statement" {
    for_each = local.has_lambda_functions ? [1] : []
    content {
      sid       = "UpdatePublishPointAndCallNamedFunctions"
      actions   = ["lambda:UpdateFunctionCode", "lambda:PublishVersion", "lambda:UpdateAlias", "lambda:InvokeFunction"]
      resources = local.lambda_function_arns
    }
  }

  # lambda-check and lambda-shift read the AWS/Lambda metrics of the named functions
  # and the states of the alarms a check names. Both calls only read, and this statement
  # reads metrics and alarm states on "*": GetMetricData has no resource-level permissions,
  # and DescribeAlarms stays on "*" so a check can name alarms in any region without this
  # policy listing them; the plan checks the names exist.
  dynamic "statement" {
    for_each = local.has_lambda_functions ? [1] : []
    content {
      sid       = "ReadLambdaMetricsAndAlarmStatesForChecks"
      actions   = ["cloudwatch:GetMetricData", "cloudwatch:DescribeAlarms"]
      resources = ["*"]
    }
  }

  # UpdateFunctionCode reads the package with the caller's permissions: a zip in
  # a named build bucket by a version id, and the layers of an image in a named repository.
  dynamic "statement" {
    for_each = local.has_lambda_functions && local.has_build_buckets ? [1] : []
    content {
      sid       = "ReadVersionsOfFilesOfNamedBuildBuckets"
      actions   = ["s3:GetObjectVersion"]
      resources = local.build_object_arns
    }
  }

  dynamic "statement" {
    for_each = local.has_lambda_functions && length(var.ecr_repository_arns) > 0 ? [1] : []
    content {
      sid       = "ReadImageLayersOfNamedRepositories"
      actions   = ["ecr:GetDownloadUrlForLayer"]
      resources = var.ecr_repository_arns
    }
  }

  # Config buckets encrypted with SSE-KMS: S3 calls KMS as the caller, so the role
  # needs the key; ViaService limits it to requests that come through S3.
  dynamic "statement" {
    for_each = length(var.config_bucket_kms_key_arns) > 0 ? [1] : []
    content {
      sid       = "UseConfigBucketKeysThroughS3"
      actions   = ["kms:Decrypt", "kms:GenerateDataKey"]
      resources = var.config_bucket_kms_key_arns
      condition {
        test     = "StringEquals"
        variable = "kms:ViaService"
        values   = ["s3.${var.region}.amazonaws.com"]
      }
    }
  }

  # ecs-run-task with an entrypoint registers a one-off revision of the service's
  # task definition and deregisters it when the task has ended.
  dynamic "statement" {
    for_each = var.enable_ecs_run_task ? [1] : []
    content {
      sid       = "DeregisterTheOneOffRevisionsOfNamedFamilies"
      actions   = ["ecs:DeregisterTaskDefinition"]
      resources = local.task_definition
    }
  }

  # run-code with run_in: the task starts in the run location's cluster, in this
  # account. Registering and reading task definitions is already allowed above.
  dynamic "statement" {
    for_each = local.run_location_enabled ? [1] : []
    content {
      sid       = "DescribeTheRunLocationCluster"
      actions   = ["ecs:DescribeClusters"]
      resources = [local.run_location_cluster_arn]
    }
  }

  dynamic "statement" {
    for_each = local.run_location_enabled ? [1] : []
    content {
      sid       = "RunTasksOfTheRunCodeFamiliesInTheRunLocationCluster"
      actions   = ["ecs:RunTask"]
      resources = [local.run_location_family_arns]
      condition {
        test     = "ArnEquals"
        variable = "ecs:cluster"
        values   = [local.run_location_cluster_arn]
      }
    }
  }

  dynamic "statement" {
    for_each = local.run_location_enabled ? [1] : []
    content {
      sid       = "ObserveAndStopTasksOfTheRunLocationCluster"
      actions   = ["ecs:DescribeTasks", "ecs:StopTask"]
      resources = [local.run_location_task_arns]
    }
  }

  # ListTasks is not authorized against a task ARN and has no resource to name;
  # the condition keeps it to the run location's cluster. run-code calls it
  # before every start, to find a task an earlier attempt started.
  dynamic "statement" {
    for_each = local.run_location_enabled ? [1] : []
    content {
      sid       = "ListTasksOfTheRunLocationCluster"
      actions   = ["ecs:ListTasks"]
      resources = ["*"]
      condition {
        test     = "ArnEquals"
        variable = "ecs:cluster"
        values   = [local.run_location_cluster_arn]
      }
    }
  }

  dynamic "statement" {
    for_each = local.run_location_enabled ? [1] : []
    content {
      sid       = "ReadTheRunLocationLog"
      actions   = ["logs:GetLogEvents"]
      resources = [local.run_location_log_group_arn]
    }
  }

  # Read a job secret's value only to mask it in the run log (ECS reads it for
  # the task with the execution role). Add kms:Decrypt on the key if a
  # customer-managed key encrypts the secrets.
  dynamic "statement" {
    for_each = local.run_location_enabled ? [1] : []
    content {
      sid       = "ReadJobSecretsToMaskThem"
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

  dynamic "statement" {
    for_each = local.run_location_enabled ? [1] : []
    content {
      sid       = "PassOnlyTheRunLocationExecutionRoleToEcs"
      actions   = ["iam:PassRole"]
      resources = [aws_iam_role.run_location_execution[0].arn]
      condition {
        test     = "StringEquals"
        variable = "iam:PassedToService"
        values   = ["ecs-tasks.amazonaws.com"]
      }
    }
  }

  statement {
    sid       = "PassOnlyTheNamedRolesToEcs"
    actions   = ["iam:PassRole"]
    resources = var.passable_role_arns
    condition {
      test     = "StringEquals"
      variable = "iam:PassedToService"
      values   = ["ecs-tasks.amazonaws.com"]
    }
  }
}

resource "aws_iam_role_policy" "deployment" {
  name   = "deployment"
  role   = aws_iam_role.deployment.id
  policy = data.aws_iam_policy_document.deployment.json
}
