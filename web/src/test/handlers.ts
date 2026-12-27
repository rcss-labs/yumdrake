// A complete in-memory stand-in for the Yumdrake API, for tests. It answers every route of the contract,
// enforces permissions the way the server does (401 when signed out, 403 when the grant is missing) and
// keeps state that changes as tests create, update and delete things. Everything resets before each test.
//
// Helpers for tests (all re-exported from ./server):
//   signInAs(me) / signOut()            who the mock server believes is signed in
//   failNext(method, path, status, code, message?, headers?)   the next matching request fails once
//   delayNext(method, path, ms)         the next matching request answers after ms
//   requests                            every request the server saw, in order
//   mockState()                         the live state, for arranging or checking things
//   resetMockApi()                      done for you in setup.ts after each test
import { http, HttpResponse } from 'msw'
import type { HttpHandler } from 'msw'
import { can } from '../auth/permissions'
import type { Target } from '../auth/permissions'
import { ALL_ACTIONS } from '../api/types'
import { LABEL_MESSAGE, LABEL_PATTERN } from '../features/admin/labels'
import type {
  Action,
  AdminGroup,
  AdminToken,
  AdminUser,
  ApiLogLine,
  Approval,
  ApprovalItem,
  AuditEntry,
  AwsAccount,
  AwsCredentialInput,
  AwsCredentialView,
  CreatedToken,
  Grant,
  ErrorBody,
  Freeze,
  GithubConnection,
  HelmRepository,
  ImageVersion,
  Inventory,
  JobDetail,
  JobSummary,
  JobConfigBranches,
  JobVersions,
  Me,
  Overview,
  SecretRef,
  QueueView,
  RunningCell,
  ServicePage,
  SystemHealth,
  Problem,
  RunDetail,
  JobGroup,
  RunLeg,
  RunState,
  Schedule,
  ScheduleDetail,
  ScheduleFiring,
  Selection,
  TeamDigest,
  TokenPermissions,
} from '../api/types'
import { buildJobDefinition, calendarFeedCreatedAt, calendarFeedFixture, calendarFeedUrl, createMockState, knownPassword, mePresets, paletteFillFixture } from './fixtures'
import type { MockState, StoredJob } from './fixtures'
import type { TerraDuckTelConnection } from '../features/admin/terraDuckTelQueries'
import { buildPlan, buildRun, fakeHash, runRow, standardLegs, summarizeLegs } from './runFixtures'
import type { RunJob } from './runFixtures'
import { stepBreakdownFixture, stepRunsFixture, stepTypesFixture } from './stepHealthFixtures'

// ---- State, request log, injected failures and delays ------------------------------

let state: MockState = createMockState()

/** Whether the server would accept a time zone: UTC, or a name the runtime knows. */
function isKnownTimeZone(zone: string): boolean {
  if (zone === 'UTC') return true
  if (typeof Intl.supportedValuesOf !== 'function') return true
  return Intl.supportedValuesOf('timeZone').includes(zone)
}

export interface SeenRequest {
  method: string
  /** The concrete path, for example "/api/v1/jobs/3". */
  path: string
  /** The query string including "?", or "". */
  search: string
  /** The parsed JSON body for requests that had one, otherwise undefined. */
  body: unknown
  /** The status the mock server answered with; undefined while it is still working on it. */
  status: number | undefined
}

/** Every request the mock server has seen since the last reset. */
export const requests: SeenRequest[] = []

interface InjectedFailure {
  status: number
  code: string
  message: string
  headers: Record<string, string>
}

const failures = new Map<string, InjectedFailure[]>()
const delays = new Map<string, number[]>()

const keyOf = (method: string, path: string) => `${method.toUpperCase()} ${path}`

/** The state behind the mock API; change it to arrange a scenario, read it to check a result. */
export function mockState(): MockState {
  return state
}

/** Puts everything back to the fixtures, signed in as the admin. Called after every test by setup.ts. */
export function resetMockApi(): void {
  state = createMockState()
  requests.length = 0
  failures.clear()
  delays.clear()
}

/** From now on the mock server treats this person as signed in (the same as having a valid session cookie). */
export function signInAs(me: Me): void {
  state.session = structuredClone(me)
}

/** From now on every route that needs a session answers 401. */
export function signOut(): void {
  state.session = null
}

/**
 * The next request with this method and path answers with this error, once, before any permission check.
 * `path` is the concrete path without the query, for example "/api/v1/jobs/3".
 */
export function failNext(
  method: string,
  path: string,
  status: number,
  code: string,
  message = 'Simulated failure',
  headers: Record<string, string> = {},
): void {
  const key = keyOf(method, path)
  failures.set(key, [...(failures.get(key) ?? []), { status, code, message, headers }])
}

/** The next request with this method and path is answered after `ms` milliseconds (real or fake timers). */
export function delayNext(method: string, path: string, ms: number): void {
  const key = keyOf(method, path)
  delays.set(key, [...(delays.get(key) ?? []), ms])
}

// ---- Small helpers -------------------------------------------------------------------

const json = (body: unknown, status = 200, headers: Record<string, string> = {}) =>
  HttpResponse.json(body as Record<string, unknown>, { status, headers })

const noContent = () => new HttpResponse(null, { status: 204 })

function errorResponse(status: number, code: string, message: string, headers: Record<string, string> = {}) {
  const body: ErrorBody = { error: { code, message } }
  return HttpResponse.json(body, { status, headers })
}

const invalid = (message: string) => errorResponse(400, 'invalid', message)
const notFound = (what: string) => errorResponse(404, 'not_found', `${what} not found`)
const conflict = (message: string) => errorResponse(409, 'conflict', message)

// A password under 8 characters leaves no hint: the table then says only that a password is set.
const passwordHint = (password: string) => (password.length < 8 ? '' : password.slice(-4))

type Fields = Record<string, unknown>

function fields(body: unknown): Fields {
  return typeof body === 'object' && body !== null ? (body as Fields) : {}
}
const text = (value: unknown): string => (typeof value === 'string' ? value : '')
const whole = (value: unknown): number => (typeof value === 'number' && Number.isFinite(value) ? value : 0)
const labelList = (value: unknown): string[] => (Array.isArray(value) ? value.map(text) : [])
const stringList = (value: unknown): string[] => (Array.isArray(value) ? value.filter((item): item is string => typeof item === 'string') : [])

/** The permissions of a token request. Like the server, all three fields must be given and a full token holds no grants. */
function tokenPermissions(request: Fields): TokenPermissions | Response {
  if (request.access !== 'full' && request.access !== 'limited') {
    return invalid('access must be "full" or "limited"')
  }
  if (typeof request.read_only !== 'boolean') {
    return invalid('read_only is required')
  }
  if (!Array.isArray(request.grants)) {
    return invalid('grants is required')
  }
  if (request.access === 'full' && request.grants.length > 0) {
    return invalid('a full token takes no grants')
  }
  return { access: request.access, read_only: request.read_only, grants: request.grants as Grant[] }
}

/** Replaces the permissions of the token with this id, wherever it is stored. */
function replaceTokenPermissions(id: string, permissions: TokenPermissions): { ownerId: number } | null {
  for (const [ownerId, owned] of Object.entries(state.tokens)) {
    const found = owned.find((token) => String(token.id) === id)
    if (found) {
      Object.assign(found, permissions)
      return { ownerId: Number(ownerId) }
    }
  }
  return null
}

/** Mints a token for `ownerId` with the plaintext the real server would show once. */
function storeNewToken(ownerId: number, name: string, ttlDays: number, permissions: TokenPermissions): CreatedToken {
  const days = Math.min(ttlDays || 90, 365)
  const id = takeId('token')
  const created: CreatedToken = {
    id,
    name,
    created_at: now(),
    expires_at: new Date(Date.parse(now()) + days * 86_400_000).toISOString(),
    last_used_at: null,
    ...permissions,
    plaintext: `ymd_mock${String(id).padStart(4, '0')}abcdefghijklmnopqrstuvwxyz0123456789`,
  }
  const { plaintext: _plaintext, ...stored } = created
  void _plaintext
  state.tokens[ownerId] = [...(state.tokens[ownerId] ?? []), stored]
  recordAudit('token.create', 'token', id, { name })
  return created
}

function takeId(prefix: string): number {
  const id = state.nextId[prefix] ?? 1
  state.nextId[prefix] = id + 1
  return id
}

/** The rule of the server for a secret reference: Secrets Manager, an allowed account, this prefix. */
function secretArnProblem(arn: string): string {
  const { account, prefix } = state.secretsSettings
  const match = /^arn:aws:secretsmanager:[a-z]{2}(?:-[a-z]+)+-\d+:(\d{12}):secret:([A-Za-z0-9/_+=.@-]+)$/.exec(arn)
  if (!match) {
    return 'arn must be a Secrets Manager ARN'
  }
  const secretName = match[2] ?? ''
  const environmentAccounts = state.inventory.environments
    .map((environment) => environment.aws_account)
    .filter((candidate, index, all) => candidate !== account && all.indexOf(candidate) === index)
  if (match[1] !== account && !environmentAccounts.includes(match[1] ?? '')) {
    const others = environmentAccounts.length > 0 ? `, or in an account of the inventory that is not read-only (${environmentAccounts.join(', ')})` : ''
    return `arn must be in AWS account ${account}, the account Yumdrake runs in${others}`
  }
  if (prefix !== '*' && (!secretName.startsWith(prefix) || secretName.length === prefix.length)) {
    return `the secret's name must start with ${prefix}`
  }
  return ''
}

const now = () => '2026-11-27T12:00:00Z'

