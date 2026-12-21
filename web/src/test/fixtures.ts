// The data behind the mock API. `createMockState()` returns a fresh copy; handlers.ts resets to one
// before every test. The Me presets and `knownPassword` are what tests sign in with.
import type {
  AdminGrant,
  CalendarFeedStatus,
  CalendarResponse,
  AssistantStatus,
  PaletteAskResponse,
  PaletteMatch,
  GeneralSettings,
  AdminGroup,
  AdminUser,
  ApiToken,
  TokenPermissions,
  AuditEntry,
  ApiLogGap,
  ApiLogLine,
  AwsAccount,
  Folder,
  Freeze,
  GithubConnection,
  IdpMapping,
  Inventory,
  JobDetail,
  JobDefinition,
  Me,
  Plan,
  RunDetail,
  Schedule,
  ScheduleFiring,
  Service,
  ServiceSummary,
  SecretRef,
  SecretsResponse,
  SlackSettings,
  SsoSettings,
  HelmRepository,
  HelmSettings,
  K8sView,
  TeamDigests,
  TerragruntSettings,
} from '../api/types'
import type { SnykConnection } from '../features/admin/snykQueries'
import type { TerraDuckTelConnection } from '../features/admin/terraDuckTelQueries'
import { logsFixture, plansFixture, runsFixtureList } from './runFixtures'

export * from './runFixtures'

/** The password every preset person signs in with on the mock server. */
export const knownPassword = 'correct-horse-battery'

// ---- People (what GET /api/v1/me returns) -----------------------------------

/** A global admin: every action everywhere, no grants needed. */
export const adminMe: Me = { id: 1, email: 'dana@example.com', name: 'Dana Levi', admin: true, grants: [], source: 'local' }

/** Signed in with no grants: may only view. */
export const viewerMe: Me = { id: 5, email: 'lior@example.com', name: 'Lior Amar', admin: false, grants: [], source: 'local' }

/** May register jobs and create folders anywhere (manage_jobs, unscoped). */
export const jobManagerMe: Me = {
  id: 6,
  email: 'yael@example.com',
  name: 'Yael Barak',
  admin: false,
  grants: [{ action: 'manage_jobs', label: '', environment: '', folder_id: 0 }],
  source: 'local',
}

/** May manage users, groups, grants, SSO (manage_access). */
export const accessManagerMe: Me = {
  id: 7,
  email: 'ron@example.com',
  name: 'Ron Shapira',
  admin: false,
  grants: [{ action: 'manage_access', label: '', environment: '', folder_id: 0 }],
  source: 'local',
}

/** May manage GitHub connections, AWS accounts and the inventory source (manage_connections). */
export const connectionsManagerMe: Me = {
  id: 8,
  email: 'tamar@example.com',
  name: 'Tamar Golan',
  admin: false,
  grants: [{ action: 'manage_connections', label: '', environment: '', folder_id: 0 }],
  source: 'local',
}

/** May manage secret references (manage_secrets). */
export const secretsManagerMe: Me = {
  id: 11,
  email: 'shir@example.com',
  name: 'Shir Dayan',
  admin: false,
  grants: [{ action: 'manage_secrets', label: '', environment: '', folder_id: 0 }],
  source: 'local',
}

/** May see the Secrets screen but not change it (view_secrets). */
export const secretsViewerMe: Me = {
  id: 12,
  email: 'noa@example.com',
  name: 'Noa Peretz',
  admin: false,
  grants: [{ action: 'view_secrets', label: '', environment: '', folder_id: 0 }],
  source: 'local',
}

/** May see the Inventory screen (view_inventory). */
export const inventoryViewerMe: Me = {
  id: 13,
  email: 'yael@example.com',
  name: 'Yael Barak',
  admin: false,
  grants: [{ action: 'view_inventory', label: '', environment: '', folder_id: 0 }],
  source: 'local',
}

/** May see the Inventory screen and sync it (manage_inventory, which includes view_inventory). */
export const inventoryManagerMe: Me = {
  id: 14,
  email: 'omer@example.com',
  name: 'Omer Katz',
  admin: false,
  grants: [{ action: 'manage_inventory', label: '', environment: '', folder_id: 0 }],
  source: 'local',
}

/** May read the audit log (view_audit). */
export const auditorMe: Me = {
  id: 9,
  email: 'eli@example.com',
  name: 'Eli Navon',
  admin: false,
  grants: [{ action: 'view_audit', label: '', environment: '', folder_id: 0 }],
  source: 'local',
}

/** A QA person with scoped grants: run and view logs in dev only, approve nothing. */
export const qaMe: Me = {
  id: 3,
  email: 'omer@example.com',
  name: 'Omer Katz',
  admin: false,
  grants: [
    { action: 'run', label: 'dev', environment: '', folder_id: 0 },
    { action: 'view_logs', label: 'dev', environment: '', folder_id: 0 },
  ],
  source: 'local',
}

/** May freeze and lift freezes in every environment (freeze, lift_freeze; unscoped). */
export const freezeManagerMe: Me = {
  id: 10,
  email: 'noa@example.com',
  name: 'Noa Peretz',
  admin: false,
  grants: [
    { action: 'freeze', label: '', environment: '', folder_id: 0 },
    { action: 'lift_freeze', label: '', environment: '', folder_id: 0 },
  ],
  source: 'local',
}

/** May freeze and lift freezes only in dev-labelled environments. */
export const devFreezerMe: Me = {
  id: 11,
  email: 'gil@example.com',
  name: 'Gil Harel',
  admin: false,
  grants: [
    { action: 'freeze', label: 'dev', environment: '', folder_id: 0 },
    { action: 'lift_freeze', label: 'dev', environment: '', folder_id: 0 },
  ],
  source: 'local',
}

