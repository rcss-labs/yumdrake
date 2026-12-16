import type { GroupVersions, JobGroup, JobVersions, Selection } from '../../api/types'

export const plural = (count: number) => (count === 1 ? 'service' : 'services')

/** What the person has chosen so far, beyond the defaults (every available service, no version yet). */
export interface Choices {
  /** `group/service` keys of services the person unticked. */
  unticked: Record<string, true>
  /** group id -> chosen version; absent means none is chosen yet. */
  versions: Record<string, string>
  /** `group/service` -> version override; absent means the group's version. */
  overrides: Record<string, string>
  /** group id -> env-config branch; absent means the branch named like the version. Kept when the version changes. */
  configBranches: Record<string, string>
}

export const serviceKey = (group: JobGroup, service: string) => `${group.id}/${service}`

/** Services of a group whose versions could be read in this environment, in the job's order. */
export function availableServices(group: JobGroup, versions: GroupVersions | undefined): string[] {
  return (group.services ?? []).filter((service) => versions !== undefined && service in versions.services && !(service in versions.unavailable))
}

export function unavailableReason(service: string, versions: GroupVersions | undefined): string {
  return versions?.unavailable[service] ?? 'its versions could not be read'
}

/**
 * The group's version: the one chosen, if this environment has it. '' when none is chosen: a version is never
 * picked for the person, so a run cannot deploy the newest one by accident.
 */
export function groupVersion(group: JobGroup, versions: GroupVersions | undefined, choices: Choices): string {
  if (!group.needs_version) return ''
  const common = versions?.common ?? []
  const chosen = choices.versions[group.id]
  return chosen !== undefined && common.includes(chosen) ? chosen : ''
}

/** A service's own version, if one was chosen and this environment has it; '' means the group's version. */
export function overrideOf(group: JobGroup, service: string, versions: GroupVersions | undefined, choices: Choices): string {
  const chosen = choices.overrides[serviceKey(group, service)]
  if (!chosen) return ''
  return (versions?.services[service] ?? []).some((item) => item.tag === chosen) ? chosen : ''
}

/** The create body for the current choices. Groups with nothing selected are left out. */
export function buildSelection(groups: JobGroup[], data: JobVersions, choices: Choices) {
  const selection: Selection = {}
  const lines: { group: JobGroup; version: string; configBranch: string; count: number; overrides: [string, string][] }[] = []
  // missingVersion: a selected group still has no version. unchosen names the ones that only wait for a choice;
  // a group left out of it has no version that all its services share.
  let missingVersion = false
  const unchosen: JobGroup[] = []
  for (const group of groups) {
    const versions = data.groups[group.id]
    const selected = availableServices(group, versions).filter((service) => !choices.unticked[serviceKey(group, service)])
    if (selected.length === 0) continue
    const version = groupVersion(group, versions, choices)
    if (group.needs_version && version === '') {
      missingVersion = true
      if ((versions?.common ?? []).length > 0) unchosen.push(group)
    }
    const effective = (service: string) => (group.needs_version ? overrideOf(group, service, versions, choices) || version : '')
    const overrides = selected.filter((service) => effective(service) !== version).map((service): [string, string] => [service, effective(service)])
    // The engine selects only the services a group names (an absent `services` selects none), so every selected service is named.
    const configBranch = group.needs_version ? choices.configBranches[group.id] : undefined
    selection[group.id] = {
      version,
      ...(configBranch ? { config_branch: configBranch } : {}),
      services: Object.fromEntries(selected.map((service) => [service, effective(service)])),
    }
    lines.push({ group, version, configBranch: configBranch ?? '', count: selected.length, overrides })
  }
  return { selection, lines, missingVersion, unchosen }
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


/** The choices that would build `selection` again: a group left out is unticked, and a service's own version is an override. */
export function choicesFromSelection(groups: JobGroup[], selection: Selection): Choices {
  const choices: Choices = { unticked: {}, versions: {}, overrides: {}, configBranches: {} }
  for (const group of groups) {
    const chosen = selection[group.id]
    for (const service of group.services ?? []) {
      const own = chosen?.services?.[service]
      if (own === undefined) {
        choices.unticked[serviceKey(group, service)] = true
      } else if (own !== '' && own !== chosen?.version) {
        choices.overrides[serviceKey(group, service)] = own
      }
    }
    if (chosen?.version) choices.versions[group.id] = chosen.version
    if (chosen?.config_branch) choices.configBranches[group.id] = chosen.config_branch
  }
  return choices
}

/** Nothing chosen beyond the defaults. */
export const emptyChoices: Choices = { unticked: {}, versions: {}, overrides: {}, configBranches: {} }

/** What the Run tab hands to the New schedule form in router state: the job, the environment and the choices so far. */
export interface ScheduleDraft {
  job: string
  environment: string
  choices: Choices
  /** What was typed for the job's inputs, as text, by name. */
  inputs?: Record<string, string>
}
