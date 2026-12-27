import type { ApiError } from "./error";

// Request and response shapes for every route of the API contract.
// Field names follow the Go structs in internal/api and internal/spec (they win over plan text);
// where the plans give none (access administration, tokens, CLI sign-in, SSO, AWS accounts)
// the names are snake_case in the same style. Timestamps are ISO 8601 strings.

// ---- Access ---------------------------------------------------------------

export type Action =
  | "view"
  | "view_logs"
  | "run"
  | "cancel"
  | "approve"
  | "restore"
  | "manage_jobs"
  | "manage_connections"
  | "manage_access"
  | "manage_secrets"
  | "view_inventory"
  | "manage_inventory"
  | "view_secrets"
  | "manage_schedules"
  | "view_audit"
  | "freeze"
  | "lift_freeze"
  | "use_assistant";

export const ALL_ACTIONS: readonly Action[] = [
  "view",
  "view_logs",
  "run",
  "cancel",
  "approve",
  "restore",
  "manage_jobs",
  "manage_connections",
  "manage_access",
  "manage_secrets",
  "view_inventory",
  "manage_inventory",
  "view_secrets",
  "manage_schedules",
  "view_audit",
  "freeze",
  "lift_freeze",
  "use_assistant",
];

/** A grant as the server sends it: an empty label or environment, or folder_id 0, means "any". */
export interface Grant {
  action: Action;
  label: string;
  environment: string;
  folder_id: number;
}

/** GET /api/v1/me and the body of a successful POST /api/v1/auth/login. */
export interface Me {
  id: number;
  email: string;
  name: string;
  admin: boolean;
  grants: Grant[];
  /** How this person signs in: only a local person can change or be given a password. */
  source: UserSource;
}

/** POST /api/v1/me/password: 204. A wrong current password answers 400. */
export interface ChangePasswordRequest {
  current_password: string;
  new_password: string;
}

/** POST /api/v1/admin/users/{id}/password-reset (no body): 201. The link is shown once and never stored. */
export interface PasswordResetLink {
  link: string;
  expires_at: string;
}

/** POST /api/v1/auth/password-reset: 204. The token is the part of the link after the "#". */
export interface RedeemPasswordResetRequest {
  token: string;
  new_password: string;
}

/** GET /api/v1/auth/methods */
export interface AuthMethods {
  password: boolean;
  saml: boolean;
}

/** POST /api/v1/auth/login */
export interface LoginRequest {
  email: string;
  password: string;
}

// ---- Problems and definitions (internal/spec) -------------------------------
// Every list the server sends is [], never null: the parsed definitions and services are passed through
// withEmptyLists in internal/api, and the API's own response structs build their lists non-nil
// (TestNoRouteReturnsNullForAList guards this). The client's null normaliser stays as a safety net.

export interface Problem {
  file: string;
  /** 0 when the problem is about the whole file. */
  line: number;
  message: string;
  /** A note that stops nothing: a job with only warnings is as runnable as one without. */
  warning?: boolean;
}

export interface EnvironmentSummary {
  name: string;
  label: string;
  aws_account: string;
  /** Whether a missing version branch falls back to the dev config branch. */
  config_fallback: boolean;
}

export interface ServiceSummary {
  name: string;
  /** Names of the environments that have a block for this service. */
  environments: string[];
  /** Path of the service file in the inventory repository. */
  file: string;
  /** The block of each environment in `environments`. */
  blocks: Record<string, ServiceEnvironment>;
  /** Text of the service file at the active commit; empty when the snapshot has none. */
  source: string;
}

/** The rejected newer commit of the inventory repository; the active commit stays in use. */
export interface RejectedInventory {
  commit: string;
  problems: Problem[];
}

/** An AWS account and the environments it owns; name is null when it is not connected under Admin, AWS accounts. */
export interface AccountSummary {
  aws_account: string;
  name: string | null;
  environments: string[];
}

/**
 * GET /api/v1/inventory, POST /api/v1/inventory/sync and PUT /api/v1/admin/inventory-source. Without view_inventory
 * the server sends only commit, environments and accounts; the other fields are empty (services is []).
 */
export interface Inventory {
  /** Empty before the first activation. */
  commit: string;
  activated_at: string | null;
  checked_at: string | null;
  sync_error: string;
  sync_error_at: string | null;
  rejected: RejectedInventory | null;
  accounts: AccountSummary[];
  /** Text of accounts.yaml at the active commit; empty when there is none. */
  source: string;
  environments: EnvironmentSummary[];
  services: ServiceSummary[];
}

export interface EnvFile {
  name: string;
  source: string;
  destination: string;
  line: number;
}

export interface Toml {
  name: string;
  source: string;
  destination: string;
  line: number;
  /** The AWS account the file is read with, when it is not the environment's own. */
  source_account?: string;
}

/** EC2 instances, Auto Scaling groups or EventBridge rules an environment selects by tags. */
export interface TagSelector {
  region: string;
  tags: Record<string, string>;
  /** events block only: the event bus; absent means the default bus. */
  bus?: string;
  line?: number;
}

export interface ServiceEnvironment {
  /** "" for a service without ECS fields; ecr_repository is then "" too. */
  ecs_service: string;
  ecr_repository: string;
  /** Names and values a step or a file may use as placeholders. */
  vars?: Record<string, string>;
  /** The EC2 instances and Auto Scaling groups the environment selects, for ec2-action and asg-action. */
  ec2?: TagSelector;
  asg?: TagSelector;
  /** The RDS databases (instances and clusters) the environment selects, for rds-action. */
  rds?: TagSelector;
  /** The EventBridge rules the environment selects, for events-rule. */
  events?: TagSelector;
  /** The Lambda functions, for the lambda steps: function (one name) or functions (several, in order); region is shared. */
  lambda?: { function?: string; functions?: string[]; region: string; line?: number };
  /** The address a verify step with health: true asks. */
  health?: { url: string; expect_status?: number; expect_text?: string; line?: number };
  env_files: EnvFile[];
  tomls: Toml[];
  line: number;
}

export interface VersionRule {
  pattern: string;
  sort: string;
  limit: number;
  /** An s3://bucket/{version}/{service}.zip template the versions are listed from instead of ECR. */
  from?: string;
  /** The account that template is read with. */
  account?: string;
}

/** GET /api/v1/inventory/services/{name} */
export interface Service {
  file: string;
  name: string;
  versions: VersionRule;
  environments: Record<string, ServiceEnvironment>;
  line: number;
  /** The text of the service's file at the active commit; "" when none is stored. */
  source: string;
}

export interface JobNeed {
  step: string;
  scope: string;
  line: number;
}

export type JobStepUse =
  | "s3-action"
  | "ecr-promote"
  | "snyk-check"
  | "git-checkout"
  | "run-code"
  | "s3-publish"
  | "cf-invalidation"
  | "cf-origin"
  | "route53-record"
  | "restore-route53-record"
  | "slack-message";

/** A step's batch rule: services in fixed waves of size, waiting after each wave that succeeded. */
export interface JobBatch {
  size: number;
  /** Nanoseconds (Go time.Duration); 0 means no wait. */
  wait: number;
}

/** A step's retry rule: the total number of tries and the pause before each new one. */
export interface JobRetry {
  attempts: number;
  /** Nanoseconds (Go time.Duration). */
  wait: number;
}

export interface CacheControlRule {
  match: string;
  value: string;
}

/** A lambda-alias's target, or a lambda-shift's: exactly one of the three is set (spec.LambdaTarget). */
export interface JobLambdaTarget {
  /** A published version number, as text. */
  version?: string;
  /** Another alias of the same function; the version it points at when the plan is made is used. */
  alias?: string;
  /** A lambda-deploy step of the same job (lambda-shift only) whose published version is used. */
  step?: string;
}

/** lambda-check's conditions, or a lambda-shift's check on each interval (spec.LambdaCheck). Nanoseconds for window. */
export interface JobLambdaCheck {
  window?: number;
  max_error_rate?: number;
  max_throttles?: number;
  max_p99_ms?: number;
  max_iterator_age_ms?: number;
  alarms?: string[];
  allow_insufficient_data?: boolean;
  min_invocations?: number;
  /** lambda-check only: evaluate every minute until the check passes or the timeout ends. */
  wait?: boolean;
}

/** The fields of lambda-alias, lambda-shift and lambda-check, and the function selector of a lambda step (spec.LambdaStep). */
export interface JobLambdaStep {
  /** The functions the step acts on, when it names a subset of the service's lambda block. */
  functions?: string[];
  /** lambda-alias: where the alias points. lambda-shift: what its traffic shifts to. */
  to?: JobLambdaTarget;
  /** lambda-shift: the percentages of traffic on the new version, ascending, ending at 100. */
  steps?: number[];
  /** lambda-shift: nanoseconds waited at each percentage before the next. 0 or absent means the default. */
  interval?: number;
  /** lambda-check: what is measured; lambda-shift: what is checked on each interval. */
  check?: JobLambdaCheck;
}

export interface JobStep {
  name: string;
  /** One of the actions the server knows; JobStepUse lists the generic ones. */
  use: string;
  group: string;
  /** 0 means not set. */
  max_parallel: number;
  /** Nanoseconds (Go time.Duration); 0 means not set. */
  timeout: number;
  /** Nanoseconds; how long a verify step needs the service healthy. Absent when not set. */
  stable_for?: number;
  /** ecs-resume: the task count to fall back on; asg-action start: the instances for an empty group with nothing recorded. Absent when not set. */
  count?: number;
  /** ecs-run-task: the command, one item per argument (placeholders allowed), and the container to run it in. */
  command?: string[];
  container?: string;
  /** log-check: a CloudWatch Logs filter pattern (placeholders allowed) and how long the log is watched (nanoseconds). max (below) is how many matching lines are allowed. */
  pattern?: string;
  watch?: number;
  /** s3-action. eks-nodegroup: update-version or scale. */
  do?: "get" | "put" | "delete" | "start" | "stop" | "reboot" | "snapshot" | "refresh" | "set" | "disable" | "enable" | "update-version" | "scale";
  /** asg-action set and eks-nodegroup scale: whole numbers written out, or text with placeholders. */
  min?: string;
  max?: string;
  desired?: string;
  from?: string;
  from_account?: string;
  /** ecr-promote: the source region and an extra tag to put on the image. */
  from_region?: string;
  tag?: string;
  /** The workspace path a get puts its files in, the destination of a put. */
  to?: string;
  to_account?: string;
  /** What a delete removes. */
  target?: string;
  account?: string;
  max_objects?: number;
  /** git-checkout: owner/name, the branch or tag (placeholders allowed) and, in `to`, the workspace folder. github-workflow: owner/name, the optional ref, the workflow file name and its inputs (placeholders allowed). */
  repo?: string;
  ref?: string;
  /** git-checkout: the branch or tag used when the repository has no `ref`. */
  fallback_ref?: string;
  workflow?: string;
  inputs?: Record<string, string>;
  /** run-code. */
  image?: string;
  code?: string;
  path?: string;
  keep?: string[];
  env?: Record<string, string>;
  /** run-code: environment variable name to secret name (Admin, Secrets). */
  secrets?: Record<string, string>;
  cpu?: number;
  memory?: number;
  retries_on_interruption?: number;
  cache?: string;
  /** run-code: the names of the values the code writes to $YUMDRAKE_OUTPUTS for later steps. */
  outputs?: string[];
  /** helm-* steps: the fields of the step (cluster, namespace, release, chart, repo, version, values, set, revision). */
  helm?: JobHelmStep;
  /** k8s-* steps: the fields of the step (cluster, namespace and what the use works on). */
  k8s?: JobK8sStep;
  /** eks-nodegroup and eks-addon steps: the fields of the step (spec.EKSStep). Placeholders are not filled in here. */
  eks?: JobEKSStep;
  /** terragrunt-plan and terragrunt-apply (path, from, image, cpu, memory and outputs are shared with run-code). */
  run_in?: string;
  all?: boolean;
  allow_destroy?: boolean;
  expect?: string;
  /** s3-publish (from, to and to_account are shared with s3-action). */
  delete?: boolean;
  last?: string[];
  cache_control?: CacheControlRule[];
  allow_shrink?: boolean;
  replace_all?: boolean;
  /** cf-invalidation and cf-origin (the distribution). */
  distribution?: string;
  /** cf-invalidation: several distributions instead of `distribution`. */
  distributions?: string[];
  paths?: string[];
  /** verify: true checks the service's health block instead of the ECS service. */
  health?: boolean;
  /** cf-origin: the behaviour ("default" or a path pattern) and the origin id it is switched to. */
  behaviour?: string;
  origin?: string;
  /** route53-record: the hosted zone (id), the account it is in ("" is the environment's), the record's name and type. */
  zone?: string;
  zone_account?: string;
  record?: string;
  type?: string;
  /** route53-record weights mode: set identifier to its weight (an integer or a placeholder). */
  weights?: Record<string, string | number>;
  /** route53-record alias mode: the target the simple alias record points at. */
  alias_target?: JobAliasTarget;
  /** verify. */
  url?: string;
  expect_status?: number;
  expect_text?: string;
  /** lambda-deploy: the alias to point at the new version (from is the s3:// object or workspace path). */
  alias?: string;
  /** lambda-invoke: the JSON sent and the alias or version called. */
  payload?: string;
  qualifier?: string;
  /** lambda-alias, lambda-shift and lambda-check fields, and the function selector of lambda-invoke (spec.LambdaStep). */
  lambda?: JobLambdaStep;
  /** http-request: the verb, the plain headers and the JSON body, placeholders not filled in (secrets above maps header name to secret name). */
  method?: string;
  headers?: Record<string, string>;
  body?: string;
  /** slack-message: the channel (starting with #) and the message, placeholders not filled in. */
  channel?: string;
  text?: string;
  /** Present when the step is tried again after a failed leg. */
  retry?: JobRetry;
  /** Present when the step rolls out in batches. */
  batch?: JobBatch;
  /** True when a leg of the step that fails does not fail the run. Absent when not set. */
  allow_failure?: boolean;
  /** The step runs for a service only when this condition holds. Absent when not set. */
  when?: string;
  /** [] when the step needs nothing. */
  needs: JobNeed[];
  line: number;
  /** Set on a step that came from an include: the steps file as the job wrote it, the include's `as` and the step's name in that file. */
  include?: JobStepInclude;
}