/** May create and manage schedules, and run jobs, in every environment (manage_schedules, run; unscoped). */
export const scheduleManagerMe: Me = {
  id: 12,
  email: 'maya@example.com',
  name: 'Maya Segal',
  admin: false,
  grants: [
    { action: 'manage_schedules', label: '', environment: '', folder_id: 0 },
    { action: 'run', label: '', environment: '', folder_id: 0 },
  ],
  source: 'local',
}

/** May manage schedules and run jobs only in dev-labelled environments. */
export const devSchedulerMe: Me = {
  id: 13,
  email: 'uri@example.com',
  name: 'Uri Tal',
  admin: false,
  grants: [
    { action: 'manage_schedules', label: 'dev', environment: '', folder_id: 0 },
    { action: 'run', label: 'dev', environment: '', folder_id: 0 },
  ],
  source: 'local',
}

/** Every preset, so the mock server can sign any of them in by email. */
export const mePresets: Me[] = [adminMe, viewerMe, jobManagerMe, accessManagerMe, connectionsManagerMe, secretsViewerMe, inventoryViewerMe, inventoryManagerMe, auditorMe, qaMe, freezeManagerMe, devFreezerMe, scheduleManagerMe, devSchedulerMe]

// ---- Inventory -----------------------------------------------------------------

const t = (iso: string) => iso

export const inventoryFixture: Inventory = {
  commit: 'a1b2c3d4e5f60718293a4b5c6d7e8f9012345678',
  activated_at: t('2026-11-27T08:30:00Z'),
  checked_at: t('2026-11-27T09:00:00Z'),
  sync_error: '',
  sync_error_at: null,
  rejected: {
    commit: 'ffee00112233445566778899aabbccddeeff0011',
    problems: [
      { file: 'services/billing.yaml', line: 14, message: 'ecs_service is required' },
      { file: 'accounts.yaml', line: 0, message: 'environment "hetzner-09" is declared twice' },
    ],
  },
  source: 'accounts:\n  - aws_account: "111111111111"\n    environments: [hetzner-01]\n',
  accounts: [
    { aws_account: '111111111111', name: 'demo-dev', environments: ['hetzner-01', 'hetzner-02', 'hetzner-03'] },
    { aws_account: '222222222222', name: null, environments: ['preprod-01'] },
    { aws_account: '333333333333', name: 'demo-prod', environments: ['prod-01'] },
  ],
  environments: [
    { name: 'hetzner-01', label: 'dev', aws_account: '111111111111', config_fallback: true },
    { name: 'hetzner-02', label: 'dev', aws_account: '111111111111', config_fallback: true },
    { name: 'hetzner-03', label: 'dev', aws_account: '111111111111', config_fallback: true },
    { name: 'preprod-01', label: 'preprod', aws_account: '222222222222', config_fallback: false },
    { name: 'prod-01', label: 'prod', aws_account: '333333333333', config_fallback: false },
  ],
  services: [
    summaryFixture('backend-api', ['hetzner-01', 'hetzner-02', 'hetzner-03', 'preprod-01', 'prod-01']),
    summaryFixture('billing', ['hetzner-01', 'hetzner-02', 'preprod-01', 'prod-01']),
  ],
}

function summaryFixture(name: string, environments: string[]): ServiceSummary {
  const service = serviceFixture(name, environments)
  return { name, environments, file: service.file, blocks: service.environments, source: service.source }
}

function serviceFixture(name: string, environments: string[]): Service {
  const perEnvironment: Service['environments'] = {}
  const yaml = [
    'apiVersion: yumdrake/v1',
    'kind: Service',
    `name: ${name}`,
    'versions:',
    "  pattern: '^\\d+\\.\\d+\\.\\d+$'",
    '  sort: semver',
    '  limit: 20',
    'environments:',
  ]
  environments.forEach((environment) => {
    const ecs = `${name}-${environment}`
    const ecr = `${environment.startsWith('prod') ? '333333333333' : '111111111111'}.dkr.ecr.eu-central-1.amazonaws.com/${name}`
    const envFiles =
      name === 'backend-api'
        ? [
            {
              name: 'backend-api.env',
              source: `example-org/env-config-repo/${environment}/backend-api/backend-api.env`,
              destination: `s3://${environment}-config/env/backend-api/backend-api.env`,
              line: 0,
            },
          ]
        : []
    const tomls =
      name === 'billing'
        ? [
            {
              name: 'billing.toml',
              source: `s3://main-config-bucket/${environment}/billing.toml`,
              destination: `s3://${environment}-config/toml/billing.toml`,
              line: 0,
            },
          ]
        : []
    yaml.push(`  ${environment}:`)
    const line = yaml.length + 1 // the first field, one line below the key
    yaml.push(`    ecs_service: ${ecs}`, `    ecr_repository: ${ecr}`)
    for (const [field, files] of [
      ['env_files', envFiles],
      ['tomls', tomls],
    ] as const) {
      if (files.length === 0) continue
      yaml.push(`    ${field}:`)
      for (const file of files) {
        yaml.push(`      - name: ${file.name}`, `        source: ${file.source}`, `        destination: ${file.destination}`)
        file.line = yaml.length - 2
      }
    }
    perEnvironment[environment] = { ecs_service: ecs, ecr_repository: ecr, env_files: envFiles, tomls, line }
  })
  yaml.push('')
  return {
    file: `services/${name}.yaml`,
    name,
    versions: { pattern: '^\\d+\\.\\d+\\.\\d+$', sort: 'semver', limit: 20 },
    environments: perEnvironment,
    line: 2,
    source: yaml.join('\n'),
  }
}

