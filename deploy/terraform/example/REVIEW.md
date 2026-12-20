# Hand review of the Terraform example

Done by reading the code against the Global Constraints of plan 11, after
`make tf-check` passed. Not a substitute for your own review: the example is
never planned or applied here.

## 1. Every IAM and policy statement

`*` column: what wildcard the statement contains and why it is needed. "none" means
no action, resource or principal wildcard.

### Root example, identity policies (`iam.tf`)

| # | Role | Sid | Actions | Resources | `*` |
|---|---|---|---|---|---|
| 1 | all roles: two task roles and three execution roles, plus the assistant's task and execution roles with `assistant_enabled` | trust (`tasks_trust`) | `sts:AssumeRole` | principal `ecs-tasks.amazonaws.com`, `aws:SourceAccount` equals this account | none |
| 2 | orchestrator task | AssumeDiscoveryRolesOnly | `sts:AssumeRole` | `var.discovery_role_arns` (validated: full ARNs, no wildcard; statement absent when empty) | none |
| 3 | orchestrator task | UseOwnSecretsPurposes | `kms:Decrypt`, `kms:Encrypt` | secrets key; condition `purpose` in `aws-discovery`, `github-connection`, `slack`, `saml-sp-key`, `saml-relay-key` | none |
| 4 | orchestrator task | EncryptDeploymentSecretsNeverDecrypt | `kms:Encrypt` | secrets key; condition `purpose` = `aws-deploy` | none |
| 5 | orchestrator task | ReadAndWriteLogArchive | `s3:GetObject`, `s3:PutObject` | `<log bucket>/*` | `/*`: S3 object ARNs end in `/*`; it is every object of this one bucket |
| 6 | orchestrator task | ListLogArchive | `s3:ListBucket` | log bucket | none |
| 7 | runner task | AssumeDeploymentRolesOnly | `sts:AssumeRole` | `var.deployment_role_arns` (validated; absent when empty) | none |
| 8 | runner task | DecryptDeploymentSecretsAndGithub | `kms:Decrypt` | secrets key; condition `purpose` in `aws-deploy`, `github-connection` | none |
| 9 | runner task | UseConfigCopiesKeyThroughS3 | `kms:Decrypt`, `kms:GenerateDataKey` | config-copies key; condition `kms:ViaService` = S3 in this region | none |
| 10 | runner task | ReadAndWriteConfigCopies | `s3:GetObject`, `s3:PutObject` | `<config bucket>/*` | `/*`: as 5 |
| 11 | runner task | ListConfigCopies | `s3:ListBucket` | config bucket | none |
| 12 | each execution role: orchestrator, runner and migrate (`iam.tf`); the assistant's own in `assistant.tf`, with `assistant_enabled` | WriteOwnLogs | `logs:CreateLogStream`, `logs:PutLogEvents` | that task's own log group `:*` | `:*`: log streams of that one group; AWS has no finer ARN |
| 11a | orchestrator task | DeleteFinishedRunFilesFromWorkspace (only with `workspace_enabled`) | `s3:DeleteObject` | `<workspace bucket>/*` | `/*`: as 5 |
| 11b | orchestrator task | ListWorkspaceToFindRunFiles (only with `workspace_enabled`) | `s3:ListBucket` | workspace bucket | none |
| 11c | runner task | ReadWriteAndDeleteWorkspaceFiles (only with `workspace_enabled`) | `s3:GetObject`, `s3:PutObject`, `s3:DeleteObject`, `s3:AbortMultipartUpload` | `<workspace bucket>/*` | `/*`: as 5 |
| 11d | runner task | ListWorkspace (only with `workspace_enabled`) | `s3:ListBucket` | workspace bucket | none |
| 11e | runner task | RegisterAndReadRunCodeTaskDefinitions (only with `run_code_cluster_arn`) | `ecs:RegisterTaskDefinition`, `ecs:DescribeTaskDefinition` | `*` | ECS has no resource-level control for registering or reading a task definition; the runner registers families named `yumdrake-run-code-<hash>` only |
| 11f | runner task | RunTasksOfTheRunCodeFamiliesInTheNamedCluster (only with `run_code_cluster_arn`) | `ecs:RunTask` | `task-definition/yumdrake-run-code-*:*`; condition `ecs:cluster` equals the cluster ARN | `-*` and `:*`: the hash of the family and the revision number |
| 11g | runner task | ObserveAndStopTasksOfTheNamedCluster (only with `run_code_cluster_arn`) | `ecs:DescribeTasks`, `ecs:StopTask` | `task/<cluster>/*` | `/*`: tasks of the one named cluster |
| 11h | runner task | ListTasksOfTheNamedCluster (only with `run_code_cluster_arn`) | `ecs:ListTasks` | `*`; condition `ecs:cluster` equals the cluster ARN | `ListTasks` has no resource to name; the condition keeps it to the one cluster |
| 11i | runner task | ReadRunCodeLogs (only with `run_code_cluster_arn`) | `logs:GetLogEvents` | the run-code log group `:*` | `:*`: log streams of that one group |
| 11j | runner task | PassOnlyTheRunCodeRolesToEcs (only with `run_code_cluster_arn`) | `iam:PassRole` | the execution role and, if set, the task role; `iam:PassedToService` = `ecs-tasks.amazonaws.com` | none (variables validated: full ARNs) |
| 11k | runner task | ReadJobSecretsToMaskThem (only with `run_code_cluster_arn`) | `secretsmanager:GetSecretValue` | `secret:<job_secrets_prefix>*` in this account and region | `*`: the random suffix Secrets Manager adds to an ARN. The runner reads a value only to mask it in the run log, and to refuse an output of another action (such as a Lambda's answer) that holds it |
| 11l | run-code execution (not created here; policy in the `run_code_secrets_policy_json` output) | ReadJobSecretsForRunCodeTasks | `secretsmanager:GetSecretValue` | `secret:<job_secrets_prefix>*` in this account and region | same as 11k. ECS reads the value with it when a task starts |
| 13 | orchestrator execution | ReadOwnSecretsAndRegistryCredentials | `secretsmanager:GetSecretValue` | the orchestrator's database-password and cache-password secrets, plus the registry secret if set | none |
| 13a | runner execution | ReadOwnSecretsAndRegistryCredentials | `secretsmanager:GetSecretValue` | the runner's database-password and cache-password secrets, plus the registry secret if set | none |
| 13b | migrate execution | ReadOwnSecretsAndRegistryCredentials | `secretsmanager:GetSecretValue` | the RDS-managed master secret, the two services' database-password secrets, plus the registry secret if set | none |
| 13c | assistant execution (only with `assistant_enabled`) | ReadOwnSecretsAndRegistryCredentials | `secretsmanager:GetSecretValue` | the `assistant-database` and `assistant-shared-key` secrets, plus the registry secret if set (the image pull, as the other roles) | none |
| 13d | orchestrator execution (only with `assistant_enabled`) | ReadAssistantSharedKey | `secretsmanager:GetSecretValue` | the `assistant-shared-key` secret, which ECS injects into the orchestrator as `YUMDRAKE_ASSISTANT_SHARED_KEY` | none |
| 13e | migrate execution (only with `assistant_enabled`) | ReadAssistantDatabasePassword | `secretsmanager:GetSecretValue` | the `assistant-database` secret, which ECS injects into the migrate task as `YUMDRAKE_ASSISTANT_DATABASE_PASSWORD` | none |
| 73 | assistant task (only with `assistant_enabled`) | InvokeListedModelsOnly | `bedrock:InvokeModel`, `bedrock:InvokeModelWithResponseStream` | `arn:aws:bedrock:<region>::foundation-model/<id>` for each id in `assistant_bedrock_model_ids`; this region only | none. The ids are validated (`anthropic.` prefix, no `:` or `/`), so there is no inference-profile ARN and no wildcard |
| 74 | assistant task (only with `assistant_enabled`) | ReadOwnSecretsOnly | `secretsmanager:GetSecretValue` | `secret:<assistant_secrets_prefix>*` in this account and region | `*`: the random suffix Secrets Manager adds to an ARN, as 11k |
| 75 | assistant task (only with `assistant_enabled`) | ReadPublicPriceList | `pricing:GetProducts` | `*` | `*`: this action has no resource-level permissions. It reads the public AWS price list only, so the assistant can look up what a Bedrock model costs and the administrator never types a price |

Only the migrate execution role (13b) can read the database owner's password: the
orchestrator and runner roles (13, 13a) read their own service passwords and
nothing else. The migrate task has no task role, because it calls no AWS API.

The assistant task role holds only statements 73, 74 and 75: no `sts:AssumeRole`, no
S3, no KMS and no ECS action. Its execution role (13c) reads its own two secrets
and nothing else.

The orchestrator has no `sts:AssumeRole` on anything but discovery roles, no
`kms:Decrypt` for `aws-deploy`, and no access to the config bucket or its key.
The runner has no `sts:AssumeRole` on anything but deployment roles and no
decrypt for the discovery, Slack or SAML purposes.

### Root example, key policies (`kms.tf`) and bucket policy (`storage.tf`)

| # | Policy | Sid | Actions | Principal / resource | `*` |
|---|---|---|---|---|---|
| 14 | secrets key | EnableIamPolicies | `kms:*` | account root; resource `*` | `kms:*` and root are the statement AWS requires so IAM policies can grant access and the key cannot be orphaned. Resource `*` means this key |
| 15 | secrets key | KeyAdministrationWithoutUse | 16 named management actions, no Encrypt or Decrypt | `var.kms_key_administrator_arns`; resource `*` | resource `*` means this key only |
| 16 | secrets key | OnlyTheRunnerDecryptsDeploymentSecrets (Deny) | `kms:Decrypt`, `kms:ReEncryptFrom` where `purpose` = `aws-deploy` and `aws:PrincipalArn` is not the runner task role | principal `*`; resource `*` | principal `*`: a Deny must catch every caller; resource `*` is this key. It also binds the account root |
| 17 | config-copies key | EnableIamPolicies | `kms:*` | account root; resource `*` | as 14 |
| 18 | config-copies key | KeyAdministrationWithoutUse | same 16 actions | administrators; resource `*` | as 15 |
| 19 | config-copies key | OnlyTheRunnerUsesTheKey (Deny) | `kms:Decrypt`, `kms:ReEncryptFrom`, `kms:GenerateDataKey`, `kms:GenerateDataKeyWithoutPlaintext` unless principal is the runner task role | principal `*`; resource `*` | as 16 |
| 20 | all buckets (the workspace bucket too, when it exists) | DenyInsecureTransport (Deny) | `s3:*` when `aws:SecureTransport` is false | principal `*`; bucket and `bucket/*` | `s3:*` and principal `*`: the point is that no action on any path may use plain HTTP |

### `target-account/` (`iam.tf`)

| # | Role | Sid | Actions | Resources | `*` |
|---|---|---|---|---|---|
| 21 | discovery | trust | `sts:AssumeRole` | principal is the orchestrator task role; `sts:ExternalId` equals the discovery external id | none |
| 22 | discovery | ListClustersAndTaskDefinitions | `ecs:ListClusters`, `ecs:ListTaskDefinitions`, `ecs:DescribeTaskDefinition` | `*` | AWS has no resource-level permissions for these calls. Read-only |
| 23 | discovery | ReadNamedClusters | `ecs:DescribeClusters`, `ListServices`, `DescribeServices`, `ListTasks`, `DescribeTasks` | named clusters, their services and tasks | `/*` after the cluster name: services and tasks of a named cluster |
| 24 | discovery | ReadNamedRepositories | `ecr:DescribeRepositories`, `DescribeImages`, `ListImages` | `var.ecr_repository_arns` | none unless you pass a pattern yourself |
| 25 | deployment | trust | `sts:AssumeRole` | principal is the runner task role; `sts:ExternalId` equals the deployment external id | none |
| 26 | deployment | RegisterAndReadTaskDefinitions | `ecs:RegisterTaskDefinition`, `DescribeTaskDefinition`, `ListTaskDefinitions` | `*` | AWS has no resource-level permissions for registering or listing task definitions |
| 27 | deployment | TagRevisionsOfNamedFamilies | `ecs:TagResource`, `ecs:ListTagsForResource` | `task-definition/<family>:*` for named families | `:*` is the revision number |
| 28 | deployment | UpdateAndObserveNamedServices | `ecs:UpdateService`, `DescribeServices`, `DescribeClusters`, `ListServices`, `ListTasks`, `DescribeTasks` | named clusters, their services and tasks | `/*` as 23 |
| 29 | deployment | ReadNamedRepositories | `ecr:DescribeRepositories`, `DescribeImages`, `ListImages`, `BatchGetImage` | `var.ecr_repository_arns` | as 24 |
| 30 | deployment | ReadAndWriteConfigFiles | `s3:GetObject`, `s3:PutObject` | `<named bucket>/*` | `/*`: objects of a named bucket |
| 31 | deployment | ListConfigBuckets | `s3:ListBucket` | named buckets | none |
| 32 | deployment | PassOnlyTheNamedRolesToEcs | `iam:PassRole` | `var.passable_role_arns` (validated: full ARNs, no wildcard); `iam:PassedToService` = `ecs-tasks.amazonaws.com` | none |
| 33 | deployment | TagNamedServicesToRememberTheirTaskCount | `ecs:TagResource`, `UntagResource`, `ListTagsForResource` | services of named clusters (`service/<cluster>/*`) | `/*` after the cluster name: services of a named cluster. Used by ecs-shutdown and ecs-resume to keep the `yumdrake:resume` tag |
| 34 | deployment | ReadAndLowerAutoScalingOfServices | `application-autoscaling:DescribeScalableTargets`, `RegisterScalableTarget` | `*` | AWS has no resource-level control for these calls on an ECS service's scalable target. The runner only lowers and restores min, max and suspensions of an existing target |
| 35 | deployment | ReadLoadBalancerTargetHealth | `elasticloadbalancing:DescribeTargetHealth` | `*` | AWS has no resource-level control for reading target health. Read-only; used by the verify step |

| 36 | discovery | ListNamedBuildBuckets (only with `build_bucket_names`) | `s3:ListBucket` | named build buckets | none |
| 37 | discovery | HeadObjectsOfNamedBuildBuckets (only with `build_bucket_names`) | `s3:GetObject` | `<named bucket>/*` | `/*`: objects of a named bucket. HeadObject is authorised by `s3:GetObject`, so this also lets the role read them |
| 38 | deployment | ReadFilesOfNamedBuildBuckets (only with `build_bucket_names`) | `s3:GetObject` | `<named bucket>/*` | `/*`: as 30 |
| 39 | deployment | ListNamedBuildBuckets (only with `build_bucket_names`) | `s3:ListBucket` | named build buckets | none |
| 40 | deployment | WriteReplaceAndDeleteFilesOfNamedSiteBuckets (only with `site_bucket_names`) | `s3:GetObject`, `s3:PutObject`, `s3:DeleteObject`, `s3:AbortMultipartUpload` | `<named bucket>/*` | `/*`: as 30. This statement can delete every object of a named site bucket: name only buckets a job may change |
| 41 | deployment | ListNamedSiteBuckets (only with `site_bucket_names`) | `s3:ListBucket` | named site buckets | none |
| 42 | deployment | InvalidateNamedDistributions (only with `cloudfront_distribution_arns`) | `cloudfront:CreateInvalidation`, `cloudfront:GetInvalidation`, `cloudfront:GetDistribution` | the named distribution ARNs | none (variable validated: full ARNs) |
| 43 | deployment | ReadEc2InstancesAndTheirStatus (only with `enable_ec2_actions`) | `ec2:DescribeInstances`, `ec2:DescribeInstanceStatus` | `*` | resource `*`: the EC2 describe calls accept no resource |
| 44 | deployment | StartStopAndRebootInstancesOfThisAccount (only with `enable_ec2_actions`) | `ec2:StartInstances`, `ec2:StopInstances`, `ec2:RebootInstances` | `instance/*` of this account, any region | `*` region and instance id: targets are found by tag in the regions the service files name |
| 45 | deployment | FindWhichAutoScalingGroupAnInstanceBelongsTo (with `enable_ec2_actions` or `enable_asg_actions`) | `autoscaling:DescribeAutoScalingInstances` | `*` | resource `*`: the Describe calls accept no resource. The ec2-action plan check needs it to refuse an instance in a group |
| 46 | deployment | ReadAutoScalingGroupsAndRefreshes (only with `enable_asg_actions`) | `autoscaling:DescribeAutoScalingGroups`, `autoscaling:DescribeInstanceRefreshes` | `*` | resource `*`: as 45 |
| 47 | deployment | ResizeTagAndRefreshAutoScalingGroupsOfThisAccount (only with `enable_asg_actions`) | `autoscaling:UpdateAutoScalingGroup`, `autoscaling:CreateOrUpdateTags`, `autoscaling:DeleteTags`, `autoscaling:StartInstanceRefresh` | `autoScalingGroup:*:autoScalingGroupName/*` of this account, any region | `*` region, uuid and group name: as 44 |
| 48 | deployment | ListEventBridgeRules (only with `enable_events_rules`) | `events:ListRules` | `*` | resource `*`: the call accepts no resource |
| 49 | deployment | ReadAndSwitchOffAndOnEventBridgeRulesOfThisAccount (only with `enable_events_rules`) | `events:ListTagsForResource`, `events:DescribeRule`, `events:DisableRule`, `events:EnableRule` | `rule/*` of this account, any region and any event bus | `*` region, bus and rule name: rules are found by tag. `DisableRule` can switch off any rule of the account |
| 50 | deployment | TagAndUntagOnlyTheYumdrakeResumeRecordOfEventBridgeRulesOfThisAccount (only with `enable_events_rules`) | `events:TagResource`, `events:UntagResource` | `rule/*` of this account, any region and any event bus | `*` region, bus and rule name: as 49. Condition `ForAllValues:StringEquals` on `aws:TagKeys` = `yumdrake:resume`: only that key can be written or removed |
| 51 | deployment | ReadNamedFunctionsVersionsAndAliases (only with `enable_lambda` and `lambda_function_names`) | `lambda:GetFunction`, `lambda:GetFunctionConfiguration`, `lambda:GetAlias`, `lambda:ListVersionsByFunction` | `function:<name>` and `function:<name>:*` of this account for each named function, any region | `*` region: the service files name the region of each function. `:*` covers the alias and version forms of the named function only |
| 52 | deployment | UpdatePublishPointAndCallNamedFunctions (only with `enable_lambda` and `lambda_function_names`) | `lambda:UpdateFunctionCode`, `lambda:PublishVersion`, `lambda:UpdateAlias`, `lambda:InvokeFunction` | as 51 | `*` region: as 51. This statement can replace the code of, and call, the named functions: name only functions a job may change |
| 53 | deployment | ReadVersionsOfFilesOfNamedBuildBuckets (only with `enable_lambda`, `lambda_function_names` and `build_bucket_names`) | `s3:GetObjectVersion` | `<named bucket>/*` | `/*`: as 30. Lambda reads a zip by version id with the caller's permissions |
| 54 | deployment | ReadImageLayersOfNamedRepositories (only with `enable_lambda`, `lambda_function_names` and `ecr_repository_arns`) | `ecr:GetDownloadUrlForLayer` | the named repository ARNs | none. Lambda reads an image's layers with the caller's permissions (`ecr:BatchGetImage` is in the existing repository statement) |
| 55 | deployment | PutImagesIntoNamedRepositories (only with `enable_ecr_promote` and `ecr_promote_destination_repository_arns`) | `ecr:BatchCheckLayerAvailability`, `InitiateLayerUpload`, `UploadLayerPart`, `CompleteLayerUpload`, `PutImage`, `BatchGetImage`, `DescribeImages`, `DescribeRepositories` | the named destination repository ARNs | none (variable validated: full ARNs). This statement can add images and tags to every named repository: name only repositories an ecr-promote step may write to. No `ecr:GetAuthorizationToken`: the calls use the ECR API, not a Docker client |
| 56 | deployment | ReadImagesOfNamedSourceRepositories (only with `enable_ecr_promote` and `ecr_promote_source_repository_arns`) | `ecr:BatchGetImage`, `ecr:GetDownloadUrlForLayer`, `ecr:DescribeImages`, `ecr:BatchCheckLayerAvailability`, `ecr:DescribeImageScanFindings`, and `ecr:DescribeImageSigningStatus` only with `ecr_promote_read_signing_status` | the named source repository ARNs | none (variable validated). Read-only; the signing action is opt-in |
| 56a | deployment | ReadInspectorFindingsForEcrPromote (only with `enable_ecr_promote` and `ecr_promote_read_enhanced_findings`) | `inspector2:ListFindings`, `inspector2:ListCoverage` | `*` | `*`: neither call takes a resource ARN. Read-only; ECR needs them to return enhanced scanning findings |
| 57 | deployment | SwitchOriginsOfNamedDistributions (only with `enable_cf_origin` and `cloudfront_distribution_arns`) | `cloudfront:GetDistributionConfig`, `cloudfront:GetDistribution`, `cloudfront:UpdateDistribution` | the named distribution ARNs | none (variable validated: full ARNs). `UpdateDistribution` replaces the whole configuration, so this statement can change anything in a named distribution: name only distributions a job may switch. The step sends the configuration back as read with one origin changed, guarded by the version it read |
| 58 | deployment | FilterEventsOfNamedLogGroupsForLogCheck (only with `enable_log_check` and `log_group_names`) | `logs:FilterLogEvents` | the named log groups `:*` | `:*`: log streams of each named group; AWS has no finer ARN. The ARNs name the account's configured region only, so a log group in another region is not readable. Read-only, and only the log groups the operator names (no `*` group). The lines a step matches are shown in the run log |
| 59 | orchestrator task | ReadJobSecretsToSignWebhooks (only with `enable_webhook_secrets`; also reads the key of a `webhook` trigger) | `secretsmanager:GetSecretValue` | secrets of this account and region under `job_secrets_prefix` (with `job_secrets_tag`, only those with the tags) | `*` after the prefix: the random suffix Secrets Manager adds. With `job_secrets_prefix = "*"` it is any secret of the account: limit it with `job_secrets_tag`. It reads a secret only when a job's `notify.webhook.secret` or the `secret` of one of its `webhook` triggers names one that is defined in Admin, Secrets |
| 60 | deployment | ReadManagedInstancesAndCommandResults (only with `enable_ssm_command`) | `ssm:DescribeInstanceInformation`, `ssm:ListCommands`, `ssm:ListCommandInvocations`, `ssm:GetCommandInvocation` | `*` | resource `*`: Systems Manager accepts no resource for these reads. They show what is managed and what a command did, and change nothing |
| 61 | deployment | SendRunShellScriptDocument (only with `enable_ssm_command`) | `ssm:SendCommand` | `document/AWS-RunShellScript` in any region | `*` region: the AWS-owned document has one ARN per region. The statement sends only this document |
| 62 | deployment | SendCommandToInstancesWithTheSsmCommandTag (only with `enable_ssm_command`) | `ssm:SendCommand` | `instance/*` of this account, any region; condition `StringEquals` on `ssm:resourceTag/<key>` = the tag value | `*` region and instance id: as 44. The tag condition is what limits the instances. A command runs as root on each, so the tag goes only on instances a job may use |
| 63 | deployment | CancelSsmCommands (only with `enable_ssm_command`) | `ssm:CancelCommand` | `*` | resource `*`: cancels a command this role sent (a cancel or a timeout). Not limited further here |
| 64 | deployment | ReadRecordsOfNamedHostedZones (only with `enable_route53_record` and `route53_hosted_zone_ids`) | `route53:GetHostedZone`, `route53:ListResourceRecordSets` | the named hosted zone ARNs (`arn:aws:route53:::hostedzone/ID`) | none. Read-only: the zones' records, which the plan and the restore read. The role reads every record of a named zone, not only those in `route53_record_names` |
| 65 | deployment | ChangeRecordsOfNamedHostedZones (only with `enable_route53_record` and `route53_hosted_zone_ids`) | `route53:ChangeResourceRecordSets`, condition `ForAllValues:StringEquals` on `route53:ChangeResourceRecordSetsNormalizedRecordNames` = `route53_record_names` (only when that list is set) | the named hosted zone ARNs | none. Without `route53_record_names` the role can change every record of a named zone (any name, any type): name the records a job may change. A batch is all or nothing and each `DELETE` must match the record as read |
| 66 | deployment | WaitForRoute53Changes (only with `enable_route53_record` and `route53_hosted_zone_ids`) | `route53:GetChange` | `arn:aws:route53:::change/*` | `change/*`: Route 53 has no finer ARN for a change. It reads the status of a change the role made; it changes nothing |
| 67 | deployment | ReadRdsInstancesClustersAndSnapshots (only with `enable_rds_actions`) | `rds:DescribeDBInstances`, `DescribeDBClusters`, `DescribeDBSnapshots`, `DescribeDBClusterSnapshots` | `*` | resource `*`: the Describe calls accept no resource. Read-only |
| 68 | deployment | StartStopAndRebootDbInstancesOfThisAccount (only with `enable_rds_actions`) | `rds:StartDBInstance`, `rds:StopDBInstance`, `rds:RebootDBInstance` | `db:*` of this account, any region | `*` region and database name: targets are found by tag in the regions the service files name. Can stop or reboot any database of the account, so name only databases a job may change |
| 69 | deployment | StartAndStopDbClustersOfThisAccount (only with `enable_rds_actions`) | `rds:StartDBCluster`, `rds:StopDBCluster` | `cluster:*` of this account, any region | `*` region and cluster name: as 68 |
| 70 | deployment | CreateDbSnapshotsOfThisAccountNamedYumdrake (only with `enable_rds_actions`) | `rds:CreateDBSnapshot` | `db:*` of this account (the source) and `snapshot:yumdrake-*` of this account (the new snapshot) | `*` region, database name and the part after `yumdrake-`: the create call needs both ARNs. The snapshot name is `yumdrake-<run id>-<database>`, so a snapshot cannot take another name |
| 71 | deployment | CreateDbClusterSnapshotsOfThisAccountNamedYumdrake (only with `enable_rds_actions`) | `rds:CreateDBClusterSnapshot` | `cluster:*` of this account and `cluster-snapshot:yumdrake-*` of this account | as 70, for clusters |
| 72 | deployment | TagYumdrakeSnapshotsOfThisAccount (only with `enable_rds_actions`) | `rds:AddTagsToResource` | `snapshot:yumdrake-*` and `cluster-snapshot:yumdrake-*` of this account | `*` region and name: as 70. Needed only for the tags the create calls put on the snapshot; it does not reach any other resource |
| 75 | deployment | ListEKSAddOnVersions (only with `enable_eks_actions`) | `eks:DescribeAddonVersions` | `*` | resource `*`: the call accepts no resource. Read-only |
| 76 | deployment | ReadEKSClustersNodeGroupsAddOnsAndUpdatesOfThisAccount (only with `enable_eks_actions`) | `eks:DescribeCluster`, `eks:DescribeNodegroup`, `eks:DescribeAddon`, `eks:ListUpdates`, `eks:DescribeUpdate` | `cluster/*`, `nodegroup/*/*/*` and `addon/*/*/*` of this account | `*` region and the cluster, node group and add-on names: as 68. Read-only |
| 77 | deployment | UpdateEKSNodeGroupsAndAddOnsOfThisAccount (only with `enable_eks_actions`) | `eks:UpdateNodegroupVersion`, `eks:UpdateNodegroupConfig`, `eks:UpdateAddon` | `nodegroup/*/*/*` and `addon/*/*/*` of this account | `*` region and names: as 68. Can change the version and size of any node group, and the version of any add-on, of this account; the ARNs cannot narrow a change to one cluster beyond what the names give, so name only the clusters a job may change |
| 78 | deployment | ReadLambdaMetricsAndAlarmStatesForChecks (only with `enable_lambda` and `lambda_function_names`) | `cloudwatch:GetMetricData`, `cloudwatch:DescribeAlarms` | `*` | resource `*`: GetMetricData takes no resource ARN, and DescribeAlarms is kept open so a check can name alarms in any region. Read-only: metrics and alarm states, nothing is changed |

**Totals.** 95 statements (78 numbered, plus 13a to 13e and 11a to 11l). Statements 11a to 11l, 13c to 13e, 36 to 78 and the workspace bucket policy (20, repeated for the third bucket) exist only when the variable that
enables them is set. No statement has a `*` action except 14, 17 (the AWS
default key statement) and 20 (a Deny). Resource `*` appears in 11e, 11h, 22, 26, 34, 35, 43, 45, 46, 48, 60, 63, 67, 75 and 78 (AWS
offers no resource-level control) and in the six key-policy statements, where it
means "this key". Principal `*` appears only in three Deny statements (16, 19,
20). The rest use named ARNs, or `/*`, `:*` suffixes inside a named parent.

**Open points to confirm against the code you run.** (a) The ECS, ECR and S3 actions
in the target account are derived from plan 6; compare with what the runner and
the orchestrator actually call and add or remove accordingly. (b) `ecr:DescribeRepositories`
without a name filter lists everything and fails with a resource-scoped policy;
if the application lists all repositories, pass a repository pattern. (c) The
secrets key serves both services under one key id, because the application reads
a single `YUMDRAKE_KMS_KEY_ID`; separation is therefore by `purpose`, written in
both the roles and the key policy.

## 2. Checklist of the rules

| Rule | Where it is satisfied |
|---|---|
| No account id, region, hostname, certificate, VPC id or identity provider in any file | All come from variables (`variables.tf`, `target-account/variables.tf`). `terraform.tfvars.example` holds `REPLACE-ME` placeholders only. The account id comes from `aws_caller_identity` |
| Each site-specific variable has a description and type; required ones have no default | `variables.tf`. Only sizing, retention and naming variables have defaults |
| `plan` and `apply` never run | `make tf-check` runs `fmt -check` and `init -backend=false` + `validate` only; CI the same, with no credentials |
| Terraform 1.17.2 accepted; provider pinned to a verified range | `versions.tf`: `>= 1.17.2, < 2.0.0`; AWS `~> 6.74.0` (6.74.0 installed by `init`); lock files carry hashes for linux and macOS, amd64 and arm64 |
| Names lowercase with hyphens, consistent | `local.name` (`<prefix>-<environment>`) used by every resource; `name_prefix` and `environment` validated against `^[a-z][a-z0-9-]*$`; bucket names derived from it |
| No secret in any `.tf` or example file | Owner password generated and kept by RDS (`manage_master_user_password`), read by the migrate task alone (`PGPASSWORD`). The four service passwords (two database roles, two cache users) are generated as ephemeral values in `secrets.tf` and passed only to write-only arguments (`secret_string_wo`, `passwords_wo`), so they are in Secrets Manager and ElastiCache but not in any file, the plan or the Terraform state. The external ids are `sensitive` variables, passed through `TF_VAR_*`, not in the example file. No key, token or password anywhere |
| Orchestrator can assume only discovery roles; cannot decrypt deployment secrets | Statements 2, 3, 4 and Deny 16 |
| Runner can assume only deployment roles | Statement 7 |
| The assistant is off unless `assistant_enabled` is true | `variables.tf` default `false`; every resource in `assistant.tf` and every assistant rule in `network.tf` is gated on it; the orchestrator's Service Connect block is absent when it is false |
| The assistant has no load balancer and no public address | `assistant.tf`: no `load_balancer` block and no target group; reached only through Service Connect |
| The assistant accepts connections from the orchestrator only | `assistant.tf`: ingress 8090 from the orchestrator's group only; egress 443, 5432 and 8080 only. `network.tf` holds the orchestrator's side (egress 8090, ingress 8080) and the database's ingress 5432 from the assistant |
| Bedrock access is limited to listed Anthropic models in this region | `variables.tf` validation of `assistant_bedrock_model_ids`; statement 73 builds the ARNs from `::foundation-model/` and the deployment's region |
| The assistant's roles read only its own secrets | Statements 13c and 74; the migrate role also reads `assistant-database` (13e), and the orchestrator reads `assistant-shared-key` (13d) |
| `iam:PassRole` limited to named task and execution roles | Statement 32, with an ARN validation that refuses wildcards |
| No `*` action or resource except where AWS requires it, each commented | Section 1 above, and a comment next to each in the code |
| KMS separation by encryption-context `purpose` | `locals.tf` lists, statements 3, 4, 8, and Deny 16; the config-copies key is runner-only (Deny 19, statement 9) |
| Orchestrator behind an internal HTTPS load balancer | `load-balancer.tf`: `internal = true`, HTTPS listener on 443 with `certificate_arn`, TLS 1.3 policy, no port 80; the security group admits only `client_cidr_blocks` (never `0.0.0.0/0`, validated) |
| Runner has no inbound rule | `aws_security_group.runner` has no ingress rule and no port mapping in its task definition |
| PostgreSQL and cache not publicly reachable | Private subnets, `publicly_accessible = false`, no public address; ingress only from the two service security groups (`network.tf`) |
| Storage encrypted | RDS `storage_encrypted`; ElastiCache at rest and in transit; S3 SSE-KMS (config copies) and SSE-S3 (logs), both with a TLS-only Deny |
| Config-copies bucket expires objects after 30 days | `storage.tf` lifecycle rule `expire-after-30-days` (and non-current versions after 1 day) |
| RDS backups, point-in-time recovery, deletion protection | `database.tf`: `backup_retention_period >= 1` (validated 1 to 35), `deletion_protection = true`, final snapshot kept |
| Load balancer does not time out the event stream early | `load-balancer.tf`: `idle_timeout = var.load_balancer_idle_timeout_seconds`, default 300, with a comment saying why |
| Secrets never plain values in task definitions | Only `PGPASSWORD`, `YUMDRAKE_VALKEY_PASSWORD` and the migrate task's two service-password variables are secrets, via `secrets`/`valueFrom`; every `environment` entry is non-secret (URLs, ARNs, names, switches, CIDRs) |
| Each service holds only its own credentials | `ecs.tf`: `orchestrator_secrets`, `runner_secrets` and `migrate_secrets` are separate lists; the master secret appears once, in `migrate_secrets`; one execution role per task (`iam.tf`); checked by `deploy/deploy_files_test.go` |
| Cache access limited per service, default user off | `cache.tf`: users `orchestrator` and `runner` with the access strings of `internal/cache/acl.go` (kept equal by `deploy/deploy_files_test.go`), the default user `off` with no commands, one user group on the replication group |
| `X-Forwarded-For` believed only from the load balancer | `ecs.tf`: `YUMDRAKE_TRUSTED_PROXIES` from `var.load_balancer_subnet_cidrs` (validated CIDRs, not `0.0.0.0/0`) |
| The runner can publish with a read-only root file system | `ecs.tf`: `readonlyRootFilesystem = true` stays; `/tmp` is a task volume (`volume "tmp"`, `mountPoints`) on `ephemeral_storage` sized by `var.runner_ephemeral_storage_gib` (validated 21 to 200; default `runner_concurrency` x 6 GiB + 1: unpack limit 2 GiB + archive cap 4 GiB per publish at once), and `YUMDRAKE_TEMP_DIR=/tmp` points `s3-publish` at it |
| Variables from later plans documented | `ecs.tf` comments "read from plan N onward"; listed in the README |
| Shell snippets fail on error | `make tf-check` and the workflow steps start with `set -euo pipefail` (or are single commands run by the shell with `-e` semantics from `||`/`exit 1`) |