export interface JobStepInclude {
  file: string;
  as: string;
  step: string;
}

export interface JobGroup {
  id: string;
  label: string;
  services: string[];
  /** False for a group whose steps deploy no version (restart, verify, shutdown, resume): a run names none for it. */
  needs_version: boolean;
  line: number;
}

export interface JobWebhook {
  url: string;
  /** The name of the stored secret that signs the calls; "" when unsigned. */
  secret?: string;
  line: number;
}

export interface JobApproval {
  labels: string[];
  /** Nanoseconds (Go time.Duration). */
  expires: number;
  /** Where approval messages go: "" (follow notify), "none" or "#channel". */
  slack: string;
  line: number;
}

/** One question a job asks of the person starting a run. The answers fill {input.<name>} and are not secret. */
export interface JobInput {
  name: string;
  type: "text" | "integer" | "boolean" | "choice";
  /** The label of the question; the name when the file gives none. */
  title: string;
  help?: string;
  /** The answer used when none is given, as text. */
  default?: string;
  required?: boolean;
  min?: number;
  max?: number;
  max_length?: number;
  pattern?: string;
  options?: string[];
  line?: number;
}

/** The parsed job definition (last good version). */
/** A trigger as the job's file declares it. */
export interface JobTriggerDeclaration {
  name: string;
  on: "new-version" | "webhook";
  group?: string;
  match?: string;
  environment: string;
  secret?: string;
  allow_approval?: boolean;
  inputs?: Record<string, string>;
}

export interface JobDefinition {
  file: string;
  id: string;
  title: string;
  labels: string[];
  labels_line: number;
  groups: JobGroup[];
  /** The job's questions in file order; always sent, optional for older fixtures. */
  inputs?: JobInput[];
  /** The job's own heading for its questions on the Run form; absent for the form's heading, "Inputs". */
  inputs_title?: string;
  /** The triggers the file declares, as written; always sent, optional for older fixtures. */
  triggers?: JobTriggerDeclaration[];
  approval: JobApproval | null;
  slack_channel: string;
  /** notify.on: the events the job sends. Absent when every event is sent. */
  notify_on?: string[];
  /** notify.webhook: where run events are posted. Absent when the job has none. */
  webhook?: JobWebhook;
  steps: JobStep[];
  /** What happens after a run of the job fails; absent for a job without an on_failure block. */
  on_failure?: { steps: JobStep[]; restore: boolean } | null;
  /** Steps that run only after a run whose steps all succeeded; absent for a job without the block. */
  on_success?: { steps: JobStep[] } | null;
  /** Steps that run after every run that was not cancelled, once the others have finished; absent for a job without the block. */
  always?: { steps: JobStep[] } | null;
  /** The steps files the job included, as paths in the repository. Absent when none. */
  includes?: string[];
  /** requires: earlier runs that must have succeeded first. Absent when the job has none. */
  requires?: JobRequirement[];
}

/** One requires entry as the job file declares it; exactly one of label and environment is set. */
export interface JobRequirement {
  job: string;
  label?: string;
  environment?: string;
  /** when.labels: the labels of the runs of this job the entry applies to. */
  when_labels: string[];
  same_version: boolean;
  /** Nanoseconds (Go time.Duration); absent for no limit. */
  within?: number;
  /** within as written, e.g. "7d"; absent for no limit. */
  within_text?: string;
}

/** A run that satisfied a requires entry, pinned on the run. service and version are absent for same_version: false. */
export interface RequiresMet {
  entry: number;
  job: string;
  service?: string;
  version?: string;
  run_id: number;
  environment: string;
  finished_at: string;
}

// ---- Folders and jobs -------------------------------------------------------

/** A folder level. Folders come from the `folder:` line of job YAML; nothing creates or moves them in the API. */
export interface Folder {
  id: number;
  name: string;
  /** null at the top level. */
  parent_id: number | null;
  /** The names from the top down, ending with this folder's own: ["Backend", "Payments"]. */
  path: string[];
  /** Jobs in this folder and in every folder below it. */
  job_count_total: number;
}

export interface FoldersResponse {
  folders: Folder[];
}

export interface JobSummary {
  id: number;
  job_id: string;
  title: string;
  folder_id: number;
  folder: string;
  repo: string;
  branch: string;
  path: string;
  /** False until a good definition has been read; the job cannot be started then. */
  runnable: boolean;
  /** The last good commit (empty when there is none). */
  commit: string;
  synced_at: string | null;
  checked_at: string | null;
  problem_count: number;
  /** The folder the job file names when it differs from the folder the job is pinned in (empty when nothing is pending). */
  pending_folder: string;
  sync_error: string;
  sync_error_at: string | null;
  /** How many distinct services the last good definition deploys across its groups; 0 when it was never good. */
  services: number;
  /** Environment labels whose runs need approval (empty when none do or the job was never good). */
  approval_labels: string[];
  /** Environment labels the last good definition may run in (empty when the job was never good). */
  labels: string[];
}

export interface JobsResponse {
  jobs: JobSummary[];
}

/** GET /api/v1/jobs/{id}, and the answer of POST /jobs, PATCH /jobs/{id} and POST /jobs/{id}/sync. */
export interface JobDetail extends JobSummary {
  /** The last good definition; null until the first good read. */
  definition: JobDefinition | null;
  /** The YAML text of the last good commit; "" when none is stored. */
  source: string;
  problems: Problem[];
  /** The commit the problems were found in. */
  problems_commit: string;
  /** Only in the answer of POST /jobs/{id}/sync, when the file names another folder than the one the job is in. */
  folder_move?: { status: 'moved' | 'pending'; folder: string; reason?: string };
}

export interface RegisterJobRequest {
  repo: string;
  branch: string;
  path: string;
}

/** GET /api/v1/admin/inventory-source: empty strings when none is stored. PUT takes the same fields. */
export interface InventorySource {
  repo: string;
  branch: string;
  path: string;
}

export type InventorySourceRequest = InventorySource;

// ---- GitHub connections -----------------------------------------------------

export type GithubMethod = "token" | "app";

export interface GithubConnection {
  id: number;
  owner: string;
  method: GithubMethod;
  app_id: number;
  installation_id: number;
  created_at: string;
  version: number;
}

export interface GithubConnectionsResponse {
  connections: GithubConnection[];
}

/** Method "token" takes only token; method "app" takes app_id, installation_id and private_key. */
export interface CreateGithubConnectionRequest {
  owner: string;
  method: GithubMethod;
  token?: string;
  app_id?: number;
  installation_id?: number;
  private_key?: string;
}

/** PUT /api/v1/admin/github-connections/{id}. An empty token or private_key keeps the stored one. */
export interface UpdateGithubConnectionRequest {
  version: number;
  method: GithubMethod;
  token?: string;
  app_id?: number;
  installation_id?: number;
  private_key?: string;
}

// ---- AWS accounts (Plan 5, Task 2) -----------------------------------------------

export type AwsMethod = "role" | "key";

/** What the server shows of a credential: never a secret; keys only by their last 4 characters. */
export interface AwsCredentialView {
  method: AwsMethod;
  role_arn: string;
  external_id: string;
  access_key_id_last4: string;
}

export interface AwsAccount {
  id: number;
  name: string;
  account_id: string;
  discovery: AwsCredentialView;
  deploy: AwsCredentialView;
  /** Names of the environments that use this account. */
  environments: string[];
  created_at: string;
  version: number;
}

export interface AwsAccountsResponse {
  accounts: AwsAccount[];
}

/** Method "role" takes role_arn and optional external_id; method "key" takes access_key_id and secret_access_key. */
export interface AwsCredentialInput {
  method: AwsMethod;
  role_arn?: string;
  external_id?: string;
  access_key_id?: string;
  secret_access_key?: string;
}

export interface CreateAwsAccountRequest {
  name: string;
  account_id: string;
  discovery: AwsCredentialInput;
  deploy: AwsCredentialInput;
}

/** PUT /api/v1/admin/aws-accounts/{id}. The account id cannot change; an omitted secret keeps the stored one. */
export interface UpdateAwsAccountRequest {
  version: number;
  name: string;
  discovery: AwsCredentialInput;
  deploy: AwsCredentialInput;
}

/** POST /api/v1/admin/aws-accounts/{id}/test */
export interface AwsCredentialCheck {
  ok: boolean;
  error_code: string;
  message: string;
}

export interface AwsAccountTestResult {
  ok: boolean;
  /** The AWS error code when ok is false (for example "AccessDenied"). */
  error_code: string;
  message: string;
  /** The check of each credential; absent when the test stopped before it. */
  discovery?: AwsCredentialCheck;
  deploy?: AwsCredentialCheck;
}

// ---- Access administration (Plan 3, Task 6) ---------------------------------

export type UserSource = "local" | "saml" | "service";

export interface GroupRef {
  id: number;
  name: string;
  /** "manual" when an administrator put the user in the group (also when both ways); "idp" when only single sign-on did. */
  source: "manual" | "idp";
}

export interface AdminUser {
  id: number;
  email: string;
  name: string;
  source: UserSource;
  disabled: boolean;
  groups: GroupRef[];
  last_sign_in_at: string | null;
  created_at: string;
  /** Only in the answer to a disable: false means the open sessions could not be ended (the user is refused anyway). */
  sessions_revoked?: boolean;
}

export interface UsersResponse {
  users: AdminUser[];
}

export interface CreateUserRequest {
  email: string;
  name: string;
  source: "local" | "service";
  /** At least 12 characters. */
  password: string;
}

/** Disable or enable, and/or replace the manual group memberships. */
export interface UpdateUserRequest {
  disabled?: boolean;
  group_ids?: number[];
}

export interface AdminGroup {
  id: number;
  name: string;
  admin: boolean;
  member_count: number;
}

export interface GroupsResponse {
  groups: AdminGroup[];
}

export interface CreateGroupRequest {
  name: string;
  admin?: boolean;
}

export interface UpdateGroupRequest {
  admin: boolean;
}

export interface IdpMapping {
  idp_group: string;
  group_id: number;
}

export interface IdpMappingsResponse {
  mappings: IdpMapping[];
}

export interface PutIdpMappingRequest {
  group_id: number;
}

export interface AdminGrant extends Grant {
  id: number;
  group_id: number;
}

export interface GrantsResponse {
  grants: AdminGrant[];
}

/** Scopes left out or empty (label "", environment "", folder_id 0) match anything. */
export interface CreateGrantRequest {
  group_id: number;
  action: Action;
  label?: string;
  environment?: string;
  folder_id?: number;
}

export interface AuditEntry {
  id: number;
  at: string;
  /** The actor's email, or "system". */
  actor: string;
  /** Null for the system or when the user was deleted. */
  actor_id: number | null;
  /** For example "grant.create" or "auth.login". */
  action: string;
  target_type: string;
  target_id: string;
  /** Safe values only; secrets are never recorded. Absent when the entry has none. */
  detail?: Record<string, unknown>;
}

/** GET /api/v1/admin/audit?before=&limit= (newest first, limit at most 200). */
export interface AuditResponse {
  entries: AuditEntry[];
  /** Pass as `before` for the next page (newest first); null on the last page. */
  next_before: number | null;
  /** Pass as `after` for the next page (oldest first); null on the last page. */
  next_after?: number | null;
  /** How many entries match the filters, whatever the page. */
  total?: number;
}

// ---- Single sign-on ---------------------------------------------------------

export interface SsoSettings {
  enabled: boolean;
  idp_metadata_xml: string;
  entity_id: string;
  groups_attribute: string;
  email_attribute: string;
  name_attribute: string;
  /** Read-only: the addresses to give the identity provider. */
  acs_url: string;
  metadata_url: string;
  /** Read-only: the entity ID in use while `entity_id` is saved empty; it follows the public URL. */
  entity_id_default: string;
}

/** An empty `entity_id` means "use the default". */
export type UpdateSsoRequest = Omit<
  SsoSettings,
  "acs_url" | "metadata_url" | "entity_id_default"
>;

export interface SsoTestResult {
  ok: boolean;
  message: string;
}

// ---- Tokens and CLI sign-in --------------------------------------------------

export type TokenAccess = "full" | "limited";

/** What a token may do: sent whole when a token is created, confirmed or edited. */
export interface TokenPermissions {
  access: TokenAccess;
  read_only: boolean;
  /** Must be empty when access is `full`. */
  grants: Grant[];
}

export interface ApiToken {
  id: number;
  name: string;
  created_at: string;
  /** Null for a token that does not expire. */
  expires_at: string | null;
  last_used_at: string | null;
  /** `full` acts as its owner; `limited` only through its grants (none: the basic lists everyone sees). */
  access: TokenAccess;
  /** The server refuses every change made with the token, whatever its grants. */
  read_only: boolean;
  /** Always an array; empty for a full token. */
  grants: Grant[];
}

export interface TokensResponse {
  tokens: ApiToken[];
}

/** One row of the administrators' list of every user's active tokens. */
export interface AdminToken extends ApiToken {
  /** True for a token past its expiry that nobody has revoked. */
  expired: boolean;
  /** `admin`: the owner is in an admin group, so only an administrator may revoke the token. */
  owner: {
    id: number;
    name: string;
    email: string;
    source: UserSource;
    admin: boolean;
  };
}

export interface AdminTokensResponse {
  tokens: AdminToken[];
}

export interface CreateTokenRequest extends TokenPermissions {
  name: string;
  /** Lifetime in days; the server defaults to 90 and caps at 365. */
  ttl_days?: number;
}

/** PATCH /api/v1/tokens/{id} and /api/v1/admin/tokens/{id}: a full replacement of the permissions. */
export type UpdateTokenPermissionsRequest = TokenPermissions;

/** The plaintext is shown once, on creation. */
export interface CreatedToken extends ApiToken {
  plaintext: string;
}