export const servicesFixture: Service[] = inventoryFixture.services.map((summary) =>
  serviceFixture(summary.name, summary.environments),
)

// ---- Folders and jobs -----------------------------------------------------------

/** A folder as the mock keeps it; job_count_total is counted from the jobs when the list is served. */
export type StoredFolder = Omit<Folder, 'job_count_total'>

export const foldersFixture: StoredFolder[] = [
  { id: 1, name: 'Backend', parent_id: null, path: ['Backend'] },
  { id: 2, name: 'Portal', parent_id: null, path: ['Portal'] },
  { id: 3, name: 'Releases', parent_id: null, path: ['Releases'] },
  { id: 4, name: 'Payments', parent_id: 1, path: ['Backend', 'Payments'] },
  { id: 5, name: 'Archive', parent_id: null, path: ['Archive'] },
]

export function buildJobDefinition(
  id: string,
  title: string,
  groups: NonNullable<JobDefinition['groups']>,
  approvalLabels: string[],
  labels: string[] = ['dev', 'preprod', 'prod'],
): JobDefinition {
  return {
    file: `jobs/${id}.yaml`,
    id,
    title,
    labels,
    labels_line: 4,
    groups,
    approval: approvalLabels.length > 0 ? { labels: approvalLabels, expires: 4 * 3600 * 1e9, slack: '', line: 9 } : null,
    slack_channel: '#deployments',
    steps: [
      { name: 'copy-config', use: 'copy-config', group: groups[0]?.id ?? '', max_parallel: 4, timeout: 0, needs: [], line: 14 },
      {
        name: 'deploy',
        use: 'ecs-deploy',
        group: groups[0]?.id ?? '',
        max_parallel: 0,
        timeout: 600 * 1e9,
        needs: [{ step: 'copy-config', scope: 'service', line: 19 }],
        line: 17,
      },
    ],
  }
}

const backendDefinition = buildJobDefinition(
  'deploy-backend',
  'Backend and microservices',
  [{ id: 'backends', label: 'Backend services', services: ['backend-api'], needs_version: true, line: 6 }],
  ['prod'],
)
const billingDefinition = buildJobDefinition(
  'deploy-billing',
  'Billing service only',
  [{ id: 'billing', label: 'billing', services: ['billing'], needs_version: true, line: 6 }],
  [],
)
const portalDefinition = buildJobDefinition(
  'deploy-portal',
  'Portal services',
  [{ id: 'portal', label: 'Portal services', services: ['backend-api', 'billing'], needs_version: true, line: 6 }],
  [],
  ['dev', 'preprod'], // not allowed in prod, so the freeze form leaves it out there
)

/** A job file as it would sit in git, written from the definition so the two agree. */
function jobYaml(definition: JobDefinition): string {
  const groups = (definition.groups ?? []).flatMap((group) => [
    `  ${group.id}:`,
    `    label: ${group.label}`,
    `    services: [${(group.services ?? []).join(', ')}]`,
  ])
  const approval = definition.approval ? ['approval:', '  when:', `    labels: [${(definition.approval.labels ?? []).join(', ')}]`] : []
  return [
    'apiVersion: yumdrake/v1',
    'kind: Job',
    `job: ${definition.id}`,
    `title: "${definition.title}"`,
    '',
    'environment:',
    `  labels: [${(definition.labels ?? []).join(', ')}]`,
    '',
    'groups:',
    ...groups,
    '',
    ...approval,
    '',
  ].join('\n')
}

const recent = t('2026-11-27T09:00:00Z')

/** A job as the mock keeps it; the list counts (services, approval labels) are derived from the definition when it is served. */
export type StoredJob = Omit<JobDetail, 'services' | 'approval_labels' | 'labels'>

export const jobsFixture: StoredJob[] = [
  {
    id: 1,
    job_id: 'deploy-backend',
    title: 'Backend and microservices',
    folder_id: 1,
    folder: 'Backend',
    repo: 'example-org/deploy-jobs',
    branch: 'main',
    path: 'jobs/deploy-backend.yaml',
    runnable: true,
    commit: '1111111111111111111111111111111111111111',
    synced_at: t('2026-11-27T08:30:00Z'),
    checked_at: recent,
    problem_count: 0,
    pending_folder: '',
    sync_error: '',
    sync_error_at: null,
    definition: backendDefinition,
    source: jobYaml(backendDefinition),
    problems: [],
    problems_commit: '',
  },
  {
    id: 2,
    job_id: 'deploy-billing',
    title: 'Billing service only',
    folder_id: 4,
    folder: 'Backend/Payments',
    repo: 'example-org/deploy-jobs',
    branch: 'main',
    path: 'jobs/deploy-billing.yaml',
    runnable: true,
    commit: '2222222222222222222222222222222222222222',
    synced_at: t('2026-11-27T08:30:00Z'),
    checked_at: recent,
    problem_count: 0,
    pending_folder: '',
    sync_error: '',
    sync_error_at: null,
    definition: billingDefinition,
    source: jobYaml(billingDefinition),
    problems: [],
    problems_commit: '',
  },
  {
    // A newer commit has problems; the last good definition is still in use, so the job stays runnable.
    id: 3,
    job_id: 'deploy-portal',
    title: 'Portal services',
    folder_id: 2,
    folder: 'Portal',
    repo: 'example-org/portal',
    branch: 'main',
    path: 'deploy/yumdrake.yaml',
    runnable: true,
    commit: '3333333333333333333333333333333333333333',
    synced_at: t('2026-11-26T16:10:00Z'),
    checked_at: recent,
    problem_count: 2,
    pending_folder: '',
    sync_error: '',
    sync_error_at: null,
    definition: portalDefinition,
    source: jobYaml(portalDefinition),
    problems: [
      { file: 'deploy/yumdrake.yaml', line: 17, message: 'step "deploy" needs "copy-configs", which does not exist' },
      { file: 'deploy/yumdrake.yaml', line: 23, message: 'group "portal-web" is not defined' },
    ],
    problems_commit: '4444444444444444444444444444444444444444',
  },
  {
    // Never read successfully: no definition, so it cannot be started; the reason is the sync error.
    id: 4,
    job_id: 'release-platform',
    title: '',
    folder_id: 3,
    folder: 'Releases',
    repo: 'example-org/platform',
    branch: 'main',
    path: 'release/yumdrake.yaml',
    runnable: false,
    commit: '',
    synced_at: null,
    checked_at: recent,
    problem_count: 0,
    pending_folder: '',
    sync_error: 'repository example-org/platform was not found or the connection has no access to it',
    sync_error_at: recent,
    definition: null,
    source: '',
    problems: [],
    problems_commit: '',
  },
]

