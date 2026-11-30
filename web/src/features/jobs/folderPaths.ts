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
