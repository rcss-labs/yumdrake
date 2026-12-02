import { useState, type ReactNode } from 'react'
import { useNavigate, useSearchParams } from 'react-router-dom'
import { errorMessage } from '../../api/client'
import { useCan } from '../../api/hooks'
import type { CreateRunRequest, EnvironmentSummary, GroupVersions, JobDetail, JobGroup, JobVersions, Selection } from '../../api/types'
import { Button, Card, Checkbox, ConfirmDialog, ErrorState, Field, Loading, Note, ProblemList, Select } from '../../ui'
import { FreezeBanner } from '../freezes/FreezeBanner'
import { useInventory } from '../inventory/queries'
import { useJobVersions } from '../runs/queries'
import { useCreateRun } from './runQueries'
import './run-tab.css'

const plural = (count: number) => (count === 1 ? 'service' : 'services')

/** What the person has chosen so far, beyond the defaults (every available service, the newest common version). */
interface Choices {
  /** `group/service` keys of services the person unticked. */
  unticked: Record<string, true>
  /** group id -> chosen version; absent means the newest common one. */
  versions: Record<string, string>
  /** `group/service` -> version override; absent means the group's version. */
  overrides: Record<string, string>
}

const serviceKey = (group: JobGroup, service: string) => `${group.id}/${service}`

/** Services of a group whose versions could be read in this environment, in the job's order. */
function availableServices(group: JobGroup, versions: GroupVersions | undefined): string[] {
  return (group.services ?? []).filter((service) => versions !== undefined && service in versions.services && !(service in versions.unavailable))
}

function unavailableReason(service: string, versions: GroupVersions | undefined): string {
  return versions?.unavailable[service] ?? 'its versions could not be read'
}

/** The group's version: the one chosen if this environment has it, else the newest common one. */
function groupVersion(group: JobGroup, versions: GroupVersions | undefined, choices: Choices): string {
  if (!group.needs_version) return ''
  const common = versions?.common ?? []
  const chosen = choices.versions[group.id]
  return chosen !== undefined && common.includes(chosen) ? chosen : (common[0] ?? '')
}

/** A service's own version, if one was chosen and this environment has it; '' means the group's version. */
function overrideOf(group: JobGroup, service: string, versions: GroupVersions | undefined, choices: Choices): string {
  const chosen = choices.overrides[serviceKey(group, service)]
  if (!chosen) return ''
  return (versions?.services[service] ?? []).some((item) => item.tag === chosen) ? chosen : ''
}

/** The create body for the current choices. Groups with nothing selected are left out. */
function buildSelection(groups: JobGroup[], data: JobVersions, choices: Choices) {
  const selection: Selection = {}
  const lines: { group: JobGroup; version: string; count: number; overrides: [string, string][] }[] = []
  let missingVersion = false
  for (const group of groups) {
    const versions = data.groups[group.id]
    const selected = availableServices(group, versions).filter((service) => !choices.unticked[serviceKey(group, service)])
    if (selected.length === 0) continue
    const version = groupVersion(group, versions, choices)
    if (group.needs_version && version === '') missingVersion = true
    const effective = (service: string) => (group.needs_version ? overrideOf(group, service, versions, choices) || version : '')
    const overrides = selected.filter((service) => effective(service) !== version).map((service): [string, string] => [service, effective(service)])
    // The engine selects only the services a group names (an absent `services` selects none), so every selected service is named.
    selection[group.id] = { version, services: Object.fromEntries(selected.map((service) => [service, effective(service)])) }
    lines.push({ group, version, count: selected.length, overrides })
  }
  return { selection, lines, missingVersion }
}

const releaseTag = /^v(\d+)\.(\d+)\.(\d+)$/

/** The highest vMAJOR.MINOR.PATCH among tags, compared as numbers (v2.213.0 is above v2.9.4); '' when there is none. */
export function latestReleaseTag(tags: string[]): string {
  let best = ''
  let bestParts: number[] = []
  for (const tag of tags) {
    const match = releaseTag.exec(tag)
    if (!match) continue
    const parts = match.slice(1).map(Number)
    const index = parts.findIndex((part, at) => part !== bestParts[at])
    if (best === '' || (index !== -1 && parts[index]! > bestParts[index]!)) {
      best = tag
      bestParts = parts
    }
  }
  return best
}

interface RunFormProps {
  job: JobDetail
  groups: JobGroup[]
  environment: EnvironmentSummary
  environments: EnvironmentSummary[]
  onEnvironment(name: string): void
}