// ---- Access ----------------------------------------------------------------------

export const groupsFixture: AdminGroup[] = [
  { id: 1, name: 'Administrators', admin: true, member_count: 1 },
  { id: 2, name: 'QA', admin: false, member_count: 2 },
]

export const usersFixture: AdminUser[] = [
  {
    id: 1,
    email: 'dana@example.com',
    name: 'Dana Levi',
    source: 'saml',
    disabled: false,
    groups: [{ id: 1, name: 'Administrators', source: 'manual' }],
    last_sign_in_at: t('2026-11-27T08:41:00Z'),
    created_at: t('2026-10-01T10:00:00Z'),
  },
  {
    id: 3,
    email: 'omer@example.com',
    name: 'Omer Katz',
    source: 'saml',
    disabled: false,
    groups: [{ id: 2, name: 'QA', source: 'manual' }],
    last_sign_in_at: t('2026-11-27T11:20:00Z'),
    created_at: t('2026-10-02T10:00:00Z'),
  },
  {
    id: 4,
    email: 'ci-pipeline@example.com',
    name: 'ci-pipeline',
    source: 'service',
    disabled: false,
    groups: [{ id: 2, name: 'QA', source: 'manual' }],
    last_sign_in_at: null,
    created_at: t('2026-10-05T10:00:00Z'),
  },
]

// Everyone the Me presets stand for is also a row here, so the Users screen can show them.
const presetUsers: AdminUser[] = [viewerMe, jobManagerMe, accessManagerMe, connectionsManagerMe, auditorMe].map((me) => ({
  id: me.id,
  email: me.email,
  name: me.name,
  source: 'saml',
  disabled: false,
  // Lior is in QA only through single sign-on; the other people have no groups.
  groups: me.id === viewerMe.id ? [{ id: 2, name: 'QA', source: 'idp' }] : [],
  last_sign_in_at: null,
  created_at: t('2026-10-06T10:00:00Z'),
}))
usersFixture.push(...presetUsers)

export const grantsFixture: AdminGrant[] = [
  { id: 1, group_id: 2, action: 'run', label: 'dev', environment: '', folder_id: 0 },
  { id: 2, group_id: 2, action: 'view_logs', label: 'dev', environment: '', folder_id: 0 },
  { id: 3, group_id: 2, action: 'approve', label: 'preprod', environment: '', folder_id: 2 },
]

export const mappingsFixture: IdpMapping[] = [
  { idp_group: 'eng-devops', group_id: 1 },
  { idp_group: 'eng-qa', group_id: 2 },
]

export const auditFixture: AuditEntry[] = [
  {
    id: 5,
    at: t('2026-11-27T11:20:00Z'),
    actor: 'omer@example.com',
    actor_id: 3,
    action: 'auth.login',
    target_type: 'user',
    target_id: '3',
    detail: { via: 'saml' },
  },
  {
    id: 4,
    at: t('2026-11-27T09:10:00Z'),
    actor: 'dana@example.com',
    actor_id: 1,
    action: 'grant.create',
    target_type: 'grant',
    target_id: '3',
    detail: { group: 'QA', action: 'approve', label: 'preprod' },
  },
  {
    id: 3,
    at: t('2026-11-27T08:45:00Z'),
    actor: 'dana@example.com',
    actor_id: 1,
    action: 'job.register',
    target_type: 'job',
    target_id: '3',
    detail: { repo: 'example-org/portal', path: 'deploy/yumdrake.yaml' },
  },
  {
    id: 2,
    at: t('2026-11-26T17:00:00Z'),
    actor: 'dana@example.com',
    actor_id: 1,
    action: 'connection.create',
    target_type: 'github_connection',
    target_id: '1',
    detail: { owner: 'example-org', method: 'app' },
  },
  {
    id: 1,
    at: t('2026-11-26T16:30:00Z'),
    actor: 'system',
    actor_id: null,
    action: 'inventory.sync',
    target_type: 'inventory',
    target_id: '',
    detail: { commit: 'a1b2c3d4e5f6' },
  },
]

export const githubConnectionsFixture: GithubConnection[] = [
  { id: 1, owner: 'example-org', method: 'app', app_id: 123456, installation_id: 7890123, created_at: t('2026-10-01T10:30:00Z'), version: 1 },
  { id: 2, owner: 'example-labs', method: 'token', app_id: 0, installation_id: 0, created_at: t('2026-10-12T14:00:00Z'), version: 1 },
]