/** POST /api/v1/cli/login (no sign-in needed). */
export interface DeviceLoginStart {
  device_code: string;
  user_code: string;
  verify_url: string;
  /** Seconds between polls. */
  interval: number;
  /** Seconds until the codes stop working. */
  expires_in: number;
}

/** GET /api/v1/cli/login/request?user_code=... (signed in): who started the sign-in. Empty strings mean unknown. */
export interface DeviceLoginRequestInfo {
  requested_from: string;
  user_agent: string;
  started_seconds_ago: number;
}

/** POST /api/v1/cli/login/confirm (signed in). */
export interface DeviceLoginConfirmRequest extends TokenPermissions {
  user_code: string;
}

/** POST /api/v1/cli/login/token */
export interface DeviceLoginPollRequest {
  device_code: string;
}

/**
 * Pending until the person confirms the code; then `complete` once, with the token. A used or unknown code is
 * a 400 with code `expired_token`.
 */
export type DeviceLoginPollResponse =
  | { status: "pending"; interval: number }
  | { status: "complete"; token: string; token_id: number; expires_at: string };

/** The body of every error response. */
export interface ErrorBody {
  error: { code: string; message: string };
}

// ---- Runs (Plan 4, internal/api/runs.go and events.go) -------------------------------------
// The Go structs win over plan text. Lists are never null after the client's normaliser has run.
// Fields marked "assumed" are not served by Go yet; they are optional so a screen shows "Not available"
// (never crashes) until the server sends them.

export type RunKind = "deploy" | "restore";

export type RunState =
  | "resolving"
  | "planned"
  | "waiting_approval"
  | "queued"
  | "running"
  | "cancelling"
  | "needs_reconciliation"
  | "succeeded"
  | "partially_succeeded"
  | "failed"
  | "cancelled"
  | "rejected"
  | "expired"
  | "invalidated";

/** The states a run never leaves. */
export const FINAL_RUN_STATES: readonly RunState[] = [
  "succeeded",
  "partially_succeeded",
  "failed",
  "cancelled",
  "rejected",
  "expired",
  "invalidated",
];

export const isFinalRunState = (state: RunState): boolean =>
  FINAL_RUN_STATES.includes(state);

export type LegState =
  | "pending"
  | "queued"
  | "claimed"
  | "running"
  | "succeeded"
  | "failed"
  | "skipped"
  | "cancelled"
  | "unknown";

export type LegKind = "resolve" | "revalidate" | "step";

/** The block of a job a step belongs to: the ordinary steps, or one of the three that run after them. */
export type StepPhase = "run" | "on_failure" | "on_success" | "always";

export interface RunStep {
  id: number;
  name: string;
  use: string;
  group: string;
  position: number;
  max_parallel: number;
  /** How many tries the step may have in all; 0 for a step without retry. */
  retry_attempts: number;
  /** Services per batch; 0 (or absent in older fixtures) for a step without batch. */
  batch_size?: number;
  /** Seconds waited after each batch that succeeded. */
  batch_wait?: number;
  /** How many batches the step has (the highest leg batch); 0 without batch. */
  batches?: number;
  /** Set while the step waits between batches: when the next one starts. */
  next_batch_at?: string | null;
  /** True when a failed leg of the step does not fail the run. Absent in older fixtures. */
  allow_failure?: boolean;
  /** True for a step of the job's on_failure block: it runs only after the run has failed. Absent in older fixtures. */
  on_failure?: boolean;
  /** The block the step belongs to: "run" for an ordinary step. Absent in older fixtures (read on_failure then). */
  phase?: StepPhase;
}

export interface RunLeg {
  id: number;
  /** null for the resolve and revalidate legs. */
  step_id: number | null;
  /** "" when step_id is null. */
  step: string;
  kind: LegKind;
  service: string;
  version: string;
  state: LegState;
  attempt: number;
  /** Which whole try of a retried step the leg is on; 1 for a step without retry. */
  try: number;
  /** When a leg waiting for its next try may be queued. */
  retry_at: string | null;
  /** Which batch (1-based) of its step the leg is in; 0 (or absent in older fixtures) without batch. */
  batch?: number;
  cancel_requested: boolean;
  failure_short: string;
  failure_detail: string;
  /** True for a failed leg of a step with allow_failure: it failed and the run went on. Absent in older fixtures. */
  allowed?: boolean;
  queued_at: string | null;
  started_at: string | null;
  finished_at: string | null;
  /** What a succeeded run-code step wrote for later steps (name to text); absent when it wrote none. */
  outputs?: Record<string, string>;
  /** Only for a leg of an ssm-command step that sent its command. */
  ssm_command?: SSMCommandResult;
  /** Only for a leg of an ecs-deploy step (or a restore's deploy) once it has read the service after updating it: what ECS said about the deployment. */
  ecs_rollout?: ECSRollout;
  /** Only for a leg of a terragrunt-plan or terragrunt-apply step: its phase and, once planned, the plan's summary. */
  terragrunt?: TerragruntView;
  /** Only for a leg of a helm-* step: its phase and, once inspected, what the change does. */
  helm?: HelmView;
  /** Only for a leg of a k8s-* step: its phase and what the change touches. */
  k8s?: K8sView;
}

/** What a run waited for. approval, lock, freeze and capacity are run-level (step_id null, batch 0); wave is the pause before wave `batch` of step `step_id`. */
export type WaitKind = "approval" | "lock" | "freeze" | "capacity" | "wave";

/** One wait of a run, oldest first in RunDetail.waits. ended_at is null while the run still waits. */
export interface RunWait {
  kind: WaitKind;
  reason: string;
  step_id: number | null;
  batch: number;
  started_at: string;
  ended_at: string | null;
}

export interface RunFailure {
  leg_id: number;
  service: string;
  step: string;
  kind: LegKind;
  /** "failed" or "unknown". */
  state: LegState;
  short: string;
  detail: string;
}

export interface RunSummaryCounts {
  /** Has an entry for every leg state, zero included. */
  counts: Record<LegState, number>;
  failures: RunFailure[];
  /** The legs that failed on a step with allow_failure (not in failures): why a succeeded run reads "with warnings". Absent in older fixtures. */
  allowed_failures?: RunFailure[];
}

/** One service of a run row (list rows only). */
export interface RunServiceChip {
  service: string;
  version: string;
  state: LegState;
}

/** What a run row and the run detail share. */
export interface RunBase {
  id: number;
  kind: RunKind;
  job_source_id: number;
  job_id: string;
  environment: string;
  label: string;
  state: RunState;
  wait_reason: string;
  end_reason: string;
  manifest_id: string;
  requested_by: number;
  via: string;
  created_at: string;
  state_changed_at: string;
  started_at: string | null;
  finished_at: string | null;
  /** The job source's title; "" when it has none. */
  job_name: string;
  /** Who asked: their name, else their email. */
  requested_by_name: string;
  /** For a restore run, the run it undoes. */
  restore_of?: number | null;
  /** The run whose run-job step started this one; null or absent for any other run. */
  started_by_run?: number | null;
  /** The schedule that started the run (via "schedule"); null or absent otherwise, or when it was deleted. */
  schedule_id?: number | null;
  schedule_name?: string;
  /** The trigger that started the run (via "trigger"); null or absent otherwise, or when it is gone. */
  trigger_id?: number | null;
  trigger_name?: string;
}

/** A run that a run-job step started, as the run page lists it. */
export interface StartedRun {
  step: string;
  visible: boolean;
  run?: number;
  job_id?: string;
  job_name?: string;
  state?: RunState;
}

/** GET /api/v1/runs rows. */
export interface RunSummary extends RunBase {
  /** One entry per service of the run's step legs, in order of first appearance, and where it stands. */
  services: RunServiceChip[];
  /** The same shape as the detail's summary. */
  summary: RunSummaryCounts;
}

/** The group choice of a run: the same shape as the body of POST /jobs/{id}/runs. */
export interface GroupSelection {
  version: string;
  /** The env-config branch the group's env files are read from; left out when it follows the version. */
  config_branch?: string;
  /** Per-service overrides of the group's version. */
  services?: Record<string, string>;
}
export type Selection = Record<string, GroupSelection>;

/** "" while the approval is open (the Go server's value), then how it ended. */
export type ApprovalDecision =
  "" | "approved" | "rejected" | "expired" | "withdrawn";

/**
 * The open or last approval of a run. The first five fields are the command-line tool's shape (`runApproval`);
 * the optional ones are web extras. Whether the viewer may decide it comes from GET /approvals, not from here.
 */
export interface Approval {
  requested_by: number;
  requested_at: string;
  expires_at: string;
  decision: ApprovalDecision;
  comment: string;
  requested_by_name?: string;
  manifest_id?: string;
  decided_by?: number | null;
  decided_by_name?: string | null;
  decided_at?: string | null;
}

/** An AWS account other than the run's own that its steps change. */
export interface ForeignChange {
  account: string;
  steps: string[];
  /** The environments of the account the job may run in: permission, approval and freezes follow them. */
  environments: { name: string; label: string }[];
  approval_environments: string[];
  /** "" when the account does not make the run need approval. */
  approval_reason: string;
}

/** Why the cross-account rule refuses the viewer each action on a run; "" when it does not (or the action is not offered). */
export interface ForeignRefusals {
  start: string;
  rerun: string;
  run_again: string;
  restore: string;
}

/** A step left out for some services of a run. `reason` is the text after "when". */
/** One answer to a job's input, as the run and approval show it. `value` is the text that was filled in. */
export interface RunInput {
  name: string;
  title: string;
  type: JobInput["type"];
  value: string;
}

/** The values sent for a job's inputs: text, a number or true or false. */
export type InputAnswers = Record<string, string | number | boolean>;

export interface SkippedStep {
  step: string;
  services: string[];
  reason: string;
}

/** GET /api/v1/runs/{id}, and the answer of every run action. */
export interface RunDetail extends RunBase {
  /** When the run released the steps of its on_failure block; null or absent when it did not. */
  failure_steps_started_at?: string | null;
  /** The same for the on_success and always blocks. */
  success_steps_started_at?: string | null;
  always_steps_started_at?: string | null;
  /** Why the automatic restore of a failed run was not made; "" or absent when there is nothing to say. */
  restore_note?: string;
  /** The restore run this run started automatically (on_failure.restore); null or absent when none. */
  automatic_restore_run?: number | null;
  /** The runs the run's run-job steps started. A run the viewer may not look into has visible false and only its step. */
  started_runs?: StartedRun[];
  foreign_changes?: ForeignChange[];
  /** Why the cross-account rule refuses the viewer each action. Always sent; optional for older fixtures. */
  foreign_refusals?: ForeignRefusals;
  /** Steps the plan leaves out for some services because their when is false there. Always sent; optional for older fixtures. */
  skipped_steps?: SkippedStep[];
  /** The runs that satisfied the job's requires entries; always sent, optional for older fixtures. */
  requires_met?: RequiresMet[];
  /** Whether change windows hold the run back now; null for a restore. Always sent; optional for older fixtures. */
  change_window?: ChangeWindowStatus | null;
  /** The run's request to start outside its change windows; null when none. Always sent; optional for older fixtures. */
  emergency_start?: EmergencyStart | null;
  /** The answers the run was planned with, in the job's order. Always sent; optional for older fixtures. */
  inputs?: RunInput[];
  aws_account: string;
  folder_id: number;
  inventory_commit: string;
  job_commit: string;
  approval_required: boolean;
  auto_start: boolean;
  /** Why the job's webhook call was given up on, such as "HTTP 502"; "" when it was not. */
  webhook_failure?: string;
  steps: RunStep[];
  cancel_requested: boolean;
  legs: RunLeg[];
  /** Names of the locks the run holds. */
  locks: string[];
  summary: RunSummaryCounts;
  /** What the run waited for, oldest first. Always sent; optional for older fixtures. */
  waits?: RunWait[];
  /** Assumed, not sent by Go: what was chosen. The screens rebuild it from the legs when absent. */
  selection?: Selection;
  /** null when the run never asked for approval. */
  approval?: Approval | null;
  /** Assumed, not sent by Go: who cancelled the run; absent until the API sends it. */
  cancelled_by_name?: string;
}

export interface RunsResponse {
  runs: RunSummary[];
  /** Pages the default order (newest first); null in any other order and on the last page. */
  next_before: number | null;
  /** Pages every other order; null on the last page and after a `before` page. */
  next_offset?: number | null;
  /** How many runs match the filters, whatever the page; only there when the request has `total: true`. */
  total?: number;
}

/** The sorts of GET /api/v1/runs. */
export type RunsSort = "started" | "run" | "status" | "job" | "environment" | "duration" | "by";

/** Filters of GET /api/v1/runs; `job` (a job source id), `environment`, `label`, `by` (a user id) and `state` may repeat. */
export interface RunsFilter {
  job?: number | number[];
  environment?: string | string[];
  label?: string | string[];
  by?: number | number[];
  q?: string;
  state?: RunState[];
  sort?: RunsSort;
  dir?: "asc" | "desc";
  before?: number;
  offset?: number;
  limit?: number;
  /** Ask for `total` in the answer (one more query on the server). */
  total?: boolean;
}

/** GET /api/v1/runs/filters: what occurs in runs, to filter the list by. */
export interface RunsFilterValues {
  environments: string[];
  labels: string[];
  jobs: { id: number; name: string }[];
  people: { value: string; label: string }[];
}

/** GET /api/v1/admin/audit/filters. */
export interface AuditFilterValues {
  actors: string[];
  target_types: string[];
}

/** The body of the stream's `state` event: the changing part of a RunDetail (no steps). */
export interface RunStateEvent {
  id: number;
  state: RunState;
  wait_reason: string;
  end_reason: string;
  state_changed_at: string;
  started_at: string | null;
  finished_at: string | null;
  cancel_requested: boolean;
  legs: RunLeg[];
  locks: string[];
  summary: RunSummaryCounts;
  /** Always sent; optional for older fixtures. */
  waits?: RunWait[];
}

export type LogLevel = "info" | "ok" | "warn" | "error";

/** A line as the API sends it; leg_id 0 is a run-level line. */
export interface ApiLogLine {
  leg_id: number;
  seq: number;
  at: string;
  level: LogLevel;
  text: string;
}

