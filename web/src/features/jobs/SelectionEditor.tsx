import { useId, useState, type ReactNode } from 'react'
import type { UseQueryResult } from '@tanstack/react-query'
import type { ApiError } from '../../api/error'
import type { EnvironmentSummary, GroupVersions, JobConfigBranches, JobGroup, JobVersions } from '../../api/types'
import { Button, Card, Checkbox, ErrorState, Field, Loading, Note, Select, TextInput } from '../../ui'
import {
  availableServices,
  groupVersion,
  latestReleaseTag,
  overrideOf,
  serviceKey,
  unavailableReason,
  type Choices,
} from './runSelection'
import './run-tab.css'

/** The reason a requires entry refuses this service's version, or undefined when it allows it. */
function refusalOf(versions: GroupVersions | undefined, service: string, tag: string): string | undefined {
  const verdict = versions?.services[service]?.find((item) => item.tag === tag)?.requires
  return verdict && !verdict.ok ? verdict.reason : undefined
}

export interface SelectionEditorProps {
  groups: JobGroup[]
  environment: EnvironmentSummary
  environments: EnvironmentSummary[]
  /** Environments that are listed but cannot be chosen, each with the reason shown beside it. */
  disabledEnvironments?: Record<string, string>
  onEnvironment(name: string): void
  /** The versions of the job in `environment`. Keep the previous answer while the next one loads. */
  versionsQuery: UseQueryResult<JobVersions, ApiError>
  /** The env-config branches of each group that has env files. Without it (or while it loads) no branch control is shown. */
  configBranches?: JobConfigBranches
  choices: Choices
  onChange(update: (current: Choices) => Choices): void
  /** Whether the person may use the controls at all. */
  allowed: boolean
  /** Shown under the environment when `allowed` is false. */
  notAllowedNote?: ReactNode
  /** Drawn between the environment and the groups: the job's questions come before what it deploys. */
  beforeGroups?: ReactNode
}

/**
 * The "Env config branch" control of a group: a text field with the repository's branches as suggestions, so a
 * branch can be picked or typed. Empty means the branch named like the version.
 */
function ConfigBranchField({
  group,
  repos,
  version,
  value,
  disabled,
  onChange,
}: {
  group: JobGroup
  repos: JobConfigBranches['groups'][number]['repos']
  version: string
  value: string
  disabled: boolean
  onChange(branch: string): void
}) {
  const listId = useId()
  const branches = [...new Set(repos.flatMap((repo) => repo.branches))]
  const problems = repos.filter((repo) => repo.unavailable !== '')
  const problemIds = problems.map((repo) => `${listId}-problem-${repo.repo}`)
  return (
    <div className="run-group-config-branch">
      <Field label="Env config branch" hint={`Where ${group.label} reads its env files. Left empty, it is the branch named like the version.`}>
        <TextInput
          className="mono"
          list={listId}
          aria-label={`${group.label} env config branch`}
          aria-describedby={problemIds.length > 0 ? problemIds.join(' ') : undefined}
          value={value}
          disabled={disabled}
          placeholder={version === '' ? 'Same as version' : `Same as version (${version})`}
          autoComplete="off"
          spellCheck={false}
          onChange={(event) => onChange(event.target.value.trim())}
        />
      </Field>
      <datalist id={listId}>
        {branches.map((branch) => (
          <option key={branch} value={branch} />
        ))}
      </datalist>
      {problems.map((repo) => (
        <p key={repo.repo} id={`${listId}-problem-${repo.repo}`} className="job-sub">{`${repo.repo}: ${repo.unavailable}`}</p>
      ))}
    </div>
  )
}

/**
 * The environment, "set all versions" and group cards of the Run form. The Run tab and the schedule form
 * share it, so a schedule is chosen with exactly the controls a run is.
 */
