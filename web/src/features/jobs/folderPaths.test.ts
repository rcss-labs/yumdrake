import { describe, expect, it } from 'vitest'
import type { Folder } from '../../api/types'
import { findFolderByPath, folderAddress } from './folderPaths'

const folder = (id: number, name: string, parent: Folder | null): Folder => ({
  id,
  name,
  parent_id: parent?.id ?? null,
  path: [...(parent?.path ?? []), name],
  job_count_total: 1,
})

describe('folder addresses', () => {
  const special = folder(1, 'R&D #1 100%', null)
  const nested = folder(2, 'Release Notes', special)
  const folders = [special, nested]

  it('encodes each name, keeps "/" between names, and reads back what it wrote', () => {
    const address = folderAddress(nested)
    expect(address).toBe('/jobs?folder=R%26D%20%231%20100%25/Release%20Notes')
    const value = new URL(address, 'http://host').searchParams.get('folder') ?? ''
    expect(findFolderByPath(folders, value)).toBe(nested)
  })

  it('ignores case, and finds nothing for an unknown or empty path', () => {
    expect(findFolderByPath(folders, 'r&d #1 100%/RELEASE notes')).toBe(nested)
    expect(findFolderByPath(folders, 'Release Notes')).toBeUndefined()
    expect(findFolderByPath(folders, '')).toBeUndefined()
  })
})