export interface ApiLogGap {
  leg_id: number;
  from_seq: number;
  to_seq: number;
}

/** GET /api/v1/runs/{id}/log, and the data of a stream `log` event. */
export interface LogPage {
  lines: ApiLogLine[];
  next: string;
  gaps: ApiLogGap[];
}

/** A log line as the screens use it (mapped once from ApiLogLine). legId 0 is a run-level line. */
export interface LogLine {
  runId: number;
  legId: number;
  seq: number;
  at: string;
  level: LogLevel;
  text: string;
}

export interface LogGap {
  legId: number;
  fromSeq: number;
  toSeq: number;
}

export type RunConnection = "live" | "reconnecting" | "finished" | "no-access";

export interface RunLive {
  /** Steps, legs, summary, wait reason, approval, locks. */
  run: RunDetail | undefined;
  /** Ordered by time, then leg, then seq. */
  lines: LogLine[];
  gaps: LogGap[];
  connection: RunConnection;
  /** True when more than 20,000 lines arrived and the oldest were dropped. */
  truncated: boolean;
  error: ApiError | undefined;
  /** Fetches the run again and replaces it (lines are kept). Call it after a 409 to show what changed. */
  reload(): void;
  /** Starts again after `error`: reads the run and its log again, or reopens the stream. */
  retry(): void;
}

/** POST /api/v1/jobs/{id}/runs. */
export interface CreateRunRequest {
  environment: string;
  selection: Selection;
  /** Left out when the job asks nothing. */
  inputs?: InputAnswers;
  start: boolean;
}

/** The body of the 422 answer for a selection that cannot be planned. */
export interface SelectionProblemsBody {
  error: { code: string; message: string; problems: Problem[] };
}

export interface ReconcileRequest {
  outcome: "succeeded" | "failed";
}

/** POST /runs/{id}/start sends the manifest the person looked at (Plan 7 contract; Go ignores it today). */
export interface StartRunRequest {
  manifest_id: string;
}

export interface RestoreRequest {
  /** Left out or empty: every service the run changed. */
  services?: string[];
  /** Start the restore as soon as its plan is ready, with the checks a person's Start has. */
  start?: boolean;
}

/** POST /runs/{id}/rerun-failed. */
export interface RerunRequest {
  start?: boolean;
}

export interface ApproveRequest {
  manifest_id: string;
  comment?: string;
}

export interface RejectRequest {
  comment?: string;
}

// ---- Versions (Plan 5 Task 4) -------------------------------------------------

export interface ImageVersion {
  tag: string;
  digest: string;
  pushed_at: string;
  /** Whether a requires entry of the job lets this version run in the environment asked for; absent when no entry applies. */
  requires?: RequiresVerdict;
}

export interface RequiresVerdict {
  ok: boolean;
  /** Why not, without the service name; "" when ok. */
  reason: string;
}

export interface GroupVersions {
  /** Tags present for every service, in the order of the first service's list. */
  common: string[];
  /** service -> its versions, newest first. */
  services: Record<string, ImageVersion[]>;
  /** service -> why its versions could not be listed (not in this environment, or an AWS error code). */
  unavailable: Record<string, string>;
}

/** The branches of one env-config repository; `unavailable` is a fixed reason when they could not be listed. */
export interface RepoBranches {
  repo: string;
  branches: string[];
  unavailable: string;
}

/** GET /api/v1/jobs/{id}/config-branches?environment=: per group with env files, the repositories and their branches. */
export interface JobConfigBranches {
  groups: { group: string; repos: RepoBranches[] }[];
}

/** GET /api/v1/jobs/{id}/versions?environment= */
export interface JobVersions {
  groups: Record<string, GroupVersions>;
  /** One sentence per requires entry that applies to the environment, e.g. "Only versions that deploy-backends finished in staging can run here."; always sent, optional for older fixtures. */
  requires_notes?: string[];
}

// ---- The plan (Plan 5 Tasks 6 and 9) ---------------------------------------------

/** 'unknown': the plan failed before it could tell. */
export type ConfigChange = "new" | "changed" | "unchanged" | "unknown";

/** Key names only; a value never travels. */
export interface KeyDiff {
  added: string[];
  removed: string[];
  changed: string[];
  /** How many names were left out because they look like values; absent when none. */
  hidden?: number;
}

export interface ConfigItem {
  kind: "env" | "toml";
  name: string;
  source: string;
  destination: string;
  /** env only. */
  branch?: string;
  commit?: string;
  /** env only: the dev branch was used because the version's branch does not exist. */
  fallback?: boolean;
  /** env only: the person chose `branch`; it does not follow the version. */
  branch_chosen?: boolean;
  source_version_id?: string;
  sha256: string;
  size: number;
  previous_exists: boolean;
  previous_sha256?: string;
  change: ConfigChange;
  /** env only, when changed. */
  keys?: KeyDiff | null;
  /** Plan 6 (restore): why this item is left alone; "" or absent otherwise. */
  not_restored?: string;
}

/** What an s3-action step will read, as pinned by the plan. */
export interface PlanSource {
  prefix: boolean;
  count: number;
  total_size: number;
  list_hash?: string;
  objects?: { key: string; etag: string; version_id?: string; size: number }[];
}

/** What the plan resolved for a terraducktel-* step (manifest.TerraDuckTelPlan, the parts the plan shows). */
export interface PlanTerraDuckTel {
  connection: string;
  connection_url: string;
  workspace_id: string;
  workspace_name: string;
  branch?: string;
  allow_destroy?: boolean;
  approver_groups?: string[];
  approver_users?: string[];
  expect?: string;
  fail_on?: string;
  max_age?: number;
  drift_status?: string;
  lock_held?: boolean;
  lock_run_id?: string;
}

/** A terragrunt-plan or terragrunt-apply step as the plan pinned it. Timeouts and approval_timeout are nanoseconds. */
export interface PlannedTerragrunt {
  from: string;
  repo?: string;
  commit?: string;
  path: string;
  all?: boolean;
  run_in: string;
  region?: string;
  image: string;
  cpu: number;
  memory: number;
  parallelism: number;
  plan_timeout: number;
  apply_timeout?: number;
  approval_timeout?: number;
  allow_destroy?: boolean;
  expect?: string;
  outputs?: string[];
  /** "run": the plan files are deleted at the end of the run; "leg": at the end of the step. */
  retention: string;
}

/** The resolved form of one generic step for one service (manifest.StepPlan). */
export interface PlanStep {
  name: string;
  use: string;
  /** True for a step of the job's on_failure block: it runs only after the run has failed. */
  on_failure?: boolean;
  /** The block the step belongs to when it runs after the run's ordinary steps; absent for an ordinary step. */
  phase?: StepPhase;
  do?: string;
  from?: string;
  from_account?: string;
  to?: string;
  to_account?: string;
  target?: string;
  account?: string;
  max_objects?: number;
  /** git-checkout: the repository, the ref the job named and the commit the plan resolved it to. */
  repo?: string;
  ref?: string;
  commit?: string;
  /** github-workflow: the workflow file name and its inputs with the placeholders filled in (repo and ref above; the ref is the default branch the plan saw when the job named none). */
  workflow?: string;
  inputs?: Record<string, string>;
  /** ecr-promote: the source region and extra tag, the image the plan pinned, its size, and what will happen ("copy" or "already there"). */
  from_region?: string;
  tag?: string;
  digest?: string;
  bytes?: number;
  outcome?: string;
  /** ecr-promote: the extra regions the image is copied into besides the service's own; outcome is "copy" or "already there", tag_was the digest the tag held there before it moved. */
  regions?: { region: string; to: string; outcome?: string; tag_was?: string }[];
  /** ecr-promote: the scan gate the leg runs, and what the plan saw of the scan. wait is in nanoseconds. */
  scan?: {
    gate: {
      fail_on?: string;
      approve_on?: string;
      approve?: { groups?: string[]; users?: string[] };
      /** Distinct approvers needed; absent means 1. */
      required?: number;
      wait?: number;
      allow_unscanned?: boolean;
      /** Where findings are read from, in the job's order; absent means ["ecr"]. */
      sources?: ("ecr" | "snyk")[];
    };
    /** "pending" while the scan has not finished or no scan has started yet; "unscanned" when the scan failed, the image is unsupported, scan eligibility expired, findings are unavailable, or ECR reports another status. */
    status?: "complete" | "pending" | "unscanned";
    verdict?: "pass" | "approve" | "fail" | "wait";
    reason?: string;
    /** Findings counted by severity, for example { critical: 2, high: 5 }. */
    counts?: Record<string, number>;
    /** source is "" or absent for ECR. */
    findings?: { source?: string; cve: string; severity: string; package?: string; version?: string; fixed_version?: string; uri?: string }[];
    /** How many findings the plan did not list. */
    truncated?: number;
    /** What each of the gate's sources said, in the gate's order; absent in plans written before sources existed. The fields above are the merge. */
    sources?: { source: string; status?: "complete" | "pending" | "unscanned"; reason?: string; counts?: Record<string, number> }[];
  };
  /** snyk-check: where the image is (the ECR repository and the tag or sha256 digest the step named); the pinned digest is `digest`. */
  snyk_check?: { account: string; region: string; repository: string; reference: string };
  /** ecr-promote: the signing record the leg requires, and what the plan saw of it. wait is in nanoseconds. */
  signing?: {
    profile: string;
    wait?: number;
    status?: "complete" | "pending" | "failed" | "missing";
    reason?: string;
  };
  image?: string;
  code_sha256?: string;
  path?: string;
  keep?: string[];
  env?: Record<string, string>;
  /** The secrets the code gets, pinned to the ARN the plan found. Never a value. */
  secrets?: { env: string; name: string; arn: string }[];
  cpu?: number;
  memory?: number;
  cache?: boolean;
  delete?: boolean;
  last?: string[];
  cache_control?: CacheControlRule[];
  allow_shrink?: boolean;
  replace_all?: boolean;
  distribution?: string;
  /** cf-invalidation: the list, when the step wrote one. */
  distributions?: string[];
  paths?: string[];
  /** verify: the address asked, with the placeholders filled in; health says it came from the service's health block. */
  url?: string;
  health?: boolean;
  expect_status?: number;
  expect_text?: string;
  /** slack-message: the channel and the message with the placeholders filled in. */
  channel?: string;
  text?: string;
  /** slack-message: the same text with the filled-in values as they are, for people to read. */
  text_shown?: string;
  /** Present when the step may be tried again after a failed leg. */
  retry?: JobRetry;
  /** Present when the step rolls out in batches; part of what an approver approves. */
  batch?: JobBatch;
  /** True when a leg of the step that fails does not fail the run; part of what an approver approves. */
  allow_failure?: boolean;
  /** The fields that read an output of an earlier step ("text", "payload", "command[1]", "env NAME"): filled in during the run. */
  fill_in?: string[];
  source?: PlanSource;
  matched?: { count: number; total_size: number };
  unreadable?: boolean;
  /** Only for a restore-publish step: the site it puts back. */
  restore?: PlanRestore;
  /** ec2-action, ssm-command: the instances the plan found. asg-action: the groups. */
  instances?: PlanInstance[];
  /** ssm-command: the command, as written (plain text, never a template). */
  shell?: string;
  /** ssm-command: how many instances run the command at once. */
  max_concurrency?: number;
  /** ssm-command: how long the command may run on one instance, in nanoseconds. */
  command_timeout?: number;
  groups?: PlanGroup[];
  /** rds-action: the databases the plan found, and tagged cluster members left out because their cluster is acted on. */
  databases?: PlanDatabase[];
  left_out?: PlanLeftOutMember[];
  /** asg-action set: the sizes it gives. */
  set?: PlanGroupSizes;
  /** asg-action start: the instances an empty group with nothing recorded gets. */
  count?: number;
  /** terragrunt-plan and terragrunt-apply: what the plan pinned. */
  terragrunt?: PlannedTerragrunt;
  /** helm-diff, helm-upgrade, helm-rollback and helm-uninstall: what the plan pinned. */
  helm?: PlannedHelm;
  /** The k8s-* steps: what the plan pinned. */
  k8s?: PlannedK8s;
  /** eks-nodegroup and eks-addon: what the plan pinned. */
  eks?: PlannedEKS;
  /** lambda-deploy, lambda-invoke, lambda-alias, lambda-shift and lambda-check: the function and what the plan saw of it (the only one unless lambdas is set). */
  lambda?: PlanLambda;
  /** The same, one entry per function acted on in the order of the lambda block, for a service whose block names several functions. */
  lambdas?: PlanLambda[];
  /** lambda-invoke: the JSON sent, placeholders filled in, and the alias or version called. */
  payload?: string;
  qualifier?: string;
  /** http-request: the verb, the plain headers and the JSON body, placeholders filled in (a body may still hold step outputs, see fill_in). The secret headers are in secrets (env is the header name), never a value; url, expect_status and expect_text are above. */
  method?: string;
  headers?: Record<string, string>;
  body?: string;
  /** Only for a restore-lambda step: the alias it points back, when the source step moved the alias of one function. */
  restore_lambda?: PlanRestoreLambda;
  /** Instead, when the source step moved the aliases of several functions: one entry per function, in the order of the lambda block. */
  restore_lambdas?: PlanRestoreLambda[];
  /** cf-origin: the behaviour, the origin it uses now, the new one and what the plan pinned. */
  cf_origin?: PlanCFOrigin;
  /** Only for a restore-cf-origin step: the behaviour it points back. */
  restore_cf_origin?: PlanRestoreCFOrigin;
  /** route53-record and restore-route53-record: the record set the plan read and what the step changes in it. */
  route53?: PlannedRecord;
  /** Only for a restore-route53-record step: the run and step it undoes. */
  restore_route53?: PlanRestoreRoute53;
  /** In a restore's plan: why the restore leaves this step of the restored run as it is (terraducktel-apply). */
  not_restored?: string;
  /** terraducktel-plan, -apply and -drift: the workspace the plan resolved and what it saw of TerraDuckTel. max_age is in nanoseconds. */
  terraducktel?: PlanTerraDuckTel;
  /** ecs-run-task: the command (one item per argument, placeholders filled in), the container, the pinned task definition and whether a revision with the version's image (`image`) is registered first. */
  command?: string[];
  /** ecs-run-task: replaces the container's entrypoint; a one-off revision of the task definition is registered for it. */
  entrypoint?: string[];
  container?: string;
  task_definition?: string;
  new_revision?: boolean;
  /** log-check: the pattern filled in, how many matching lines are allowed (absent: none), how long the log is watched (nanoseconds), and the log groups. A step with `logs_from_task_definition` reads the groups of the service's task definition when it starts; `log_groups` is then what the plan saw there. */
  pattern?: string;
  max_matches?: number;
  watch?: number;
  log_groups?: PlanLogGroup[];
  logs_from_task_definition?: boolean;
  /** events-rule: the bus, the rules the plan found and the rules left alone because an AWS service manages them. */
  bus?: string;
  rules?: PlanRule[];
  managed_rules?: string[];
  /** Matching rules in a state other than ENABLED and DISABLED, which are never touched. */
  unsupported_rules?: { name: string; state: string }[];
}