export function SelectionEditor({
  groups,
  environment,
  environments,
  disabledEnvironments = {},
  onEnvironment,
  versionsQuery,
  configBranches,
  choices,
  onChange: change,
  allowed,
  notAllowedNote,
  beforeGroups,
}: SelectionEditorProps) {
  // The `group/service` row whose own version picker is open.
  const [editing, setEditing] = useState<string | null>(null)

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
            setEditing(null)
            onEnvironment(event.target.value)
          }}
        >
          {environments.map((candidate) => {
            const reason = disabledEnvironments[candidate.name]
            return (
              <option key={candidate.name} value={candidate.name} disabled={reason !== undefined && candidate.name !== environment.name}>
                {reason === undefined ? `${candidate.name} (${candidate.label})` : `${candidate.name} (${candidate.label}) - ${reason}`}
              </option>
            )
          })}
        </Select>
      </Field>
      <p className="job-sub">
        One environment for the whole run. {environment.name} is labelled {environment.label} and lives in AWS account{' '}
        <span className="mono">{environment.aws_account}</span>.
      </p>
      {!allowed && (notAllowedNote ?? <Note>Your role may not run jobs in {environment.label}</Note>)}
      {versionsQuery.isPlaceholderData && <p className="job-sub" role="status">Reading the versions in {environment.name}…</p>}
      </div>
    </Card>
  )

  if (versionsQuery.isPending) {
    return (
      <>
        {environmentCard()}
        {beforeGroups}
        <Loading />
      </>
    )
  }
  if (versionsQuery.isError) {
    return (
      <>
        {environmentCard()}
        {beforeGroups}
        <ErrorState error={versionsQuery.error} onRetry={() => void versionsQuery.refetch()} />
      </>
    )
  }

  const data = versionsQuery.data
  const configRepos = (groupId: string) => configBranches?.groups.find((entry) => entry.group === groupId)?.repos ?? []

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

  return (
    <>
      {environmentCard(quickSet || undefined)}
      {beforeGroups}
      {groups.map((group) => {
          const versions = data.groups[group.id]
          const members = group.services ?? []
          const available = availableServices(group, versions)
          const selected = available.filter((service) => !choices.unticked[serviceKey(group, service)])
          const version = groupVersion(group, versions, choices)
          const common = versions?.common ?? []
          // A tag is greyed at group level when a selected service that takes the group version refuses it.
          const takesGroupVersion = selected.filter((service) => overrideOf(group, service, versions, choices) === '')
          const groupRefusal = (tag: string) =>
            takesGroupVersion.map((service) => refusalOf(versions, service, tag)).find((reason) => reason !== undefined)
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
                    <option value="">{common.length === 0 ? 'No common version' : 'Choose a version'}</option>
                    {common.map((tag, index) => {
                      const reason = groupRefusal(tag)
                      return (
                        <option key={tag} value={tag} className={reason === undefined ? undefined : 'run-option-refused'} title={reason}>
                          {index === 0 ? `${tag} (newest)` : tag}
                        </option>
                      )
                    })}
                  </Select>
                </div>
              )}
              {group.needs_version && (configRepos(group.id).length > 0 || (choices.configBranches[group.id] ?? '') !== '') && (
                <ConfigBranchField
                  group={group}
                  repos={configRepos(group.id)}
                  version={version}
                  value={choices.configBranches[group.id] ?? ''}
                  disabled={!allowed}
                  onChange={(branch) =>
                    change((current) => {
                      const configBranches = { ...current.configBranches }
                      if (branch === '') delete configBranches[group.id]
                      else configBranches[group.id] = branch
                      return { ...current, configBranches }
                    })
                  }
                />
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
                                    {tags.map((tag) => {
                                      const reason = refusalOf(versions, service, tag)
                                      return (
                                        <option key={tag} value={tag} className={reason === undefined ? undefined : 'run-option-refused'} title={reason}>
                                          {tag}
                                        </option>
                                      )
                                    })}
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
    </>
  )
}
