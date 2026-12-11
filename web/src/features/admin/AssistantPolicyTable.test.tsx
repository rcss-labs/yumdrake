import { render, screen, within } from '@testing-library/react'
import userEvent from '@testing-library/user-event'
import { describe, expect, it, vi } from 'vitest'
import type { AssistantSettings } from '../../api/types'
import { chooseOption, selectedValue } from '../../test/select'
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

describe('AssistantPolicyTable', () => {
  it('shows a row per label and the default row', () => {
    renderTable()
    expect(screen.getByRole('combobox', { name: 'prod' })).toBeInTheDocument()
    expect(screen.getByRole('combobox', { name: 'staging' })).toBeInTheDocument()
    expect(screen.getByRole('combobox', { name: S.admin.anyOtherLabel })).toBeInTheDocument()
  })

  it('an unlisted label shows the default values', () => {
    renderTable({ labels: ['prod'], policy: { default: { send: 'any', redact: false }, labels: {} } })
    expect(selectedValue(screen.getByRole('combobox', { name: 'prod' }))).toBe('any')
    const row = screen.getByRole('combobox', { name: 'prod' }).closest('tr') as HTMLElement
    expect(within(row).getByRole('checkbox', { name: S.admin.redact })).not.toBeChecked()
  })

  it('changing a row calls onChange with only that label added', async () => {
    const { onChange, user } = renderTable({ labels: ['prod'] })
    await chooseOption(user, screen.getByRole('combobox', { name: 'prod' }), S.admin.anyProvider)
    expect(onChange).toHaveBeenCalledWith({
      default: { send: 'bedrock_only', redact: true },
      labels: { prod: { send: 'any', redact: true } },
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

  it('keeps a stored label that left the inventory', () => {
    renderTable({
      labels: ['prod'],
      policy: { default: defaults.default, labels: { retired: { send: 'none', redact: false } } },
    })
    const row = screen.getByRole('combobox', { name: 'retired' }).closest('tr') as HTMLElement
    expect(within(row).getByText(S.notInInventory)).toBeInTheDocument()
  })
})
