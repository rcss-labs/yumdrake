import type { JobRequirement } from '../../api/types'

// Words for one requires entry, shown on the job page. The server decides whether a run is allowed;
// this only says the rule in plain words.
export function requiresSentence(requirement: JobRequirement): string {
  const target = requirement.label ?? requirement.environment
  const labels = requirement.when_labels.join(', ')
  const within = requirement.within_text
  const needed = requirement.same_version
    ? `needs ${requirement.job} succeeded in ${target} with the same version${within ? `, within ${within}` : ''}.`
    : `needs a run of ${requirement.job} succeeded in ${target}${within ? ` within ${within}` : ''}.`
  return `In ${labels}: ${needed}`
}

export function requiresSentences(requirements: JobRequirement[] | undefined): string[] {
  return (requirements ?? []).map(requiresSentence)
}