/** A Snyk connection as the API shows a configured one; the mock starts without one. */
export const snykConnectionFixture: Extract<SnykConnection, { configured: true }> = {
  configured: true,
  region: 'eu',
  org_id: '0f8a5c1e-2b7d-4c3a-9e11-5d6a7b8c9d00',
  token_hint: 'k3Zq',
  version: 1,
  created_at: t('2026-12-10T09:00:00Z'),
  updated_at: t('2026-12-10T09:00:00Z'),
}

export const terraDuckTelConnectionsFixture: TerraDuckTelConnection[] = [
  {
    id: 1,
    name: 'tdt-prod',
    url: 'https://tdt.example.com',
    key_hint: 'x7Qa',
    allowed_labels: ['prod', 'staging'],
    plan_timeout_seconds: 1800,
    approval_timeout_seconds: 86400,
    apply_timeout_seconds: 3600,
    version: 1,
    created_at: t('2026-11-20T09:00:00Z'),
    updated_at: t('2026-11-20T09:00:00Z'),
  },
  {
    id: 2,
    name: 'tdt-lab',
    url: 'http://localhost:8080',
    key_hint: 'M2PD',
    allowed_labels: [],
    plan_timeout_seconds: 900,
    approval_timeout_seconds: 3600,
    apply_timeout_seconds: 1800,
    version: 1,
    created_at: t('2026-11-22T14:00:00Z'),
    updated_at: t('2026-11-22T14:00:00Z'),
  },
]

export const awsAccountsFixture: AwsAccount[] = [
  {
    id: 1,
    name: 'Development',
    account_id: '111111111111',
    discovery: { method: 'role', role_arn: 'arn:aws:iam::111111111111:role/yumdrake-discovery', external_id: 'yumdrake-dev', access_key_id_last4: '' },
    deploy: { method: 'role', role_arn: 'arn:aws:iam::111111111111:role/yumdrake-deploy', external_id: 'yumdrake-dev', access_key_id_last4: '' },
    environments: ['hetzner-01', 'hetzner-02', 'hetzner-03'],
    created_at: t('2026-10-02T09:00:00Z'),
    version: 1,
  },
  {
    id: 2,
    name: 'Production',
    account_id: '333333333333',
    discovery: { method: 'key', role_arn: '', external_id: '', access_key_id_last4: 'Q7XA' },
    deploy: { method: 'key', role_arn: '', external_id: '', access_key_id_last4: 'M2PD' },
    environments: ['prod-01'],
    created_at: t('2026-10-03T09:00:00Z'),
    version: 1,
  },
]

export const ssoFixture: SsoSettings = {
  enabled: true,
  idp_metadata_xml: '<EntityDescriptor entityID="https://idp.example.com/metadata"></EntityDescriptor>',
  entity_id: 'https://yumdrake.example.com/saml/metadata',
  groups_attribute: 'groups',
  email_attribute: '',
  name_attribute: 'displayName',
  acs_url: 'https://yumdrake.example.com/saml/acs',
  metadata_url: 'https://yumdrake.example.com/saml/metadata',
  entity_id_default: 'https://yumdrake.example.com/saml/metadata',
}

const fullToken = { access: 'full' as const, read_only: false, grants: [] }

export const tokensFixture: Record<number, ApiToken[]> = {
  1: [
    {
      id: 1,
      name: 'laptop cli',
      created_at: t('2026-11-01T10:00:00Z'),
      expires_at: t('2027-01-30T10:00:00Z'),
      last_used_at: t('2026-11-26T12:00:00Z'),
      ...fullToken,
    },
  ],
  3: [
    {
      id: 2,
      name: 'omer laptop',
      created_at: t('2026-11-05T10:00:00Z'),
      expires_at: t('2027-02-03T10:00:00Z'),
      last_used_at: null,
      access: 'limited',
      read_only: false,
      grants: [{ action: 'run', label: 'dev', environment: '', folder_id: 0 }],
    },
  ],
  4: [
    { id: 3, name: 'ci deploy', created_at: t('2026-11-10T10:00:00Z'), expires_at: null, last_used_at: t('2026-11-27T11:50:00Z'), access: 'limited', read_only: false, grants: [] },
    { id: 4, name: 'old pipeline', created_at: t('2026-06-01T10:00:00Z'), expires_at: t('2026-09-01T10:00:00Z'), last_used_at: t('2026-08-30T10:00:00Z'), ...fullToken },
  ],
}

// ---- Freezes and Slack (Plan 7) ----------------------------------------------------------------

/** One active freeze (every job in prod-01) and one that has ended (a database migration of the billing job in preprod-01). */
export const freezesFixture: Freeze[] = [
  {
    id: 1,
    environment: 'prod-01',
    jobs: [],
    reason: 'Quarter-end change freeze',
    created_by_name: 'Dana Levi',
    created_at: t('2026-11-26T09:00:00Z'),
    expires_at: t('2026-11-30T18:00:00Z'),
    ended_at: null,
    ended_by_name: '',
  },
  {
    id: 2,
    environment: 'preprod-01',
    jobs: ['deploy-billing'],
    reason: 'Database migration',
    created_by_name: 'Ron Shapira',
    created_at: t('2026-11-25T08:00:00Z'),
    expires_at: t('2026-11-25T20:00:00Z'),
    ended_at: t('2026-11-25T14:30:00Z'),
    ended_by_name: 'Ron Shapira',
  },
]

const firing = (outcome: ScheduleFiring['outcome'], reason: string, firedAt: string, runId: number | null): ScheduleFiring => ({
  outcome,
  reason,
  fired_at: firedAt,
  run_id: runId,
})