/** The function of a lambda step as the plan found it (manifest.PlannedLambda). */
export interface PlanLambda {
  function: string;
  region: string;
  package_type?: string;
  /** The code hash the function holds now; shown, not approved. */
  code_sha256?: string;
  alias?: string;
  alias_version?: string;
  image?: string;
  restorable: boolean;
  /** The additional version weights (0 to 1) the alias had when the plan was made (lambda-alias, lambda-shift); a split alias only. */
  alias_weights?: Record<string, number>;
  /** The version lambda-alias points the alias at, or lambda-shift shifts it to. "" for a lambda-shift to: step, whose version is read when the leg starts. */
  target_version?: string;
  /** The alias to: alias names (informational; target_version is what is pinned). */
  target_alias?: string;
  /** The lambda-deploy step a to: step names. */
  target_step?: string;
  /** The alias already points at target_version alone: the step changes nothing and asks no approval. */
  in_place?: boolean;
  /** The alias or version lambda-check reads; "" for the whole function. */
  qualifier?: string;
}

/** What a restore of a function's alias does (manifest.RestoreLambda). */
export interface PlanRestoreLambda {
  source_run: number;
  source_step: string;
  function: string;
  region: string;
  alias: string;
  back_to: string;
  set_version: string;
  alias_now?: string;
  /** The additional version weights (0 to 1) the alias had before the source step reset its split; the restore puts them back. Absent puts the alias on back_to alone. */
  back_to_weights?: Record<string, number>;
}

/** What a cf-origin step found in the distribution (manifest.PlannedOrigin). */
export interface PlanCFOrigin {
  behaviour: string;
  now: string;
  target: string;
  /** The version of the configuration the plan read; the update sends it. */
  etag: string;
  /** The behaviour already uses the target: the step changes nothing. */
  unchanged?: boolean;
  /** The origins the distribution has. */
  origins?: string[];
  /** now or target is an origin group, not an origin. */
  now_group?: boolean;
  target_group?: boolean;
}

/** What a restore of a switched origin does (manifest.RestoreCFOrigin). */
export interface PlanRestoreCFOrigin {
  source_run: number;
  source_step: string;
  behaviour: string;
  back_to: string;
  set_origin: string;
  /** back_to or set_origin is an origin group. */
  back_to_group?: boolean;
  set_group?: boolean;
  etag: string;
  now?: string;
}

/** The target of a simple alias record, as a route53-record step writes it (spec.AliasTarget). */
export interface JobAliasTarget {
  name: string;
  zone: string;
  evaluate_target_health?: boolean;
}

/** A whole Route 53 record as read or as written (manifest.Route53Record). */
export interface Route53Record {
  set_identifier?: string;
  weight?: number;
  ttl?: number;
  values?: string[];
  alias_target?: Route53Alias;
  health_check_id?: string;
}

/** The target of an alias record (manifest.Route53Alias). */
export interface Route53Alias {
  dns_name: string;
  hosted_zone_id: string;
  evaluate_target_health: boolean;
}

/** One record a step changes: before as read (or as the run left it), after as written (manifest.RecordChange). */
export interface RecordChange {
  before: Route53Record;
  after: Route53Record;
}

/** A record of a weighted set the step leaves as it is (manifest.RecordWeight). */
export interface RecordWeight {
  set_identifier: string;
  weight: number;
}

/** What a route53-record plan pinned (manifest.PlannedRecord). Mode is "weights" or "alias". */
export interface PlannedRecord {
  zone: string;
  zone_name: string;
  private: boolean;
  account: string;
  name: string;
  type: string;
  mode: "weights" | "alias";
  changes?: RecordChange[];
  set_identifiers?: string[];
  others?: RecordWeight[];
  unchanged?: boolean;
}

/** What a restore-route53-record step undoes (manifest.RestoreRoute53Source). */
export interface PlanRestoreRoute53 {
  source_run: number;
  source_step: string;
}

/** One EventBridge rule an events-rule step found (manifest.PinnedRule). */
export interface PlanRule {
  name: string;
  state: string;
  /** The schedule expression; absent for a rule with an event pattern. */
  schedule?: string;
  /** The rule carries yumdrake:resume: an earlier disable switched it off. */
  resume?: boolean;
}

export interface PlanLogGroup {
  group: string;
  region: string;
}

export interface PlanInstance {
  id: string;
  name?: string;
  state: string;
  /** ssm-command: the platform Systems Manager reports ("Linux", "Windows", "MacOS"); absent when SSM does not list the instance. */
  platform?: string;
  /** ssm-command: the instance's Systems Manager ping status ("Online", "ConnectionLost", ...). */
  ping_status?: string;
}

/** What ECS said about an ecs-deploy leg's deployment (ecsdeploy.Rollout). Every status, stage and strategy value is ECS's own text. */
export interface ECSRollout {
  /** ROLLING, BLUE_GREEN, LINEAR or CANARY; "" when the service reports none (ECS treats that as ROLLING). */
  strategy: string;
  bake_time_minutes?: number;
  /** The ECS service deployment ARN; absent until the leg found it. */
  service_deployment?: string;
  /** PENDING, IN_PROGRESS, SUCCESSFUL, STOPPED, STOP_REQUESTED, ROLLBACK_REQUESTED, ROLLBACK_IN_PROGRESS, ROLLBACK_SUCCESSFUL or ROLLBACK_FAILED. */
  status?: string;
  status_reason?: string;
  /** The lifecycle stage, e.g. SCALE_UP, TEST_TRAFFIC_SHIFT, PRODUCTION_TRAFFIC_SHIFT, BAKE_TIME, CLEAN_UP. */
  stage?: string;
  circuit_breaker?: { status: string; failures: number; threshold: number };
  alarms?: { status: string; triggered?: string[] };
  rollback?: { reason: string; service_revision?: string; started_at?: string };
  hooks?: { id: string; target?: string; target_type?: string; status: string; expires_at?: string }[];
  /** How the leg changed the service: "update", or "ecs-rollback" for a restore that had ECS roll back a deployment in progress. */
  via?: 'update' | 'ecs-rollback';
}

/** What a terragrunt-plan or terragrunt-apply leg shows: its phase, and once planned, the plan's summary. */
export interface TerragruntView {
  phase: string;
  summary?: TerragruntSummary;
  /** The approvers, once the apply was approved. */
  approved_by?: string[];
  /** The commit of the from folder, when the plan knew it. */
  commit?: string;
}

/** The plan of every unit of a leg, sorted by unit; a replace counts as one add and one destroy. */
export interface TerragruntSummary {
  units: TerragruntUnit[];
  add: number;
  change: number;
  destroy: number;
}

export interface TerragruntUnit {
  /** The unit's folder relative to the step's from ("." for from itself). */
  unit: string;
  add: number;
  change: number;
  destroy: number;
  changes?: TerragruntChange[];
  /** The changes were cut at a fixed number; the counts stay exact. */
  truncated?: boolean;
}

export interface TerragruntChange {
  address: string;
  /** Terraform's actions: ["create"], ["update"], ["delete"], ["delete", "create"] or ["create", "delete"] (a replace). */
  actions: string[];
}

/** The result of an ssm-command leg: the command sent and how it went on each pinned instance. */
export interface SSMCommandResult {
  command_id: string;
  instances: { id: string; name?: string; status: string; exit_code?: number }[];
  /** Instances SSM never started the command on (it stops after the first failure). */
  not_started?: number;
}

/** One RDS database an rds-action step found (manifest.PinnedDatabase). */
export interface PlanDatabase {
  id: string;
  kind: "instance" | "cluster";
  engine?: string;
  engine_mode?: string;
  state: string;
  members?: string[];
  read_replica?: boolean;
  /** do: snapshot only: the snapshot name the step will take. */
  snapshot?: string;
  /** do: snapshot only: how many snapshots taken by Yumdrake already exist for the database. */
  snapshots?: number;
}

/** A tagged cluster member an rds-action step leaves to its cluster (manifest.LeftOutMember). */
export interface PlanLeftOutMember {
  id: string;
  cluster: string;
}

/** Sizes any of which may be absent (manifest.GroupSizes). */
export interface PlanGroupSizes {
  min?: number;
  max?: number;
  desired?: number;
}

export interface PlanGroup {
  name: string;
  min: number;
  max: number;
  desired: number;
  /** The sizes the yumdrake:resume tag holds. */
  recorded?: PlanGroupSizes;
  refreshing?: boolean;
}

/** What a restore of a published site does (manifest.RestorePublish, without the stored copies). */
export interface PlanRestore {
  source_run: number;
  source_step: string;
  bucket: string;
  prefix: string;
  /** What the plan saw of the live prefix; the step looks again when it runs. */
  put_back: number;
  remove: number;
  already_back?: number;
  left_alone: number;
  left?: { key: string; reason: string }[];
}

export interface PlanService {
  name: string;
  group: string;
  version: string;
  image_digest: string;
  ecs_service: string;
  ecr_repository: string;
  previous_task_definition: string;
  /** "" when unknown. */
  previous_version: string;
  /** Plan 6 (restore). */
  target_task_definition?: string;
  config: ConfigItem[];
  /** Only for a service an ecs-shutdown or ecs-resume step covers: what the plan saw. */
  desired_count?: number;
  running_count?: number;
  scaling?: PlanScaling;
  /** The state an earlier shutdown saved on the service. */
  saved_state?: { count: number; run_id: number; scaling?: PlanScaling };
  /** The resolved generic steps that cover the service; absent when none does. */
  steps?: PlanStep[];
}

export interface PlanScaling {
  /** False when the service has no auto scaling target. */
  exists: boolean;
  min: number;
  max: number;
  /** True when every kind of scaling is suspended. */
  suspended: boolean;
}

/** "warning" is shown and never stops a run (for example a secret past its rotate-by date). */
export type CheckStatus = "passed" | "failed" | "not_verified" | "warning";

export interface Check {
  name: string;
  service: string;
  status: CheckStatus;
  detail: string;
}

/** GET /api/v1/runs/{id}/plan: the redacted manifest. */
export interface Plan {
  id: string;
  run_id: number;
  environment: string;
  label: string;
  aws_account: string;
  inventory_commit: string;
  job_commit: string;
  services: PlanService[];
  checks: Check[];
  /** Plan 6: the run this restore undoes. */
  restore_of?: number;
  /** The plans of the jobs the run's run-job steps start. A job the viewer may not look into has visible false and no plan. */
  children?: PlanChild[];
  /** The runs that satisfied the job's requires entries; always sent, optional for older fixtures. */
  requires_met?: RequiresMet[];
  /** Whether change windows hold the run back and when the next one opens; null for a restore. Always sent; optional for older fixtures. */
  change_window?: ChangeWindowStatus | null;
}

export interface PlanChild {
  step: string;
  visible: boolean;
  job?: string;
  plan?: Plan;
}

// ---- Approvals (Plan 7 Task 2) -----------------------------------------------------

/** A row of GET /approvals. The names follow the command-line tool (`approvalItem`); the optional ones are web extras. */
export interface ApprovalItem {
  run_id: number;
  job_id: string;
  environment: string;
  requested_by_name: string;
  requested_at: string;
  expires_at: string;
  versions: { service: string; version: string }[];
  can_approve: boolean;
  reason: string;
  /** Why the run needs approval beyond its own label: one line per other AWS account it changes. */
  foreign_reasons?: string[];
  /** The answers the run was planned with: part of what is approved. */
  inputs?: RunInput[];
  job_source_id?: number;
  job_name?: string;
  label?: string;
  manifest_id?: string;
}

export interface ApprovalsResponse {
  approvals: ApprovalItem[];
}

// ---- Freezes (Plan 7 Task 3) --------------------------------------------------------

export interface Freeze {
  id: number;
  environment: string;
  /** Job ids the freeze covers; empty means every job. */
  jobs: string[];
  reason: string;
  created_by_name: string;
  created_at: string;
  expires_at: string;
  /** Set on an ended freeze: when and by whom it was lifted ("" when it simply expired). */
  ended_at: string | null;
  ended_by_name: string;
}

export interface FreezesResponse {
  active: Freeze[];
  ended: Freeze[];
}

export interface CreateFreezeRequest {
  environment: string;
  /** Job ids; empty freezes every job in the environment. */
  jobs: string[];
  reason: string;
  /** ISO 8601, at most 30 days ahead. */
  expires_at: string;
}

// ---- Schedules ---------------------------------------------------------------------------

export type ScheduleKind = "once" | "weekly";
export type ScheduleState = "active" | "paused" | "done";
export type FiringOutcome = "created" | "refused" | "missed" | "skipped";

/** What one due time of a schedule did. */
export interface ScheduleFiring {
  outcome: FiringOutcome;
  reason: string;
  fired_at: string;
  run_id: number | null;
}

