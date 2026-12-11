import type { ReactNode } from 'react'
import type { AssistantSettings } from '../../api/types'
import { Checkbox } from '../../ui/Checkbox'
import { Select } from '../../ui/Select'
import { S } from '../assistant/strings'

type LabelPolicy = AssistantSettings['policy']['default']
type Policy = AssistantSettings['policy']

export interface AssistantPolicyTableProps {
  labels: string[]
  policy: Policy
  provider: string
  onChange(policy: Policy): void
  disabled?: boolean
}

const SEND_WORDS: Record<LabelPolicy['send'], string> = {
  bedrock_only: S.admin.bedrockOnly,
  any: S.admin.anyProvider,
  none: S.admin.nothing,
}

function forbidsProvider(send: LabelPolicy['send'], provider: string): boolean {
  return send === 'none' || (send === 'bedrock_only' && provider !== 'bedrock')
}

export function AssistantPolicyTable({ labels, policy, provider, onChange, disabled }: AssistantPolicyTableProps) {
  const inInventory = [...labels].sort()
  const leftInventory = Object.keys(policy.labels)
    .filter((label) => !labels.includes(label))
    .sort()

  const rowPolicy = (label: string): LabelPolicy => policy.labels[label] ?? policy.default

  const changeLabel = (label: string, patch: Partial<LabelPolicy>) =>
    onChange({ ...policy, labels: { ...policy.labels, [label]: { ...rowPolicy(label), ...patch } } })

  const changeDefault = (patch: Partial<LabelPolicy>) =>
    onChange({ ...policy, default: { ...policy.default, ...patch } })

  const renderRow = (name: string, current: LabelPolicy, change: (patch: Partial<LabelPolicy>) => void, note?: ReactNode) => (
    <tr key={name}>
      <th scope="row">
        {name}
        {note}
      </th>
      <td>
        <Select
          aria-label={name}
          value={current.send}
          disabled={disabled}
          onChange={(event) => change({ send: event.target.value as LabelPolicy['send'] })}
        >
          {(Object.keys(SEND_WORDS) as LabelPolicy['send'][]).map((send) => (
            <option key={send} value={send}>
              {SEND_WORDS[send]}
            </option>
          ))}
        </Select>
      </td>
      <td>
        <Checkbox
          label={S.admin.redact}
          checked={current.redact}
          disabled={disabled}
          onChange={(event) => change({ redact: event.target.checked })}
        />
      </td>
    </tr>
  )

  return (
    <table>
      <tbody>
        {inInventory.map((label) => {
          const current = rowPolicy(label)
          const note = forbidsProvider(current.send, provider) ? (
            <p>{S.policyWontRead(label)}</p>
          ) : undefined
          return renderRow(label, current, (patch) => changeLabel(label, patch), note)
        })}
        {leftInventory.map((label) =>
          renderRow(label, rowPolicy(label), (patch) => changeLabel(label, patch), <span> {S.notInInventory}</span>),
        )}
        {renderRow(
          S.admin.anyOtherLabel,
          policy.default,
          changeDefault,
          forbidsProvider(policy.default.send, provider) ? (
            <p>{S.policyWontRead(S.admin.anyOtherLabel)}</p>
          ) : undefined,
        )}
      </tbody>
    </table>
  )
}