export const scheduleFiringsFixture: Record<number, ScheduleFiring[]> = {
  1: [
    firing('created', '', t('2026-11-26T19:00:02Z'), 104),
    firing('skipped', 'previous run still open', t('2026-11-25T19:00:01Z'), null),
  ],
  2: [],
  3: [firing('refused', 'the owner is disabled', t('2026-11-26T21:00:03Z'), null)],
}

/** Three schedules: an active weekly one with a run, an upcoming one-off, and a paused one whose owner was disabled. */
export const schedulesFixture: Omit<Schedule, 'can_manage'>[] = [
  {
    id: 1,
    name: 'Weekday evening backend',
    job_id: 'deploy-backend',
    job_title: 'Backend and microservices',
    environment: 'hetzner-01',
    label: 'dev',
    selection: { backends: { version: '1.9.4', services: { 'backend-api': '' } } },
    kind: 'weekly',
    weekdays: [1, 2, 3, 4, 5],
    time: '20:00',
    once_at: null,
    timezone: 'Europe/Berlin',
    when: 'Mon-Fri 20:00 Europe/Berlin',
    state: 'active',
    pause_reason: '',
    owner_id: 1,
    owner_name: 'Dana Levi',
    next_fire_at: t('2026-11-27T19:00:00Z'),
    last_firing: scheduleFiringsFixture[1]![0]!,
  },
  {
    id: 2,
    name: 'Thursday release',
    job_id: 'deploy-billing',
    job_title: 'Billing service only',
    environment: 'preprod-01',
    label: 'preprod',
    selection: { billing: { version: '1.9.3', services: { billing: '' } } },
    kind: 'once',
    weekdays: [],
    time: '',
    once_at: t('2026-12-03T21:00:00Z'),
    timezone: 'Europe/Berlin',
    when: 'Once, Thu 3 Dec 22:00 Europe/Berlin',
    state: 'active',
    pause_reason: '',
    owner_id: 7,
    owner_name: 'Ron Shapira',
    next_fire_at: t('2026-12-03T21:00:00Z'),
    last_firing: null,
  },
  {
    id: 3,
    name: 'Stop dev at night',
    job_id: 'deploy-portal',
    job_title: 'Portal services',
    environment: 'hetzner-02',
    label: 'dev',
    selection: { portal: { version: '1.9.4', services: { 'backend-api': '', billing: '' } } },
    kind: 'weekly',
    weekdays: [1, 2, 3, 4, 5],
    time: '22:00',
    once_at: null,
    timezone: 'UTC',
    when: 'Mon-Fri 22:00 UTC',
    state: 'paused',
    pause_reason: 'owner disabled',
    owner_id: 9,
    owner_name: 'Eli Navon',
    next_fire_at: t('2026-11-27T22:00:00Z'),
    last_firing: scheduleFiringsFixture[3]![0]!,
  },
]

export const digestsFixture: TeamDigests = {
  assistant_available: true,
  teams: [
    {
      channel: '#payments',
      configured: true,
      enabled: true,
      weekday: 1,
      local_time: '09:00',
      timezone: 'Europe/Berlin',
      use_assistant: true,
      webhook_url: '',
      webhook_secret: '',
      updated_by_name: 'Dana Levi',
      updated_at: '2026-11-20T10:00:00Z',
      next_at: '2026-12-14T08:00:00Z',
      last_send: { due_at: '2026-12-07T08:00:00Z', state: 'queued', summary_by: 'assistant', fallback_reason: '', finished_at: null },
    },
    {
      channel: '#web',
      configured: false,
      enabled: false,
      weekday: 1,
      local_time: '09:00',
      timezone: 'UTC',
      use_assistant: true,
      webhook_url: '',
      webhook_secret: '',
      updated_by_name: '',
      updated_at: null,
      next_at: null,
      last_send: null,
    },
  ],
}

export const slackFixture: SlackSettings = { token_set: true, set_at: t('2026-11-20T10:00:00Z'), set_by_name: 'Dana Levi' }

export const generalFixture: GeneralSettings = { week_start: 'sunday', default_timezone: 'UTC', default_job_repo: '', default_job_branch: '' }

/** Terragrunt settings never saved: no image yet, the defaults of the server. */
export const terragruntFixture: TerragruntSettings = {
  image: '',
  other_images: [],
  run_locations: [],
  plan_timeout_seconds: 1800,
  approval_timeout_seconds: 86400,
  apply_timeout_seconds: 3600,
  max_parallelism: 4,
  plan_retention: 'run',
}

/** Helm settings never saved: no image yet, no clusters, the defaults of the server. */
export const helmFixture: HelmSettings = {
  image: '',
  helm_version: '',
  diff_version: '',
  kubectl_version: '',
  clusters: [],
  diff_timeout_seconds: 900,
  approval_timeout_seconds: 86400,
  helm_timeout_seconds: 600,
}

/** A k8s-apply leg waiting for its approval: counts, a few objects and the commit of the folder. */
export const k8sViewFixture: K8sView = {
  phase: 'awaiting_approval',
  use: 'k8s-apply',
  cluster: 'prod-cluster',
  namespace: 'shop',
  target: 'manifests: deploy/manifests',
  add: 1,
  change: 1,
  remove: 0,
  objects: [
    { kind: 'Deployment', name: 'api', namespace: 'shop', change: 'change', replicas: 3 },
    { kind: 'Service', name: 'api', namespace: 'shop', change: 'add' },
  ],
  commit: '0123456789abcdef0123',
}

export const helmRepositoriesFixture: HelmRepository[] = []