/** A saved "run this job in this environment with this selection, once or weekly". */
export interface Schedule {
  id: number;
  name: string;
  job_id: string;
  job_title: string;
  environment: string;
  label: string;
  /** The same shape the Run form sends. */
  selection: Selection;
  /** The answers kept with the schedule, by input name, as text. Always sent; optional for older fixtures. */
  inputs?: Record<string, string>;
  kind: ScheduleKind;
  /** 0 = Sunday .. 6 = Saturday; empty for a one-off. */
  weekdays: number[];
  /** HH:MM in the schedule's time zone; "" for a one-off. */
  time: string;
  once_at: string | null;
  timezone: string;
  /** The timing in words, for example "Mon-Fri 20:00 Europe/Berlin". */
  when: string;
  state: ScheduleState;
  /** Why it is paused, when the system paused it; "" otherwise. */
  pause_reason: string;
  owner_id: number;
  owner_name: string;
  next_fire_at: string | null;
  last_firing: ScheduleFiring | null;
  /** True when the signed-in person may pause, resume, edit and delete it. */
  can_manage: boolean;
}

export interface SchedulesResponse {
  schedules: Schedule[];
}

/** GET /api/v1/schedules/{id}: the schedule and its last 50 firings, newest first. */
export interface ScheduleDetail extends Schedule {
  firings: ScheduleFiring[];
}

/** POST /api/v1/schedules and PUT /api/v1/schedules/{id}. */
export interface SaveScheduleRequest {
  name: string;
  /** The job's id, as the job page's address has it. */
  job: string;
  environment: string;
  selection: Selection;
  inputs?: InputAnswers;
  kind: ScheduleKind;
  weekdays?: number[];
  time?: string;
  /** ISO 8601, for a one-off. */
  once_at?: string;
  timezone: string;
}

// ---- Slack (Plan 7 Task 5) ------------------------------------------------------------

export interface SlackSettings {
  token_set: boolean;
  set_at: string | null;
  set_by_name: string;
  /** True when Slack refused the token: nothing is sent until a new one is stored. */
  token_invalid?: boolean;
  token_invalid_since?: string | null;
}

export interface SlackTestResult {
  ok: boolean;
  /** Slack's error code when ok is false (for example "channel_not_found"); "" otherwise. */
  code: string;
}

// ---- Weekly digests --------------------------------------------------------------------

/** The newest digest of a team. */
export interface DigestSend {
  due_at: string;
  state: "building" | "queued" | "failed";
  /** "" while building. */
  summary_by: "" | "assistant" | "template";
  /** Why the digest used the template although the team asked for the assistant, or why it could not be built; "" otherwise. */
  fallback_reason: string;
  finished_at: string | null;
}

/** One team: a Slack channel jobs name in notify.slack. configured is false for a channel with no digest set. */
export interface TeamDigest {
  channel: string;
  configured: boolean;
  enabled: boolean;
  /** 0 is Sunday. */
  weekday: number;
  /** HH:MM in timezone. */
  local_time: string;
  timezone: string;
  use_assistant: boolean;
  webhook_url: string;
  webhook_secret: string;
  updated_by_name: string;
  updated_at: string | null;
  /** The next time the digest goes out; null when disabled or not configured. */
  next_at: string | null;
  last_send: DigestSend | null;
}

export interface TeamDigests {
  teams: TeamDigest[];
  /** True when the assistant is configured and enabled, so use_assistant can take effect. */
  assistant_available: boolean;
}

export interface TeamDigestInput {
  enabled: boolean;
  weekday: number;
  local_time: string;
  timezone: string;
  use_assistant: boolean;
  webhook_url: string;
  webhook_secret: string;
}

// ---- General settings ----------------------------------------------------------------

export type WeekStart = "sunday" | "monday";

/** Instance-wide defaults an administrator sets: GET /api/v1/settings/general (any signed-in user), PUT with manage_connections. */
export interface GeneralSettings {
  week_start: WeekStart;
  /** An IANA time zone name, such as "Asia/Jerusalem". */
  default_timezone: string;
  /** The repository ("owner/name") the Add job form starts with; "" for none. */
  default_job_repo: string;
  /** The branch the Add job form starts with; "" for the form's own default, main. */
  default_job_branch: string;
}

/** "run" deletes plan files at the end of the run; "leg" as soon as the step's leg ends. */
export type TerragruntPlanRetention = "run" | "leg";

/** Admin, Terragrunt: what terragrunt-plan and terragrunt-apply steps may use. Holds no credentials. GET and PUT /api/v1/settings/terragrunt. */
export interface TerragruntSettings {
  /** The default image (Terragrunt with Terraform or OpenTofu), pinned by digest; "" means not configured. */
  image: string;
  /** Further images a step may name, each pinned by digest. */
  other_images: string[];
  /** Run location names a step may use; their task role is the AWS identity Terraform runs as. */
  run_locations: string[];
  plan_timeout_seconds: number;
  approval_timeout_seconds: number;
  apply_timeout_seconds: number;
  /** Passed as --parallelism to `terragrunt run --all`. */
  max_parallelism: number;
  plan_retention: TerragruntPlanRetention;
  /** Set by a save; absent when the settings were never saved. */
  updated_at?: string;
  updated_by?: string;
}

/** One EKS cluster helm-* steps running in run_location may name. */
export interface HelmCluster {
  run_location: string;
  cluster: string;
}

/** Admin, Helm: the image and versions helm-* steps run with, the clusters they may use and their timeouts. Holds no credentials. GET and PUT /api/v1/settings/helm. */
export interface HelmSettings {
  /** Helm, the helm-diff plugin and the AWS CLI, pinned by digest; "" means Helm is not configured. */
  image: string;
  /** The exact versions the task checks the image has, for example 3.16.2 and 3.9.11. */
  helm_version: string;
  diff_version: string;
  /** The exact kubectl version the k8s-* steps check the image has, for example 1.31.2; optional. */
  kubectl_version: string;
  clusters: HelmCluster[];
  diff_timeout_seconds: number;
  approval_timeout_seconds: number;
  helm_timeout_seconds: number;
  /** Set by a save; absent when the settings were never saved. */
  updated_at?: string;
  updated_by?: string;
}

/** A private chart repository of Admin, Helm, without its password: only the last four characters of it. */
export interface HelmRepository {
  id: number;
  name: string;
  /** https://... for a classic repository, oci://host[/path] for a registry. */
  url: string;
  username: string;
  password_hint: string;
  version: number;
  created_at: string;
  updated_at: string;
}

/** GET /api/v1/admin/helm-repositories. */
export interface HelmRepositoriesResponse {
  repositories: HelmRepository[];
}

/** The resolved form of a helm-* step as the plan pinned it (manifest.PlannedHelm). Durations are nanoseconds. */
export interface PlannedHelm {
  run_in: string;
  region: string;
  cluster: string;
  namespace: string;
  release: string;
  chart?: string;
  /** spec.HelmChartOCI ("oci"), HelmChartRepo ("repo") or HelmChartLocal ("local"); absent for helm-rollback and helm-uninstall. */
  chart_kind?: string;
  repo?: string;
  version?: string;
  /** The Admin, Helm repository whose credentials the task logs in with; absent when none. */
  repository?: string;
  from?: string;
  from_repo?: string;
  commit?: string;
  values?: string[];
  /** --set keys and values as the plan filled them in. The values are visible in the plan API, so never put a secret in set; the web app shows the keys only. */
  set?: Record<string, string>;
  revision?: number;
  image: string;
  helm_version: string;
  diff_version: string;
  cpu: number;
  memory: number;
  inspect_timeout: number;
  helm_timeout?: number;
  approval_timeout?: number;
  /** "no-changes" or absent (helm-diff only). */
  expect?: string;
}

/** One resource a helm change touches: what helm-diff's report says of it. change is "add", "change" or "remove". */
export interface HelmResource {
  change: string;
  api?: string;
  kind: string;
  namespace?: string;
  name: string;
}

/** What a helm change does: exact counts and, up to a fixed number, the resources. */
export interface HelmSummary {
  add: number;
  change: number;
  remove: number;
  resources?: HelmResource[] | null;
  truncated?: boolean;
}

/** What a helm-* leg shows: no value, manifest or credential. */
export interface HelmView {
  phase: string;
  summary?: HelmSummary;
  cluster: string;
  namespace: string;
  release: string;
  chart?: string;
  version?: string;
  commit?: string;
  from_revision?: number;
  revision?: number;
  approved_by?: string[];
}

/** The fields of a helm-* step in the job definition (spec.HelmStep). Set and values hold placeholders, not filled-in values. */
export interface JobHelmStep {
  cluster: string;
  namespace: string;
  release: string;
  chart?: string;
  repo?: string;
  version?: string;
  values?: string[];
  set?: Record<string, string>;
  revision?: number;
}

/** The resolved form of a k8s-* step as the plan pinned it (manifest.PlannedK8s). Durations are nanoseconds. */
export interface PlannedK8s {
  use: string;
  run_in: string;
  region: string;
  cluster: string;
  namespace: string;
  manifest?: string;
  from_cronjob?: string;
  /** "<kind>/<name>", kind in lower case. */
  workload?: string;
  replicas?: number;
  min?: number;
  max?: number;
  workloads?: string[];
  condition?: string;
  selector?: string;
  manifests?: string;
  kustomize?: boolean;
  allow_prune?: boolean;
  apply_set?: string;
  cronjob?: string;
  /** k8s-cronjob: suspend, resume or trigger. */
  do?: string;
  wait?: boolean;
  from?: string;
  from_repo?: string;
  commit?: string;
  image: string;
  kubectl_version: string;
  cpu: number;
  memory: number;
  inspect_timeout: number;
  timeout: number;
  approval_timeout?: number;
  /** "no-changes" or absent (k8s-apply only). */
  expect?: string;
}

/** One object a k8s-* leg read or changed: kinds, names and numbers only. change is "add", "change", "remove", "prune" or absent. */
export interface K8sObject {
  kind: string;
  name: string;
  namespace?: string;
  change?: string;
  replicas?: number;
  previous?: number;
  ready?: number;
  min?: number;
  max?: number;
  suspend?: boolean;
  status?: string;
}

/** What a k8s-* leg shows: no value, manifest or credential. */
export interface K8sView {
  phase: string;
  use: string;
  cluster: string;
  namespace: string;
  target?: string;
  job?: string;
  add?: number;
  change?: number;
  remove?: number;
  objects?: K8sObject[] | null;
  truncated?: boolean;
  status?: string;
  exit_code?: number | null;
  commit?: string;
  approved_by?: string[];
}

/** The fields of a k8s-* step in the job definition (spec.K8sStep). Names hold placeholders, not filled-in values. */
export interface JobK8sStep {
  cluster: string;
  namespace: string;
  manifest?: string;
  from_cronjob?: string;
  workload?: string;
  workloads?: string[];
  replicas?: number;
  min?: number;
  max?: number;
  condition?: string;
  selector?: string;
  manifests?: string;
  kustomize?: boolean;
  allow_prune?: boolean;
  cronjob?: string;
  do?: string;
  wait?: boolean;
}

/** The node group an eks-nodegroup step sees when its plan was made (manifest.EKSNodegroupState). */
export interface EKSNodegroupState {
  status: string;
  version: string;
  release_version: string;
  min: number;
  max: number;
  desired: number;
}

/** The resolved form of an eks-* step as the plan pinned it (manifest.PlannedEKS). Durations are nanoseconds. */
export interface PlannedEKS {
  /** The run location; region is its region, which is the cluster's region too. */
  run_in: string;
  region: string;
  cluster: string;
  /** The cluster's Kubernetes version, for example "1.30". */
  cluster_version?: string;
  /** eks-nodegroup: the node group, placeholders filled in. */
  nodegroup?: string;
  /** eks-nodegroup: "update-version" or "scale". */
  do?: string;
  /** update-version targets; absent means not given. */
  kubernetes_version?: string;
  release_version?: string;
  /** scale targets; absent means left as it is. */
  min?: number;
  max?: number;
  desired?: number;
  /** The node group as the plan saw it; absent for eks-addon. */
  current?: EKSNodegroupState;
  /** eks-addon: the add-on, the exact version it is updated to, and "none", "preserve" or "overwrite". */
  addon?: string;
  version?: string;
  resolve_conflicts?: string;
  /** The add-on's version as the plan saw it. */
  current_version?: string;
  /** True when the plan found the targets already in place: the step changes nothing. */
  in_place?: boolean;
  /** How long the step waits for its approval; absent when the step has no approve. */
  approval_timeout?: number;
}

/** The fields of an eks-* step in the job definition (spec.EKSStep). Nodegroup, kubernetes_version, release_version, addon and version hold placeholders, not filled-in values. */
export interface JobEKSStep {
  cluster: string;
  nodegroup?: string;
  kubernetes_version?: string;
  release_version?: string;
  addon?: string;
  version?: string;
  /** "none", "preserve" or "overwrite"; absent means "none". */
  resolve_conflicts?: string;
  /** Literal true is required with resolve_conflicts: overwrite. */
  allow_overwrite?: boolean;
}

// ---- Secret references ---------------------------------------------------------------

/** A reference to a secret in AWS Secrets Manager. Yumdrake never holds the value. */
export interface SecretRef {
  id: number;
  /** How job files refer to it; never changes. */
  name: string;
  label: string;
  arn: string;
  created_by: number | null;
  created_by_name: string;
  created_at: string;
  updated_by: number | null;
  updated_by_name: string;
  updated_at: string;
  /** When the value last changed as far as Yumdrake knows; null is unknown (made before this was recorded). */
  value_changed_at: string | null;
  /** "YYYY-MM-DD" (UTC) or null for none. */
  rotate_by: string | null;
  /** Slack channel ("#name") or member ID that is reminded; "" for none. */
  owner: string;
  /** The rotate-by date has passed (UTC). */
  overdue: boolean;
}

/** GET /api/v1/admin/secrets (view_secrets, or manage_secrets which includes it). `account` is "" until YUMDRAKE_SECRETS_ACCOUNT is set. */
export interface SecretsResponse {
  secrets: SecretRef[];
  account: string;
  prefix: string;
}

/** POST /api/v1/admin/secrets: 201 with the SecretRef; a name already taken answers 409. */
export interface CreateSecretRequest {
  name: string;
  label: string;
  arn: string;
  /** "YYYY-MM-DD"; omitted or "" for none. */
  rotate_by?: string;
  /** Slack channel or member ID; omitted or "" for none. */
  owner?: string;
}

