import { describe, expect, it } from 'vitest'
import { ACTION_WORDS, FOLDERLESS_ACTIONS, GLOBAL_ACTIONS, GRANTABLE_ACTIONS } from './grantWords'

describe('use_assistant as a grant', () => {
  it('use_assistant is grantable with scope fields', () => {
    expect(GRANTABLE_ACTIONS).toContain('use_assistant')
    expect(GLOBAL_ACTIONS).not.toContain('use_assistant')
    expect(FOLDERLESS_ACTIONS).not.toContain('use_assistant')
    expect(ACTION_WORDS.use_assistant).toBe('Use the assistant')
  })
})