/** What the mock says about the assistant by default: not configured, so no screen draws it. */
export const assistantStatusFixture: AssistantStatus = {
  available: false,
  enabled: false,
  may_use: false,
  level: 'explain',
  provider: '',
  models: { fast: '', deep: '' },
  day_used: 0,
  day_cap: 0,
  month_exhausted: false,
  day_resets_at: '',
  month_resets_at: '',
  features_off: [],
}

/** The palette's default answer: one reading, deploy-web in qa, ready to fill the run form. */
export const paletteFillFixture: PaletteAskResponse = {
  outcome: 'fill',
  message: '',
  matches: [
    {
      job_id: 'deploy-web',
      job_title: 'Deploy web',
      environment: 'qa',
      inputs: { ticket: 'OPS-12' },
      selection: [{ group: 'apps', version: '1.4.2', services: [] }],
      unresolved: [],
      confidence: 0.92,
    },
  ],
}

/** Two readings to pick from. */
export const paletteChooseFixture: PaletteAskResponse = {
  outcome: 'choose',
  message: '',
  matches: [
    { ...(paletteFillFixture.matches[0] as PaletteMatch), confidence: 0.55 },
    {
      job_id: 'deploy-web',
      job_title: 'Deploy web',
      environment: 'staging',
      inputs: { ticket: 'OPS-12' },
      selection: [{ group: 'apps', version: '1.4.2', services: [] }],
      unresolved: [],
      confidence: 0.45,
    },
  ],
}

/** No reading: the message says why. */
export const paletteNoneFixture: PaletteAskResponse = {
  outcome: 'none',
  message: 'I could not tell which job you mean.',
  matches: [],
}

/** The AWS account the mock orchestrator runs in, and where secret values must live. */
export const secretsAccountFixture = '111122223333'

export const secretsFixture: SecretRef[] = [
  {
    id: 1,
    name: 'db_password',
    label: 'Production database password',
    arn: 'arn:aws:secretsmanager:eu-west-1:111122223333:secret:yumdrake-jobs/db/password-AbC123',
    created_by: 1,
    created_by_name: 'Dana Levi',
    created_at: t('2026-11-20T10:00:00Z'),
    updated_by: 1,
    updated_by_name: 'Dana Levi',
    updated_at: t('2026-11-21T10:00:00Z'),
    value_changed_at: t('2026-11-20T10:00:00Z'),
    rotate_by: '2026-12-01',
    owner: '#team-payments',
    overdue: true,
  },
  {
    id: 2,
    name: 'slack_webhook',
    label: 'Release channel webhook',
    arn: 'arn:aws:secretsmanager:eu-west-1:111122223333:secret:yumdrake-jobs/slack-ZzY987',
    created_by: 1,
    created_by_name: 'Dana Levi',
    created_at: t('2026-11-22T10:00:00Z'),
    updated_by: 1,
    updated_by_name: 'Dana Levi',
    updated_at: t('2026-11-22T10:00:00Z'),
    value_changed_at: null,
    rotate_by: null,
    owner: '',
    overdue: false,
  },
]

// ---- The mutable state of the mock server ------------------------------------------

export interface PendingDevice {
  userCode: string
  confirmedBy: Me | null
  tokenIssued: boolean
  /** Who started the sign-in, as the server recorded it; empty means unknown. */
  requestedFrom: string
  userAgent: string
  /** Milliseconds since the epoch. */
  startedAt: number
  /** What the person chose when confirming; the token minted afterwards carries it. */
  permissions?: TokenPermissions
}

/** The calendar feed link the mock server makes; its token is shown only in the POST answer. */
export const calendarFeedUrl = `https://yumdrake.example/api/v1/ical/ycal_${'A'.repeat(43)}.ics`

/** When the mock server says the calendar feed link was made. */
export const calendarFeedCreatedAt = '2026-11-27T12:00:00Z'

/** The calendar feed state before anyone makes a link. */
export const calendarFeedFixture: CalendarFeedStatus = { exists: false, created_at: null, last_used_at: null }

/**
 * What GET /api/v1/calendar knows; the mock keeps the items in the asked range and filters. Times sit around
 * Fri 27 Nov 2026 08:00Z, the clock the calendar tests fake.
 */
export const calendarFixture: CalendarResponse = {
  from: '',
  to: '',
  freezes: [
    {
      id: 1,
      environment: 'prod-01',
      label: 'prod',
      jobs: [],
      reason: 'Quarter-end change freeze',
      created_by_name: 'Dana Levi',
      starts_at: t('2026-11-26T09:00:00Z'),
      ends_at: t('2026-11-30T18:00:00Z'),
      active: true,
    },
    {
      id: 2,
      environment: 'preprod-01',
      label: 'preprod',
      jobs: ['deploy-billing'],
      reason: 'Database migration',
      created_by_name: 'Ron Shapira',
      starts_at: t('2026-11-25T08:00:00Z'),
      ends_at: t('2026-11-25T14:30:00Z'),
      active: false,
    },
  ],
  occurrences: [
    ['2026-11-27T19:00:00Z', '2026-11-30T19:00:00Z', '2026-12-01T19:00:00Z'].map((at) => ({
      schedule_id: 1,
      name: 'Weekday evening backend',
      job_id: 'deploy-backend',
      job_title: 'Backend and microservices',
      environment: 'hetzner-01',
      label: 'dev',
      at: t(at),
      when: 'Mon–Fri at 20:00 · Berlin',
    })),
    [
      {
        schedule_id: 2,
        name: 'Thursday release',
        job_id: 'deploy-billing',
        job_title: 'Billing service only',
        environment: 'preprod-01',
        label: 'preprod',
        at: t('2026-12-03T21:00:00Z'),
        when: 'Thu at 22:00 · Berlin',
      },
    ],
  ].flat(),
  runs: [
    {
      id: 105,
      kind: 'deploy',
      job_id: 'deploy-billing',
      job_title: 'Billing service only',
      environment: 'prod-01',
      label: 'prod',
      state: 'failed',
      via: 'web',
      schedule_id: null,
      created_at: t('2026-11-24T10:15:00Z'),
      started_at: t('2026-11-24T10:16:00Z'),
      finished_at: t('2026-11-24T10:30:00Z'),
    },
    {
      id: 104,
      kind: 'deploy',
      job_id: 'deploy-backend',
      job_title: 'Backend and microservices',
      environment: 'hetzner-01',
      label: 'dev',
      state: 'succeeded',
      via: 'schedule',
      schedule_id: 1,
      created_at: t('2026-11-26T19:00:05Z'),
      started_at: t('2026-11-26T19:00:10Z'),
      finished_at: t('2026-11-26T19:12:00Z'),
    },
    {
      id: 106,
      kind: 'deploy',
      job_id: 'deploy-billing',
      job_title: 'Billing service only',
      environment: 'preprod-01',
      label: 'preprod',
      state: 'running',
      via: 'cli',
      schedule_id: null,
      created_at: t('2026-11-27T07:30:00Z'),
      started_at: t('2026-11-27T07:31:00Z'),
      finished_at: null,
    },
  ],
  runs_truncated: false,
  occurrences_truncated: false,
}