/** PATCH /api/v1/admin/secrets/{id}: the name cannot change. rotate_by "" and owner "" clear them; rotated true records now as when the value changed. */
export interface UpdateSecretRequest {
  label?: string;
  arn?: string;
  rotate_by?: string;
  owner?: string;
  rotated?: boolean;
}

// ---- Overview (Plan 9) -------------------------------------------------------

export interface OverviewDay {
  /** "2026-11-28". */
  date: string;
  succeeded: number;
  /** Includes partly succeeded runs. */
  failed: number;
  /** Cancelled and invalidated runs. */
  other: number;
}

export interface OverviewFailingService {
  service: string;
  failures: number;
  common_reason: string;
}

export interface OverviewAttention {
  run_id: number;
  state: RunState;
  job: string;
  environment: string;
  label: string;
  reason: string;
  by: string;
  at: string;
}

export interface OverviewEnvironment {
  environment: string;
  label: string;
  run_id: number | null;
  /** "" (with run_id null) for an environment that never had a run. */
  state: RunState | "";
  job: string;
  at: string | null;
}

/** GET /api/v1/analytics/overview?label=&days=. */
export interface Overview {
  from: string;
  to: string;
  runs: number;
  prev_runs: number;
  /** 0..1, null when no run finished in the period. */
  success_rate: number | null;
  prev_success_rate: number | null;
  median_duration_seconds: number | null;
  prev_median_duration_seconds: number | null;
  waiting_approval: number;
  oldest_waiting: string | null;
  days: OverviewDay[];
  top_failing: OverviewFailingService[];
  attention: OverviewAttention[];
  environments: OverviewEnvironment[];
}

// ---- Step health (GET /api/v1/analytics/step-health/...) ---------------------------

/** The figures of a group of step runs over the period; the same fields on every level. */
export interface StepStats {
  /** Tries of the legs: a leg on try 3 made 3 attempts. */
  attempts: number;
  failed_attempts: number;
  /** 0..1: failed_attempts / attempts. */
  failure_rate: number;
  /** Later tries of a retried step plus failed legs whose next attempt had no change. */
  retried: number;
  passed_on_retry: number;
  /** 0..1, null when nothing was retried. */
  pass_on_retry_rate: number | null;
  /** Taken across the whole group, not combined from its parts. */
  median_seconds: number | null;
  p90_seconds: number | null;
  /** Failed attempts' run time plus retry waits plus the run time of retries that passed. */
  time_lost_seconds: number;
  /** It failed, then passed on a retry with nothing changed. */
  flaky: boolean;
}

/** Failed attempts of one UTC day: those whose step later passed on a retry, and the rest. */
export interface StepDay {
  /** YYYY-MM-DD. */
  date: string;
  failed: number;
  passed_on_retry: number;
}

/** One step type over all its services and jobs (GET .../step-health/types). */
export interface StepTypeRow extends StepStats {
  use: string;
  /** Distinct services; 0 when the step is not run per service. */
  services: number;
  jobs: number;
  /** One entry per day of the period, oldest first. */
  daily: StepDay[];
}

export interface StepTypes {
  from: string;
  to: string;
  /** Sorted by time lost, most first. */
  types: StepTypeRow[];
  daily: StepDay[];
}

export type StepBreakdownBy = "service" | "job";

/** A step type on one service (name "" = not run per service) or one job. */
export interface StepGroupRow extends StepStats {
  name: string;
  last_failure_at: string | null;
}

/** GET .../step-health/breakdown?use=&by=. */
export interface StepBreakdown {
  from: string;
  to: string;
  use: string;
  by: StepBreakdownBy;
  /** The step type as a whole. */
  summary: StepTypeRow;
  /** Sorted by time lost, most first. */
  groups: StepGroupRow[];
}

/** What happened after the failure. "" = not retried. */
export type StepRetryOutcome = "" | "passed_in_run" | "passed" | "failed_again" | "changed";

export type StepRunOutcome = "passed" | "passed_on_retry" | "failed";

/** One run of a step type for one service (GET .../step-health/runs). */
export interface StepRun {
  run_id: number;
  job: string;
  environment: string;
  label: string;
  /** The step's name in the job. */
  step: string;
  service: string;
  try: number;
  /** The leg's final state. */
  state: "failed" | "succeeded";
  outcome: StepRunOutcome;
  /** "" unless the leg failed. */
  failure: string;
  at: string;
  /** The last try; null without a start and an end. */
  duration_seconds: number | null;
  retry: StepRetryOutcome;
  /** The run of the next attempt, for passed, failed_again and changed. */
  retry_run_id: number | null;
}

export interface StepRuns {
  /** Counts every run of the period, not only the ones listed. */
  summary: {
    runs: number;
    failed: number;
    passed_on_retry: number;
    /** The same definition as on the other levels: includes a failure a re-run with nothing changed passed. */
    flaky: boolean;
    median_seconds: number | null;
    p90_seconds: number | null;
  };
  /** Newest first. */
  runs: StepRun[];
}

// ---- Running versions and the service page (Plan 9) -----------------------------

/** One service in one environment, as read from ECS. */
export interface RunningCell {
  state: "ok" | "error" | "absent" | "not_applicable";
  /** "" when ECS runs it but no version could be worked out. */
  version: string;
  /** "family:revision". */
  task_definition: string;
  /** False when no Yumdrake run deployed what is running. */
  by_yumdrake: boolean;
  /** The run that deployed it; 0 when by_yumdrake is false. */
  run_id: number;
  last_deploy_failed: boolean;
  /** Another environment with the same label runs a newer version. */
  behind: boolean;
  /** The AWS error code when state is "error", otherwise "". */
  error: string;
  read_at: string;
}

export interface ServiceEnvironmentRunning {
  environment: string;
  label: string;
  cell: RunningCell;
  /** The run a restore of this service in this environment would start from, if any. */
  restore_from_run_id: number | null;
  /** The folder of that run, for a folder-scoped restore grant; null with restore_from_run_id. */
  restore_from_folder_id: number | null;
  /** Why the cross-account rule refuses the viewer this restore; "" when it does not. Always sent; optional for older fixtures. */
  restore_refusal?: string;
}

export interface ServiceDeployment {
  run_id: number;
  leg_id: number;
  environment: string;
  version: string;
  state: LegState;
  at: string;
  by: string;
}

export interface ServiceConfigItem {
  kind: string;
  name: string;
  destination: string;
  /** The first 12 characters. */
  checksum: string;
}

export interface ServiceConfigChange {
  run_id: number;
  environment: string;
  at: string;
  items: ServiceConfigItem[];
}

/** GET /api/v1/services/{name}. */
export interface ServicePage {
  service: Service;
  environments: ServiceEnvironmentRunning[];
  deployments: ServiceDeployment[];
  config: ServiceConfigChange[];
}

export interface QueueRun {
  id: number;
  job_id: string;
  job_name: string;
  environment: string;
  label: string;
  state: RunState;
  /** In words, for example "waiting for run #41". */
  wait_reason: string;
  /** Parsed from a wait reason of the form "waiting for run #N". */
  blocked_by_run_id: number | null;
  waiting_since: string;
  waited_seconds: number;
  legs_running: number;
  legs_queued: number;
}

export interface QueueLock {
  resource: string;
  run_id: number;
  acquired_at: string;
}

export interface RunnerInfo {
  id: string;
  version: string;
  concurrency: number;
  busy: number;
  started_at: string;
  last_seen_at: string;
}

/** GET /api/v1/queue. */
export interface QueueView {
  runs: QueueRun[];
  locks: QueueLock[];
  runners: RunnerInfo[];
  free_slots: number;
  queued_legs: number;
  oldest_queued_at: string | null;
  runner_gone_after_seconds: number;
}

export interface SyncStatus {
  checked_at: string | null;
  error: string;
  error_at: string | null;
}

export interface SyncJobStatus extends SyncStatus {
  id: number;
  job_id: string;
  title: string;
}

export interface ConnectionHealth {
  kind: "aws" | "github" | "slack";
  name: string;
  last_ok_at: string | null;
  last_error_at: string | null;
  last_error_code: string;
  failing: boolean;
}

export interface HealthCounter {
  hour: number;
  day: number;
}

/** GET /api/v1/system/health (needs manage_connections). */
export interface SystemHealth {
  /** Plain-words problems, in order; empty when healthy. */
  problems: string[];
  runners: RunnerInfo[];
  runner_gone_after_seconds: number;
  queue: {
    queued_legs: number;
    oldest_queued_at: string | null;
    active_runs: number;
  };
  counters: {
    lease_expired: HealthCounter;
    log_persist_failed: HealthCounter;
    sync_failed: HealthCounter;
  };
  sync: { inventory: SyncStatus; jobs: SyncJobStatus[] };
  connections: ConnectionHealth[];
  notifications: {
    pending: number;
    failed_last_day: number;
    oldest_pending_at: string | null;
  };
}

// ---- Triggers ----------------------------------------------------------------------------

export type TriggerState = "off" | "active" | "paused";

/** What one firing of a trigger did. */
export interface TriggerFiring {
  outcome: "created" | "refused" | "skipped";
  reason: string;
  /** What started it: the version, or "webhook". */
  detail: string;
  fired_at: string;
  run_id: number | null;
}

/** GET /api/v1/jobs/{id}/triggers: a trigger of the job's file and whether a person has switched it on. */
export interface Trigger {
  /** The number webhook requests name; null until the trigger has been switched on. */
  id: number | null;
  name: string;
  on: "new-version" | "webhook";
  group: string;
  match: string;
  environment: string;
  label: string;
  secret: string;
  allow_approval: boolean;
  inputs: Record<string, string>;
  state: TriggerState;
  off_reason: string;
  pause_reason: string;
  owner_id: number | null;
  owner_name: string;
  /** Where a webhook trigger takes requests; "" until it is switched on. */
  fire_url: string;
  next_look_at: string | null;
  poll_error: string;
  pending_version: string;
  last_firing: TriggerFiring | null;
  /** The signed-in person may run the job there, so may switch it on. */
  can_enable: boolean;
  /** The signed-in person owns it or may manage schedules there. */
  can_manage: boolean;
}

export interface TriggersResponse {
  triggers: Trigger[];
}

/** One trigger with its last 20 firings, newest first. */
export interface TriggerDetail extends Trigger {
  firings: TriggerFiring[];
}

// ---- Assistant ------------------------------------------------------------

export type AssistantTask = "explain_failure" | "plan_summary" | "ask" | "explain_job" | "explain_sync" | "what_changed" | "explain_stuck" | "check_deploy";

/** A task as the usage ledger records it: a chat task, or one that is asked outside the chat (the weekly digest, the command palette). */
export type AssistantLedgerTask = AssistantTask | "weekly_digest" | "palette_ask";

export interface AssistantPageContext {
  page: "run" | "approval" | "job" | "inventory" | "service" | "overview" | "queue" | "other";
  run_id?: number;
  job_id?: number;
  environment?: string;
  service?: string;
}

export interface AssistantStatus {
  available: boolean;
  enabled: boolean;
  may_use: boolean;
  level: "explain" | "suggest";
  provider: string;
  models: { fast: string; deep: string };
  day_used: number;
  day_cap: number;
  month_exhausted: boolean;
  /** When today's allowance resets (the next local midnight) and when the month's budget does, RFC 3339 in the installation's time zone; "" when the assistant is not configured. */
  day_resets_at: string;
  month_resets_at: string;
  /** Ids of the features an administrator switched off, plus those stopped because a tool they need is off. Always a list. */
  features_off: string[];
}

/** POST /api/v1/assistant/palette: the person's words from the command palette. */
export interface PaletteAskRequest {
  text: string;
}

/** A part of the reading the server did not accept; it is shown, never filled in. field: "input <name>", "group <id>" or "service <group>/<name>". */
export interface PaletteUnresolved {
  field: string;
  value: string;
  reason: string;
}

/** A version for one group and, when not empty, the only services of it to deploy. */
export interface PaletteGroupChoice {
  group: string;
  version: string;
  services: string[];
}

/** A validated reading: a job and environment the person may start, input values the job's rules accept. */
export interface PaletteMatch {
  job_id: string;
  job_title: string;
  environment: string;
  inputs: Record<string, string>;
  selection: PaletteGroupChoice[];
  unresolved: PaletteUnresolved[];
  confidence: number;
}

/** fill: one match, open its run form filled in. choose: one or two matches to pick from. none: message says why. */
export interface PaletteAskResponse {
  outcome: "fill" | "choose" | "none";
  message: string;
  matches: PaletteMatch[];
}

export interface AssistantChatRequest {
  task: AssistantTask;
  message: string;
  context: AssistantPageContext;
  conversation_id?: string;
}

export type AssistantToolStatus = "ok" | "denied" | "policy" | "error";

export interface AssistantCitation {
  n: number;
  handle: string;
  kind: "log" | "config" | "doc" | "run" | "audit" | "job";
  quote: string;
  run_id?: number;
  leg_id?: number;
  seq?: number;
  service?: string;
  file?: string;
  key?: string;
  guide?: string;
  heading?: string;
  audit_id?: number;
  job_id?: number;
}

export interface AssistantCard {
  id: string;
  kind: "run" | "rerun_failed" | "cancel";
  run_id?: number;
  job_id?: number;
  params: Record<string, unknown>;
  reason: string;
}

export type AssistantEvent =
  | { type: "meta"; conversation_id: string; provider: string; model: string; request_id?: string }
  | { type: "tool"; name: string; args: string; status: AssistantToolStatus }
  | { type: "text"; delta: string }
  | { type: "cite"; citation: AssistantCitation }
  | { type: "card"; card: AssistantCard }
  | { type: "risk"; level: "low" | "medium" | "high"; note: string }
  | { type: "usage"; in: number; out: number }
  | { type: "error"; code: string; message: string; provider?: string }
  | { type: "done"; reason: string };

export interface AssistantConversationSummary {
  id: string;
  task: AssistantTask;
  title: string;
  updated_at: string;
  /** Where the first question was asked; absent on conversations listed by an older assistant. */
  context?: AssistantPageContext;
}

