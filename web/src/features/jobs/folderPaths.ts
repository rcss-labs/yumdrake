import type { Folder } from '../../api/types'

/** "Backend / Payments": a folder's full path for headlines, group rows and pickers. */
export const folderText = (folder: Pick<Folder, 'path'>): string => folder.path.join(' / ')

/** A job's `folder` string ("Backend/Payments") as the same display text. */
export const jobFolderText = (path: string): string => path.split('/').join(' / ')

/** The folders from the top down to `target`, found by following parent_id. Empty when `target` is undefined. */
export function trailTo(folders: Folder[], target: Folder | undefined): Folder[] {
  const trail: Folder[] = []
  for (let current = target; current !== undefined && trail.length <= folders.length; ) {
    trail.unshift(current)
    const parent: number | null = current.parent_id
    current = parent === null ? undefined : folders.find((folder) => folder.id === parent)
  }
  return trail
}

/** The ids of `root` and every folder below it. */
export function subtreeIds(folders: Folder[], root: Folder): Set<number> {
  const ids = new Set<number>([root.id])
  let grew = true
  while (grew) {
    grew = false
    for (const folder of folders) {
      if (folder.parent_id !== null && ids.has(folder.parent_id) && !ids.has(folder.id)) {
        ids.add(folder.id)
        grew = true
      }
    }
  }
  return ids
}

/** The Jobs page address of a folder: its names from the top, each encoded, joined with "/" ("/jobs?folder=Backend/Payments"). */
export const folderAddress = (folder: Pick<Folder, 'path'>): string =>
  `/jobs?folder=${folder.path.map(encodeURIComponent).join('/')}`

/**
 * The folder a `?folder=` value names: its names from the top joined with "/", matched ignoring case.
 * Names are unique among siblings, so at most one folder matches. Undefined for an unknown path.
 */
export function findFolderByPath(folders: Folder[], address: string): Folder | undefined {
  if (address === '') return undefined
  let current: Folder | undefined
  for (const name of address.split('/')) {
    const parentId: number | null = current?.id ?? null
    current = folders.find((folder) => folder.parent_id === parentId && folder.name.toLowerCase() === name.trim().toLowerCase())
    if (current === undefined) return undefined
  }
  return current
}

/** The page of a job, addressed by its own id (the `job:` line of its YAML). */
export const jobAddress = (jobId: string): string => `/jobs/${encodeURIComponent(jobId)}`