export interface MockState {
  /** The person the mock server believes is signed in (the session cookie's stand-in); null when signed out. */
  session: Me | null
  inventory: Inventory
  inventorySource: { repo: string; branch: string; path: string }
  services: Service[]
  folders: StoredFolder[]
  jobs: StoredJob[]
  users: AdminUser[]
  groups: AdminGroup[]
  grants: AdminGrant[]
  mappings: IdpMapping[]
  audit: AuditEntry[]
  githubConnections: GithubConnection[]
  terraDuckTelConnections: TerraDuckTelConnection[]
  /** The one Snyk connection, or the not-configured answer. */
  snykConnection: SnykConnection
  awsAccounts: AwsAccount[]
  sso: SsoSettings
  tokens: Record<number, ApiToken[]>
  /** Every run in full; the list and the stream views are derived from these. */
  runs: RunDetail[]
  /** The redacted manifest of each run, by run id; a run without one answers 404 on /plan. */
  plans: Record<number, Plan>
  /** The log of each run, by run id (any order; the mock sorts by time, leg and seq when it serves them). */
  logs: Record<number, ApiLogLine[]>
  /** Holes the mock reports in a run's log, by run id. */
  logGaps: Record<number, ApiLogGap[]>
  freezes: Freeze[]
  /** Everything GET /api/v1/calendar can answer with; from and to are set per request. */
  calendar: CalendarResponse
  /** The person's calendar feed link: whether there is one and when it was made and last fetched. */
  calendarFeed: CalendarFeedStatus
  /** Schedules without can_manage, which the server works out for whoever asks. */
  schedules: Omit<Schedule, 'can_manage'>[]
  /** The firings of each schedule, newest first. */
  scheduleFirings: Record<number, ScheduleFiring[]>
  slack: SlackSettings
  general: GeneralSettings
  terragrunt: TerragruntSettings
  helm: HelmSettings
  helmRepositories: HelmRepository[]
  /** The answer of GET /api/v1/assistant/status; a test sets it to turn the assistant on. */
  assistantStatus: AssistantStatus
  secrets: SecretRef[]
  /** The account and name prefix the server reports for secret references; "" account means not configured. */
  secretsSettings: Pick<SecretsResponse, 'account' | 'prefix'>
  devices: Record<string, PendingDevice>
  /** The weekly digest of each team, and whether the assistant can write them. */
  digests: TeamDigests
  nextId: Record<string, number>
}

export function createMockState(): MockState {
  return structuredClone({
    session: adminMe as Me | null,
    inventory: inventoryFixture,
    inventorySource: { repo: 'example-org/deploy-config', branch: 'main', path: 'inventory' },
    services: servicesFixture,
    folders: foldersFixture,
    jobs: jobsFixture,
    users: usersFixture,
    groups: groupsFixture,
    grants: grantsFixture,
    mappings: mappingsFixture,
    audit: auditFixture,
    githubConnections: githubConnectionsFixture,
    terraDuckTelConnections: terraDuckTelConnectionsFixture,
    snykConnection: { configured: false } as SnykConnection,
    awsAccounts: awsAccountsFixture,
    sso: ssoFixture,
    tokens: tokensFixture,
    runs: runsFixtureList,
    plans: plansFixture,
    logs: logsFixture,
    logGaps: {},
    freezes: freezesFixture,
    calendar: calendarFixture,
    calendarFeed: calendarFeedFixture,
    schedules: schedulesFixture,
    scheduleFirings: scheduleFiringsFixture,
    slack: slackFixture,
    general: generalFixture,
    terragrunt: structuredClone(terragruntFixture),
    helm: structuredClone(helmFixture),
    helmRepositories: structuredClone(helmRepositoriesFixture),
    assistantStatus: assistantStatusFixture,
    secrets: secretsFixture,
    secretsSettings: { account: secretsAccountFixture, prefix: 'yumdrake-jobs/' },
    devices: {},
    digests: digestsFixture,
    nextId: { folder: 6, job: 5, user: 10, group: 3, grant: 4, audit: 6, connection: 3, aws: 3, token: 5, run: 110, freeze: 3, secret: 3, schedule: 4 },
  })
}
