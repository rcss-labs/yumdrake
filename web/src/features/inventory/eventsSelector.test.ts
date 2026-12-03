import { describe, expect, it } from 'vitest'
import { selectorText } from './ServiceInventoryBlock'

describe('selectorText for an events block', () => {
  it('names the bus only when the block sets one', () => {
    const selector = { region: 'eu-central-1', tags: { Role: 'nightly-jobs' } }
    expect(selectorText('EventBridge rules', selector)).toBe('EventBridge rules with tags Role=nightly-jobs in eu-central-1')
    expect(selectorText('EventBridge rules', { ...selector, bus: 'custom-bus' })).toBe(
      'EventBridge rules with tags Role=nightly-jobs in eu-central-1 on bus custom-bus',
    )
  })
})
