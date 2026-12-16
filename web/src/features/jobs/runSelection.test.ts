import { describe, expect, it } from 'vitest'
import type { JobGroup, JobVersions } from '../../api/types'
import { buildSelection, choicesFromSelection, emptyChoices, type Choices } from './runSelection'

const backends: JobGroup = { id: 'backends', label: 'Backends', services: ['api'], needs_version: true, line: 1 }
const ops: JobGroup = { id: 'ops', label: 'Ops', services: ['cache'], needs_version: false, line: 2 }
const data: JobVersions = {
  groups: {
    backends: { common: ['1.4.2', 'dev'], services: { api: [{ tag: '1.4.2', digest: 'd', pushed_at: 'p' }, { tag: 'dev', digest: 'd', pushed_at: 'p' }] }, unavailable: {} },
    ops: { common: [], services: { cache: [] }, unavailable: {} },
  },
}
const choose = (extra: Partial<Choices>): Choices => ({ ...emptyChoices, versions: { backends: '1.4.2' }, ...extra })

describe('config branch choices', () => {
  it('sends config_branch for a group that takes a version, and nothing by default', () => {
    expect(buildSelection([backends], data, choose({})).selection.backends).toEqual({ version: '1.4.2', services: { api: '1.4.2' } })
    expect(buildSelection([backends], data, choose({ configBranches: { backends: 'hotfix' } })).selection.backends).toEqual({
      version: '1.4.2',
      config_branch: 'hotfix',
      services: { api: '1.4.2' },
    })
  })

  it('ignores a branch for a group that takes no version', () => {
    const { selection } = buildSelection([ops], data, { ...emptyChoices, configBranches: { ops: 'hotfix' } })
    expect(selection.ops).toEqual({ version: '', services: { cache: '' } })
  })

  it('keeps the chosen branch when the version changes', () => {
    const first = buildSelection([backends], data, choose({ configBranches: { backends: 'hotfix' } }))
    const second = buildSelection([backends], data, choose({ versions: { backends: 'dev' }, configBranches: { backends: 'hotfix' } }))
    expect(first.selection.backends?.config_branch).toBe('hotfix')
    expect(second.selection.backends?.config_branch).toBe('hotfix')
  })

  it('gives the branch back from a selection, so a run or schedule opens with it', () => {
    const selection = { backends: { version: '1.4.2', config_branch: 'release/2.1', services: { api: '' } } }
    expect(choicesFromSelection([backends], selection).configBranches).toEqual({ backends: 'release/2.1' })
    expect(choicesFromSelection([backends], { backends: { version: '1.4.2', services: { api: '' } } }).configBranches).toEqual({})
  })
})