export interface AssistantStoredMessage {
  role: "user" | "assistant";
  text: string;
  tools: { name: string; args: string; status: AssistantToolStatus }[];
  citations: AssistantCitation[];
  cards: AssistantCard[];
  risk?: { level: string; note: string };
  /** What an assistant message kept since the panel redesign: its ledger row (to rate it by), the model, the tokens and the seconds of the turn. */
  request_id?: string;
  model?: string;
  units?: number;
  seconds?: number;
}

export interface AssistantConversation extends AssistantConversationSummary {
  context: AssistantPageContext;
  messages: AssistantStoredMessage[];
}

/** What may be sent to the provider for data of one label. */
export interface AssistantLabelPolicy {
  send: "bedrock_only" | "any" | "none";
  redact: boolean;
}

/** Mirror of store.AssistantSettings. */
export interface AssistantSettings {
  enabled: boolean;
  level: "explain" | "suggest";
  provider: "bedrock" | "anthropic" | "openai" | "gemini" | "fake";
  providers: {
    bedrock: { region: string };
    anthropic: { key_secret: string };
    openai: { key_secret: string };
    gemini: { key_secret: string };
  };
  models: { fast: string; deep: string };
  /**
   * Legacy: prices an older version let an administrator type. They are no longer typed or used for anything but a
   * one-time seed of the looked-up prices (AssistantAdminView.prices); the server accepts and keeps them as they are.
   */
  prices: { fast: { in: number; out: number }; deep: { in: number; out: number } };
  policy: { default: AssistantLabelPolicy; labels: Record<string, AssistantLabelPolicy> };
  budget: { monthly_usd: number; daily_units: number; turn_units: number };
  features: AssistantFeatures;
}

/** What an administrator switched off for everyone: feature ids, tool category ids, and single tool names. A category switch never changes tools_off. */
export interface AssistantFeatures {
  off: string[];
  categories_off: string[];
  tools_off: string[];
}

/** A switchable feature and the tools it cannot work without; when one is off the feature is stopped. */
export interface AssistantFeatureEntry {
  id: string;
  needs: string[];
}

/** Tools switched together. */
export interface AssistantToolCategory {
  id: string;
  tools: string[];
}

/** What can be switched; the server serves it so a new feature or category appears without a web change. */
export interface AssistantCatalogue {
  features: AssistantFeatureEntry[];
  categories: AssistantToolCategory[];
}

/** Body of POST /api/v1/admin/assistant/test: the form's provider, deep model and credential field. */
export interface AssistantTestRequest {
  provider: string;
  model: string;
  config?: Record<string, string>;
}

/** How fresh the price of a model is: looked up within 48 hours, older, never looked up, or nothing to pay. */
export type AssistantPriceState = "live" | "stale" | "missing" | "free";

/** What one slot's model costs, in US dollars per million tokens, looked up from a public price list. */
export interface AssistantPriceSlot {
  model: string;
  in: number;
  out: number;
  /** "aws_price_list", "openrouter", "manual" (typed in an older version), "none" (a free provider) or "". */
  source: string;
  /** Bedrock only: "global" or "regional". */
  rate: string;
  state: AssistantPriceState;
  /** When the price was last looked up successfully; null when never. */
  fetched_at: string | null;
  /** Why the last lookup failed, in words; empty when it did not. */
  error: string;
}

export interface AssistantPrices {
  /** When prices were last looked up, successfully or not; null when never. */
  checked_at: string | null;
  fast: AssistantPriceSlot;
  deep: AssistantPriceSlot;
}

/** Who may use the assistant: people who are not disabled, and the groups that give them the right. */
export interface AssistantAccess {
  granted_people: number;
  groups: { group_id: number; name: string; members: number }[];
}

export interface AssistantAdminView {
  settings: AssistantSettings;
  month_used_usd: number;
  env_keys: string[];
  secrets_prefix: string;
  labels: string[];
  prices: AssistantPrices;
  access: AssistantAccess;
  catalogue: AssistantCatalogue;
}

/** One setting a save changed; from is "" for a setting that was not there before. */
export interface AssistantSettingChange {
  field: string;
  from: string;
  to: string;
}

/** GET /api/v1/admin/assistant/changes: the latest saves that changed something, newest first. */
export interface AssistantChangesView {
  items: { at: string; actor: string; changes: AssistantSettingChange[] }[];
}

/** This month's cost projected to its end, per model slot. */
export interface AssistantEstimate {
  total_usd: number;
  slots: { slot: "fast" | "deep"; answers: number; usd: number }[];
}

/** ?period= of the assistant usage screens. */
export type AssistantUsagePeriodKey = "this_month" | "last_month" | "7d" | "30d";

/** Days are "YYYY-MM-DD" in the installation's time zone, both ends inclusive. */
export interface AssistantUsagePeriod {
  key: AssistantUsagePeriodKey;
  from: string;
  to: string;
}

export interface AssistantUsageDay {
  day: string;
  answers: number;
  units: number;
  cost_usd: number;
}

export interface AssistantTaskRow {
  task: AssistantLedgerTask;
  answers: number;
  cost_usd: number;
}

export interface AssistantCardRow {
  kind: "run" | "rerun_failed" | "cancel";
  suggested: number;
  /** Cards a person opened to review. */
  opened: number;
  used: number;
}

/** Use of one model; digests and the palette count as the fast slot. */
export interface AssistantModelRow {
  slot: "fast" | "deep";
  model: string;
  answers: number;
  cost_usd: number;
  units_in: number;
  units_out: number;
}

export interface AssistantPersonRow {
  user_id: number;
  name: string;
  email: string;
  groups: string[];
  answers: number;
  cost_usd: number;
  units_today: number;
  limit_hits: number;
  last_at: string;
}

export interface AssistantGroupRow {
  group_id: number;
  name: string;
  members: number;
  active: number;
  answers: number;
  cost_usd: number;
  limit_hits: number;
  top_task: AssistantLedgerTask | "";
}

export interface AssistantAlert {
  kind: "limit_reached" | "error_burst" | "over_pace" | "price_missing" | "price_stale";
  severity: "warning" | "error";
  user_id?: number;
  name?: string;
  day?: string;
  count?: number;
  projected_usd?: number;
  /** Set on the price alerts: the slot and the model whose price is missing or stale. */
  slot?: "fast" | "deep";
  model?: string;
}

export type AssistantOutcome = "open" | "done" | "error" | "cancelled" | "budget" | "timeout";

/** GET /api/v1/admin/assistant/usage */
export interface AssistantUsageView {
  period: AssistantUsagePeriod;
  monthly_cap_usd: number;
  daily_limit_units: number;
  /** Set for this_month only. */
  projected_usd: number | null;
  totals: {
    answers: number;
    finished: number;
    cost_usd: number;
    units_in: number;
    units_out: number;
    active_people: number;
    granted_people: number;
    cost_per_answer_usd: number;
    units_per_answer: number;
    median_seconds: number;
    p90_seconds: number;
    /** The most units one answer of the period used. */
    max_units_answer: number;
  };
  outcomes: Record<AssistantOutcome, number>;
  days: AssistantUsageDay[];
  tasks: AssistantTaskRow[];
  models: AssistantModelRow[];
  cards: AssistantCardRow[];
  reads: { total: number; logs: number; runs: number; definitions: number; other: number };
  people: AssistantPersonRow[];
  groups: AssistantGroupRow[];
  alerts: AssistantAlert[];
  /** This month's cost projected to its end, whatever the period. */
  estimate: AssistantEstimate;
}

/** GET /api/v1/admin/assistant/usage/people/{id} and .../usage/groups/{id}; member_costs for a group only. */
export interface AssistantSubjectUsageView {
  period: AssistantUsagePeriod;
  days: AssistantUsageDay[];
  tasks: AssistantTaskRow[];
  member_costs?: AssistantPersonRow[];
}

export interface AssistantActivityItem {
  request_id: string;
  user_id: number;
  name: string;
  started_at: string;
  ended_at: string | null;
  task: AssistantLedgerTask;
  provider: string;
  model: string;
  run_id?: number;
  job_id?: number;
  reads: number;
  units: number;
  cost_usd: number;
  outcome: AssistantOutcome;
  card_used: "" | "run" | "rerun_failed" | "cancel";
}

/** GET /api/v1/admin/assistant/activity; next is the ?before= cursor, "" on the last page. */
export interface AssistantActivityView {
  items: AssistantActivityItem[];
  next: string;
}

/** A freeze as a calendar band: from when it was made to when it ended or will expire. */
export interface CalendarFreeze {
  id: number;
  environment: string;
  /** The environment's label in the active inventory; "" when the environment left it. */
  label: string;
  /** Job ids the freeze covers; empty means every job. */
  jobs: string[];
  reason: string;
  created_by_name: string;
  starts_at: string;
  ends_at: string;
  active: boolean;
}

/** One future firing of an active schedule. */
export interface CalendarOccurrence {
  schedule_id: number;
  name: string;
  job_id: string;
  job_title: string;
  environment: string;
  label: string;
  at: string;
  /** The schedule's timing in words, as the schedules list says it. */
  when: string;
}

/** One run created in the range. */
export interface CalendarRun {
  id: number;
  kind: "deploy" | "restore";
  job_id: string;
  job_title: string;
  environment: string;
  label: string;
  state: RunState;
  via: string;
  schedule_id: number | null;
  created_at: string;
  started_at: string | null;
  finished_at: string | null;
}

/** GET /api/v1/calendar?from=&to=&environment=&label= */
export interface CalendarResponse {
  from: string;
  to: string;
  /** Overlap [from, to), oldest start first. */
  freezes: CalendarFreeze[];
  /** In [max(from, now), to), soonest first. */
  occurrences: CalendarOccurrence[];
  /** Created in [from, to), oldest first. */
  runs: CalendarRun[];
  runs_truncated: boolean;
  occurrences_truncated: boolean;
  /** Open spans of enabled change windows overlapping [from, to), clipped, earliest first. Always sent; optional for older fixtures. */
  change_windows?: CalendarChangeWindow[];
  change_windows_truncated?: boolean;
}

/** One open span of a change window, as a calendar band. */
export interface CalendarChangeWindow {
  window_id: number;
  name: string;
  /** "" when the window names a label. */
  environment: string;
  /** "" when the window names an environment. */
  label: string;
  /** The timing in words, such as "Tue-Thu 09:00-16:00 Europe/Berlin". */
  description: string;
  starts_at: string;
  ends_at: string;
}

/** A recurring change window. Exactly one of environment and label is set. */
export interface ChangeWindow {
  id: number;
  name: string;
  environment: string;
  label: string;
  /** 0 (Sunday) to 6 (Saturday). */
  weekdays: number[];
  /** HH:MM */
  start: string;
  /** HH:MM, or 24:00 */
  end: string;
  timezone: string;
  enabled: boolean;
  description: string;
  open_now: boolean;
  /** Null when open now or disabled. */
  next_opens_at: string | null;
  created_by_name: string;
  created_at: string;
  updated_at: string;
}

/** GET /api/v1/change-windows */
export interface ChangeWindowList {
  windows: ChangeWindow[];
}

/** Body of POST /api/v1/admin/change-windows and PUT /api/v1/admin/change-windows/{id}. */
export interface ChangeWindowRequest {
  name: string;
  environment: string;
  label: string;
  weekdays: number[];
  start: string;
  end: string;
  timezone: string;
  enabled: boolean;
}

/** A window named where a status lists it. */
export interface ChangeWindowRef {
  id: number;
  name: string;
  description: string;
}

/** How the change windows stand for one run now. */
export interface ChangeWindowStatus {
  /** At least one enabled window applies to the run's environment or label. */
  governed: boolean;
  /** The run may start now as far as windows go (a window is open, or a confirmed emergency start). */
  open: boolean;
  /** True when the windows are closed and only a confirmed emergency start lets the run through. Always sent; optional for older fixtures. */
  open_by_emergency_start?: boolean;
  /** The earliest the windows can let the run start (latest opening among its closed environments); null when open or when one has no opening within eight days. */
  next_opens_at: string | null;
  windows: ChangeWindowRef[];
}

/** A run's request to start outside its change windows: one person asks, a second confirms. */
export interface EmergencyStart {
  reason: string;
  requested_by_name: string;
  requested_at: string;
  /** "" until confirmed. */
  confirmed_by_name: string;
  confirmed_at: string | null;
}

/** GET /api/v1/calendar/feed: whether the person has a calendar feed link (its token is never shown again). */
export interface CalendarFeedStatus {
  exists: boolean;
  /** Null when there is no link. */
  created_at: string | null;
  /** Null when there is no link or it was never fetched. */
  last_used_at: string | null;
}

/** POST /api/v1/calendar/feed: a new link; the old one, if any, stops working. `url` holds the token and is shown only this once. */
export interface CalendarFeedCreated {
  /** <public URL>/api/v1/ical/<token>.ics, without filters. */
  url: string;
  created_at: string;
}

/** Someone who decided a mid-run approval. */
export interface StepApprovalPerson {
  user_id: number
  email: string
  name: string
}

/** One person's decision on a mid-run approval. */
export interface StepApprovalVote {
  person: StepApprovalPerson
  decision: 'approved' | 'rejected'
  comment: string
  at: string
}

/**
 * An approval asked for in the middle of a run (an approval step, or a step
 * such as terraducktel-apply pausing before its change), as the caller sees it.
 * GET /api/v1/runs/{id}/step-approvals and GET /api/v1/step-approvals return
 * { step_approvals: StepApproval[] }; POST /api/v1/step-approvals/{id}/approve
 * and /reject take { comment } and answer 204; read the list again for the new state.
 */
export interface StepApproval {
  id: number
  run_id: number
  job: string
  environment: string
  step: string
  key: string
  title: string
  summary: string
  link: string
  groups: string[]
  users: string[]
  required: number
  requested_by: string
  requested_at: string
  expires_at: string
  state: 'open' | 'approved' | 'rejected' | 'expired' | 'cancelled'
  decided_at: string | null
  decided_by: StepApprovalPerson[]
  comment: string
  votes: StepApprovalVote[]
  may_decide: boolean
  reason: string
}
