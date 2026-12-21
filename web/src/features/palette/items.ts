import { adminSections } from '../admin/sections'
import { can, canSomewhere } from '../../auth/permissions'
import { jobAddress } from '../jobs/folderPaths'
import { navGroups, seesAdmin } from '../../shell/nav'
import { servicePath } from '../service/servicePath'
import { P, type PaletteItem, type PaletteSources } from './types'

/** The entry that opens run number n; the run page itself answers 404 or "no access". */
export function runItem(n: number): PaletteItem {
  return { id: `run:${n}`, kind: 'run', title: `Run #${n}`, target: { kind: 'navigate', to: `/runs/${n}` } }
}

const jobTitle = (job: { title: string; path: string }): string => job.title || job.path

/** A subtitle only when there is text to show. */
const subtitleOf = (text: string): { subtitle?: string } => (text === '' ? {} : { subtitle: text })

/**
 * Every entry the person may use, in this order: pages, jobs, services, environments, actions.
 * Permissions are checked here so the palette does not offer what the person cannot do; the server still decides on submit.
 */
export function buildItems(sources: PaletteSources): PaletteItem[] {
  const { me, jobs, environments, services, assistantVisible, assistantStatus } = sources
  const items: PaletteItem[] = []

  for (const item of navGroups.flat()) {
    if (item.action === undefined || canSomewhere(me, item.action)) {
      items.push({ id: `page:${item.to}`, kind: 'page', title: item.label, target: { kind: 'navigate', to: item.to } })
    }
  }
  if (seesAdmin(me)) {
    for (const section of adminSections) {
      if (canSomewhere(me, section.action) && (section.visible?.(me, assistantStatus) ?? true)) {
        const to = `/admin/${section.slug}`
        items.push({ id: `page:${to}`, kind: 'page', title: `Admin: ${section.label}`, target: { kind: 'navigate', to } })
      }
    }
  }
  items.push({ id: 'page:/profile', kind: 'page', title: 'Your profile', target: { kind: 'navigate', to: '/profile' } })

  for (const job of jobs) {
    if (job.job_id === '') continue
    items.push({
      id: `job:${job.job_id}`,
      kind: 'job',
      title: jobTitle(job),
      ...subtitleOf(job.folder),
      keywords: [job.job_id],
      target: { kind: 'navigate', to: jobAddress(job.job_id) },
    })
  }

  for (const service of services) {
    items.push({
      id: `service:${service.name}`,
      kind: 'service',
      title: service.name,
      ...subtitleOf(service.environments.join(', ')),
      target: { kind: 'navigate', to: servicePath(service.name) },
    })
  }

  for (const environment of environments) {
    items.push({
      id: `environment:${environment.name}`,
      kind: 'environment',
      title: environment.name,
      subtitle: `Runs in ${environment.name}, label ${environment.label}`,
      keywords: [environment.label],
      target: { kind: 'navigate', to: `/runs?environment=${encodeURIComponent(environment.name)}` },
    })
  }

  for (const job of jobs) {
    if (job.job_id === '' || !job.runnable) continue
    // Same check as the Run tab: the job runs in an environment whose label it allows, and a grant covers that environment.
    // The Run tab falls back to the first environment, so the entry names that same environment.
    const allowed = environments.find(
      (environment) =>
        job.labels.includes(environment.label) &&
        can(me, 'run', { label: environment.label, environment: environment.name, folderId: job.folder_id }),
    )
    if (allowed) {
      items.push({
        id: `action:run:${job.job_id}`,
        kind: 'action',
        title: `Run ${jobTitle(job)}`,
        subtitle: 'Opens the Run tab',
        target: {
          kind: 'navigate',
          to: `${jobAddress(job.job_id)}?tab=run&env=${encodeURIComponent(allowed.name)}`,
        },
      })
    }
  }

  for (const environment of environments) {
    if (can(me, 'freeze', { label: environment.label, environment: environment.name })) {
      items.push({
        id: `action:freeze:${environment.name}`,
        kind: 'action',
        title: `Freeze ${environment.name}`,
        subtitle: 'Opens the freeze form',
        target: { kind: 'navigate', to: `/freezes?environment=${encodeURIComponent(environment.name)}` },
      })
    }
  }

  if (assistantVisible && !assistantStatus?.features_off.includes('ask')) {
    items.push({ id: 'action:ask', kind: 'action', title: P.askTitle, subtitle: 'Opens the assistant', target: { kind: 'ask' } })
  }

  return items
}