// The same rules as the server (internal/store/secretrules.go).
const secretOwnerPattern = /^(#[a-z0-9][a-z0-9._-]{0,79}|[UW][A-Z0-9]{8,20})$/
const secretDatePattern = /^\d{4}-\d{2}-\d{2}$/
const secretOwnerProblem = (owner: string): string =>
  owner === '' || secretOwnerPattern.test(owner) ? '' : 'owner must be a Slack channel like #team-payments or a Slack member ID'
const secretRotateByProblem = (rotateBy: string): string =>
  rotateBy === '' || secretDatePattern.test(rotateBy) ? '' : 'rotate_by must be a date like 2026-12-01'
/** Overdue from the day after the rotate-by date, judged on the UTC day. */
const secretIsOverdue = (rotateBy: string | null): boolean => rotateBy !== null && rotateBy < new Date().toISOString().slice(0, 10)
/** A rotate-by date before today (UTC) is refused when set or changed. */
const secretRotateByIsPast = (rotateBy: string): boolean => rotateBy !== '' && rotateBy < new Date().toISOString().slice(0, 10)
const secretRotateByIsAfterToday = (rotateBy: string): boolean => rotateBy > new Date().toISOString().slice(0, 10)

function recordAudit(action: string, targetType: string, targetId: string | number, detail: Record<string, unknown> = {}) {
  const entry: AuditEntry = {
    id: takeId('audit'),
    at: now(),
    actor: state.session?.email ?? 'system',
    actor_id: state.session?.id ?? null,
    action,
    target_type: targetType,
    target_id: String(targetId),
    detail,
  }
  state.audit.unshift(entry)
}

// ---- Routes ---------------------------------------------------------------------------

type Guard = 'public' | 'session' | { action: Action; target?: (ctx: Context) => Target }

interface Params {
  id: string
  name: string
  idpGroup: string
  leg: string
}

interface Context {
  me: Me | null
  params: Params
  url: URL
  body: unknown
}

type Resolver = (ctx: Context) => Response | Promise<Response>

const factories = { GET: http.get, POST: http.post, PUT: http.put, PATCH: http.patch, DELETE: http.delete }

function route(method: keyof typeof factories, path: string, guard: Guard, resolver: Resolver): HttpHandler {
  return factories[method](path, async ({ request, params }) => {
    const url = new URL(request.url)
    let body: unknown
    if (method !== 'GET') {
      const raw = await request.text()
      try {
        body = raw === '' ? undefined : JSON.parse(raw)
      } catch {
        body = raw
      }
    }
    const seen: SeenRequest = { method, path: url.pathname, search: url.search, body, status: undefined }
    requests.push(seen)
    const finish = (response: Response) => {
      seen.status = response.status
      return response
    }

    const key = keyOf(method, url.pathname)
    const waits = delays.get(key)
    const wait = waits?.shift()
    if (wait !== undefined) {
      await new Promise((resolve) => setTimeout(resolve, wait))
    }
    const failure = failures.get(key)?.shift()
    if (failure) {
      return finish(errorResponse(failure.status, failure.code, failure.message, failure.headers))
    }

    const me = state.session
    const context: Context = {
      me,
      params: { id: String(params.id ?? ''), name: String(params.name ?? ''), idpGroup: String(params.idpGroup ?? ''), leg: String(params.leg ?? '') },
      url,
      body,
    }
    if (guard !== 'public') {
      if (me === null) {
        return finish(errorResponse(401, 'unauthorized', 'You are not signed in'))
      }
      if (guard !== 'session') {
        const target = guard.target ? guard.target(context) : {}
        if (!can(me, guard.action, target)) {
          return finish(errorResponse(403, 'forbidden', 'You do not have permission to do this'))
        }
      }
    }
    return finish(await resolver(context))
  })
}

const view = { action: 'view' } as const
const manageJobs = (target?: (ctx: Context) => Target): Guard => ({ action: 'manage_jobs', target })
const manageConnections: Guard = { action: 'manage_connections' }
const manageAccess: Guard = { action: 'manage_access' }
const manageSecrets: Guard = { action: 'manage_secrets' }
const viewSecrets: Guard = { action: 'view_secrets' }
const viewInventory: Guard = { action: 'view_inventory' }
const manageInventory: Guard = { action: 'manage_inventory' }
/** The label of an inventory environment; '' for one that is not in the inventory. */
const labelOfEnvironment = (environment: string): string =>
  state.inventory.environments.find((candidate) => candidate.name === environment)?.label ?? ''
const freezeGuard: Guard = {
  action: 'freeze',
  target: ({ body }) => {
    const environment = text(fields(body).environment).trim()
    return { label: labelOfEnvironment(environment), environment }
  },
}
/** What manage_schedules is judged against for a schedule on this job in this environment. */
const scheduleTargetOf = (environment: string, jobId: string): Target => ({
  label: labelOfEnvironment(environment),
  environment,
  folderId: findJob(jobId)?.folder_id,
})
const saveScheduleGuard: Guard = {
  action: 'manage_schedules',
  target: ({ body }) => scheduleTargetOf(text(fields(body).environment).trim(), text(fields(body).job).trim()),
}
const existingScheduleGuard: Guard = {
  action: 'manage_schedules',
  target: ({ params }) => {
    const stored = state.schedules.find((candidate) => String(candidate.id) === params.id)
    return stored ? scheduleTargetOf(stored.environment, stored.job_id) : {}
  },
}
const liftFreezeGuard: Guard = {
  action: 'lift_freeze',
  target: ({ params }) => {
    const environment = state.freezes.find((candidate) => String(candidate.id) === params.id)?.environment ?? ''
    return { label: labelOfEnvironment(environment), environment }
  },
}

// ---- Derived views ----------------------------------------------------------------------

function jobCounts(job: StoredJob): Pick<JobSummary, 'services' | 'approval_labels' | 'labels'> {
  const services = new Set((job.definition?.groups ?? []).flatMap((group) => group.services ?? []))
  return { services: services.size, approval_labels: job.definition?.approval?.labels ?? [], labels: job.definition?.labels ?? [] }
}

function jobSummary(job: StoredJob): JobSummary {
  const { definition: _definition, source: _source, problems: _problems, problems_commit: _problemsCommit, ...summary } = job
  void _definition
  void _source
  void _problems
  void _problemsCommit
  return { ...summary, ...jobCounts(job) }
}

function jobDetail(job: StoredJob): JobDetail {
  return { ...job, ...jobCounts(job) }
}

/** Like the server: the job's own id first, then (all digits) its row number for older clients. */
function findJob(idText: string): StoredJob | undefined {
  return (
    state.jobs.find((job) => job.job_id !== '' && job.job_id === idText) ??
    (/^\d+$/.test(idText) ? state.jobs.find((job) => String(job.id) === idText) : undefined)
  )
}

function userView(user: AdminUser): AdminUser {
  return user
}

function groupView(group: AdminGroup): AdminGroup {
  return { ...group, member_count: state.users.filter((user) => user.groups.some((ref) => ref.id === group.id)).length }
}

/** At least one enabled user in an admin group must remain (Plan 3, Task 6). */
function hasAdministratorLeft(): boolean {
  const adminGroupIds = new Set(state.groups.filter((group) => group.admin).map((group) => group.id))
  return state.users.some((user) => !user.disabled && user.groups.some((ref) => adminGroupIds.has(ref.id)))
}

const staleEditMessage = 'This connection was changed by someone else since you opened it. Reload it and make your changes again.'

/** An edit may omit the key id and the secret (both keep the stored values); a new key id needs its new secret. */
function awsUpdateProblem(label: string, input: unknown): string {
  const credential = fields(input)
  if (credential.method === 'key') {
    return text(credential.access_key_id).trim() !== '' && text(credential.secret_access_key) === '' ? `${label} needs secret_access_key` : ''
  }
  return awsCredentialProblem(label, input)
}

function awsUpdatedView(stored: AwsCredentialView, input: AwsCredentialInput): AwsCredentialView {
  if (input.method === 'key' && (input.access_key_id ?? '').trim() === '') {
    return { ...awsView(input), access_key_id_last4: stored.access_key_id_last4 }
  }
  return awsView(input)
}

function awsView(input: AwsCredentialInput): AwsCredentialView {
  return {
    method: input.method,
    role_arn: input.method === 'role' ? (input.role_arn ?? '') : '',
    external_id: input.method === 'role' ? (input.external_id ?? '') : '',
    access_key_id_last4: input.method === 'key' ? (input.access_key_id ?? '').slice(-4) : '',
  }
}

function awsCredentialProblem(label: string, input: unknown): string {
  const credential = fields(input)
  if (credential.method === 'role') {
    return text(credential.role_arn) === '' ? `${label} needs a role ARN` : ''
  }
  if (credential.method === 'key') {
    return text(credential.access_key_id) === '' || text(credential.secret_access_key) === ''
      ? `${label} needs an access key id and a secret access key`
      : ''
  }
  return `${label} method must be "role" or "key"`
}

function syncInventoryNow(): Inventory {
  state.inventory.checked_at = now()
  return state.inventory
}

const ownerPattern = /^[A-Za-z0-9](?:[A-Za-z0-9-]{0,38})$/
const validRepo = (repo: string) => /^[^\s/]+\/[^\s/]+$/.test(repo)

// ---- Runs, approvals, freezes and Slack (helpers) -------------------------------------------------

const forbiddenResponse = () => errorResponse(403, 'forbidden', 'You do not have permission to do this')

const runStateNames: RunState[] = [
  'resolving',
  'planned',
  'waiting_approval',
  'queued',
  'running',
  'cancelling',
  'needs_reconciliation',
  'succeeded',
  'partially_succeeded',
  'failed',
  'cancelled',
  'rejected',
  'expired',
  'invalidated',
]

const runTarget = (run: RunDetail): Target => ({ label: run.label, environment: run.environment, folderId: run.folder_id })

function findRun(idText: string): RunDetail | undefined {
  return state.runs.find((run) => String(run.id) === idText)
}

/** The run as the server sends it. Whether this person may decide the approval is in GET /approvals, not here. */
function runView(run: RunDetail): RunDetail {
  // Go sends the selection the run was made with, but not who cancelled; the mock keeps that in its state only.
  const { cancelled_by_name: _cancelledBy, ...wire } = structuredClone(run)
  void _cancelledBy
  return wire
}

/** Who may approve: the grant in the run's label, and not the person who started it (an admin may). */
function approvalAbility(me: Me, run: RunDetail): { can: boolean; reason: string } {
  if (!can(me, 'approve', runTarget(run))) {
    return { can: false, reason: `You do not have permission to approve in ${run.label}.` }
  }
  if (run.requested_by === me.id && !me.admin) {
    return { can: false, reason: 'You started this run, so someone else has to approve it.' }
  }
  return { can: true, reason: '' }
}

function wrongState(action: string, run: RunDetail, extra = ''): Response {
  return conflict(`${action} run ${run.id}: run is not in a state that allows this: it is ${run.state}${extra}`)
}

function appendRunLine(run: RunDetail, level: ApiLogLine['level'], text: string): void {
  const lines = (state.logs[run.id] ??= [])
  const seq = lines.filter((line) => line.leg_id === 0).length + 1
  lines.push({ leg_id: 0, seq, at: now(), level, text })
}

const finalStates: RunState[] = ['succeeded', 'partially_succeeded', 'failed', 'cancelled', 'rejected', 'expired', 'invalidated']

function moveRun(run: RunDetail, next: RunState, reason: string): void {
  run.state = next
  run.state_changed_at = now()
  if (finalStates.includes(next)) {
    run.wait_reason = ''
    run.end_reason = reason
    run.finished_at = now()
  } else {
    run.wait_reason = reason
    run.end_reason = ''
  }
}

function refreshSummary(run: RunDetail): void {
  run.summary = summarizeLegs(run.legs)
}

function runJobInfo(job: StoredJob): RunJob {
  return {
    sourceId: job.id,
    jobId: job.job_id,
    title: job.title,
    folderId: job.folder_id,
    groups: (job.definition?.groups ?? []).map((group) => ({ id: group.id, services: group.services ?? [] })),
    approvalLabels: job.definition?.approval?.labels ?? [],
  }
}

function approvalFor(requestedBy: Me, expiresInMs: number, manifestId: string): Approval {
  return {
    requested_by: requestedBy.id,
    requested_by_name: requestedBy.name,
    requested_at: now(),
    expires_at: new Date(Date.parse(now()) + expiresInMs).toISOString(),
    manifest_id: manifestId,
    decision: '',
    decided_by: null,
    decided_by_name: null,
    decided_at: null,
    comment: '',
  }
}

/** Moves a planned run on the way Start does: to approval when the job needs it, otherwise to the queue. */
function startRun(run: RunDetail, me: Me): void {
  if (run.approval_required) {
    const job = state.jobs.find((candidate) => candidate.id === run.job_source_id)
    const expires = job?.definition?.approval?.expires ? job.definition.approval.expires / 1e6 : 4 * 3600 * 1000
    run.approval = approvalFor(me, expires, run.manifest_id)
    moveRun(run, 'waiting_approval', 'Waiting for someone with approval rights in ' + run.label)
  } else {
    moveRun(run, 'queued', 'Waiting for its turn')
  }
  appendRunLine(run, 'info', `Started by ${me.name}`)
}

interface NewRunInput {
  job: StoredJob
  environment: string
  services: Record<string, string>
  stepNames?: { name: string; use: string }[]
  kind?: 'deploy' | 'restore'
  restoreOf?: number
  selection?: Selection
  me: Me
}

/** Creates a planned run (the mock skips "resolving": the plan is ready at once) and stores its plan and log. */
function createPlannedRun({ job, environment, services, stepNames, kind, restoreOf, selection, me }: NewRunInput): RunDetail {
  const id = takeId('run')
  const names = (stepNames ?? job.definition?.steps?.map((step) => ({ name: step.name, use: step.use })) ?? [{ name: 'deploy', use: 'ecs-deploy' }]).map(
    (step) => step.name,
  )
  const run = buildRun({
    id,
    job: job.id,
    jobInfo: runJobInfo(job),
    environment,
    state: 'planned',
    kind,
    restoreOf,
    services,
    steps: stepNames ?? job.definition?.steps?.map((step) => ({ name: step.name, use: step.use })),
    legs: standardLegs(Object.keys(services), {}, names),
    requestedBy: { id: me.id, name: me.name },
    createdAt: now(),
    waitReason: 'Planned. Nothing runs until someone starts it.',
    selection,
  })
  state.runs.push(run)
  state.plans[id] = buildPlan(
    run,
    Object.entries(services).map(([name, version]) => ({ name, version, previous: '' })),
  )
  state.logs[id] = []
  appendRunLine(run, 'info', `Run #${id} created by ${me.name}`)
  return run
}

/** The services of the group that its selection entry names. */
function namedServices(group: JobGroup, selection: Fields): string[] {
  if (!(group.id in selection)) return []
  const named = fields(fields(selection[group.id]).services)
  return (group.services ?? []).filter((service) => service in named)
}

function selectionProblems(job: StoredJob, environment: string, selection: Fields): Problem[] {
  const problems: Problem[] = []
  const known = state.inventory.environments.some((candidate) => candidate.name === environment)
  if (!known) {
    problems.push({ file: job.path, line: 0, message: `environment "${environment}" is not in the inventory` })
  }
  const groups = job.definition?.groups ?? []
  // As in Go, only the services a group names are selected: a group missing from the selection, or naming no
  // service, selects nothing, and a selection that selects no service is refused.
  const chosen = groups.filter((group) => namedServices(group, selection).length > 0)
  if (chosen.length === 0) {
    problems.push({ file: job.path, line: 0, message: 'nothing is selected' })
  }
  for (const group of chosen) {
    const choice = fields(selection[group.id])
    if (!group.needs_version && text(choice.version).trim() !== '') {
      problems.push({ file: job.path, line: group.line, message: `group "${group.id}" takes no version: none of its steps deploys a version` })
      continue
    }
    if (group.needs_version && text(choice.version).trim() === '') {
      problems.push({ file: job.path, line: group.line, message: `group "${group.id}" needs a version` })
      continue
    }
    for (const service of namedServices(group, selection)) {
      const summary = state.inventory.services.find((candidate) => candidate.name === service)
      if (known && !summary?.environments.includes(environment)) {
        problems.push({ file: job.path, line: group.line, message: `service "${service}" has no block for environment "${environment}"` })
      }
    }
  }
  for (const name of Object.keys(selection)) {
    if (!groups.some((group) => group.id === name)) {
      problems.push({ file: job.path, line: 0, message: `the job has no group "${name}"` })
    }
  }
  return problems
}

/** service -> version for a selection that passed selectionProblems. */
function servicesOfSelection(job: StoredJob, selection: Fields): Record<string, string> {
  const result: Record<string, string> = {}
  for (const group of job.definition?.groups ?? []) {
    const choice = fields(selection[group.id])
    const overrides = fields(choice.services)
    for (const service of namedServices(group, selection)) {
      result[service] = text(overrides[service]) || text(choice.version)
    }
  }
  return result
}

/** The selection that would plan these services again: one entry per group, overrides where versions differ. */
function selectionOfServices(job: StoredJob, services: Record<string, string>): Selection {
  const selection: Selection = {}
  for (const group of job.definition?.groups ?? []) {
    const mine = (group.services ?? []).filter((service) => service in services)
    const first = mine[0]
    if (first === undefined) continue
    const base = services[first] ?? ''
        selection[group.id] = { version: base, services: Object.fromEntries(mine.map((service) => [service, services[service] ?? base])) }
  }
  return selection
}

function serviceVersionsOf(run: RunDetail): Record<string, string> {
  return Object.fromEntries(run.legs.filter((leg) => leg.kind === 'step').map((leg) => [leg.service, leg.version]))
}

// Mirrors restorableUses in features/runs/runModel.ts: the steps a restore can put back.
const restorableUses = [
  'copy-config',
  'ecs-deploy',
  's3-publish',
  'restore-publish',
  'cf-origin',
  'restore-cf-origin',
  'route53-record',
  'restore-route53-record',
  'lambda-deploy',
  'restore-lambda',
]

/** Services whose restorable step legs ended in a way that changed something. */
function changedServices(run: RunDetail): string[] {
  const restorable = new Set(run.steps.filter((step) => restorableUses.includes(step.use)).map((step) => step.name))
  return [...new Set(run.legs.filter((leg) => leg.kind === 'step' && leg.state === 'succeeded' && restorable.has(leg.step)).map((leg) => leg.service))]
}

function unknownLeg(run: RunDetail, legIdText: string): RunLeg | undefined {
  return run.legs.find((leg) => String(leg.id) === legIdText)
}

/** What is left to say about a run once every unknown leg has been decided. */
function settleReconciledRun(run: RunDetail): void {
  if (run.legs.some((leg) => leg.state === 'unknown')) {
    return
  }
  for (const leg of run.legs) {
    if (leg.state === 'pending' || leg.state === 'queued') {
      leg.state = 'skipped'
    }
  }
  const failed = run.legs.some((leg) => leg.state === 'failed')
  const succeeded = run.legs.some((leg) => leg.kind === 'step' && leg.state === 'succeeded')
  if (!failed) {
    moveRun(run, 'succeeded', '')
  } else {
    moveRun(run, succeeded ? 'partially_succeeded' : 'failed', 'Decided by hand')
  }
  run.locks = []
}

/** A run-scoped route: 404 for an unknown run first, then 403 (like the server), then the resolver. */
function runRoute(
  method: keyof typeof factories,
  path: string,
  action: Action,
  resolver: (ctx: Context, run: RunDetail, me: Me) => Response | Promise<Response>,
): HttpHandler {
  return route(method, path, 'session', (ctx) => {
    const run = findRun(ctx.params.id)
    if (!run) {
      return notFound('run')
    }
    const me = ctx.me as Me
    if (!can(me, action, runTarget(run))) {
      return forbiddenResponse()
    }
    return resolver(ctx, run, me)
  })
}

function imageVersions(service: string): ImageVersion[] {
  const tags: Record<string, string[]> = { 'backend-api': ['1.9.4', '1.9.3', '1.9.2', '1.9.1'], billing: ['2.4.0', '2.3.9', '2.3.8'] }
  return (tags[service] ?? ['1.0.0']).map((tag, index) => ({
    tag,
    digest: `sha256:${fakeHash(tag.length * 7 + index + service.length)}`,
    pushed_at: new Date(Date.parse(now()) - (index + 1) * 86_400_000).toISOString(),
  }))
}

function versionsOfJob(job: StoredJob, environment: string): JobVersions {
  const environmentServices = new Set(
    state.inventory.services.filter((service) => service.environments.includes(environment)).map((service) => service.name),
  )
  const groups: JobVersions['groups'] = {}
  for (const group of job.definition?.groups ?? []) {
    const names = group.services ?? []
    const present = names.filter((name) => environmentServices.has(name))
    // A group that deploys no version lists its services with no versions, as the server does.
    const lists = Object.fromEntries(present.map((name) => [name, group.needs_version ? imageVersions(name) : []]))
    const first = present[0]
    const common = first === undefined || !group.needs_version ? [] : (lists[first] ?? []).map((v) => v.tag).filter((tag) => present.every((name) => (lists[name] ?? []).some((v) => v.tag === tag)))
    groups[group.id] = {
      common,
      services: lists,
      unavailable: Object.fromEntries(names.filter((name) => !environmentServices.has(name)).map((name) => [name, 'not in this environment'])),
    }
  }
  return { groups }
}

const mockConfigBranches = ['dev', 'main', 'v1.9.4', 'v1.9.3']

/** Per group that takes a version, the repositories its services' env files come from in the environment, each with the mock's branches. */
function configBranchesOfJob(job: StoredJob, environment: string): JobConfigBranches {
  const groups: JobConfigBranches['groups'] = []
  for (const group of job.definition?.groups ?? []) {
    if (!group.needs_version) continue
    const repos = new Set<string>()
    for (const name of group.services ?? []) {
      for (const file of state.services.find((service) => service.name === name)?.environments[environment]?.env_files ?? []) {
        const [owner, repo] = file.source.split('/')
        if (owner && repo) repos.add(`${owner}/${repo}`)
      }
    }
    if (repos.size === 0) continue
    groups.push({ group: group.id, repos: [...repos].sort().map((repo) => ({ repo, branches: [...mockConfigBranches], unavailable: '' })) })
  }
  return { groups }
}

const weekdayNames = ['Sun', 'Mon', 'Tue', 'Wed', 'Thu', 'Fri', 'Sat']

/** The words the server puts in `when`: "Mon-Fri 20:00 Europe/Berlin", "Every day 02:00 UTC", "Once, Thu 3 Dec 22:00 Europe/Berlin". */
function describeTiming(kind: string, weekdays: number[], time: string, onceAt: string | null, timezone: string): string {
  if (kind === 'once') {
    const parts = Object.fromEntries(
      new Intl.DateTimeFormat('en-GB', { timeZone: timezone, weekday: 'short', day: 'numeric', month: 'short', hour: '2-digit', minute: '2-digit', hourCycle: 'h23' })
        .formatToParts(new Date(onceAt ?? 0))
        .map((part) => [part.type, part.value]),
    )
    return `Once, ${parts.weekday} ${parts.day} ${parts.month} ${parts.hour}:${parts.minute} ${timezone}`
  }
  const order = [...weekdays].sort((a, b) => ((a + 6) % 7) - ((b + 6) % 7))
  const first = order[0] ?? 0
  const last = order[order.length - 1] ?? 0
  const days =
    order.length === 7
      ? 'Every day'
      : order.length >= 3 && ((last + 6) % 7) - ((first + 6) % 7) === order.length - 1
        ? `${weekdayNames[first]}-${weekdayNames[last]}`
        : order.map((day) => weekdayNames[day]).join(', ')
  return `${days} ${time} ${timezone}`
}

/** The stored schedule as the server answers it to this person. */
function scheduleView(stored: Omit<Schedule, 'can_manage'>, me: Me | null): Schedule {
  const canManage = me !== null && can(me, 'manage_schedules', scheduleTargetOf(stored.environment, stored.job_id))
  return { ...stored, last_firing: state.scheduleFirings[stored.id]?.[0] ?? null, can_manage: canManage }
}

const unprocessable = (message: string) => errorResponse(422, 'invalid', message)

/** Saves a schedule the way the server's rules read: who may, what is refused with a reason, who owns it after. */
function saveSchedule(me: Me | null, body: unknown, existing?: Omit<Schedule, 'can_manage'>): Response {
  const request = fields(body)
  const name = text(request.name).trim()
  if (name === '' || name.length > 100) {
    return invalid('name is required and at most 100 characters')
  }
  const job = findJob(text(request.job).trim())
  if (!job) {
    return unprocessable(`job "${text(request.job)}" is not a known job`)
  }
  const environmentName = text(request.environment).trim()
  const environment = state.inventory.environments.find((candidate) => candidate.name === environmentName)
  if (!environment) {
    return unprocessable(`environment "${environmentName}" is not in the inventory`)
  }
  if (!can(me as Me, 'run', scheduleTargetOf(environmentName, job.job_id))) {
    return forbiddenResponse()
  }
  const kind = text(request.kind)
  if (kind !== 'once' && kind !== 'weekly') {
    return unprocessable('a schedule runs once or weekly')
  }
  const timezone = text(request.timezone)
  try {
    new Intl.DateTimeFormat('en-GB', { timeZone: timezone })
  } catch {
    return unprocessable(`"${timezone}" is not a known time zone; use a name such as Europe/Berlin`)
  }
  const weekdays = Array.isArray(request.weekdays) ? request.weekdays.map(whole) : []
  const time = text(request.time)
  const onceAt = text(request.once_at)
  if (kind === 'weekly') {
    if (weekdays.length === 0) {
      return unprocessable('choose at least one weekday')
    }
    if (!/^([01][0-9]|2[0-3]):[0-5][0-9]$/.test(time)) {
      return unprocessable('the time must be written HH:MM, for example 20:00')
    }
  } else if (Number.isNaN(Date.parse(onceAt)) || Date.parse(onceAt) <= Date.parse(now())) {
    return unprocessable('the time must be in the future')
  } else if (Date.parse(onceAt) > Date.parse(now()) + 365 * 86_400_000) {
    return unprocessable('the time must be within 365 days from now')
  }
  if ((job.definition?.approval?.labels ?? []).includes(environment.label)) {
    return unprocessable(`This job needs approval in ${environmentName}, so it cannot be scheduled.`)
  }
  const selection = (typeof request.selection === 'object' && request.selection !== null ? request.selection : {}) as Selection
  const next = kind === 'once' ? new Date(onceAt).toISOString() : '2026-11-28T' + time + ':00Z'
  const saved: Omit<Schedule, 'can_manage'> = {
    id: existing?.id ?? takeId('schedule'),
    name,
    job_id: job.job_id,
    job_title: job.title,
    environment: environmentName,
    label: environment.label,
    selection,
    inputs: Object.fromEntries(Object.entries(fields(request.inputs)).map(([name, value]) => [name, String(value)])),
    kind,
    weekdays: kind === 'weekly' ? weekdays : [],
    time: kind === 'weekly' ? time : '',
    once_at: kind === 'once' ? new Date(onceAt).toISOString() : null,
    timezone,
    when: describeTiming(kind, weekdays, time, onceAt, timezone),
    state: existing ? (existing.state === 'done' ? 'active' : existing.state) : 'active',
    pause_reason: existing?.pause_reason === 'owner disabled' ? '' : (existing?.pause_reason ?? ''),
    owner_id: me?.id ?? 0,
    owner_name: me?.name ?? '',
    next_fire_at: next,
    last_firing: null,
  }
  if (existing) {
    state.schedules[state.schedules.indexOf(existing)] = saved
    recordAudit('schedule.update', 'schedule', saved.id, { old_owner: existing.owner_name, new_owner: saved.owner_name })
  } else {
    state.schedules.push(saved)
    state.scheduleFirings[saved.id] = []
    recordAudit('schedule.create', 'schedule', saved.id, { name })
  }
  return json(scheduleDetailOf(saved, me), existing ? 200 : 201)
}

function scheduleDetailOf(stored: Omit<Schedule, 'can_manage'>, me: Me | null): ScheduleDetail {
  const firings: ScheduleFiring[] = (state.scheduleFirings[stored.id] ?? []).slice(0, 50)
  return { ...scheduleView(stored, me), firings }
}

function isActiveFreeze(freeze: Freeze): boolean {
  return freeze.ended_at === null && Date.parse(freeze.expires_at) > Date.parse(now())
}

// ---- Overview fixture (Plan 9) ---------------------------------------------------------------

/** A period of `days` days ending 2026-11-28 with a fixed shape; exported so tests can read the numbers. */
export function overviewFixture(days: number, label = ''): Overview {
  const end = Date.UTC(2026, 10, 28)
  const list = Array.from({ length: days }, (_, index) => {
    const date = new Date(end - (days - 1 - index) * 86_400_000).toISOString().slice(0, 10)
    return { date, succeeded: index % 3 === 0 ? 0 : 2, failed: index % 5 === 0 ? 1 : 0, other: index === 1 ? 1 : 0 }
  })
  const total = list.reduce((sum, day) => sum + day.succeeded + day.failed + day.other, 0)
  return {
    from: list[0]?.date ?? '',
    to: list[list.length - 1]?.date ?? '',
    runs: total,
    prev_runs: total - 3,
    success_rate: 0.8,
    prev_success_rate: 0.85,
    median_duration_seconds: 134,
    prev_median_duration_seconds: 150,
    waiting_approval: 1,
    oldest_waiting: '2026-11-28T10:00:00Z',
    days: list,
    top_failing: [{ service: 'billing-api', failures: 3, common_reason: 'Health check failed' }],
    attention: [
      {
        run_id: 41,
        state: 'failed',
        job: 'deploy-billing',
        environment: label === '' ? 'hetzner-01' : `${label}-01`,
        label: label === '' ? 'dev' : label,
        reason: 'billing-api did not become healthy',
        by: 'Ada',
        at: '2026-11-28T09:00:00Z',
      },
    ],
    environments: [
      { environment: 'hetzner-01', label: 'dev', run_id: 41, state: 'failed', job: 'deploy-billing', at: '2026-11-28T09:00:00Z' },
      { environment: 'preprod-01', label: 'preprod', run_id: null, state: '', job: '', at: null },
    ],
  }
}

/** A cell that is running `version`, deployed by run #12 unless said otherwise. */
export function runningCell(version: string, over: Partial<RunningCell> = {}): RunningCell {
  return {
    state: 'ok',
    version,
    task_definition: `billing-api:${version.replace(/\D/g, '') || '1'}`,
    by_yumdrake: true,
    run_id: 12,
    last_deploy_failed: false,
    behind: false,
    error: '',
    read_at: '2026-11-28T11:58:00Z',
    ...over,
  }
}

export const absentCell: RunningCell = {
  state: 'absent',
  version: '',
  task_definition: '',
  by_yumdrake: false,
  run_id: 0,
  last_deploy_failed: false,
  behind: false,
  error: '',
  read_at: '',
}

/** The default answer of GET /api/v1/queue: two runners, one run running, one waiting on it, one lock. */
export function queueFixture(): QueueView {
  return {
    runs: [
      {
        id: 41,
        job_id: 'deploy-billing',
        job_name: 'Deploy billing',
        environment: 'hetzner-01',
        label: 'dev',
        state: 'running',
        wait_reason: '',
        blocked_by_run_id: null,
        waiting_since: '2026-11-28T11:50:00Z',
        waited_seconds: 0,
        legs_running: 1,
        legs_queued: 0,
      },
      {
        id: 42,
        job_id: 'deploy-backend',
        job_name: 'Deploy backend',
        environment: 'hetzner-01',
        label: 'dev',
        state: 'queued',
        wait_reason: 'waiting for run #41',
        blocked_by_run_id: 41,
        waiting_since: '2026-11-28T11:58:00Z',
        waited_seconds: 134,
        legs_running: 0,
        legs_queued: 2,
      },
    ],
    locks: [{ resource: 'ecs:111111111111:eu-west-1:cluster/main:service/billing-api', run_id: 41, acquired_at: '2026-11-28T11:50:00Z' }],
    runners: [
      { id: 'runner-a', version: '0.9.0', concurrency: 8, busy: 3, started_at: '2026-11-28T08:00:00Z', last_seen_at: '2026-11-28T11:59:55Z' },
      { id: 'runner-b', version: '0.9.0', concurrency: 8, busy: 2, started_at: '2026-11-28T08:00:00Z', last_seen_at: '2026-11-28T11:59:58Z' },
    ],
    free_slots: 11,
    queued_legs: 2,
    oldest_queued_at: '2026-11-28T11:58:00Z',
    runner_gone_after_seconds: 120,
  }
}

/** The default answer of GET /api/v1/system/health: everything works. */
export function healthFixture(): SystemHealth {
  const queue = queueFixture()
  return {
    problems: [],
    runners: queue.runners,
    runner_gone_after_seconds: 120,
    queue: { queued_legs: 2, oldest_queued_at: queue.oldest_queued_at, active_runs: 2 },
    counters: {
      lease_expired: { hour: 0, day: 1 },
      log_persist_failed: { hour: 0, day: 0 },
      sync_failed: { hour: 0, day: 2 },
    },
    sync: {
      inventory: { checked_at: '2026-11-28T11:57:00Z', error: '', error_at: null },
      jobs: [{ id: 1, job_id: 'deploy-billing', title: 'Deploy billing', checked_at: '2026-11-28T11:55:00Z', error: '', error_at: null }],
    },
    connections: [
      { kind: 'aws', name: 'homelab', last_ok_at: '2026-11-28T11:59:00Z', last_error_at: null, last_error_code: '', failing: false },
      { kind: 'github', name: 'rcss-labs', last_ok_at: '2026-11-28T11:56:00Z', last_error_at: null, last_error_code: '', failing: false },
    ],
    notifications: { pending: 0, failed_last_day: 0, oldest_pending_at: null },
  }
}

/** The default answer of GET /api/v1/services/{name}. */
export function servicePageFixture(service: ServicePage['service']): ServicePage {
  return {
    service,
    environments: [
      { environment: 'hetzner-01', label: 'dev', cell: runningCell('1.4.2'), restore_from_run_id: 12, restore_from_folder_id: 1 },
      { environment: 'prod-01', label: 'prod', cell: runningCell('1.4.1', { by_yumdrake: false, run_id: 0 }), restore_from_run_id: null, restore_from_folder_id: null },
    ],
    deployments: [
      { run_id: 12, leg_id: 301, environment: 'hetzner-01', version: '1.4.2', state: 'succeeded', at: '2026-11-28T11:00:00Z', by: 'Ada' },
    ],
    config: [
      {
        run_id: 12,
        environment: 'hetzner-01',
        at: '2026-11-28T11:00:00Z',
        items: [{ kind: 'env_file', name: 'app.env', destination: '/etc/app/app.env', checksum: 'a1b2c3d4e5f6' }],
      },
    ],
  }
}

// ---- The handlers --------------------------------------------------------------------------

export const handlers: HttpHandler[] = [
  // Sign-in
  route('GET', '/api/v1/auth/methods', 'public', () => json({ password: true, saml: state.sso.enabled })),

  route('POST', '/api/v1/auth/login', 'public', ({ body }) => {
    const { email, password } = fields(body)
    const person = mePresets.find((preset) => preset.email === email)
    const disabled = state.users.some((user) => user.email === email && user.disabled)
    if (!person || password !== knownPassword || disabled) {
      return errorResponse(401, 'unauthorized', 'email or password is not correct')
    }
    state.session = structuredClone(person)
    return json(person)
  }),

  // Like the server, a sign-out needs a session; the web treats the 401 for none as signed out.
  route('POST', '/api/v1/auth/logout', 'session', () => {
    state.session = null
    return noContent()
  }),

  route('GET', '/api/v1/me', 'session', ({ me }) => json(me)),

  route('POST', '/api/v1/me/password', 'session', ({ me, body }) => {
    if (me?.source === 'saml') {
      return invalid('your password is managed by your identity provider')
    }
    if (me?.source === 'service') {
      return invalid('password change is for local users only')
    }
    const request = fields(body)
    if (text(request.current_password) !== knownPassword) {
      return invalid('the current password is wrong')
    }
    if (text(request.new_password).length < 12) {
      return invalid('password must be at least 12 characters')
    }
    return noContent()
  }),

  // Like the server, the token is only ever checked for its shape here; a bad one gets the same generic answer.
  route('POST', '/api/v1/auth/password-reset', 'public', ({ body }) => {
    const request = fields(body)
    if (text(request.token).length !== 43) {
      return invalid('this reset link is invalid, used or expired')
    }
    if (text(request.new_password).length < 12) {
      return invalid('password must be at least 12 characters')
    }
    return noContent()
  }),

  // Inventory
  // Like the server: without view_inventory only the commit, environments and accounts are sent.
  route('GET', '/api/v1/inventory', view, ({ me }) =>
    json(
      me !== null && can(me, 'view_inventory')
        ? state.inventory
        : {
            ...state.inventory,
            activated_at: null,
            checked_at: null,
            sync_error: '',
            sync_error_at: null,
            rejected: null,
            source: '',
            services: [],
          },
    ),
  ),

  route('GET', '/api/v1/inventory/services/:name', viewInventory, ({ params }) => {
    const service = state.services.find((candidate) => candidate.name === params.name)
    return service ? json(service) : notFound('service')
  }),

  route('POST', '/api/v1/inventory/sync', manageInventory, () => json(syncInventoryNow())),

  route('GET', '/api/v1/admin/inventory-source', manageConnections, () => json(state.inventorySource)),

  route('PUT', '/api/v1/admin/inventory-source', manageConnections, ({ body }) => {
    const { repo, branch, path } = fields(body)
    if (!validRepo(text(repo))) {
      return invalid(`repo "${text(repo)}" must look like owner/name`)
    }
    if (text(branch).trim() === '') {
      return invalid('branch is required')
    }
    state.inventorySource = { repo: text(repo), branch: text(branch), path: text(path) }
    recordAudit('inventory.source', 'inventory', '', { repo: text(repo), branch: text(branch), path: text(path) })
    return json(syncInventoryNow())
  }),

  // GitHub connections
  route('GET', '/api/v1/admin/github-connections', manageConnections, () =>
    json({ connections: state.githubConnections }),
  ),

  route('POST', '/api/v1/admin/github-connections', manageConnections, ({ body }) => {
    const request = fields(body)
    const owner = text(request.owner).trim().toLowerCase()
    if (!ownerPattern.test(owner)) {
      return invalid(`owner "${text(request.owner)}" is not a valid GitHub user or organisation name`)
    }
    const method = text(request.method)
    const appId = whole(request.app_id)
    const installationId = whole(request.installation_id)
    if (method === 'token') {
      if (text(request.token) === '') {
        return invalid('method "token" requires token')
      }
      if (appId !== 0 || installationId !== 0 || text(request.private_key) !== '') {
        return invalid('method "token" takes only token')
      }
    } else if (method === 'app') {
      if (appId <= 0 || installationId <= 0 || text(request.private_key) === '') {
        return invalid('method "app" requires app_id, installation_id and private_key')
      }
      if (text(request.token) !== '') {
        return invalid('method "app" takes no token')
      }
      if (!text(request.private_key).includes('BEGIN')) {
        return invalid('private_key is not a valid RSA private key in PEM form')
      }
    } else {
      return invalid('method must be "token" or "app"')
    }
    if (state.githubConnections.some((connection) => connection.owner === owner)) {
      return conflict(`owner "${owner}" already has a connection`)
    }
    const created: GithubConnection = {
      id: takeId('connection'),
      owner,
      method,
      app_id: appId,
      installation_id: installationId,
      created_at: now(),
      version: 1,
    }
    state.githubConnections.push(created)
    recordAudit('connection.create', 'github_connection', created.id, { owner, method })
    return json(created, 201)
  }),

  route('PUT', '/api/v1/admin/github-connections/:id', manageConnections, ({ params, body }) => {
    const connection = state.githubConnections.find((candidate) => String(candidate.id) === params.id)
    if (!connection) {
      return notFound('GitHub connection')
    }
    const request = fields(body)
    if (whole(request.version) !== connection.version) {
      return conflict(staleEditMessage)
    }
    const method = text(request.method)
    const appId = whole(request.app_id)
    const installationId = whole(request.installation_id)
    if (method === 'token') {
      if (text(request.token) === '' && connection.method !== 'token') {
        return invalid('method "token" requires token')
      }
    } else if (method === 'app') {
      if (appId <= 0 || installationId <= 0) {
        return invalid('method "app" requires app_id and installation_id')
      }
      if (text(request.private_key) === '' && (connection.method !== 'app' || connection.app_id !== appId)) {
        return invalid('method "app" requires private_key with a new app_id')
      }
    } else {
      return invalid('method must be "token" or "app"')
    }
    connection.method = method as GithubConnection['method']
    connection.app_id = method === 'app' ? appId : 0
    connection.installation_id = method === 'app' ? installationId : 0
    connection.version += 1
    recordAudit('connection.update', 'github_connection', connection.id, { owner: connection.owner })
    return json(connection)
  }),

  // TerraDuckTel connections. The key is never stored here in full: only its last four characters are kept.
  route('GET', '/api/v1/admin/terraducktel-connections', manageConnections, () =>
    json({ connections: state.terraDuckTelConnections }),
  ),

  route('POST', '/api/v1/admin/terraducktel-connections', manageConnections, ({ body }) => {
    const request = fields(body)
    const name = text(request.name).trim()
    const key = text(request.key)
    if (name === '') {
      return invalid('name is required')
    }
    if (!key.startsWith('tdt_')) {
      return invalid('key must start with "tdt_"')
    }
    if (state.terraDuckTelConnections.some((connection) => connection.name === name)) {
      return conflict(`name "${name}" is already used`)
    }
    const created: TerraDuckTelConnection = {
      id: takeId('terraducktel'),
      name,
      url: text(request.url),
      key_hint: key.slice(-4),
      allowed_labels: labelList(request.allowed_labels),
      plan_timeout_seconds: whole(request.plan_timeout_seconds) || 1800,
      approval_timeout_seconds: whole(request.approval_timeout_seconds) || 86400,
      apply_timeout_seconds: whole(request.apply_timeout_seconds) || 3600,
      version: 1,
      created_at: now(),
      updated_at: now(),
    }
    state.terraDuckTelConnections.push(created)
    recordAudit('terraducktel_connection.create', 'terraducktel_connection', created.id, { name })
    return json(created, 201)
  }),

  route('PUT', '/api/v1/admin/terraducktel-connections/:id', manageConnections, ({ params, body }) => {
    const connection = state.terraDuckTelConnections.find((candidate) => String(candidate.id) === params.id)
    if (!connection) {
      return notFound('TerraDuckTel connection')
    }
    const request = fields(body)
    if (whole(request.version) !== connection.version) {
      return conflict(staleEditMessage)
    }
    const key = text(request.key)
    if (key !== '' && !key.startsWith('tdt_')) {
      return invalid('key must start with "tdt_"')
    }
    connection.url = text(request.url)
    connection.allowed_labels = labelList(request.allowed_labels)
    connection.plan_timeout_seconds = whole(request.plan_timeout_seconds) || 1800
    connection.approval_timeout_seconds = whole(request.approval_timeout_seconds) || 86400
    connection.apply_timeout_seconds = whole(request.apply_timeout_seconds) || 3600
    if (key !== '') {
      connection.key_hint = key.slice(-4)
    }
    connection.version += 1
    connection.updated_at = now()
    recordAudit('terraducktel_connection.update', 'terraducktel_connection', connection.id, { name: connection.name })
    return json(connection)
  }),

  route('DELETE', '/api/v1/admin/terraducktel-connections/:id', manageConnections, ({ params, url }) => {
    const removed = state.terraDuckTelConnections.find((candidate) => String(candidate.id) === params.id)
    if (!removed) {
      return notFound('TerraDuckTel connection')
    }
    if (Number(url.searchParams.get('version')) !== removed.version) {
      return conflict(staleEditMessage)
    }
    state.terraDuckTelConnections = state.terraDuckTelConnections.filter((candidate) => candidate !== removed)
    recordAudit('terraducktel_connection.delete', 'terraducktel_connection', removed.id, { name: removed.name })
    return noContent()
  }),

  // A connection on localhost is not running in the mock world, so its test fails the way an unreachable server does.
  route('POST', '/api/v1/admin/terraducktel-connections/:id/test', manageConnections, ({ params }) => {
    const connection = state.terraDuckTelConnections.find((candidate) => String(candidate.id) === params.id)
    if (!connection) {
      return notFound('TerraDuckTel connection')
    }
    if (connection.url.includes('localhost')) {
      return json({ ok: false, error_code: 'Unreachable', message: 'TerraDuckTel could not be reached.', version: '', workspaces: 0 })
    }
    return json({ ok: true, error_code: '', message: '', version: '2.4.1', workspaces: 3 })
  }),

  // The Snyk connection: one per Yumdrake. The token is never stored here in full: only its last four characters are kept.
  route('GET', '/api/v1/admin/snyk-connection', manageConnections, () => json(state.snykConnection)),

  route('PUT', '/api/v1/admin/snyk-connection', manageConnections, ({ body }) => {
    const request = fields(body)
    const region = text(request.region)
    const orgId = text(request.org_id).trim()
    const token = text(request.token)
    const version = whole(request.version)
    const current = state.snykConnection
    if (!['us', 'eu', 'au'].includes(region)) {
      return invalid('region must be US, EU or AU')
    }
    if (orgId === '') {
      return invalid('org_id is required')
    }
    if (!/^[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}$/i.test(orgId)) {
      return invalid('organization ID must be a UUID like 0a1b2c3d-0a1b-0a1b-0a1b-0a1b2c3d4e5f')
    }
    if (!current.configured) {
      if (version !== 0) {
        return conflict(staleEditMessage)
      }
      if (token === '') {
        return invalid('token is required')
      }
      state.snykConnection = {
        configured: true,
        region,
        org_id: orgId,
        token_hint: token.slice(-4),
        version: 1,
        created_at: now(),
        updated_at: now(),
      }
      recordAudit('snyk_connection.create', 'snyk_connection', 1, { region, org_id: orgId })
      return json(state.snykConnection)
    }
    if (version !== current.version) {
      return conflict(staleEditMessage)
    }
    if (region !== current.region && token === '') {
      return invalid('changing the region needs the token again')
    }
    current.region = region
    current.org_id = orgId
    if (token !== '') {
      current.token_hint = token.slice(-4)
    }
    current.version += 1
    current.updated_at = now()
    recordAudit('snyk_connection.update', 'snyk_connection', 1, { region, org_id: orgId })
    return json(current)
  }),

  route('DELETE', '/api/v1/admin/snyk-connection', manageConnections, ({ url }) => {
    const current = state.snykConnection
    if (!current.configured) {
      return notFound('Snyk connection')
    }
    if (Number(url.searchParams.get('version')) !== current.version) {
      return conflict(staleEditMessage)
    }
    state.snykConnection = { configured: false }
    recordAudit('snyk_connection.delete', 'snyk_connection', 1, {})
    return noContent()
  }),

  // An org ID that starts with "bad" is one Snyk would refuse, so its test fails the way a rejected token does.
  route('POST', '/api/v1/admin/snyk-connection/test', manageConnections, () => {
    const current = state.snykConnection
    if (!current.configured) {
      return notFound('Snyk connection')
    }
    if (current.org_id.startsWith('bad')) {
      return json({ ok: false, error_code: 'unauthorized', message: 'Snyk refused the token.', org_name: '' })
    }
    return json({ ok: true, error_code: '', message: '', org_name: 'Example Org' })
  }),

  // AWS accounts
  route('GET', '/api/v1/admin/aws-accounts', manageConnections, () => json({ accounts: state.awsAccounts })),

  route('POST', '/api/v1/admin/aws-accounts', manageConnections, ({ body }) => {
    const request = fields(body)
    const name = text(request.name).trim()
    const accountId = text(request.account_id).trim()
    if (name === '') {
      return invalid('name is required')
    }
    if (!/^\d{12}$/.test(accountId)) {
      return invalid('account_id must be 12 digits')
    }
    const problem = awsCredentialProblem('discovery', request.discovery) || awsCredentialProblem('deploy', request.deploy)
    if (problem !== '') {
      return invalid(problem)
    }
    if (state.awsAccounts.some((account) => account.name === name || account.account_id === accountId)) {
      return conflict(`an account named "${name}" or with id ${accountId} already exists`)
    }
    const account: AwsAccount = {
      id: takeId('aws'),
      name,
      account_id: accountId,
      discovery: awsView(request.discovery as AwsCredentialInput),
      deploy: awsView(request.deploy as AwsCredentialInput),
      environments: state.inventory.environments.filter((env) => env.aws_account === accountId).map((env) => env.name),
      created_at: now(),
      version: 1,
    }
    state.awsAccounts.push(account)
    recordAudit('aws_account.create', 'aws_account', account.id, { name, account_id: accountId })
    return json(account, 201)
  }),

  route('PUT', '/api/v1/admin/aws-accounts/:id', manageConnections, ({ params, body }) => {
    const account = state.awsAccounts.find((candidate) => String(candidate.id) === params.id)
    if (!account) {
      return notFound('AWS account')
    }
    const request = fields(body)
    if (whole(request.version) !== account.version) {
      return conflict(staleEditMessage)
    }
    const name = text(request.name).trim()
    if (name === '') {
      return invalid('name is required')
    }
    if (state.awsAccounts.some((other) => other.id !== account.id && other.name === name)) {
      return conflict(`an account named "${name}" or with id ${account.account_id} already exists`)
    }
    const problem = awsUpdateProblem('discovery', request.discovery) || awsUpdateProblem('deploy', request.deploy)
    if (problem !== '') {
      return invalid(problem)
    }
    account.name = name
    account.discovery = awsUpdatedView(account.discovery, request.discovery as AwsCredentialInput)
    account.deploy = awsUpdatedView(account.deploy, request.deploy as AwsCredentialInput)
    account.version += 1
    recordAudit('aws_account.update', 'aws_account', account.id, { account_id: account.account_id })
    return json(account)
  }),

  // An account id ending in 999 answers like a role in another account; every other account is fine.
  route('POST', '/api/v1/admin/aws-accounts/:id/test', manageConnections, ({ params }) => {
    const account = state.awsAccounts.find((candidate) => String(candidate.id) === params.id)
    if (!account) {
      return notFound('AWS account')
    }
    if (account.account_id.endsWith('999')) {
      return json({
        ok: false,
        error_code: 'AccountMismatch',
        message: `The credential belongs to another account than ${account.account_id}`,
      })
    }
    return json({ ok: true, error_code: '', message: `Connected to account ${account.account_id}` })
  }),

  // Folders
  // job_count_total counts the jobs in the folder and below it, from each job's folder path.
  route('GET', '/api/v1/folders', view, () =>
    json({
      folders: state.folders.map((folder) => {
        const own = folder.path.join('/')
        const total = state.jobs.filter((job) => job.folder === own || job.folder.startsWith(`${own}/`)).length
        return { ...folder, job_count_total: total }
      }),
    }),
  ),

  // Jobs
  route('GET', '/api/v1/jobs', view, () => json({ jobs: state.jobs.map(jobSummary) })),

  route('GET', '/api/v1/jobs/:id', view, ({ params }) => {
    const job = findJob(params.id)
    return job ? json(jobDetail(job)) : notFound('job')
  }),

  // A path containing "broken" is a file without a valid job id: the registration is refused with its problems.
  route(
    'POST',
    '/api/v1/jobs',
    manageJobs(),
    ({ body }) => {
      const request = fields(body)
      const repo = text(request.repo)
      const branch = text(request.branch)
      const path = text(request.path)
      if (!validRepo(repo)) {
        return invalid(`repo "${repo}" must look like owner/name`)
      }
      if (branch.trim() === '') {
        return invalid('branch is required')
      }
      if (path.trim() === '') {
        return invalid('path is required')
      }
      if (state.jobs.some((job) => job.repo === repo && job.branch === branch && job.path === path)) {
        return conflict(`${repo} on branch ${branch} at ${path} is already registered`)
      }
      const jobId = (path.split('/').pop() ?? path).replace(/\.ya?ml$/, '')
      if (path.includes('broken')) {
        return json(
          {
            error: {
              code: 'invalid',
              message: 'the file cannot be registered: it must be a readable job file with a valid job id',
              problems: [{ file: path, line: 3, message: 'missing required field "job"' }],
            },
          },
          422,
        )
      }
      if (state.jobs.some((job) => job.job_id === jobId)) {
        return conflict(`job id "${jobId}" is already used by another job file`)
      }
      const created: StoredJob = {
        id: takeId('job'),
        job_id: jobId,
        title: jobId,
        // The folder comes from the YAML on the first good sync; until then the job has none.
        folder_id: 0,
        folder: '',
        repo,
        branch,
        path,
        runnable: true,
        commit: '5555555555555555555555555555555555555555',
        synced_at: now(),
        checked_at: now(),
        problem_count: 0,
        pending_folder: '',
        sync_error: '',
        sync_error_at: null,
        definition: buildJobDefinition(jobId, jobId, [{ id: 'all', label: 'All services', services: ['backend-api'], needs_version: true, line: 6 }], []),
        source: `apiVersion: yumdrake/v1\nkind: Job\njob: ${jobId}\n`,
        problems: [],
        problems_commit: '',
      }
      state.jobs.push(created)
      recordAudit('job.register', 'job', created.id, { repo, branch, path })
      return json(jobDetail(created), 201)
    },
  ),

  // Changing a job's source. A path containing "broken" is refused like a registration; a file called
  // renamed-<id>.yaml declares the job id <id>; any other file declares the job's present id.
  route(
    'PUT',
    '/api/v1/jobs/:id',
    manageJobs(({ params }) => ({ folderId: findJob(params.id)?.folder_id })),
    ({ params, body }) => {
      const job = findJob(params.id)
      if (!job) {
        return notFound('job')
      }
      const request = fields(body)
      const repo = text(request.repo).trim()
      const branch = text(request.branch).trim()
      const path = text(request.path).trim()
      if (!validRepo(repo)) {
        return invalid(`repo "${repo}" must look like owner/name`)
      }
      if (branch === '') {
        return invalid('branch is required')
      }
      if (path === '') {
        return invalid('path is required')
      }
      if (path.includes('broken')) {
        return json(
          {
            error: {
              code: 'invalid',
              message: 'the file cannot be registered: it must be a readable job file with a valid job id',
              problems: [{ file: path, line: 3, message: 'missing required field "job"' }],
            },
          },
          422,
        )
      }
      if (state.jobs.some((other) => other !== job && other.repo === repo && other.branch === branch && other.path === path)) {
        return conflict(`${repo} on branch ${branch} at ${path} is already registered`)
      }
      const fileName = (path.split('/').pop() ?? path).replace(/\.ya?ml$/, '')
      const jobId = fileName.startsWith('renamed-') ? fileName : job.job_id
      if (state.jobs.some((other) => other !== job && other.job_id === jobId)) {
        return conflict(`job id "${jobId}" is already used by another job file`)
      }
      recordAudit('job.source_change', 'job', job.id, { from: { repo: job.repo, branch: job.branch, path: job.path }, to: { repo, branch, path } })
      for (const run of state.runs) {
        if (run.job_source_id === job.id) run.job_id = jobId
      }
      Object.assign(job, { repo, branch, path, job_id: jobId, checked_at: now() })
      return json(jobDetail(job))
    },
  ),

  // Deleting a job removes its runs and schedules too; a run that has not ended blocks it.
  route(
    'DELETE',
    '/api/v1/jobs/:id',
    manageJobs(({ params }) => ({ folderId: findJob(params.id)?.folder_id })),
    ({ params }) => {
      const job = findJob(params.id)
      if (!job) {
        return notFound('job')
      }
      if (state.runs.some((run) => run.job_source_id === job.id && !finalStates.includes(run.state))) {
        return conflict('the job has a run that has not ended: wait for it or cancel it, then delete the job')
      }
      state.runs = state.runs.filter((run) => run.job_source_id !== job.id)
      state.schedules = state.schedules.filter((schedule) => schedule.job_id !== job.job_id)
      state.jobs = state.jobs.filter((other) => other !== job)
      recordAudit('job.delete', 'job', job.id, { job_id: job.job_id, repo: job.repo, branch: job.branch, path: job.path })
      return new HttpResponse(null, { status: 204 })
    },
  ),

  route(
    'POST',
    '/api/v1/jobs/:id/sync',
    manageJobs(({ params }) => ({ folderId: findJob(params.id)?.folder_id })),
    ({ params }) => {
      const job = findJob(params.id)
      if (!job) {
        return notFound('job')
      }
      job.checked_at = now()
      return json(jobDetail(job))
    },
  ),

  // Users
  route('GET', '/api/v1/admin/users', manageAccess, () => json({ users: state.users.map(userView) })),

  route('POST', '/api/v1/admin/users', manageAccess, ({ me, body }) => {
    // Creating an account is admin power, not just manage_access.
    if (!me?.admin) {
      return errorResponse(403, 'forbidden', 'only an administrator may change administrator access')
    }
    const request = fields(body)
    const email = text(request.email).trim().toLowerCase()
    const name = text(request.name).trim()
    if (!email.includes('@') || name === '') {
      return invalid('email and name are required')
    }
    if (request.source !== 'local' && request.source !== 'service') {
      return invalid('source must be "local" or "service"')
    }
    if (text(request.password).length < 12) {
      return invalid('password must be at least 12 characters')
    }
    if (state.users.some((user) => user.email === email)) {
      return conflict(`a user with email "${email}" already exists`)
    }
    const user: AdminUser = {
      id: takeId('user'),
      email,
      name,
      source: request.source,
      disabled: false,
      groups: [],
      last_sign_in_at: null,
      created_at: now(),
    }
    state.users.push(user)
    recordAudit('user.create', 'user', user.id, { email, source: request.source })
    return json(user, 201)
  }),

  route('POST', '/api/v1/admin/users/:id/password-reset', manageAccess, ({ me, params }) => {
    const user = state.users.find((candidate) => String(candidate.id) === params.id)
    if (!user) {
      return notFound('user')
    }
    if (user.id === me?.id) {
      return errorResponse(403, 'forbidden', 'use the change password form on your profile for your own password')
    }
    if (user.source !== 'local') {
      return errorResponse(422, 'unprocessable', 'only local users can be given a reset link')
    }
    if (user.disabled) {
      return errorResponse(422, 'unprocessable', 'this user is disabled')
    }
    return json({ link: 'https://yumdrake.example.test/reset-password#mock-reset-token', expires_at: '2026-11-28T12:00:00Z' }, 201)
  }),

  // The mock keeps no run history, so it never refuses for history; tests that need that 409 override this route.
  route('DELETE', '/api/v1/admin/users/:id', manageAccess, ({ me, params }) => {
    const index = state.users.findIndex((candidate) => String(candidate.id) === params.id)
    if (index < 0) {
      return notFound('user')
    }
    if (state.users[index]!.id === me?.id) {
      return conflict('you cannot delete your own account')
    }
    state.users.splice(index, 1)
    return noContent()
  }),

  route('PATCH', '/api/v1/admin/users/:id', manageAccess, ({ params, body }) => {
    const user = state.users.find((candidate) => String(candidate.id) === params.id)
    if (!user) {
      return notFound('user')
    }
    const request = fields(body)
    const before = structuredClone(user)
    if (typeof request.disabled === 'boolean') {
      user.disabled = request.disabled
    }
    if (Array.isArray(request.group_ids)) {
      const ids = request.group_ids.map(Number)
      const unknown = ids.find((id) => !state.groups.some((group) => group.id === id))
      if (unknown !== undefined) {
        return invalid(`group ${unknown} does not exist`)
      }
      // Like the server, only the manual memberships are replaced; a group reached only through single sign-on stays.
      const manual = state.groups.filter((group) => ids.includes(group.id)).map((group) => ({ id: group.id, name: group.name, source: 'manual' as const }))
      const idpOnly = user.groups.filter((ref) => ref.source === 'idp' && !ids.includes(ref.id))
      user.groups = [...manual, ...idpOnly].sort((a, b) => a.id - b.id)
    }
    if (!hasAdministratorLeft()) {
      user.disabled = before.disabled
      user.groups = before.groups
      return conflict('at least one enabled user must remain in an admin group')
    }
    recordAudit('user.update', 'user', user.id, { disabled: user.disabled, groups: user.groups.map((ref) => ref.name) })
    return json(typeof request.disabled === 'boolean' && request.disabled ? { ...user, sessions_revoked: true } : user)
  }),

  // Groups
  route('GET', '/api/v1/admin/groups', manageAccess, () => json({ groups: state.groups.map(groupView) })),

  route('POST', '/api/v1/admin/groups', manageAccess, ({ body }) => {
    const request = fields(body)
    const name = text(request.name).trim()
    if (name === '') {
      return invalid('name is required')
    }
    if (state.groups.some((group) => group.name === name)) {
      return conflict(`a group named "${name}" already exists`)
    }
    const group: AdminGroup = { id: takeId('group'), name, admin: request.admin === true, member_count: 0 }
    state.groups.push(group)
    recordAudit('group.create', 'group', group.id, { name, admin: group.admin })
    return json(groupView(group), 201)
  }),

  route('PATCH', '/api/v1/admin/groups/:id', manageAccess, ({ params, body }) => {
    const group = state.groups.find((candidate) => String(candidate.id) === params.id)
    if (!group) {
      return notFound('group')
    }
    const before = group.admin
    group.admin = fields(body).admin === true
    if (!hasAdministratorLeft()) {
      group.admin = before
      return conflict('at least one enabled user must remain in an admin group')
    }
    recordAudit('group.update', 'group', group.id, { admin: group.admin })
    return json(groupView(group))
  }),

  // Identity provider group mappings
  route('GET', '/api/v1/admin/idp-mappings', manageAccess, () => json({ mappings: state.mappings })),

  route('GET', '/api/v1/admin/idp-mappings/:idpGroup', manageAccess, ({ params }) => {
    const mapping = state.mappings.find((candidate) => candidate.idp_group === decodeURIComponent(params.idpGroup))
    return mapping ? json(mapping) : notFound('mapping')
  }),

  route('PUT', '/api/v1/admin/idp-mappings/:idpGroup', manageAccess, ({ params, body }) => {
    const idpGroup = decodeURIComponent(params.idpGroup)
    const groupId = whole(fields(body).group_id)
    if (!state.groups.some((group) => group.id === groupId)) {
      return invalid(`group ${groupId} does not exist`)
    }
    const existing = state.mappings.find((mapping) => mapping.idp_group === idpGroup)
    if (existing) {
      existing.group_id = groupId
    } else {
      state.mappings.push({ idp_group: idpGroup, group_id: groupId })
    }
    recordAudit('idp_mapping.put', 'idp_mapping', idpGroup, { group_id: groupId })
    return json({ idp_group: idpGroup, group_id: groupId })
  }),

  route('DELETE', '/api/v1/admin/idp-mappings/:idpGroup', manageAccess, ({ params }) => {
    const idpGroup = decodeURIComponent(params.idpGroup)
    const index = state.mappings.findIndex((mapping) => mapping.idp_group === idpGroup)
    if (index < 0) {
      return notFound('mapping')
    }
    state.mappings.splice(index, 1)
    recordAudit('idp_mapping.delete', 'idp_mapping', idpGroup)
    return noContent()
  }),

  // Grants
  route('GET', '/api/v1/admin/grants', manageAccess, () => json({ grants: state.grants })),

  route('POST', '/api/v1/admin/grants', manageAccess, ({ body }) => {
    const request = fields(body)
    const action = text(request.action) as Action
    const groupId = whole(request.group_id)
    if (!ALL_ACTIONS.includes(action)) {
      return invalid(`action "${text(request.action)}" is not an action`)
    }
    if (!state.groups.some((group) => group.id === groupId)) {
      return invalid(`group ${groupId} does not exist`)
    }
    if (text(request.label) !== '' && !LABEL_PATTERN.test(text(request.label))) {
      return invalid(`label "${text(request.label)}" is invalid: ${LABEL_MESSAGE}`)
    }
    if ((action === 'freeze' || action === 'lift_freeze') && whole(request.folder_id) !== 0) {
      return invalid(`${action} cannot be limited to a folder`)
    }
    const grant = {
      id: takeId('grant'),
      group_id: groupId,
      action,
      label: text(request.label),
      environment: text(request.environment),
      folder_id: whole(request.folder_id),
    }
    state.grants.push(grant)
    recordAudit('grant.create', 'grant', grant.id, { group_id: groupId, action })
    return json(grant, 201)
  }),

  route('DELETE', '/api/v1/admin/grants/:id', manageAccess, ({ params }) => {
    const index = state.grants.findIndex((grant) => String(grant.id) === params.id)
    if (index < 0) {
      return notFound('grant')
    }
    state.grants.splice(index, 1)
    recordAudit('grant.delete', 'grant', params.id)
    return noContent()
  }),

  // Audit log
  route('GET', '/api/v1/admin/audit/filters', { action: 'view_audit' }, () => {
    const sorted = (values: string[]) => [...new Set(values.filter((value) => value !== ''))].sort((a, b) => a.localeCompare(b))
    return json({ actors: sorted(state.audit.map((entry) => entry.actor)), target_types: sorted(state.audit.map((entry) => entry.target_type)) })
  }),

  route('GET', '/api/v1/admin/audit', { action: 'view_audit' }, ({ url }) => {
    const params = url.searchParams
    const before = Number(params.get('before') ?? '')
    const after = Number(params.get('after') ?? '')
    const oldest = params.get('dir') === 'asc'
    const requested = Number(params.get('limit') ?? '')
    const limit = Number.isFinite(requested) && requested > 0 ? Math.min(requested, 200) : 50
    const actors = params.getAll('actor')
    const types = params.getAll('target_type')
    const needle = (params.get('q') ?? '').trim().toLowerCase()
    const matching = [...state.audit]
      .filter((entry) => actors.length === 0 || actors.includes(entry.actor))
      .filter((entry) => types.length === 0 || types.includes(entry.target_type))
      .filter((entry) => needle === '' || [entry.actor, entry.action, entry.target_type, entry.target_id].some((part) => part.toLowerCase().includes(needle)))
      .sort((a, b) => (oldest ? a.id - b.id : b.id - a.id))
    const rest = matching.filter((entry) => (oldest ? !(after > 0) || entry.id > after : !(before > 0) || entry.id < before))
    const page = rest.slice(0, limit)
    const hasMore = rest.length > page.length
    const lastId = page[page.length - 1]?.id ?? null
    return json({
      entries: page,
      next_before: hasMore && !oldest ? lastId : null,
      next_after: hasMore && oldest ? lastId : null,
      total: matching.length,
    })
  }),

  // Single sign-on settings
  route('GET', '/api/v1/admin/sso', manageAccess, () => json(state.sso)),

  route('PUT', '/api/v1/admin/sso', manageAccess, ({ me, body }) => {
    // Changing the single sign-on settings is admin power, not just manage_access.
    if (!me?.admin) {
      return errorResponse(403, 'forbidden', 'only an administrator may change administrator access')
    }
    const request = fields(body)
    const metadata = text(request.idp_metadata_xml)
    if (request.enabled === true && !metadata.includes('<EntityDescriptor')) {
      return invalid('the identity provider metadata is not valid SAML metadata')
    }
    state.sso = {
      ...state.sso,
      enabled: request.enabled === true,
      idp_metadata_xml: metadata,
      // Empty means the default, which follows the public URL.
      entity_id: text(request.entity_id) || state.sso.entity_id_default,
      groups_attribute: text(request.groups_attribute) || 'groups',
      email_attribute: text(request.email_attribute),
      name_attribute: text(request.name_attribute) || 'displayName',
    }
    recordAudit('sso.update', 'sso', '', { enabled: state.sso.enabled })
    return json(state.sso)
  }),

  route('POST', '/api/v1/admin/sso/test', manageAccess, () => {
    const ok = state.sso.idp_metadata_xml.includes('<EntityDescriptor')
    return json({
      ok,
      message: ok
        ? 'The metadata is valid and has a signing certificate and a sign-on endpoint'
        : 'The metadata could not be read',
    })
  }),

  // Every user's tokens, for administrators
  route('GET', '/api/v1/admin/tokens', manageAccess, () => {
    const owners = new Map(state.users.map((user) => [user.id, user]))
    const isAdminOwner = (user: AdminUser) => user.groups.some((ref) => state.groups.find((group) => group.id === ref.id)?.admin)
    const tokens: AdminToken[] = []
    for (const [ownerId, owned] of Object.entries(state.tokens)) {
      const owner = owners.get(Number(ownerId))
      if (!owner) {
        continue
      }
      for (const token of owned) {
        const expired = token.expires_at !== null && Date.parse(token.expires_at) <= Date.parse(now())
        tokens.push({ ...token, expired, owner: { id: owner.id, name: owner.name, email: owner.email, source: owner.source, admin: isAdminOwner(owner) } })
      }
    }
    return json({ tokens: tokens.sort((a, b) => b.id - a.id) })
  }),

  route('DELETE', '/api/v1/admin/tokens/:id', manageAccess, ({ me, params }) => {
    for (const [ownerId, owned] of Object.entries(state.tokens)) {
      if (owned.some((token) => String(token.id) === params.id)) {
        const owner = state.users.find((user) => user.id === Number(ownerId))
        const ownerIsAdmin = owner?.groups.some((ref) => state.groups.find((group) => group.id === ref.id)?.admin)
        if (ownerIsAdmin && !me?.admin) {
          return errorResponse(403, 'forbidden', 'only an administrator may change administrator access')
        }
        state.tokens[Number(ownerId)] = owned.filter((token) => String(token.id) !== params.id)
        recordAudit('token.revoke', 'token', params.id, { owner_id: Number(ownerId), by_admin: true })
        return noContent()
      }
    }
    return notFound('token')
  }),

  route('PATCH', '/api/v1/admin/tokens/:id', manageAccess, ({ me, params, body }) => {
    if (!me?.admin) {
      return errorResponse(403, 'forbidden', 'only an administrator may change token permissions')
    }
    const permissions = tokenPermissions(fields(body))
    if (permissions instanceof Response) {
      return permissions
    }
    const owned = Object.entries(state.tokens).find(([, tokens]) => tokens.some((token) => String(token.id) === params.id))
    if (!owned) {
      return notFound('token')
    }
    if (state.users.find((user) => user.id === Number(owned[0]))?.source !== 'service') {
      return errorResponse(403, 'forbidden', 'only the permissions of a service account token can be changed here')
    }
    replaceTokenPermissions(params.id ?? '', permissions)
    recordAudit('token.update', 'token', params.id, { owner_id: Number(owned[0]), by_admin: true })
    const token = owned[1].find((candidate) => String(candidate.id) === params.id)
    return json(token)
  }),

  route('POST', '/api/v1/admin/users/:id/tokens', manageAccess, ({ me, params, body }) => {
    if (!me?.admin) {
      return errorResponse(403, 'forbidden', 'only an administrator may change token permissions')
    }
    const owner = state.users.find((user) => String(user.id) === params.id)
    if (!owner) {
      return notFound('user')
    }
    if (owner.source !== 'service') {
      return invalid('tokens can only be made here for a service account')
    }
    const request = fields(body)
    const name = text(request.name).trim()
    const permissions = tokenPermissions(request)
    if (name === '') {
      return invalid('name is required')
    }
    if (permissions instanceof Response) {
      return permissions
    }
    return json(storeNewToken(owner.id, name, whole(request.ttl_days), permissions), 201)
  }),

  // The caller's own tokens
  route('GET', '/api/v1/tokens', 'session', ({ me }) => json({ tokens: state.tokens[me?.id ?? 0] ?? [] })),

  route('POST', '/api/v1/tokens', 'session', ({ me, body }) => {
    const request = fields(body)
    const name = text(request.name).trim()
    if (name === '') {
      return invalid('name is required')
    }
    const permissions = tokenPermissions(request)
    if (permissions instanceof Response) {
      return permissions
    }
    return json(storeNewToken(me?.id ?? 0, name, whole(request.ttl_days), permissions), 201)
  }),

  route('PATCH', '/api/v1/tokens/:id', 'session', ({ me, params, body }) => {
    const own = state.tokens[me?.id ?? 0] ?? []
    const token = own.find((candidate) => String(candidate.id) === params.id)
    if (!token) {
      return notFound('token')
    }
    const permissions = tokenPermissions(fields(body))
    if (permissions instanceof Response) {
      return permissions
    }
    Object.assign(token, permissions)
    recordAudit('token.update', 'token', params.id)
    return json(token)
  }),

  route('DELETE', '/api/v1/tokens/:id', 'session', ({ me, params }) => {
    const userId = me?.id ?? 0
    const own = state.tokens[userId] ?? []
    if (!own.some((token) => String(token.id) === params.id)) {
      return notFound('token')
    }
    state.tokens[userId] = own.filter((token) => String(token.id) !== params.id)
    recordAudit('token.revoke', 'token', params.id)
    return noContent()
  }),

  // CLI device sign-in
  route('POST', '/api/v1/cli/login', 'public', () => {
    const count = Object.keys(state.devices).length + 1
    const deviceCode = `device-code-${count}`
    const userCode = `KQ7M2X${String(10 + count)}`
    state.devices[deviceCode] = { userCode, confirmedBy: null, tokenIssued: false, requestedFrom: '198.51.100.20', userAgent: 'yumdrake/dev', startedAt: Date.now() }
    return json({
      device_code: deviceCode,
      user_code: userCode,
      verify_url: 'https://yumdrake.example.com/cli/confirm',
      interval: 5,
      expires_in: 600,
    })
  }),

  route('GET', '/api/v1/cli/login/request', 'session', ({ url }) => {
    const userCode = (url.searchParams.get('user_code') ?? '').trim().toUpperCase()
    const device = Object.values(state.devices).find((candidate) => candidate.userCode === userCode)
    if (!device) {
      return notFound('code')
    }
    return json({
      requested_from: device.requestedFrom,
      user_agent: device.userAgent,
      started_seconds_ago: Math.max(Math.round((Date.now() - device.startedAt) / 1000), 0),
    })
  }),

  route('POST', '/api/v1/cli/login/confirm', 'session', ({ me, body }) => {
    const userCode = text(fields(body).user_code).trim().toUpperCase()
    const device = Object.values(state.devices).find((candidate) => candidate.userCode === userCode)
    if (!device) {
      return notFound('code')
    }
    const permissions = tokenPermissions(fields(body))
    if (permissions instanceof Response) {
      return permissions
    }
    device.confirmedBy = me
    device.permissions = permissions
    recordAudit('cli.login.confirm', 'user', me?.id ?? 0)
    return noContent()
  }),

  route('POST', '/api/v1/cli/login/token', 'public', ({ body }) => {
    const device = state.devices[text(fields(body).device_code)]
    // Like the server: an unknown, used or timed-out code is one answer, 400 expired_token.
    if (!device || device.tokenIssued) {
      return errorResponse(400, 'expired_token', 'the device code is unknown or has expired')
    }
    if (!device.confirmedBy) {
      return json({ status: 'pending', interval: 5 })
    }
    device.tokenIssued = true
    const id = takeId('token')
    const expiresAt = new Date(Date.parse(now()) + 90 * 86_400_000).toISOString()
    const owner = device.confirmedBy.id
    state.tokens[owner] = [...(state.tokens[owner] ?? []), { id, name: 'yumdrake CLI', created_at: now(), expires_at: expiresAt, last_used_at: null, ...(device.permissions ?? { access: 'full', read_only: false, grants: [] }) }]
    return json({ status: 'complete', token: `ymd_mockcli${String(id).padStart(4, '0')}abcdefghijklmnopqrstuvwxyz0123456789`, token_id: id, expires_at: expiresAt })
  }),

  // ---- Runs ----

  route('GET', '/api/v1/runs/filters', view, () => {
    const names = (values: string[]) => [...new Set(values.filter((value) => value !== ''))].sort((a, b) => a.localeCompare(b))
    const jobs = new Map(state.runs.map((run) => [run.job_source_id, run.job_name || run.job_id]))
    const people = new Map(state.runs.map((run) => [String(run.requested_by), run.requested_by_name]))
    return json({
      environments: names(state.runs.map((run) => run.environment)),
      labels: names(state.runs.map((run) => run.label)),
      jobs: [...jobs].map(([id, name]) => ({ id, name })).sort((a, b) => a.name.localeCompare(b.name)),
      people: [...people].map(([value, label]) => ({ value, label })).sort((a, b) => a.label.localeCompare(b.label)),
    })
  }),

  route('GET', '/api/v1/runs', view, ({ url }) => {
    const params = url.searchParams
    const wanted = params.getAll('state')
    const unknown = wanted.find((name) => !runStateNames.includes(name as RunState))
    if (unknown) {
      return invalid(`unknown state "${unknown}"`)
    }
    if (!['', '0', '1'].includes(params.get('total') ?? '')) {
      return invalid('total must be 0 or 1')
    }
    const number = (name: string): number | undefined => {
      const raw = params.get(name)
      return raw === null || raw === '' ? undefined : Number(raw)
    }
    const jobs = params.getAll('job').map(Number)
    const people = params.getAll('by').map(Number)
    const before = number('before')
    const offset = number('offset')
    const limit = Math.min(number('limit') ?? 50, 200)
    if ([...jobs, ...people, before, limit].some((value) => value !== undefined && (!Number.isInteger(value) || value < 1))) {
      return invalid('job, by, before and limit must be integers of at least 1')
    }
    const sort = params.get('sort') ?? 'started'
    const direction = params.get('dir') ?? (['started', 'run', 'duration'].includes(sort) ? 'desc' : 'asc')
    const defaultOrder = sort === 'started' && direction === 'desc'
    if (before !== undefined && !defaultOrder) {
      return invalid('before pages the default order only')
    }
    const environments = params.getAll('environment')
    const labels = params.getAll('label')
    const query = (params.get('q') ?? '').trim().toLowerCase()
    const problems = ['failed', 'partially_succeeded', 'needs_reconciliation']
    const statusRank = (run: RunDetail) => (problems.includes(run.state) ? 0 : run.state === 'succeeded' ? 9 : run.state === 'running' ? 5 : 3)
    const duration = (run: RunDetail) => (run.started_at && run.finished_at ? Date.parse(run.finished_at) - Date.parse(run.started_at) : null)
    const key = (run: RunDetail): string | number | null => {
      switch (sort) {
        case 'status':
          return statusRank(run)
        case 'job':
          return run.job_name || run.job_id
        case 'environment':
          return run.environment
        case 'duration':
          return duration(run)
        case 'by':
          return run.requested_by_name
        default:
          return run.id
      }
    }
    const sign = direction === 'asc' ? 1 : -1
    const matching = state.runs
      .filter((run) => jobs.length === 0 || jobs.includes(run.job_source_id))
      .filter((run) => people.length === 0 || people.includes(run.requested_by))
      .filter((run) => environments.length === 0 || environments.includes(run.environment))
      .filter((run) => labels.length === 0 || labels.includes(run.label))
      .filter((run) => wanted.length === 0 || wanted.includes(run.state))
      .filter(
        (run) =>
          query === '' ||
          [String(run.id), run.job_id, run.label, run.environment, run.manifest_id].some((part) => part.toLowerCase().includes(query)),
      )
      .sort((a, b) => {
        const x = key(a)
        const y = key(b)
        if (x === null || y === null) return Number(x === null) - Number(y === null) || b.id - a.id
        const order = typeof x === 'string' && typeof y === 'string' ? x.localeCompare(y) : Number(x) - Number(y)
        return order * sign || b.id - a.id
      })
    const start = defaultOrder ? 0 : (offset ?? 0)
    const page = matching.filter((run) => before === undefined || run.id < before).slice(start, start + limit)
    const last = page[page.length - 1]
    const more = defaultOrder ? matching.filter((run) => before === undefined || run.id < before).length > limit : start + limit < matching.length
    return json({
      runs: page.map(runRow),
      next_before: defaultOrder && more && last ? last.id : null,
      next_offset: !defaultOrder && more ? start + limit : null,
      // Like the server, count only when asked.
      ...(url.searchParams.get('total') === '1' ? { total: matching.length } : {}),
    })
  }),

  route('POST', '/api/v1/jobs/:id/runs', 'session', ({ me, params, body }) => {
    const job = findJob(params.id)
    if (!job) {
      return notFound('job')
    }
    const request = fields(body)
    const environment = text(request.environment)
    const known = state.inventory.environments.find((candidate) => candidate.name === environment)
    if (known && !can(me as Me, 'run', { label: known.label, environment, folderId: job.folder_id })) {
      return forbiddenResponse()
    }
    if (!job.definition) {
      return conflict('the job has no definition that can be run')
    }
    const selection = fields(request.selection)
    const problems = selectionProblems(job, environment, selection)
    if (problems.length > 0) {
      return json({ error: { code: 'invalid', message: 'the selection cannot be planned', problems } }, 422)
    }
    const run = createPlannedRun({
      job,
      environment,
      services: servicesOfSelection(job, selection),
      selection: request.selection as Selection,
      me: me as Me,
    })
    recordAudit('run.create', 'run', run.id, { environment })
    if (request.start === true) {
      run.auto_start = true
      startRun(run, me as Me)
    }
    return json(runView(run), 201)
  }),

  runRoute('GET', '/api/v1/runs/:id', 'view', (_ctx, run) => json(runView(run))),

  runRoute('GET', '/api/v1/runs/:id/plan', 'view', (_ctx, run) => {
    const plan = state.plans[run.id]
    return plan ? json(plan) : notFound('plan')
  }),

  runRoute('GET', '/api/v1/runs/:id/log', 'view_logs', ({ url }, run) => {
    const params = url.searchParams
    const level = params.get('level') ?? ''
    if (level !== '' && !['info', 'ok', 'warn', 'error'].includes(level)) {
      return invalid(`unknown level "${level}"`)
    }
    const step = params.get('step') ?? ''
    if (step !== '' && !run.steps.some((candidate) => candidate.name === step)) {
      return invalid(`the run has no step "${step}"`)
    }
    const raw = params.get('limit')
    const requested = raw === null || raw === '' ? 200 : Number(raw)
    if (!Number.isInteger(requested) || requested < 1) {
      return invalid('limit must be an integer of at least 1')
    }
    const limit = Math.min(requested, 1000)
    const after = params.get('after') ?? ''
    const match = /^c(\d+)$/.exec(after)
    if (after !== '' && !match) {
      return invalid('the after cursor is not one this log produced')
    }
    const start = match ? Number(match[1]) : 0
    const service = params.get('service') ?? ''
    const query = (params.get('q') ?? '').toLowerCase()
    const legOf = new Map(run.legs.map((leg) => [leg.id, leg]))
    const all = [...(state.logs[run.id] ?? [])]
      .sort((a, b) => a.at.localeCompare(b.at) || a.leg_id - b.leg_id || a.seq - b.seq)
      .filter((line) => {
        const leg = legOf.get(line.leg_id)
        if (step !== '' && leg?.step !== step) return false
        if (service !== '' && leg?.service !== service) return false
        if (level !== '' && line.level !== level) return false
        return query === '' || line.text.toLowerCase().includes(query)
      })
    const page = all.slice(start, start + limit)
    return json({ lines: page, next: page.length > 0 ? `c${start + page.length}` : after, gaps: state.logGaps[run.id] ?? [] })
  }),

  runRoute('POST', '/api/v1/runs/:id/start', 'view', (_ctx, run, me) => {
    // A restore starts with the restore permission, a deploy with run.
    if (!can(me, run.kind === 'restore' ? 'restore' : 'run', runTarget(run))) {
      return forbiddenResponse()
    }
    if (run.state !== 'planned') {
      return wrongState('start', run)
    }
    startRun(run, me)
    recordAudit('run.start', 'run', run.id, { manifest_id: run.manifest_id, next_state: run.state })
    return json(runView(run))
  }),

  runRoute('POST', '/api/v1/runs/:id/cancel', 'cancel', (_ctx, run, me) => {
    if (finalStates.includes(run.state)) {
      return wrongState('cancel', run)
    }
    const wasState = run.state
    run.cancel_requested = true
    appendRunLine(run, 'warn', `Cancel requested by ${me.name} while ${wasState}.`)
    if (wasState === 'running' || wasState === 'cancelling') {
      moveRun(run, 'cancelling', 'Waiting for the services already rolling to finish')
    } else {
      for (const leg of run.legs) {
        if (leg.state === 'pending' || leg.state === 'queued') leg.state = 'cancelled'
      }
      run.locks = []
      moveRun(run, 'cancelled', `Cancelled by ${me.name}`)
    }
    refreshSummary(run)
    recordAudit('run.cancel', 'run', run.id, { state: wasState })
    return json(runView(run))
  }),

  runRoute('POST', '/api/v1/runs/:id/legs/:leg/reconcile', 'restore', ({ params, body }, run, me) => {
    const outcome = text(fields(body).outcome)
    if (outcome !== 'succeeded' && outcome !== 'failed') {
      return invalid('outcome must be "succeeded" or "failed"')
    }
    const leg = unknownLeg(run, params.leg)
    if (run.state !== 'needs_reconciliation') {
      return conflict(`run is not in a state that allows this: it is ${run.state}`)
    }
    if (!leg) {
      return notFound('run or leg')
    }
    if (leg.state !== 'unknown') {
      return conflict(`run is not in a state that allows this: the leg is ${leg.state}, not unknown`)
    }
    leg.state = outcome
    leg.finished_at = now()
    appendRunLine(run, outcome === 'succeeded' ? 'ok' : 'warn', `${me.name} marked ${leg.step} for ${leg.service} as ${outcome}.`)
    settleReconciledRun(run)
    refreshSummary(run)
    recordAudit('run.reconcile', 'run', run.id, { leg: leg.id, outcome })
    return json(runView(run))
  }),

  runRoute('POST', '/api/v1/runs/:id/legs/:leg/check-again', 'restore', ({ params }, run, me) => {
    const leg = unknownLeg(run, params.leg)
    if (run.state !== 'needs_reconciliation') {
      return conflict(`run is not in a state that allows this: it is ${run.state}`)
    }
    if (!leg) {
      return notFound('run or leg')
    }
    if (leg.state !== 'unknown') {
      return conflict(`run is not in a state that allows this: the leg is ${leg.state}, not unknown`)
    }
    leg.state = 'queued'
    leg.attempt += 1
    refreshSummary(run)
    appendRunLine(run, 'info', `${me.name} asked to check ${leg.step} for ${leg.service} again.`)
    recordAudit('run.check_again', 'run', run.id, { leg: leg.id })
    return json(runView(run))
  }),

  // The route needs manage_access; the engine then wants an administrator.
  route('POST', '/api/v1/admin/runs/:id/release-locks', manageAccess, ({ me, params }) => {
    const run = findRun(params.id)
    if (!run) {
      return notFound('run')
    }
    if (!me?.admin) {
      return forbiddenResponse()
    }
    if (run.state !== 'needs_reconciliation') {
      return wrongState('release locks of', run)
    }
    const active = run.legs.find((leg) => ['queued', 'claimed', 'running'].includes(leg.state))
    if (active) {
      return wrongState('release locks of', run, `: a leg is still ${active.state}`)
    }
    run.locks = []
    moveRun(run, 'failed', `locks released by ${me.name} without reconciliation`)
    appendRunLine(run, 'warn', `Locks released by ${me.name} without reconciliation.`)
    recordAudit('run.release_locks', 'run', run.id)
    return json(runView(run))
  }),

  runRoute('POST', '/api/v1/runs/:id/restore', 'restore', ({ body }, run, me) => {
    const changed = changedServices(run)
    if (!state.plans[run.id] || changed.length === 0 || !finalStates.includes(run.state)) {
      return wrongState('restore', run, ': nothing in it can be restored')
    }
    const asked = fields(body).services
    const services = Array.isArray(asked) && asked.length > 0 ? asked.map(text) : changed
    const stranger = services.find((service) => !changed.includes(service))
    if (stranger) {
      return invalid(`the run did not change service "${stranger}"`)
    }
    const job = state.jobs.find((candidate) => candidate.id === run.job_source_id)
    if (!job) {
      return notFound('job')
    }
    const restore = createPlannedRun({
      job,
      environment: run.environment,
      services: Object.fromEntries(services.map((service) => [service, serviceVersionsOf(run)[service] ?? ''])),
      stepNames: [
        { name: 'restore-config', use: 'copy-config' },
        { name: 'restore-deploy', use: 'ecs-deploy' },
      ],
      kind: 'restore',
      restoreOf: run.id,
      me,
    })
    recordAudit('run.restore', 'run', restore.id, { source: run.id })
    if (fields(body).start === true) {
      restore.auto_start = true
      startRun(restore, me)
    }
    return json(runView(restore), 201)
  }),

  runRoute('POST', '/api/v1/runs/:id/rerun-failed', 'run', ({ body }, run, me) => {
    const broken = [...new Set(run.legs.filter((leg) => leg.kind === 'step' && ['failed', 'unknown', 'skipped', 'cancelled'].includes(leg.state)).map((leg) => leg.service))]
    const job = state.jobs.find((candidate) => candidate.id === run.job_source_id)
    if (broken.length === 0) {
      return wrongState('rerun', run, ': no service failed, was skipped or was cancelled')
    }
    if (!job) {
      return notFound('job')
    }
    const versions = serviceVersionsOf(run)
    const services = Object.fromEntries(broken.map((service) => [service, versions[service] ?? '']))
    const rerun = createPlannedRun({ job, environment: run.environment, services, selection: selectionOfServices(job, services), me })
    recordAudit('run.create', 'run', rerun.id, { rerun_of: run.id })
    if (fields(body).start === true) {
      rerun.auto_start = true
      startRun(rerun, me)
    }
    return json(runView(rerun), 201)
  }),

  runRoute('POST', '/api/v1/runs/:id/approve', 'approve', ({ body }, run, me) => {
    if (!approvalAbility(me, run).can) {
      return forbiddenResponse()
    }
    if (run.state !== 'waiting_approval' || run.approval?.decision !== '') {
      return conflict('This run was already decided.')
    }
    const request = fields(body)
    if (text(request.manifest_id) === '') {
      return invalid('manifest_id is required')
    }
    if (text(request.manifest_id) !== run.manifest_id) {
      return conflict('The plan changed. Reload and review it again.')
    }
    run.approval = { ...run.approval, decision: 'approved', decided_by: me.id, decided_by_name: me.name, decided_at: now(), comment: text(request.comment) }
    moveRun(run, 'queued', 'Waiting for its turn')
    appendRunLine(run, 'ok', `Approved by ${me.name}.`)
    recordAudit('run.approve', 'run', run.id, { manifest_id: run.manifest_id })
    return json(runView(run))
  }),

  runRoute('POST', '/api/v1/runs/:id/reject', 'approve', ({ body }, run, me) => {
    if (!approvalAbility(me, run).can) {
      return forbiddenResponse()
    }
    if (run.state !== 'waiting_approval' || run.approval?.decision !== '') {
      return conflict('This run was already decided.')
    }
    run.approval = { ...run.approval, decision: 'rejected', decided_by: me.id, decided_by_name: me.name, decided_at: now(), comment: text(fields(body).comment) }
    moveRun(run, 'rejected', `Rejected by ${me.name}`)
    appendRunLine(run, 'warn', `Rejected by ${me.name}.`)
    recordAudit('run.reject', 'run', run.id)
    return json(runView(run))
  }),

  // Mid-run approvals: none by default; a test lists some with server.use(http.get(...)).
  route('GET', '/api/v1/runs/:id/step-approvals', 'session', () => json({ step_approvals: [] })),
  route('GET', '/api/v1/step-approvals', 'session', () => json({ step_approvals: [] })),
  route('POST', '/api/v1/step-approvals/:id/approve', 'session', () => new HttpResponse(null, { status: 204 })),
  route('POST', '/api/v1/step-approvals/:id/reject', 'session', () => new HttpResponse(null, { status: 204 })),

  route('GET', '/api/v1/approvals', view, ({ me }) => {
    const approvals: ApprovalItem[] = state.runs
      .filter((run) => run.state === 'waiting_approval' && run.approval)
      .sort((a, b) => b.id - a.id)
      .map((run) => {
        const ability = approvalAbility(me as Me, run)
        return {
          run_id: run.id,
          job_source_id: run.job_source_id,
          job_id: run.job_id,
          job_name: run.job_name || run.job_id,
          environment: run.environment,
          label: run.label,
          manifest_id: run.manifest_id,
          requested_by_name: run.approval?.requested_by_name ?? run.requested_by_name,
          requested_at: run.approval?.requested_at ?? run.created_at,
          expires_at: run.approval?.expires_at ?? '',
          versions: Object.entries(serviceVersionsOf(run)).map(([service, version]) => ({ service, version })),
          can_approve: ability.can,
          reason: ability.reason,
        }
      })
    return json({ approvals })
  }),

  // Versions of the images a job's services can be deployed at, for one environment.
  route('GET', '/api/v1/jobs/:id/versions', view, ({ params, url }) => {
    const job = findJob(params.id)
    if (!job) {
      return notFound('job')
    }
    if (!job.definition) {
      return conflict('the job has no definition that can be run')
    }
    const environment = url.searchParams.get('environment') ?? ''
    if (!state.inventory.environments.some((candidate) => candidate.name === environment)) {
      return notFound('environment')
    }
    return json(versionsOfJob(job, environment))
  }),

  // The env-config branches of each group whose services have env files in the environment.
  route('GET', '/api/v1/jobs/:id/config-branches', view, ({ params, url }) => {
    const job = findJob(params.id)
    if (!job) {
      return notFound('job')
    }
    if (!job.definition) {
      return conflict('the job has no definition that can be run')
    }
    const environment = url.searchParams.get('environment') ?? ''
    if (!state.inventory.environments.some((candidate) => candidate.name === environment)) {
      return notFound('environment')
    }
    return json(configBranchesOfJob(job, environment))
  }),

  // ---- Freezes ----

  route('GET', '/api/v1/freezes', view, () => {
    const active = state.freezes.filter(isActiveFreeze)
    const ended = state.freezes
      .filter((freeze) => !isActiveFreeze(freeze))
      .sort((a, b) => (b.ended_at ?? b.expires_at).localeCompare(a.ended_at ?? a.expires_at))
    return json({ active, ended })
  }),

  route('POST', '/api/v1/admin/freezes', freezeGuard, ({ me, body }) => {
    const request = fields(body)
    const environment = text(request.environment).trim()
    const jobs = Array.isArray(request.jobs) ? request.jobs.map((job) => text(job).trim()) : []
    const reason = text(request.reason).trim()
    if (reason === '') {
      return invalid('reason is required')
    }
    if (!state.inventory.environments.some((candidate) => candidate.name === environment)) {
      return invalid(`environment "${environment}" is not in the inventory`)
    }
    const unknownJob = jobs.find((job) => !state.jobs.some((candidate) => candidate.job_id === job))
    if (unknownJob !== undefined) {
      return invalid(`job "${unknownJob}" is not registered`)
    }
    const expires = Date.parse(text(request.expires_at))
    if (Number.isNaN(expires) || expires <= Date.parse(now())) {
      return invalid('expires_at must be a time in the future')
    }
    if (expires > Date.parse(now()) + 30 * 86_400_000) {
      return invalid('a freeze lasts at most 30 days')
    }
    const freeze: Freeze = {
      id: takeId('freeze'),
      environment,
      jobs: [...new Set(jobs)],
      reason,
      created_by_name: me?.name ?? '',
      created_at: now(),
      expires_at: new Date(expires).toISOString(),
      ended_at: null,
      ended_by_name: '',
    }
    state.freezes.push(freeze)
    recordAudit('freeze.create', 'freeze', freeze.id, { environment, jobs, reason })
    return json(freeze, 201)
  }),

  route('DELETE', '/api/v1/admin/freezes/:id', liftFreezeGuard, ({ me, params }) => {
    const freeze = state.freezes.find((candidate) => String(candidate.id) === params.id)
    if (!freeze) {
      return notFound('freeze')
    }
    if (!isActiveFreeze(freeze)) {
      return conflict('The freeze has already ended.')
    }
    freeze.ended_at = now()
    freeze.ended_by_name = me?.name ?? ''
    recordAudit('freeze.delete', 'freeze', freeze.id)
    return noContent()
  }),

  // ---- Calendar ----

  route('GET', '/api/v1/calendar', view, ({ url }) => {
    const from = Date.parse(url.searchParams.get('from') ?? '')
    const to = Date.parse(url.searchParams.get('to') ?? '')
    if (Number.isNaN(from) || Number.isNaN(to)) {
      return invalid('from and to must be RFC 3339 times')
    }
    if (to <= from) {
      return invalid('to must be after from')
    }
    const environment = url.searchParams.get('environment') ?? ''
    const label = url.searchParams.get('label') ?? ''
    const matches = (item: { environment: string; label: string }) =>
      (environment === '' || item.environment === environment) && (label === '' || item.label === label)
    const within = (iso: string) => Date.parse(iso) >= from && Date.parse(iso) < to
    const calendar = state.calendar
    return json({
      ...calendar,
      from: new Date(from).toISOString(),
      to: new Date(to).toISOString(),
      freezes: calendar.freezes.filter(
        (freeze) => matches(freeze) && Date.parse(freeze.starts_at) < to && Date.parse(freeze.ends_at) > from,
      ),
      occurrences: calendar.occurrences.filter((item) => matches(item) && within(item.at)),
      runs: calendar.runs.filter((run) => matches(run) && within(run.created_at)),
    })
  }),

  route('GET', '/api/v1/calendar/feed', view, () => json(state.calendarFeed)),

  route('POST', '/api/v1/calendar/feed', view, () => {
    state.calendarFeed = { exists: true, created_at: calendarFeedCreatedAt, last_used_at: null }
    return json({ url: calendarFeedUrl, created_at: calendarFeedCreatedAt }, 201)
  }),

  route('DELETE', '/api/v1/calendar/feed', view, () => {
    if (!state.calendarFeed.exists) {
      return notFound('calendar feed')
    }
    state.calendarFeed = structuredClone(calendarFeedFixture)
    return noContent()
  }),

  // ---- Schedules ----

  route('GET', '/api/v1/schedules', view, ({ me, url }) => {
    const job = url.searchParams.get('job') ?? ''
    const environment = url.searchParams.get('environment') ?? ''
    const owner = url.searchParams.get('owner') ?? ''
    const scheduleState = url.searchParams.get('state') ?? ''
    const jobId = job === '' ? '' : (findJob(job)?.job_id ?? '\u0000')
    const schedules = state.schedules
      .filter((stored) => jobId === '' || stored.job_id === jobId)
      .filter((stored) => environment === '' || stored.environment === environment)
      .filter((stored) => owner === '' || String(stored.owner_id) === owner)
      .filter((stored) => scheduleState === '' || stored.state === scheduleState)
      .map((stored) => scheduleView(stored, me))
    return json({ schedules })
  }),

  route('GET', '/api/v1/schedules/:id', view, ({ me, params }) => {
    const stored = state.schedules.find((candidate) => String(candidate.id) === params.id)
    return stored ? json(scheduleDetailOf(stored, me)) : notFound('schedule')
  }),

  route('POST', '/api/v1/schedules', saveScheduleGuard, ({ me, body }) => saveSchedule(me, body)),

  route('PUT', '/api/v1/schedules/:id', saveScheduleGuard, ({ me, params, body }) => {
    const stored = state.schedules.find((candidate) => String(candidate.id) === params.id)
    if (!stored) {
      return notFound('schedule')
    }
    if (!can(me as Me, 'manage_schedules', scheduleTargetOf(stored.environment, stored.job_id))) {
      return forbiddenResponse()
    }
    return saveSchedule(me, body, stored)
  }),

  route('POST', '/api/v1/schedules/:id/pause', existingScheduleGuard, ({ me, params }) => {
    const stored = state.schedules.find((candidate) => String(candidate.id) === params.id)
    if (!stored) {
      return notFound('schedule')
    }
    if (stored.state === 'done') {
      return conflict('this schedule is done; edit it to run it again')
    }
    stored.state = 'paused'
    recordAudit('schedule.pause', 'schedule', stored.id, { name: stored.name })
    return json(scheduleDetailOf(stored, me))
  }),

  route('POST', '/api/v1/schedules/:id/resume', existingScheduleGuard, ({ me, params }) => {
    const stored = state.schedules.find((candidate) => String(candidate.id) === params.id)
    if (!stored) {
      return notFound('schedule')
    }
    if (stored.state === 'done') {
      return conflict('this schedule is done; edit it to run it again')
    }
    if (state.users.find((user) => user.id === stored.owner_id)?.disabled) {
      return conflict('the owner is disabled; edit the schedule to take it over')
    }
    stored.state = 'active'
    stored.pause_reason = ''
    recordAudit('schedule.resume', 'schedule', stored.id, { name: stored.name })
    return json(scheduleDetailOf(stored, me))
  }),

  route('DELETE', '/api/v1/schedules/:id', existingScheduleGuard, ({ params }) => {
    const index = state.schedules.findIndex((candidate) => String(candidate.id) === params.id)
    if (index < 0) {
      return notFound('schedule')
    }
    const [removed] = state.schedules.splice(index, 1)
    delete state.scheduleFirings[removed!.id]
    recordAudit('schedule.delete', 'schedule', removed!.id, { name: removed!.name })
    return noContent()
  }),

  // ---- Slack ----

  route('GET', '/api/v1/admin/slack', manageConnections, () => json(state.slack)),

  route('PUT', '/api/v1/admin/slack', manageConnections, ({ me, body }) => {
    if (text(fields(body).token).trim() === '') {
      return invalid('token is required')
    }
    state.slack = { token_set: true, set_at: now(), set_by_name: me?.name ?? '' }
    recordAudit('slack.update', 'slack', '')
    return json(state.slack)
  }),

  // A channel whose name contains "missing" answers like Slack's channel_not_found.
  route('POST', '/api/v1/admin/slack/test', manageConnections, ({ body }) => {
    const channel = text(fields(body).channel).trim()
    if (channel === '') {
      return invalid('channel is required')
    }
    if (!state.slack.token_set) {
      return json({ ok: false, code: 'not_configured' })
    }
    return json(channel.includes('missing') ? { ok: false, code: 'channel_not_found' } : { ok: true, code: '' })
  }),

  // ---- Weekly digests ----

  route('GET', '/api/v1/admin/digests', manageConnections, () => json(state.digests)),

  route('PUT', '/api/v1/admin/digests/:name', manageConnections, ({ me, params, body }) => {
    const input = fields(body)
    if (typeof input.weekday !== 'number' || !Number.isInteger(input.weekday) || input.weekday < 0 || input.weekday > 6) {
      return invalid('weekday must be 0 (Sunday) to 6 (Saturday)')
    }
    if (!/^([01]\d|2[0-3]):[0-5]\d$/.test(text(input.local_time))) {
      return invalid('the time must be written HH:MM, for example 20:00')
    }
    const timeZone = text(input.timezone).trim()
    if (!isKnownTimeZone(timeZone)) {
      return invalid(`"${timeZone}" is not a known time zone; use a name such as Europe/Berlin`)
    }
    const webhookURL = text(input.webhook_url)
    if (webhookURL !== '' && !webhookURL.startsWith('https://')) {
      return invalid('webhook_url: must be an https address')
    }
    const secret = text(input.webhook_secret)
    if (secret !== '' && webhookURL === '') {
      return invalid('webhook_secret needs a webhook_url')
    }
    if (secret !== '' && !/^[a-z][a-z0-9_]*$/.test(secret)) {
      return invalid('webhook_secret must use lower-case letters, digits and underscores, starting with a letter')
    }
    const channel = `#${params.name}`
    const team: TeamDigest = {
      channel,
      configured: true,
      enabled: input.enabled === true,
      weekday: input.weekday,
      local_time: text(input.local_time),
      timezone: timeZone,
      use_assistant: input.use_assistant === true,
      webhook_url: webhookURL,
      webhook_secret: secret,
      updated_by_name: me?.name ?? '',
      updated_at: now(),
      next_at: input.enabled === true ? '2026-12-14T08:00:00Z' : null,
      last_send: state.digests.teams.find((candidate) => candidate.channel === channel)?.last_send ?? null,
    }
    const index = state.digests.teams.findIndex((candidate) => candidate.channel === channel)
    if (index < 0) {
      state.digests.teams.push(team)
    } else {
      state.digests.teams[index] = team
    }
    recordAudit('digest.set', 'digest', params.name)
    return json(team)
  }),

  route('DELETE', '/api/v1/admin/digests/:name', manageConnections, ({ params }) => {
    const team = state.digests.teams.find((candidate) => candidate.channel === `#${params.name}`)
    if (!team?.configured) {
      return notFound('digest')
    }
    // The backend keeps past sends; only the setting goes back to its defaults.
    Object.assign(team, {
      configured: false,
      enabled: false,
      weekday: 1,
      local_time: '09:00',
      timezone: state.general.default_timezone || 'UTC',
      use_assistant: true,
      webhook_url: '',
      webhook_secret: '',
      updated_by_name: '',
      updated_at: null,
      next_at: null,
    })
    recordAudit('digest.delete', 'digest', params.name)
    return noContent()
  }),

  // ---- Assistant ----

  route('GET', '/api/v1/assistant/status', view, () => json(state.assistantStatus)),

  route('POST', '/api/v1/assistant/palette', 'session', () => json(paletteFillFixture)),

  route('GET', '/api/v1/assistant/conversations', 'session', () => json({ conversations: [] })),

  route('PUT', '/api/v1/assistant/requests/:id/feedback', 'session', noContent),

  route('POST', '/api/v1/assistant/cards/:id/opened', 'session', noContent),

  // ---- Terragrunt settings ----

  route('GET', '/api/v1/settings/terragrunt', manageConnections, () => json(state.terragrunt)),

  route('PUT', '/api/v1/settings/terragrunt', manageConnections, ({ body }) => {
    const input = fields(body)
    const plan = input.plan_retention
    if (plan !== 'run' && plan !== 'leg') {
      return invalid('plan_retention must be run or leg')
    }
    state.terragrunt = {
      image: text(input.image),
      other_images: stringList(input.other_images),
      run_locations: stringList(input.run_locations),
      plan_timeout_seconds: whole(input.plan_timeout_seconds),
      approval_timeout_seconds: whole(input.approval_timeout_seconds),
      apply_timeout_seconds: whole(input.apply_timeout_seconds),
      max_parallelism: whole(input.max_parallelism),
      plan_retention: plan,
      updated_at: now(),
      updated_by: state.session?.name ?? '',
    }
    recordAudit('settings.terragrunt.update', 'settings', 'terragrunt', { ...state.terragrunt })
    return json(state.terragrunt)
  }),

  // ---- Helm settings and private repositories ----

  route('GET', '/api/v1/settings/helm', manageConnections, () => json(state.helm)),

  route('PUT', '/api/v1/settings/helm', manageConnections, ({ body }) => {
    const input = fields(body)
    const clusters = Array.isArray(input.clusters)
      ? input.clusters.map((cluster: Fields) => ({ run_location: text(cluster.run_location), cluster: text(cluster.cluster) }))
      : []
    state.helm = {
      image: text(input.image),
      helm_version: text(input.helm_version),
      diff_version: text(input.diff_version),
      kubectl_version: text(input.kubectl_version),
      clusters,
      diff_timeout_seconds: whole(input.diff_timeout_seconds),
      approval_timeout_seconds: whole(input.approval_timeout_seconds),
      helm_timeout_seconds: whole(input.helm_timeout_seconds),
      updated_at: now(),
      updated_by: state.session?.name ?? '',
    }
    recordAudit('settings.helm.update', 'settings', 'helm', { image: state.helm.image })
    return json(state.helm)
  }),

  route('GET', '/api/v1/admin/helm-repositories', manageConnections, () => json({ repositories: state.helmRepositories })),

  // Only the last four characters of a password of 8 characters or more are kept; the password itself is never sent back.
  route('POST', '/api/v1/admin/helm-repositories', manageConnections, ({ body }) => {
    const request = fields(body)
    const name = text(request.name).trim()
    const password = text(request.password)
    if (name === '') {
      return invalid('name is required')
    }
    if (password === '') {
      return invalid('password is required')
    }
    if (state.helmRepositories.some((repository) => repository.name === name)) {
      return conflict(`name "${name}" is already used`)
    }
    const created: HelmRepository = {
      id: takeId('helm-repository'),
      name,
      url: text(request.url),
      username: text(request.username),
      password_hint: passwordHint(password),
      version: 1,
      created_at: now(),
      updated_at: now(),
    }
    state.helmRepositories.push(created)
    recordAudit('helm_repository.create', 'helm_repository', created.id, { name })
    return json(created, 201)
  }),

  route('PUT', '/api/v1/admin/helm-repositories/:id', manageConnections, ({ params, body }) => {
    const repository = state.helmRepositories.find((candidate) => String(candidate.id) === params.id)
    if (!repository) {
      return notFound('Helm repository')
    }
    const request = fields(body)
    if (whole(request.version) !== repository.version) {
      return conflict(staleEditMessage)
    }
    const url = text(request.url)
    const password = text(request.password)
    if (url !== repository.url && password === '') {
      return invalid('a new url needs the password sent again')
    }
    repository.url = url
    repository.username = text(request.username)
    if (password !== '') {
      repository.password_hint = passwordHint(password)
    }
    repository.version += 1
    repository.updated_at = now()
    recordAudit('helm_repository.update', 'helm_repository', repository.id, { name: repository.name })
    return json(repository)
  }),

  route('DELETE', '/api/v1/admin/helm-repositories/:id', manageConnections, ({ params }) => {
    const removed = state.helmRepositories.find((candidate) => String(candidate.id) === params.id)
    if (!removed) {
      return notFound('Helm repository')
    }
    state.helmRepositories = state.helmRepositories.filter((candidate) => candidate !== removed)
    recordAudit('helm_repository.delete', 'helm_repository', removed.id, { name: removed.name })
    return noContent()
  }),

  // ---- General settings ----

  route('GET', '/api/v1/settings/general', view, () => json(state.general)),

  route('PUT', '/api/v1/settings/general', manageConnections, ({ body }) => {
    const { week_start: weekStart, default_timezone: zone, default_job_repo: jobRepo, default_job_branch: jobBranch } = fields(body)
    if (weekStart !== 'sunday' && weekStart !== 'monday') {
      return invalid('week_start must be sunday or monday')
    }
    if (text(zone).trim() === '') {
      return invalid('default_timezone is required')
    }
    try {
      new Intl.DateTimeFormat('en', { timeZone: text(zone) })
    } catch {
      return invalid('default_timezone is not a known time zone')
    }
    const repo = text(jobRepo).trim()
    const branch = text(jobBranch).trim()
    if (repo !== '' && !/^[^\s/]+\/[^\s/]+$/.test(repo)) {
      return invalid(`default_job_repo "${repo}" must look like owner/name`)
    }
    if (/\s/.test(branch)) {
      return invalid('default_job_branch must not contain spaces')
    }
    state.general = { week_start: weekStart, default_timezone: text(zone), default_job_repo: repo, default_job_branch: branch }
    recordAudit('settings.general.update', 'settings', 'general', { ...state.general })
    return json(state.general)
  }),

  // ---- Secret references ----

  route('GET', '/api/v1/admin/secrets', viewSecrets, () =>
    json({ secrets: [...state.secrets].sort((a, b) => a.name.localeCompare(b.name)), ...state.secretsSettings }),
  ),

  route('POST', '/api/v1/admin/secrets', manageSecrets, ({ me, body }) => {
    const request = fields(body)
    const name = text(request.name)
    const label = text(request.label).trim()
    const arn = text(request.arn).trim()
    if (state.secretsSettings.account === '') {
      return errorResponse(422, 'invalid', 'secret references cannot be created yet: set YUMDRAKE_SECRETS_ACCOUNT to the AWS account Yumdrake runs in')
    }
    if (!/^[a-z][a-z0-9_]{0,62}$/.test(name)) {
      return invalid('name is invalid')
    }
    if (label === '' || label.length > 200) {
      return invalid('label is required and at most 200 characters')
    }
    const arnProblem = secretArnProblem(arn)
    if (arnProblem !== '') {
      return invalid(arnProblem)
    }
    const rotateBy = text(request.rotate_by)
    const owner = text(request.owner).trim()
    if (secretRotateByProblem(rotateBy) !== '') {
      return invalid(secretRotateByProblem(rotateBy))
    }
    if (secretOwnerProblem(owner) !== '') {
      return invalid(secretOwnerProblem(owner))
    }
    if (secretRotateByIsPast(rotateBy)) {
      return invalid('rotate_by cannot be in the past')
    }
    if (state.secrets.some((secret) => secret.name === name)) {
      return conflict('a secret with that name already exists')
    }
    const created: SecretRef = {
      id: takeId('secret'),
      name,
      label,
      arn,
      created_by: me?.id ?? null,
      created_by_name: me?.name ?? '',
      created_at: now(),
      updated_by: me?.id ?? null,
      updated_by_name: me?.name ?? '',
      updated_at: now(),
      value_changed_at: now(),
      rotate_by: rotateBy === '' ? null : rotateBy,
      owner,
      overdue: secretIsOverdue(rotateBy === '' ? null : rotateBy),
    }
    state.secrets.push(created)
    recordAudit('secret.create', 'secret', created.id, { name, label, arn, rotate_by: rotateBy, owner })
    return json(created, 201)
  }),

  route('PATCH', '/api/v1/admin/secrets/:id', manageSecrets, ({ me, params, body }) => {
    const secret = state.secrets.find((candidate) => String(candidate.id) === params.id)
    if (!secret) {
      return notFound('secret')
    }
    const request = fields(body)
    if ('name' in request) {
      return invalid('the name cannot be changed')
    }
    const changes = ['label', 'arn', 'rotate_by', 'owner', 'rotated'].some((key) => key in request)
    if (!changes) {
      return invalid('send a label, an arn, rotate_by, owner or rotated to change; the name cannot be changed')
    }
    const label = 'label' in request ? text(request.label).trim() : secret.label
    const arn = 'arn' in request ? text(request.arn).trim() : secret.arn
    const rotateBy = 'rotate_by' in request ? text(request.rotate_by) : (secret.rotate_by ?? '')
    const owner = 'owner' in request ? text(request.owner).trim() : secret.owner
    const rotated = request.rotated === true
    if (label === '' || label.length > 200) {
      return invalid('label is required and at most 200 characters')
    }
    const arnProblem = secretArnProblem(arn)
    if (arnProblem !== '') {
      return invalid(arnProblem)
    }
    if (secretRotateByProblem(rotateBy) !== '') {
      return invalid(secretRotateByProblem(rotateBy))
    }
    if (secretOwnerProblem(owner) !== '') {
      return invalid(secretOwnerProblem(owner))
    }
    if (rotateBy !== (secret.rotate_by ?? '') && secretRotateByIsPast(rotateBy)) {
      return invalid('rotate_by cannot be in the past')
    }
    // Marking rotated clears a rotate-by date that has come, unless the request sends a date.
    const clearsRotateBy = rotated && !('rotate_by' in request) && rotateBy !== '' && !secretRotateByIsAfterToday(rotateBy)
    const storedRotateBy = clearsRotateBy ? '' : rotateBy
    // A rotation is recorded at the real clock so the page can show it as today.
    if (rotated || arn !== secret.arn) {
      secret.value_changed_at = new Date().toISOString()
    }
    secret.label = label
    secret.arn = arn
    secret.rotate_by = storedRotateBy === '' ? null : storedRotateBy
    secret.owner = owner
    secret.overdue = secretIsOverdue(secret.rotate_by)
    secret.updated_by = me?.id ?? null
    secret.updated_by_name = me?.name ?? ''
    secret.updated_at = now()
    recordAudit('secret.update', 'secret', secret.id, {
      name: secret.name,
      label,
      arn,
      rotate_by: storedRotateBy,
      owner,
      ...(rotated ? { rotated: true } : {}),
    })
    return json(secret)
  }),

  route('DELETE', '/api/v1/admin/secrets/:id', manageSecrets, ({ params }) => {
    const index = state.secrets.findIndex((candidate) => String(candidate.id) === params.id)
    const secret = state.secrets[index]
    if (!secret) {
      return notFound('secret')
    }
    state.secrets.splice(index, 1)
    recordAudit('secret.delete', 'secret', secret.id, { name: secret.name, label: secret.label, arn: secret.arn })
    return noContent()
  }),

  // ---- The service page (Plan 9) ----
  route('GET', '/api/v1/services/:name', view, ({ me, params }) => {
    const service = state.services.find((candidate) => candidate.name === params.name)
    if (!service) return notFound('service')
    // Like the server: without view_inventory the definition (blocks and file text) is left out.
    const page = servicePageFixture(service)
    return json(me !== null && can(me, 'view_inventory') ? page : { ...page, service: { ...page.service, environments: {}, source: '' } })
  }),

  // ---- Queue and system health (Plan 9) ----
  route('GET', '/api/v1/queue', view, () => json(queueFixture())),
  route('GET', '/api/v1/system/health', manageConnections, () => json(healthFixture())),

  // ---- Overview (Plan 9) ----
  route('GET', '/api/v1/analytics/overview', view, ({ url }) => {
    const days = Number(url.searchParams.get('days') ?? '14')
    return json(overviewFixture(days, url.searchParams.get('label') ?? ''))
  }),

  // ---- Step health ----
  route('GET', '/api/v1/analytics/step-health/types', view, () => json(stepTypesFixture())),
  route('GET', '/api/v1/analytics/step-health/breakdown', view, ({ url }) =>
    json(stepBreakdownFixture(url.searchParams.get('use') ?? '', url.searchParams.get('by') === 'job' ? 'job' : 'service')),
  ),
  route('GET', '/api/v1/analytics/step-health/runs', view, ({ url }) => json(stepRunsFixture(url.searchParams.get('use') ?? ''))),
]