function RunForm({ job, groups, environment, environments, onEnvironment }: RunFormProps) {
  const canDo = useCan()
  const navigate = useNavigate()
  // Choices outlive a change of environment, and the previous environment's lists stay on screen until the
  // new ones arrive; a choice the new environment does not have falls back to the default.
  const versionsQuery = useJobVersions(job.job_id, environment.name, { keepPrevious: true })
  const create = useCreateRun(job.job_id)
  const [choices, setChoices] = useState<Choices>({ unticked: {}, versions: {}, overrides: {} })
  // The `group/service` row whose own version picker is open.
  const [editing, setEditing] = useState<string | null>(null)
  const [confirming, setConfirming] = useState(false)

  const allowed = canDo('run', { label: environment.label, environment: environment.name, folderId: job.folder_id })
  const approvalNeeded = (job.definition?.approval?.labels ?? []).includes(environment.label)

  // Any change to the choices clears the last answer of the server, which was about the old choices.
  const change = (update: (current: Choices) => Choices) => {
    create.reset()
    setChoices(update)
  }

  const environmentCard = (quickSet?: ReactNode) => (
    <Card className={quickSet ? 'run-card run-env-card' : 'run-card'}>
      {quickSet}
      <div className="run-env-pick">
      <h2>Environment</h2>
      <Field label="Environment">
        <Select
          className="run-env"
          value={environment.name}
          onChange={(event) => {
            create.reset()
            setEditing(null)
            onEnvironment(event.target.value)
          }}
        >
          {environments.map((candidate) => (
            <option key={candidate.name} value={candidate.name}>{`${candidate.name} (${candidate.label})`}</option>
          ))}
        </Select>
      </Field>
      <p className="job-sub">
        One environment for the whole run. {environment.name} is labelled {environment.label} and lives in AWS account{' '}
        <span className="mono">{environment.aws_account}</span>.
      </p>
      {!allowed && <Note>Your role may not run jobs in {environment.label}</Note>}
      {versionsQuery.isPlaceholderData && <p className="job-sub" role="status">Reading the versions in {environment.name}…</p>}
      </div>
    </Card>
  )

  if (versionsQuery.isPending) {
    return (
      <div className="run-layout">
        <div className="run-main">{environmentCard()}<Loading /></div>
      </div>
    )
  }
  if (versionsQuery.isError) {
    return (
      <div className="run-layout">
        <div className="run-main">
          {environmentCard()}
          <ErrorState error={versionsQuery.error} onRetry={() => void versionsQuery.refetch()} />
        </div>
      </div>
    )
  }

  const data = versionsQuery.data
  const { selection, lines, missingVersion } = buildSelection(groups, data, choices)
  const total = lines.reduce((sum, line) => sum + line.count, 0)
  const canPlan = allowed && total > 0 && !missingVersion && !create.isPending && !versionsQuery.isPlaceholderData

  // The run starts as soon as its plan is ready, so a label that needs approval is confirmed here, before it is created.
  const run = () => {
    setConfirming(false)
    const request: CreateRunRequest = { environment: environment.name, selection, start: true }
    create.mutate(request, { onSuccess: (created) => navigate(`/runs/${created.id}`) })
  }

  // "Set to dev" and "Set to <latest vX.Y.Z>" put every group that deploys a version on one tag; a tag is offered
  // only when every such group has it, since a group's list holds the tags all its services share.
  const versionGroups = groups.filter((group) => group.needs_version)
  const commons = versionGroups.map((group) => data.groups[group.id]?.common ?? [])
  const everyGroupHas = (tag: string) => tag !== '' && commons.every((common) => common.includes(tag))
  const latest = latestReleaseTag((commons[0] ?? []).filter(everyGroupHas))
  const devShared = everyGroupHas('dev')
  const setAll = (tag: string) => {
    setEditing(null)
    change((current) => ({ ...current, versions: Object.fromEntries(versionGroups.map((group) => [group.id, tag])) }))
  }
  const quickNote = !devShared && latest === ''
    ? 'Not every group has a dev or vX.Y.Z version.'
    : !devShared
      ? 'Not every group has a dev version.'
      : latest === ''
        ? 'No vX.Y.Z version is shared by every group.'
        : 'Sets every group to that version. A service given its own version keeps it.'
  const quickSet = versionGroups.length > 0 && (
    <div className="run-quick" role="group" aria-label="Set every version">
      <span className="run-quick-title">Set all versions</span>
      <Button size="sm" disabled={!allowed || !devShared} onClick={() => setAll('dev')}>
        Set to dev
      </Button>
      <Button size="sm" disabled={!allowed || latest === ''} onClick={() => setAll(latest)}>
        {latest === '' ? 'Set to latest v tag' : `Set to ${latest}`}
      </Button>
      <p className="job-sub">{quickNote}</p>
    </div>
  )

  const failure = create.error
  const problems = failure?.problems ?? []

  return (
    <div className="run-layout">
      <div className="run-main">
        {environmentCard(quickSet || undefined)}
        {groups.map((group) => {
          const versions = data.groups[group.id]
          const members = group.services ?? []
          const available = availableServices(group, versions)
          const selected = available.filter((service) => !choices.unticked[serviceKey(group, service)])
          const version = groupVersion(group, versions, choices)
          const common = versions?.common ?? []
          // Services the environment has come first, in the job's order; the ones it lacks follow, greyed, with the reason.
          const ordered = [...available, ...members.filter((service) => !available.includes(service))]
          const toggle = (key: string) =>
            change((current) => {
              const unticked = { ...current.unticked }
              if (unticked[key]) delete unticked[key]
              else unticked[key] = true
              return { ...current, unticked }
            })
          const setOverride = (key: string, tag: string) =>
            change((current) => {
              const overrides = { ...current.overrides }
              if (tag === '') delete overrides[key]
              else overrides[key] = tag
              return { ...current, overrides }
            })
          return (
            <Card key={group.id} className="run-card run-group">
              <div className="run-group-head">
                <Checkbox
                  label={
                    <span className="run-group-label">
                      <span className="run-group-name">{group.label}</span>
                      <span className="job-sub">{`${selected.length} of ${members.length} selected`}</span>
                    </span>
                  }
                  checked={available.length > 0 && selected.length === available.length}
                  disabled={!allowed || available.length === 0}
                  onChange={() =>
                    change((current) => {
                      const unticked = { ...current.unticked }
                      for (const service of available) {
                        if (selected.length === available.length) unticked[serviceKey(group, service)] = true
                        else delete unticked[serviceKey(group, service)]
                      }
                      return { ...current, unticked }
                    })
                  }
                />
              </div>
              {group.needs_version && (
                <div className="run-group-version">
                  <span className="run-group-version-label" aria-hidden="true">Version</span>
                  <Select
                    className="mono"
                    aria-label={`${group.label} version`}
                    value={version}
                    disabled={!allowed || common.length === 0}
                    onChange={(event) => change((current) => ({ ...current, versions: { ...current.versions, [group.id]: event.target.value } }))}
                  >
                    {common.length === 0 && <option value="">No common version</option>}
                    {common.map((tag, index) => (
                      <option key={tag} value={tag}>{index === 0 ? `${tag} (newest)` : tag}</option>
                    ))}
                  </Select>
                </div>
              )}
              <div className="run-services-wrap">
                <table className="run-services" aria-label={`${group.label} services`}>
                  <thead>
                    <tr>
                      <th scope="col" className="run-col-check"><span className="ui-visually-hidden">Deploy</span></th>
                      <th scope="col">Service</th>
                      <th scope="col">{group.needs_version ? 'Version' : ''}</th>
                      <th scope="col"><span className="ui-visually-hidden">Change</span></th>
                    </tr>
                  </thead>
                  <tbody>
                    {ordered.map((service) => {
                      const key = serviceKey(group, service)
                      const isAvailable = available.includes(service)
                      const reasonId = `run-reason-${group.id}-${service}`
                      const tags = (versions?.services[service] ?? []).map((item) => item.tag)
                      const override = overrideOf(group, service, versions, choices) || undefined
                      const ticked = isAvailable && !choices.unticked[key]
                      const isEditing = editing === key
                      return (
                        <tr key={service} className={!isAvailable ? 'run-row-absent' : ticked ? undefined : 'run-row-off'}>
                          <td className="run-col-check">
                            {members.length > 1 && (
                              <input
                                type="checkbox"
                                aria-label={service}
                                checked={ticked}
                                disabled={!allowed || !isAvailable}
                                aria-describedby={isAvailable ? undefined : reasonId}
                                onChange={() => toggle(key)}
                              />
                            )}
                          </td>
                          <td className="run-col-name mono">{service}</td>
                          {!isAvailable ? (
                            <td colSpan={2} id={reasonId} className="job-sub">{`Not available: ${unavailableReason(service, versions)}`}</td>
                          ) : (
                            <>
                              <td className="run-col-version">
                                {!group.needs_version ? null : isEditing ? (
                                  <Select
                                    size="sm"
                                    className="mono"
                                    aria-label={`Version for ${service}`}
                                    value={override ?? ''}
                                    disabled={!allowed}
                                    onChange={(event) => {
                                      setOverride(key, event.target.value)
                                      setEditing(null)
                                    }}
                                  >
                                    <option value="">Same as the group</option>
                                    {tags.map((tag) => (
                                      <option key={tag} value={tag}>{tag}</option>
                                    ))}
                                  </Select>
                                ) : override ? (
                                  <span className="run-pill run-pill-override mono" title={override}>{override}</span>
                                ) : (
                                  <span className="run-pill">group version</span>
                                )}
                              </td>
                              <td className="run-col-action">
                                {group.needs_version && allowed && (
                                  isEditing ? (
                                    <Button size="sm" className="run-row-btn" aria-label={`Done changing ${service}`} onClick={() => setEditing(null)}>Done</Button>
                                  ) : override ? (
                                    <Button size="sm" className="run-row-btn" aria-label={`Reset version of ${service}`} onClick={() => setOverride(key, '')}>Reset</Button>
                                  ) : (
                                    <Button size="sm" className="run-row-btn" aria-label={`Change version of ${service}`} onClick={() => setEditing(key)}>Change</Button>
                                  )
                                )}
                              </td>
                            </>
                          )}
                        </tr>
                      )
                    })}
                  </tbody>
                </table>
              </div>
            </Card>
          )
        })}
        {groups.some((group) => group.needs_version) && (
          <p className="job-sub">A group's version list shows the tags every service of the group has.</p>
        )}
      </div>

      <Card className="run-card run-summary">
        <h2>{`Plan for ${environment.name}`}</h2>
        <FreezeBanner environment={environment.name} job={job.job_id} />
        {total === 0 ? (
          <p className="job-sub">Nothing is selected yet</p>
        ) : (
          <>
            <p>{`${total} ${plural(total)} selected`}</p>
            <ol className="run-plan-list">
              {lines.map((line) => (
                <li key={line.group.id}>
                  {line.group.needs_version
                    ? `${line.group.label}: ${line.count} ${plural(line.count)} at ${line.version || 'no version'}`
                    : `${line.group.label}: ${line.count} ${plural(line.count)}`}
                  {line.overrides.map(([service, tag]) => (
                    <span key={service} className="run-override">{`${service} at ${tag}`}</span>
                  ))}
                </li>
              ))}
            </ol>
          </>
        )}
        {missingVersion && <Note tone="warning">A selected group has no version that all its services share, so it cannot be planned.</Note>}
        {approvalNeeded && (
          <Note tone="warning">
            This job needs approval in {environment.label}. The run starts planning at once, then waits until someone approves it.
          </Note>
        )}
        {failure &&
          (problems.length > 0 ? (
            <Note tone="error">
              <p>The selection cannot be planned.</p>
              <ProblemList problems={problems} />
            </Note>
          ) : (
            <Note tone="error">{errorMessage(failure)}</Note>
          ))}
        {allowed && (
          <Button variant="primary" disabled={!canPlan} loading={create.isPending} onClick={approvalNeeded ? () => setConfirming(true) : run}>
            Run
          </Button>
        )}
        <ConfirmDialog
          open={confirming}
          title={`Run in ${environment.name}?`}
          body={`This job needs approval in ${environment.label}. The run will wait for approval before anything is deployed.`}
          confirmLabel="Run and wait for approval"
          onConfirm={run}
          onCancel={() => setConfirming(false)}
        />
      </Card>
    </div>
  )
}

export function RunTab({ job }: { job: JobDetail }) {
  const [searchParams, setSearchParams] = useSearchParams()
  const inventory = useInventory()
  const definition = job.definition

  if (!job.runnable || !definition) {
    return (
      <Note tone="error">
        This job cannot be run. {job.sync_error || 'No good version of the file has been read yet.'}
      </Note>
    )
  }
  if (inventory.isPending) return <Loading />
  if (inventory.isError) return <ErrorState error={inventory.error} onRetry={() => void inventory.refetch()} />

  const labels = definition.labels ?? []
  const environments = inventory.data.environments.filter((environment) => labels.includes(environment.label))
  const requested = searchParams.get('env')
  const environment = environments.find((candidate) => candidate.name === requested) ?? environments[0]
  if (!environment) {
    return <Note>No environment in the inventory has a label this job permits.</Note>
  }

  const chooseEnvironment = (name: string) =>
    setSearchParams(
      (current) => {
        const next = new URLSearchParams(current)
        next.set('tab', 'run')
        next.set('env', name)
        return next
      },
      { replace: true },
    )

  return (
    <RunForm
      job={job}
      groups={definition.groups ?? []}
      environment={environment}
      environments={environments}
      onEnvironment={chooseEnvironment}
    />
  )
}
