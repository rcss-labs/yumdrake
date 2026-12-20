import { render, screen, within } from '@testing-library/react'
import userEvent from '@testing-library/user-event'
import { describe, expect, it, vi } from 'vitest'
import type { AssistantSettings } from '../../api/types'
import { S } from '../assistant/strings'
import { AssistantPolicyTable } from './AssistantPolicyTable'

type Policy = AssistantSettings['policy']

const defaults: Policy = { default: { send: 'bedrock_only', redact: true }, labels: {} }

function renderTable(overrides: Partial<Parameters<typeof AssistantPolicyTable>[0]> = {}) {
  const onChange = vi.fn()
  const props = { labels: ['prod', 'staging'], policy: defaults, provider: 'bedrock', onChange, ...overrides }
  render(<AssistantPolicyTable {...props} />)
  return { onChange, user: userEvent.setup() }
}

const rowOf = (name: string) => screen.getByRole('group', { name }).closest('tr') as HTMLElement

describe('AssistantPolicyTable', () => {
  it('shows a row per label and the default row, each with the three choices and a redact switch', () => {
    renderTable()
    for (const name of ['prod', 'staging', S.admin.anyOtherLabel]) {
      const row = rowOf(name)
      expect(within(row).getAllByRole('button').map((button) => button.textContent)).toEqual([
        S.admin.bedrockOnly,
        S.admin.anyProvider,
        S.admin.nothing,
      ])
      expect(within(row).getByRole('switch', { name: S.admin.redactValuesFor(name) })).toBeInTheDocument()
    }
  })

  it('an unlisted label shows the default values', () => {
    renderTable({ labels: ['prod'], policy: { default: { send: 'any', redact: false }, labels: {} } })
    const row = rowOf('prod')
    expect(within(row).getByRole('button', { name: S.admin.anyProvider })).toHaveAttribute('aria-pressed', 'true')
    expect(within(row).getByRole('switch', { name: S.admin.redactValuesFor('prod') })).not.toBeChecked()
  })

  it('choosing for a row calls onChange with only that label added, and keeps its redaction', async () => {
    const { onChange, user } = renderTable({ labels: ['prod'] })
    await user.click(within(rowOf('prod')).getByRole('button', { name: S.admin.anyProvider }))
    expect(onChange).toHaveBeenCalledWith({
      default: { send: 'bedrock_only', redact: true },
      labels: { prod: { send: 'any', redact: true } },
    })
  })

  it("the redact switch changes only that row's redaction", async () => {
    const { onChange, user } = renderTable({ labels: ['prod'] })
    await user.click(within(rowOf('prod')).getByRole('switch', { name: S.admin.redactValuesFor('prod') }))
    expect(onChange).toHaveBeenCalledWith({
      default: { send: 'bedrock_only', redact: true },
      labels: { prod: { send: 'bedrock_only', redact: false } },
    })
  })

  it('notes a label the provider may not read', () => {
    renderTable({
      provider: 'openai',
      labels: ['prod'],
      policy: { default: { send: 'any', redact: false }, labels: { prod: { send: 'bedrock_only', redact: true } } },
    })
    expect(screen.getByText(S.policyWontRead('prod'))).toBeInTheDocument()
  })

  it('shows how many environments carry each label', () => {
    renderTable({ labels: ['prod'], environments: { prod: ['prod-eu', 'prod-us'] } })
    expect(within(rowOf('prod')).getByText('2')).toBeInTheDocument()
  })

  it('keeps a stored label that left the inventory', () => {
    renderTable({
      labels: ['prod'],
      policy: { default: defaults.default, labels: { retired: { send: 'none', redact: false } } },
    })
    expect(within(rowOf('retired')).getByText(S.notInInventory)).toBeInTheDocument()
  })
})
